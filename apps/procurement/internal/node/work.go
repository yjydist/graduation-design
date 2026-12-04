package node

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"grad/framework/delegation"
	"grad/framework/gateway"
	"grad/framework/ledger"
	"grad/framework/storage/fabric"
	"grad/framework/storage/fabric/provision"
	"grad/framework/transport/gatewayhttp"
	"grad/framework/wallet"
	"grad/procurement/auth"
	"grad/procurement/domain"
	"grad/procurement/storage/postgres"
	"grad/protocol"
	"grad/protocol/registry"
)

func (rt *runtime) recipient(_ context.Context, did string) (wallet.Recipient, error) {
	for role, identity := range rt.fixtures.Identities {
		if identity.ID != did {
			continue
		}
		credential := rt.fixtures.Credentials[role]
		presentation, err := rt.presentation(role)
		if err != nil {
			return wallet.Recipient{}, err
		}
		certification, err := readSecret(rt.state.instance.RegistryPath("certifications", identity.Domain+".jws"))
		if err != nil {
			return wallet.Recipient{}, err
		}
		return wallet.Recipient{
			DID: did, KeyVersion: identity.KeyVersion, CredentialID: credential.ID, Presentation: presentation,
			TrustPaths: []protocol.TrustPathEntry{{Issuer: credential.Issuer, DomainCertification: certification}},
		}, nil
	}
	return wallet.Recipient{}, registry.NewError(protocol.ErrCodeMaterialNotSynced, "recipient presentation unavailable")
}

func (rt *runtime) signedGrant(ctx context.Context, run domain.Run, issuerRole, holderRole, hop string, parent protocol.DelegationEvidence) (protocol.DelegationEvidence, error) {
	issuer := rt.fixtures.Identities[issuerRole]
	holder := rt.fixtures.Identities[holderRole]
	iss, err := rt.recipient(ctx, issuer.ID)
	if err != nil {
		return protocol.DelegationEvidence{}, err
	}
	recipient, err := rt.recipient(ctx, holder.ID)
	if err != nil {
		return protocol.DelegationEvidence{}, err
	}
	snapshot, err := rt.state.full(ctx, protocol.GrantClaims{}, time.Now())
	if err != nil {
		return protocol.DelegationEvidence{}, err
	}
	task := snapshot.Tasks[run.TaskID]
	spec := run.Task.TaskSpec()
	digest, err := spec.Digest()
	if err != nil {
		return protocol.DelegationEvidence{}, err
	}
	if task.ID != run.TaskID || task.Digest != digest || task.Creator != seedSubject(rt, "U") || task.Mode != run.Task.Mode ||
		run.Task.MaxAmountMinor <= 0 || run.Task.MaxAmountMinor > protocol.MaxSafeInt {
		return protocol.DelegationEvidence{}, registry.NewError(protocol.ErrCodeTaskScopeMismatch, "confirmed task does not match the ledger")
	}
	id := run.GrantID(hop)
	constraints := maps.Clone(spec.Constraints)
	constraints["amountMinor"] = protocol.Constraint{Operator: "max", Value: json.RawMessage(strconv.FormatInt(run.Task.MaxAmountMinor, 10))}
	claims := protocol.GrantClaims{
		ID: id, RootID: id, TaskID: task.ID, TaskSpecDigest: task.Digest, AuthorizationMode: task.Mode, PrincipalDomain: task.Domain,
		DeploymentID: rt.cfg.DeploymentID, ResourceID: task.Resource,
		Issuer: iss.DID, IssuerKeyVersion: iss.KeyVersion, IssuerCredentialID: iss.CredentialID,
		Grantee: recipient.DID, GranteeKeyVersion: recipient.KeyVersion, GranteeCredentialID: recipient.CredentialID,
		Resources: spec.Resources, Actions: spec.Actions, Audiences: []string{rt.cfg.Peers["C"].URL},
		Constraints: constraints, NBF: task.NBF, EXP: task.EXP, RemainingDepth: 2,
	}
	if len(parent.Grants) > 0 {
		parentID := run.GrantID("G0")
		parentDigest := protocol.DigestBytes([]byte(parent.Grants[len(parent.Grants)-1]))
		claims.RootID, claims.ParentID, claims.ParentDigest, claims.RemainingDepth = parentID, &parentID, &parentDigest, 1
	}
	priv, err := provision.LoadECPrivateKeyPEM(rt.state.instance.PrivatePath("app", issuerRole+".key.pem"))
	if err != nil {
		return protocol.DelegationEvidence{}, err
	}
	raw, _, err := (*protocol.OperatorRegistry)(nil).SignStableGrant(priv, issuer.KeyID, &claims)
	if err != nil {
		return protocol.DelegationEvidence{}, err
	}
	credentials := append(slices.Clone(parent.AncestorCredentials), protocol.AncestorCredential{
		CredentialID: iss.CredentialID, Presentation: iss.Presentation,
	})
	slices.SortFunc(credentials, func(a, b protocol.AncestorCredential) int {
		return protocol.CompareUTF16(a.CredentialID, b.CredentialID)
	})
	trust := append(slices.Clone(parent.TrustPaths), iss.TrustPaths...)
	trust = append(trust, recipient.TrustPaths...)
	slices.SortFunc(trust, func(a, b protocol.TrustPathEntry) int { return protocol.CompareUTF16(a.Issuer, b.Issuer) })
	trust = slices.CompactFunc(trust, func(a, b protocol.TrustPathEntry) bool { return a.Issuer == b.Issuer })
	evidence := protocol.DelegationEvidence{
		TaskID: task.ID, TaskSpec: spec, Holder: holder.ID, HolderPresentation: recipient.Presentation,
		AncestorCredentials: credentials, Grants: append(slices.Clone(parent.Grants), raw), TrustPaths: trust,
	}
	_, err = rt.delegation.Submit(ctx, delegation.Submission{Key: "stage/" + hop + "/" + run.TaskID, Caller: issuer.Management, Evidence: evidence})
	return evidence, err
}

func seedSubject(rt *runtime, role string) string { return rt.fixtures.Identities[role].ID }

func (rt *runtime) runBackground(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var recovery sync.WaitGroup
	defer recovery.Wait()
	recovery.Go(func() {
		if err := rt.writes.RunRecovery(ctx); err != nil && !errors.Is(err, context.Canceled) {
			slog.Error("management recovery stopped", "error", err)
		}
	})
	if rt.cfg.DomainID == "A" {
		recovery.Go(func() { rt.recoverGrantControls(ctx) })
	}
	if rt.cfg.DomainID == "B" {
		recovery.Go(func() { rt.recoverOrders(ctx) })
	}
	if rt.gateway != nil {
		recovery.Go(func() { rt.runReconciliationAudits(ctx) })
	}
	for ctx.Err() == nil {
		if rt.cfg.DomainID != "C" {
			if err := rt.workflow.ReapExpiredDispatches(ctx); err != nil && ctx.Err() == nil {
				slog.WarnContext(ctx, "expired dispatch sweep failed", "code", registry.ErrCodeStateUnavailable)
			}
		}
		if rt.cfg.DomainID == "A" {
			for _, stage := range []string{"REGISTER_TASK", "DELIVER_G0", "DELIVER_G1", "EXECUTE"} {
				if err := rt.advanceRun(ctx, stage); err != nil && ctx.Err() == nil {
					slog.Warn("procurement run pending", "stage", stage, "code", registry.CodeOf(err), "error", err)
				}
			}
		}
		if rt.gateway != nil {
			_, err := rt.gateway.DeliverPending(ctx, func(ctx context.Context, receipt protocol.ReconciliationReceipt) (protocol.ReconciliationReceipt, error) {
				b, err := gatewayhttp.NewClient(rt.cfg.Peers["B"].URL, nil, rt.clients["B"], nil)
				if err != nil {
					return protocol.ReconciliationReceipt{}, err
				}
				return b.SendReceipt(ctx, receipt)
			})
			if err != nil && ctx.Err() == nil {
				slog.Warn("reconciliation delivery pending", "code", registry.CodeOf(err))
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (rt *runtime) advanceRun(ctx context.Context, stage string) error {
	claim, found, err := rt.workflow.ClaimRun(ctx, stage, 70*time.Second)
	if err != nil || !found {
		return err
	}
	run := claim.Run
	expired := func() bool { return run.Stage != "EXECUTE" && time.Now().Unix() >= run.Task.ExpiresAt }
	var advanceErr error
	settleExpiry := expired()
	if !settleExpiry {
		advanceErr = rt.advance(ctx, &run)
		if advanceErr != nil {
			// Retain stage and original journal keys after a transient failure.
			run = claim.Run
			settleExpiry = expired()
		}
	}
	if settleExpiry {
		advanceErr = errors.Join(advanceErr, rt.expireRun(ctx, &run))
	}
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if !settleExpiry && advanceErr == nil && claim.Run.Stage == "DELIVER_G1" && run.Stage == "EXECUTE" {
		return rt.workflow.PublishDelegation(finishCtx, claim, run, seedSubject(rt, "A1"))
	}
	return errors.Join(advanceErr, rt.workflow.FinishRun(finishCtx, claim, run))
}

func (rt *runtime) expireRun(ctx context.Context, run *domain.Run) error {
	switch run.Stage {
	case "DELIVER_G1":
		// Recover dispatches published by older coordinators before they
		// persisted the corresponding stage. EXECUTE checks B and C at expiry.
		published, err := rt.workflow.HasDispatch(ctx, run.RunID)
		if err != nil {
			return err
		}
		if published {
			markWaitingForAgent(run)
			return nil
		}
	case "REGISTER_TASK":
		// Recover a terminal rejection persisted before a coordinator restart.
		original, err := rt.journal.Load(ctx, taskRegistrationKey(*run))
		if err != nil || recordTaskRegistrationFailure(run, original.Receipt()) {
			return err
		}
	}
	recordRunExpiry(run)
	return nil
}

func markWaitingForAgent(run *domain.Run) {
	run.GrantStatus, run.GrantRevision = registry.Active, 1
	run.Status, run.Stage = "WAITING_AGENT", "EXECUTE"
	run.AllowedActions = []string{"suspend", "revoke"}
}

func recordRunExpiry(run *domain.Run) {
	run.Status = "EXPIRED"
	run.AllowedActions = []string{}
	run.Steps = append(run.Steps, domain.RunStep{Stage: run.Stage, Status: run.Status, At: time.Now().Unix()})
}

func taskRegistrationKey(run domain.Run) string { return "stage/task/" + run.TaskID }

// recordTaskRegistrationFailure settles a run only from a terminal journal receipt.
func recordTaskRegistrationFailure(run *domain.Run, operation *ledger.OperationReceipt) bool {
	if operation == nil || operation.Status != "FAILED" || operation.FailureCode == nil {
		return false
	}
	run.Status = "FAILED"
	run.AllowedActions = []string{}
	run.Steps = append(run.Steps, domain.RunStep{
		Stage: run.Stage, Status: run.Status, Code: *operation.FailureCode, TxID: operation.TxID, At: time.Now().Unix(),
	})
	return true
}

func (rt *runtime) advance(ctx context.Context, run *domain.Run) error {
	owner := rt.fixtures.Identities["U"]
	task := run.Task.TaskSpec()
	switch run.Stage {
	case "REGISTER_TASK":
		digest, err := task.Digest()
		if err != nil {
			return err
		}
		record := registry.Task{
			Bound: registry.Bound{DeploymentID: rt.cfg.DeploymentID}, ID: run.TaskID,
			Creator: owner.ID, CreatorCredential: rt.fixtures.Credentials["U"].ID, CreatorKeyVersion: owner.KeyVersion,
			Domain: "A", Mode: run.Task.Mode, Resource: rt.state.deploy.Bootstrap.ResourceID, Digest: digest,
			Interval: registry.Interval{NBF: run.ConfirmedAt - 10, EXP: run.Task.ExpiresAt},
		}
		raw, err := protocol.MarshalJCS(record)
		if err != nil {
			return err
		}
		operation, err := rt.writeGrant(ctx, taskRegistrationKey(*run), owner.Management, "RegisterTask", raw)
		if recordTaskRegistrationFailure(run, operation) {
			return nil
		}
		if err != nil {
			return err
		}
		run.Steps = append(run.Steps, domain.RunStep{Stage: run.Stage, Status: "CONFIRMED", TxID: operation.TxID, At: time.Now().Unix()})
		run.Stage = "DELIVER_G0"
	case "DELIVER_G0":
		var root protocol.DelegationEvidence
		var err error
		if run.Task.Mode == registry.ModeResourcePreauth {
			root, err = peerJSON[protocol.DelegationEvidence](ctx, rt, "C", "POST", "/internal/root-grants", run)
		} else {
			root, err = rt.signedGrant(ctx, *run, "PA", "U", "G0", protocol.DelegationEvidence{})
		}
		if err != nil {
			return err
		}
		if _, err := rt.delegation.Receive(ctx, owner.ID, root); err != nil {
			return err
		}
		if _, err := peerJSON[gateway.TrustedContext](ctx, rt, "C", "POST", "/internal/task-context", map[string]string{"taskId": run.TaskID}); err != nil {
			return err
		}
		run.Stage = "DELIVER_G1"
	case "DELIVER_G1":
		root, err := rt.delegation.Delivery(ctx, owner.ID, run.GrantID("G0"), true)
		if err != nil {
			return err
		}
		g1, err := rt.signedGrant(ctx, *run, "U", "A1", "G1", root)
		if err != nil {
			return err
		}
		if _, err := rt.delegation.Receive(ctx, g1.Holder, g1); err != nil {
			return err
		}
		if err := rt.wallet.AddGrant(g1); err != nil {
			return err
		}
		markWaitingForAgent(run)
	case "EXECUTE":
		expired := time.Now().Unix() >= run.Task.ExpiresAt
		var pending orderProgress
		if expired {
			// An intent is durable before a send. Read it before checking
			// the resource, so a just-committed order cannot be missed.
			var err error
			pending, err = peerJSON[orderProgress](ctx, rt, "B", "POST", "/internal/order-progress/"+run.RunID, nil)
			if err != nil {
				return err
			}
		}
		reassignment, approved, err := rt.workflow.Reassignment(ctx, run.RunID)
		if err != nil {
			return err
		}
		request := taskOutcomeRequest{TaskID: run.TaskID, Expired: expired}
		if approved {
			request.Actor = reassignment.Recipient
		}
		outcome, err := peerJSON[taskOutcome](ctx, rt, "C", "POST", "/internal/task-outcome", request)
		if err != nil {
			return err
		}
		switch {
		case outcome.Ordered:
			run.Status = "DECIDED"
			run.Steps = append(run.Steps, domain.RunStep{Stage: run.Stage, Status: run.Status, Code: "ALLOW", At: time.Now().Unix(),
				OrderID: outcome.OrderID, DecisionID: outcome.DecisionID})
		case pending.Unknown:
			run.Status = "OUTCOME_UNKNOWN"
		case outcome.DenialCode != "":
			run.Status = "GATEWAY_DENIED"
			run.AllowedActions = []string{}
			run.Steps = append(run.Steps, domain.RunStep{Stage: run.Stage, Status: run.Status, Code: outcome.DenialCode, At: time.Now().Unix(),
				DecisionID: outcome.DecisionID})
		case expired:
			recordRunExpiry(run)
		case run.Status == "GATEWAY_DENIED":
			run.Status = "WAITING_AGENT"
		}
	}
	return nil
}

type dispatchContextKey struct{}

// Check classifies inactive claims before the actor can start any action.
func (rt *runtime) Check(ctx context.Context, claim domain.Dispatch, active bool) error {
	_, err := rt.bound(ctx, claim, active)
	if active && claim.Phase == "EXECUTE" && (err == nil || errors.Is(err, domain.ErrDispatchDeferred)) {
		assignments, lookupErr := rt.workflow.ExecutionDispatches(ctx, claim.RunID)
		if lookupErr != nil {
			return lookupErr
		}
		for _, assignment := range assignments {
			key, lookupErr := rt.orderIntentKey(assignment)
			if lookupErr != nil {
				return lookupErr
			}
			intent, lookupErr := rt.wallet.InspectStoredIntent(ctx, key)
			if lookupErr != nil && !errors.Is(lookupErr, wallet.ErrNotFound) {
				return lookupErr
			}
			if intent.Status == wallet.IntentOutcomeUnknown {
				return errors.Join(domain.ErrDispatchReconcile, err)
			}
		}
	}
	return err
}

func (rt *runtime) bound(ctx context.Context, claim domain.Dispatch, active bool) (*wallet.ExecutionScope, error) {
	binding := dispatchBinding(claim)
	ctx = context.WithValue(ctx, dispatchContextKey{}, claim)
	if err := rt.verifyWalletScope(ctx, binding, active); err != nil {
		return nil, err
	}
	if active {
		evidence, err := rt.delegation.Delivery(ctx, claim.Actor, claim.GrantID, true)
		if err != nil {
			return nil, err
		}
		if err := rt.wallet.AddGrant(evidence); err != nil {
			return nil, err
		}
	}
	return rt.wallet.Bind(binding)
}

func dispatchBinding(claim domain.Dispatch) wallet.ScopeBinding {
	return wallet.ScopeBinding{Actor: claim.Actor, GrantID: claim.GrantID, TaskID: claim.TaskID,
		AuthorizationMode: claim.Task.Mode, IdempotencyPrefix: claim.RunID}
}

func (rt *runtime) orderIntentKey(claim domain.Dispatch) (wallet.IntentKey, error) {
	scope, err := rt.wallet.Bind(dispatchBinding(claim))
	if err != nil {
		return wallet.IntentKey{}, err
	}
	return wallet.IntentKey{Actor: claim.Actor, TaskID: claim.TaskID,
		Action: domain.OrderCreate, IdempotencyKey: scope.IdempotencyKey(domain.OrderCreate)}, nil
}

// recoverOrder seals unsent work after permanent retirement and registers
// uncertain sends from released work using B's existing peer identity.
func (rt *runtime) recoverOrder(ctx context.Context, claim domain.Dispatch) (bool, error) {
	key, err := rt.orderIntentKey(claim)
	if err != nil {
		return false, err
	}
	var intent wallet.IntentView
	if claim.ReconcileOnly || time.Now().Unix() >= claim.Task.ExpiresAt {
		intent, err = rt.wallet.StopUnsentIntent(ctx, key)
	} else {
		intent, err = rt.wallet.InspectStoredIntent(ctx, key)
	}
	if err != nil && !errors.Is(err, wallet.ErrNotFound) {
		return false, err
	}
	if intent.Status == wallet.IntentOutcomeUnknown {
		intent, err = rt.wallet.ReconcileStoredIntent(ctx, key)
		if err != nil {
			// A transient outage must not make the coordinator treat the
			// durable uncertain send as an absent order.
			slog.Warn("order reconciliation pending", "run", claim.RunID, "code", registry.CodeOf(err))
			return true, nil
		}
		return intent.Status == wallet.IntentOutcomeUnknown, nil
	}
	return false, nil
}

func (rt *runtime) recoverOrders(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var cursor domain.Dispatch
	for ctx.Err() == nil {
		dispatches, err := rt.workflow.RecoverableOrders(ctx, cursor)
		if err != nil {
			if ctx.Err() == nil {
				slog.WarnContext(ctx, "order recovery query failed", "code", registry.ErrCodeStateUnavailable)
			}
			// Retry from the same cursor if reading the batch stopped midway.
			dispatches = nil
		} else if len(dispatches) == 0 {
			cursor = domain.Dispatch{}
		}
		for _, claim := range dispatches {
			var unknown bool
			unknown, err = rt.recoverOrder(ctx, claim)
			if err == nil && !unknown {
				err = rt.workflow.CompleteOrderRecovery(ctx, claim)
			}
			if err != nil && ctx.Err() == nil {
				slog.Warn("order intent recovery pending", "run", claim.RunID, "code", registry.CodeOf(err))
			}
			cursor = claim
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (rt *runtime) verifyWalletScope(ctx context.Context, binding wallet.ScopeBinding, active bool) error {
	claim, ok := ctx.Value(dispatchContextKey{}).(domain.Dispatch)
	if !ok || claim.Actor != binding.Actor || claim.GrantID != binding.GrantID || claim.TaskID != binding.TaskID || claim.RunID != binding.IdempotencyPrefix {
		return registry.NewError(protocol.ErrCodeTaskScopeMismatch, "wallet binding does not match the task claim")
	}
	current, err := rt.workflow.DispatchByClaim(ctx, claim.Actor, claim.TokenID)
	if err != nil || current.LeaseID != claim.LeaseID || current.GrantID != binding.GrantID || current.TaskID != binding.TaskID {
		return registry.NewError(protocol.ErrCodeTaskScopeMismatch, "task claim is inactive")
	}
	if !active {
		return nil
	}
	now := time.Now()
	if current.ReconcileOnly || now.Unix() >= current.Task.ExpiresAt {
		return errors.Join(domain.ErrDispatchRetired, registry.Reject(protocol.ErrCodeGrantInactive))
	}
	snapshot, err := rt.state.AssembleSnapshot(ctx, binding.GrantID, now)
	if err != nil {
		return err
	}
	path := snapshot.Snapshot.Grants
	leaf := path[binding.GrantID]
	if leaf.Grantee != binding.Actor || leaf.Task != binding.TaskID || leaf.Mode != binding.AuthorizationMode {
		return registry.NewError(protocol.ErrCodeTaskScopeMismatch, "grant does not match the task claim")
	}
	inactive := registry.NewError(protocol.ErrCodeAncestorInactive, "authorization is inactive")
	deferred := false
	for _, grant := range path {
		if grant.Status == registry.Revoked || now.Unix() >= grant.EXP {
			return errors.Join(domain.ErrDispatchRetired, inactive)
		}
		deferred = deferred || grant.Status != registry.Active || !grant.Interval.Current(now, 0)
	}
	if deferred {
		return errors.Join(domain.ErrDispatchDeferred, inactive)
	}
	return nil
}

func (rt *runtime) Invoke(ctx context.Context, claim domain.Dispatch, tool domain.ToolCommand) (any, error) {
	active := tool.Name != domain.ReconcileOrderTool
	scope, err := rt.bound(ctx, claim, active)
	if err != nil {
		return nil, err
	}
	ctx = context.WithValue(ctx, dispatchContextKey{}, claim)
	switch args := tool.Arguments.(type) {
	case domain.InspectWalletArgs:
		return domain.InspectWallet(ctx, scope)
	case domain.DelegateGrantArgs:
		return rt.delegate(ctx, claim, scope, args.SubjectDID, args.MaxAmountMinor, args.RemainingDepth, args.ExpiresInSeconds)
	case domain.ReplaceGrantArgs:
		return rt.replace(ctx, claim, scope, args)
	case domain.RequestQuoteArgs:
		payload, err := protocol.MarshalJCS(claim.Task.Terms())
		if err != nil {
			return nil, err
		}
		return scope.InvokeRenewableAction(ctx, wallet.ActionInput{Resource: domain.QuotesURI, Action: domain.QuoteRead, Payload: payload}, domain.CodeQuoteExpiry)
	case domain.CreateOrderArgs:
		return invokeAction(ctx, scope, domain.OrdersURI, domain.OrderCreate, domain.OrderInput{
			Terms: claim.Task.Terms(), QuoteID: args.QuoteID, AmountMinor: args.AmountMinor,
		})
	case domain.ReconcileOrderArgs:
		return scope.ReconcileAction(ctx, domain.OrderCreate, args.IdempotencyKey)
	default:
		return nil, registry.NewError(protocol.ErrCodeInvalidSchema, "unsupported workflow action")
	}
}

func invokeAction(ctx context.Context, scope *wallet.ExecutionScope, resource, action string, value any) (*protocol.ExecuteResponse, error) {
	payload, err := protocol.MarshalJCS(value)
	if err != nil {
		return nil, err
	}
	return scope.InvokeAction(ctx, wallet.ActionInput{Resource: resource, Action: action, Payload: payload})
}

func (rt *runtime) delegate(ctx context.Context, claim domain.Dispatch, scope *wallet.ExecutionScope, subject string,
	limit int64, depth int, lifetime int64) (any, error) {
	if subject == "" {
		subject = seedSubject(rt, "B1")
	}
	if claim.Phase != "DELEGATE" || subject != seedSubject(rt, "B1") {
		return nil, registry.NewError(protocol.ErrCodeTaskScopeMismatch, "recipient was not approved for this dispatch")
	}
	if limit == 0 {
		limit = claim.Task.MaxAmountMinor
	}
	if limit < 1 || limit > claim.Task.MaxAmountMinor || depth != 0 || lifetime < 0 {
		return nil, registry.NewError(protocol.ErrCodeDelegationExpansion, "requested award exceeds the task scope")
	}
	spec := claim.Task.TaskSpec()
	bounds := maps.Clone(spec.Constraints)
	bounds["amountMinor"] = protocol.Constraint{Operator: "max", Value: json.RawMessage(strconv.FormatInt(limit, 10))}
	deadline := claim.Task.ExpiresAt
	if lifetime > 0 {
		deadline = min(deadline, claim.ConfirmedAt+lifetime)
	}
	input := wallet.DelegateInput{IdempotencyKey: "delegate", RecipientDID: subject, Resources: spec.Resources, Actions: spec.Actions,
		Audiences: []string{rt.cfg.Peers["C"].URL}, Constraints: bounds,
		NotBefore: claim.ConfirmedAt - 10, ExpiresAt: deadline, RemainingDepth: 0}
	return scope.Delegate(ctx, input)
}

func (rt *runtime) submitWalletGrant(ctx context.Context, key string, evidence protocol.DelegationEvidence, prior *registry.Mutation) error {
	claim, ok := ctx.Value(dispatchContextKey{}).(domain.Dispatch)
	if !ok || claim.TaskID != evidence.TaskID ||
		(prior == nil && (claim.Phase != "DELEGATE" || evidence.Holder != seedSubject(rt, "B1"))) ||
		(prior != nil && claim.Phase != "REASSIGN") {
		return registry.NewError(protocol.ErrCodeTaskScopeMismatch, "missing scoped delegation assignment")
	}
	delivery := dispatchDelivery{Evidence: evidence}
	if prior != nil {
		approved, err := rt.approvedReassignment(ctx, claim)
		if err != nil {
			return err
		}
		if *prior != approved.Old || evidence.Holder != approved.Recipient {
			return registry.Reject(protocol.ErrCodeTaskScopeMismatch)
		}
		delivery.ReplacesGrantID = prior.ID
	}
	role := rt.actorRoles[claim.Actor]
	grant, err := rt.delegation.Submit(ctx, delegation.Submission{
		Key: key, Caller: rt.fixtures.Identities[role].Management, Evidence: evidence, Replace: prior,
	})
	if err != nil {
		return err
	}
	delivery.Dispatch = domain.Dispatch{Run: claim.Run, Actor: evidence.Holder, GrantID: grant.Record.ID, Phase: "EXECUTE"}
	if _, err := peerJSON[map[string]string](ctx, rt, "B", "POST", "/internal/dispatches", delivery); err != nil {
		return err
	}
	if prior != nil {
		return rt.workflow.RecordReassignmentDelivery(ctx, claim.RunID, grant.Record.ID)
	}
	return nil
}

func (rt *runtime) Completed(ctx context.Context, claim domain.Dispatch) (bool, error) {
	if claim.ReconcileOnly && claim.Phase != "EXECUTE" {
		return true, nil
	}
	if claim.Phase == "REASSIGN" {
		approval, err := rt.approvedReassignment(ctx, claim)
		return approval.DeliveredGrantID != "", err
	}
	if claim.Phase == "DELEGATE" {
		status, err := peerJSON[map[string]bool](ctx, rt, "B", "GET", "/internal/dispatches/"+claim.RunID, nil)
		return status["accepted"], err
	}
	scope, err := rt.bound(ctx, claim, false)
	if err != nil {
		return false, err
	}
	ctx = context.WithValue(ctx, dispatchContextKey{}, claim)
	intent, err := scope.InspectIntent(ctx, domain.OrderCreate)
	if errors.Is(err, wallet.ErrNotFound) {
		return claim.ReconcileOnly, nil
	}
	if err == nil && claim.ReconcileOnly && intent.Status == wallet.IntentPending {
		intent, err = scope.StopUnsentAction(ctx, domain.OrderCreate)
	}
	return intent.Status == wallet.IntentCompleted || intent.Status == wallet.IntentReconciled ||
		(intent.Status == wallet.IntentFailed && (claim.ReconcileOnly ||
			(intent.FailureCode != "" && intent.DecisionID != "" && !domain.RetryOrderDenial(intent.FailureCode)))), err
}

func (rt *runtime) Control(ctx context.Context, p auth.Principal, run domain.Run, method, key string) (domain.Run, error) {
	control, found, err := rt.workflow.GrantControl(ctx, p.SubjectID, run.RunID, key)
	if err != nil {
		return domain.Run{}, err
	}
	if !found {
		snapshot, err := rt.state.full(ctx, protocol.GrantClaims{}, time.Now())
		if err != nil {
			return domain.Run{}, err
		}
		grant := snapshot.Grants[run.GrantID("G1")]
		if grant.ID == "" || grant.Issuer != p.SubjectID {
			return domain.Run{}, registry.NewError(protocol.ErrCodeTaskScopeMismatch, "run authority is absent")
		}
		control, err = rt.workflow.ReserveGrantControl(ctx, p.SubjectID, run.RunID, key, postgres.GrantControl{
			Method:   method,
			Caller:   &p.Management,
			Mutation: registry.Mutation{Bound: grant.Bound, ID: grant.ID, ExpectedRevision: run.GrantRevision, ExpectedDigest: grant.Digest, Reason: "owner control"},
		})
		if err != nil {
			return domain.Run{}, err
		}
	}
	if control.Method != method {
		return domain.Run{}, registry.NewError(protocol.ErrCodeIdempotencyConflict, "key already belongs to another grant control")
	}
	reservation := postgres.ReservedGrantControl{Owner: p.SubjectID, RunID: run.RunID, Key: key, Control: control}
	if control.Caller != nil && *control.Caller != p.Management {
		return domain.Run{}, registry.Reject(protocol.ErrCodeTaskScopeMismatch)
	}
	return rt.completeGrantControl(ctx, reservation, p.Management)
}

// completeGrantControl always drives the admitted operation key. A durable
// ledger result can be projected even when the browser has disconnected.
func (rt *runtime) completeGrantControl(ctx context.Context, reservation postgres.ReservedGrantControl, caller registry.Management) (domain.Run, error) {
	control := reservation.Control
	if control.Run != nil {
		return *control.Run, nil
	}
	if control.Failure != "" {
		return domain.Run{}, registry.NewError(control.Failure, "ledger rejected the original operation")
	}
	raw, err := protocol.MarshalJCS(control.Mutation)
	if err != nil {
		return domain.Run{}, err
	}
	opKey := "control/" + reservation.RunID + "/" + reservation.Key
	op, err := rt.journal.Load(ctx, opKey)
	if err != nil {
		return domain.Run{}, err
	}
	var receipt *ledger.OperationReceipt
	if op == nil {
		receipt, err = rt.writeGrant(ctx, opKey, caller, control.Method, raw)
	} else {
		if err := op.VerifyInput(caller, control.Method, raw); err != nil {
			return domain.Run{}, err
		}
		if op.Status == "PENDING" {
			op, err = rt.journal.Recover(ctx, opKey)
		}
		receipt = op.Receipt()
		if err == nil {
			err = fabric.ExpectOperation(op, "VALID")
		}
	}
	if receipt == nil {
		return domain.Run{}, err
	}
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if receipt.Status == "FAILED" && receipt.FailureCode != nil {
		failure := registry.NewError(*receipt.FailureCode, "ledger rejected the original operation")
		return domain.Run{}, errors.Join(failure, rt.workflow.FailGrantControl(finishCtx, reservation, *receipt.FailureCode))
	}
	if err != nil {
		return domain.Run{}, err
	}
	return rt.workflow.SettleGrantControl(finishCtx, reservation.Owner, reservation.RunID, reservation.Key, receipt.TxID)
}

func (rt *runtime) recoverGrantControls(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var cursor postgres.ReservedGrantControl
	for ctx.Err() == nil {
		reservations, err := rt.workflow.PendingGrantControls(ctx, cursor)
		if err != nil && ctx.Err() == nil {
			slog.Warn("grant control recovery query failed", "code", registry.CodeOf(err))
		}
		if err == nil && len(reservations) == 0 {
			cursor = postgres.ReservedGrantControl{}
		}
		for _, reservation := range reservations {
			cursor = reservation
			caller := reservation.Control.Caller
			if caller == nil {
				// Older reservations could only come from the local buyer.
				buyer := rt.fixtures.Identities["U"]
				if buyer.ID != reservation.Owner {
					continue
				}
				caller = &buyer.Management
			}
			if _, err := rt.completeGrantControl(ctx, reservation, *caller); err != nil && ctx.Err() == nil {
				slog.Warn("grant control recovery pending", "run", reservation.RunID, "code", registry.CodeOf(err))
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

var _ domain.Operations = (*runtime)(nil)
