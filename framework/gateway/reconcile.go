package gateway

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"grad/framework/ledger"
	"grad/protocol"
	"grad/protocol/registry"
)

const (
	OutcomeUnknown    = "UNKNOWN"
	OutcomeCreated    = "CREATED"
	OutcomeNotCreated = "NOT_CREATED"
)

// RegisterReconciliationCase fences future executions of the same action key.
// It uses the same lock as Execute so a committed effect is discoverable even
// when a final dispatch races with the wallet's stop request.
func (g *AuthGateway) RegisterReconciliationCase(ctx context.Context, caller CallerIdentity, req protocol.ReconciliationCaseRequest) (*protocol.ReconciliationCaseResponse, error) {
	if caller.DID == "" || caller.Role == "" || g.cfg.AuthorizeRecovery == nil || !g.cfg.AuthorizeRecovery(caller, req.Request.Actor) {
		return nil, registry.NewError(protocol.ErrCodeAuditForbidden, "recovery caller is not authorized")
	}
	if strings.TrimSpace(req.CaseID) == "" || req.SendRevision < 2 || req.DeploymentID != g.cfg.DeploymentID {
		return nil, registry.NewError(protocol.ErrCodeInvalidSchema, "reconciliation case requires post-stop revision and deployment")
	}
	if _, err := g.validateRequest(req.Request); err != nil {
		return nil, err
	}
	hash, err := req.Request.Hash(false)
	if err != nil {
		return nil, err
	}
	if req.RequestHash != hash {
		return nil, registry.NewError(protocol.ErrCodeBindingMismatch, "reconciliation request hash mismatch")
	}
	req.ChallengeIDs = canonicalIDs(req.ChallengeIDs)
	key := keyFor(req.Request)
	err = g.cfg.Store.Write(ctx, func(ctx context.Context) error {
		if err := g.cfg.Store.LockActionKey(ctx, key); err != nil {
			return err
		}
		existing, err := g.cfg.Store.CaseForAction(ctx, key)
		if err == nil {
			if existing.CaseID != req.CaseID || existing.RequestHash != req.RequestHash ||
				existing.SendRevision != req.SendRevision || !slices.Equal(existing.ChallengeIDs, req.ChallengeIDs) {
				return registry.NewError(protocol.ErrCodeIdempotencyConflict, "action reconciliation binding already exists")
			}
			return nil
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		record, err := g.cfg.Store.BusinessKey(ctx, key)
		if err == nil && record.RequestHash != hash {
			return registry.NewError(protocol.ErrCodeIdempotencyConflict, "idempotency key is bound to another request")
		}
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		return g.cfg.Store.InsertCase(ctx, req)
	})
	if err != nil {
		return nil, storageError("register reconciliation case", err)
	}
	return &protocol.ReconciliationCaseResponse{
		CaseID: req.CaseID, DeploymentID: g.cfg.DeploymentID, SendRevision: req.SendRevision,
		Actor: key.Actor, TaskID: key.TaskID, Action: key.Action, IdempotencyKey: key.IdempotencyKey,
		RequestHash: hash, ChallengeIDs: req.ChallengeIDs, Status: "REGISTERED",
	}, nil
}

// AuditReconciliation checks the candidate challenges and business key under
// lock, then replays immutable creation evidence after releasing those locks.
func (g *AuthGateway) AuditReconciliation(ctx context.Context, caller CallerIdentity, req protocol.AuditReconciliationRequest) (*protocol.AuditReconciliationResponse, error) {
	if !g.AuthorizeAudit(caller) {
		return nil, registry.NewError(protocol.ErrCodeAuditForbidden, "audit caller is not authorized")
	}
	key, caseReq, err := g.resolveAuditRequest(ctx, req)
	if err != nil {
		return nil, err
	}
	audit := protocol.AuditReconciliationResponse{
		CaseID: caseReq.CaseID, DeploymentID: g.cfg.DeploymentID, SendRevision: caseReq.SendRevision,
		Actor: key.Actor, TaskID: key.TaskID, Action: key.Action, IdempotencyKey: key.IdempotencyKey,
		RequestHash: caseReq.RequestHash, Outcome: OutcomeUnknown, HistoricalStatus: "NO_DECISION", VerifierID: caller.DID,
	}
	var creationDecision string
	err = g.cfg.Store.Write(ctx, func(ctx context.Context) error {
		expected := canonicalIDs(slices.Concat(caseReq.ChallengeIDs, req.ChallengeIDs))
		challenges, err := g.cfg.Store.LockActiveChallenges(ctx, ChallengeKey{key.Actor, key.TaskID, caseReq.RequestHash})
		if err != nil {
			return err
		}
		if err := g.cfg.Store.LockActionKey(ctx, key); err != nil {
			return err
		}
		now, err := g.cfg.Store.Clock(ctx)
		if err != nil {
			return err
		}
		audit.AuditAt = now.Unix()
		audit.LockedChallengeIDs = make([]string, 0, len(challenges))
		terminated := len(challenges) > 0
		for _, ch := range challenges {
			audit.LockedChallengeIDs = append(audit.LockedChallengeIDs, ch.ChallengeID)
			if ch.ConsumedAt == nil {
				terminated = terminated && now.Unix() >= ch.ExpiresAt
				continue
			}
			if ch.DecisionID == nil {
				terminated = false
				continue
			}
			decision, err := g.cfg.Store.Decision(ctx, *ch.DecisionID)
			if errors.Is(err, ErrNotFound) {
				terminated = false
				continue
			}
			if err != nil {
				return err
			}
			if decision.Outcome == DecisionDeny {
				audit.DenialDecisionIDs = append(audit.DenialDecisionIDs, *ch.DecisionID)
			} else {
				terminated = false
			}
		}
		// Any candidate whose binding cannot be confirmed keeps the
		// outcome unknown. The returned set never leaks another request.
		for _, id := range expected {
			terminated = terminated && slices.Contains(audit.LockedChallengeIDs, id)
		}
		record, err := g.cfg.Store.BusinessKey(ctx, key)
		switch {
		case err == nil && record.RequestHash != caseReq.RequestHash:
			return registry.NewError(protocol.ErrCodeIdempotencyConflict, "audit request mismatches the action key binding")
		case err == nil && record.DecisionID != "" && record.Result.ID != "":
			audit.Outcome, audit.ResultID = OutcomeCreated, &record.Result.ID
			creationDecision = record.DecisionID
		case errors.Is(err, ErrNotFound) && caseReq.SendRevision >= 2 && terminated:
			audit.Outcome, audit.HistoricalReason = OutcomeNotCreated, "creation is fenced and all candidate challenges terminated"
		case err != nil && !errors.Is(err, ErrNotFound):
			return err
		default:
			audit.HistoricalReason = "outcome is unconfirmed"
		}
		return nil
	})
	if err != nil {
		return nil, storageError("check reconciliation outcome", err)
	}
	if creationDecision != "" {
		audit.CreationDecisionID = &creationDecision
		if err := g.reviewCreation(ctx, &audit, key, creationDecision); err != nil {
			return nil, storageError("replay committed decision", err)
		}
	}
	err = g.cfg.Store.Write(ctx, func(ctx context.Context) error {
		checkNo, err := g.cfg.Store.NextAuditCheck(ctx, audit.CaseID)
		if err != nil {
			return err
		}
		audit.CheckNo = checkNo
		audit.Receipt = protocol.ReconciliationReceipt{
			CaseID: audit.CaseID, CheckNo: checkNo, SendRevision: audit.SendRevision, DeploymentID: audit.DeploymentID,
			Actor: audit.Actor, TaskID: audit.TaskID, Action: audit.Action, IdempotencyKey: audit.IdempotencyKey, RequestHash: audit.RequestHash,
			Outcome: audit.Outcome, ResultID: audit.ResultID, CreationDecisionID: audit.CreationDecisionID,
			HistoricalStatus: audit.HistoricalStatus, AuditAt: audit.AuditAt,
		}
		return g.cfg.Store.InsertAudit(ctx, audit)
	})
	if err != nil {
		return nil, storageError("record reconciliation audit", err)
	}
	return &audit, nil
}

func (g *AuthGateway) resolveAuditRequest(ctx context.Context, req protocol.AuditReconciliationRequest) (ActionKey, protocol.ReconciliationCaseRequest, error) {
	if req.DeploymentID != "" && req.DeploymentID != g.cfg.DeploymentID {
		return ActionKey{}, protocol.ReconciliationCaseRequest{}, registry.NewError(protocol.ErrCodeBindingMismatch, "audit deployment mismatch")
	}
	key := ActionKey{req.Actor, req.TaskID, req.Action, req.IdempotencyKey}
	hash := req.RequestHash
	if req.Request != nil {
		if _, err := g.validateRequest(*req.Request); err != nil {
			return ActionKey{}, protocol.ReconciliationCaseRequest{}, err
		}
		computed, err := req.Request.Hash(false)
		if err != nil {
			return ActionKey{}, protocol.ReconciliationCaseRequest{}, err
		}
		requestKey := keyFor(*req.Request)
		if !keyMatches(key, requestKey) || (hash != "" && hash != computed) {
			return ActionKey{}, protocol.ReconciliationCaseRequest{}, registry.NewError(protocol.ErrCodeBindingMismatch, "audit request binding mismatch")
		}
		key, hash = requestKey, computed
	}
	var stored protocol.ReconciliationCaseRequest
	var err error
	if req.CaseID != "" {
		stored, err = g.cfg.Store.Case(ctx, req.CaseID)
		if errors.Is(err, ErrNotFound) {
			return ActionKey{}, protocol.ReconciliationCaseRequest{}, registry.NewError("NOT_FOUND", "reconciliation case not found")
		}
	} else if key.Actor != "" && key.TaskID != "" && key.Action != "" && idempotencyKeyPattern.MatchString(key.IdempotencyKey) {
		stored, err = g.cfg.Store.CaseForAction(ctx, key)
	} else {
		return ActionKey{}, protocol.ReconciliationCaseRequest{}, registry.NewError(protocol.ErrCodeInvalidSchema, "audit requires a caseId or a complete action key")
	}
	if errors.Is(err, ErrNotFound) && protocol.IsHexDigest(hash, false) {
		// Observing a key without a registered stop may identify an
		// existing result, but cannot certify a negative outcome.
		return key, protocol.ReconciliationCaseRequest{CaseID: "urn:grad:audit:" + protocol.NewUUID(), SendRevision: 1, RequestHash: hash}, nil
	}
	if err != nil {
		return ActionKey{}, protocol.ReconciliationCaseRequest{}, storageError("read reconciliation case", err)
	}
	storedKey := keyFor(stored.Request)
	if !keyMatches(key, storedKey) || (hash != "" && hash != stored.RequestHash) {
		return ActionKey{}, protocol.ReconciliationCaseRequest{}, registry.NewError(protocol.ErrCodeIdempotencyConflict, "audit binding mismatches registered case")
	}
	return storedKey, stored, nil
}

func (g *AuthGateway) reviewCreation(ctx context.Context, audit *protocol.AuditReconciliationResponse, key ActionKey, decisionID string) error {
	record, err := g.cfg.Store.Decision(ctx, decisionID)
	audit.HistoricalStatus = "INCOMPLETE"
	if errors.Is(err, ErrNotFound) {
		audit.HistoricalReason = "original creation decision unavailable"
		return nil
	}
	if err != nil {
		return err
	}
	if record.StateSource == ledger.SourceCentralized {
		audit.HistoricalReason = "centralized decision has no Fabric block history"
		return nil
	}
	history, available := g.cfg.State.(ledger.HistoricalStateSource)
	if !available || record.Fabric == nil || record.Fabric.Probe == nil || record.Fabric.BlockNumber <= 0 || len(record.GrantPath) == 0 {
		audit.HistoricalReason = "original Fabric checkpoint or history unavailable"
		return nil
	}
	height := record.Fabric.BlockNumber
	audit.DecisionBlock = &height
	audit.HistoricalStatus = "MISMATCH"
	probe := record.Fabric.Probe
	if probe.TxID == "" || probe.ProbeBlock > uint64(height) || probe.CheckedMonoNs < probe.SentMonoNs ||
		probe.CheckedMonoNs >= probe.DeadlineMonoNs ||
		record.Outcome != DecisionAllow || record.RequestHash != audit.RequestHash || record.ResultID != *audit.ResultID ||
		(ActionKey{record.Actor, record.TaskID, record.Action, record.IdempotencyKey}) != key {
		audit.HistoricalReason = "original creation decision or probe binding mismatch"
		return nil
	}
	leafID := record.GrantPath[len(record.GrantPath)-1]
	view, err := history.AssembleHistoricalSnapshot(ctx, leafID, height, record.DecisionAt)
	if errors.Is(err, ledger.ErrHistoryUnavailable) || registry.HasCode(err, protocol.ErrCodeMissingDependency) {
		audit.HistoricalStatus, audit.HistoricalReason = "INCOMPLETE", "original fixed-height ledger state unavailable"
		return nil
	}
	if err != nil {
		return err
	}
	if view == nil || view.Snapshot == nil || view.Fabric == nil {
		audit.HistoricalStatus, audit.HistoricalReason = "INCOMPLETE", "original fixed-height ledger state unavailable"
		return nil
	}
	if view.Fabric.BlockNumber != height || view.Fabric.BlockHash != record.Fabric.BlockHash {
		audit.HistoricalReason = "original block hash does not match historical replay"
		return nil
	}
	// The fixed-height snapshot is the closure of the original action's
	// dependencies. A later change only matters if it deactivates that closure.
	dependencies := []struct {
		kind string
		ids  []string
	}{
		{registry.KeyKindTask, []string{key.TaskID}},
		{registry.KeyKindGrant, record.GrantPath},
		{registry.KeyKindDomain, slices.Sorted(maps.Keys(view.Snapshot.Domains))},
		{registry.KeyKindCertification, slices.Sorted(maps.Keys(view.Snapshot.Certifications))},
		{registry.KeyKindIdentity, slices.Sorted(maps.Keys(view.Snapshot.Identities))},
		{registry.KeyKindCredential, slices.Sorted(maps.Keys(view.Snapshot.Credentials))},
		{registry.KeyKindLink, relatedEffectiveLinks(view.Snapshot, record)},
	}
	for _, dependency := range dependencies {
		for _, id := range dependency.ids {
			block, _, found, err := history.FindInactiveBlock(ctx, dependency.kind, id, height)
			if errors.Is(err, ledger.ErrHistoryUnavailable) {
				audit.HistoricalStatus, audit.HistoricalReason = "INCOMPLETE", "dependency status history unavailable"
				audit.RevocationBlock = nil
				return nil
			}
			if err != nil {
				return err
			}
			if found && (audit.RevocationBlock == nil || block < *audit.RevocationBlock) {
				audit.RevocationBlock = &block
			}
		}
	}
	if audit.RevocationBlock != nil && *audit.RevocationBlock <= height {
		audit.HistoricalReason = "creation checkpoint was at or after a dependency inactivation"
		return nil
	}
	evidence, err := g.cfg.Store.DecisionEvidence(ctx, decisionID)
	if errors.Is(err, ErrNotFound) {
		audit.HistoricalStatus, audit.HistoricalReason = "INCOMPLETE", "original access evidence unavailable"
		return nil
	}
	if err != nil {
		return err
	}
	policyBundle := g.cfg.Policy
	if policyBundle.Digest() != record.PolicyDigest {
		policyBundle = g.cfg.PolicyArchive[record.PolicyDigest]
	}
	if policyBundle == nil || policyBundle.Digest() != record.PolicyDigest {
		audit.HistoricalStatus, audit.HistoricalReason = "INCOMPLETE", "original policy bundle unavailable"
		return nil
	}
	if err := policyBundle.ValidateBinding(g.cfg.DeploymentID, g.cfg.ServiceDID, view.Snapshot.Root); err != nil {
		audit.HistoricalReason = "original policy deployment binding mismatch"
		return nil
	}
	if err := validateModePolicy(g.cfg.Modes, policyBundle, evidence.Package.Request.AuthorizationMode); err != nil {
		audit.HistoricalStatus, audit.HistoricalReason = "INCOMPLETE", "original mode policy unavailable"
		return nil
	}
	root := view.Snapshot.Root
	resolver, err := protocol.NewArchivedDIDResolver(evidence.DIDDocuments, protocol.RootPreseed{
		DID: root.DID, KeyID: root.KeyID, KeyVersion: root.KeyVersion, PublicKeyHex: root.PublicKey,
		DIDDocumentDigest: root.DocumentDigest, RawDocument: evidence.DIDDocuments[root.DID],
	})
	if registry.HasCode(err, protocol.ErrCodeMaterialNotSynced) {
		audit.HistoricalStatus, audit.HistoricalReason = "INCOMPLETE", "original trust-root document unavailable"
		return nil
	}
	if err != nil {
		audit.HistoricalReason = "original trust-root document contradicts the historical root"
		return nil
	}
	checked, err := g.cfg.Operators.VerifyAccessEvidencePackage(ctx, &evidence.Package, view.Snapshot, resolver, evidence.Challenge, g.cfg.SignatureCache)
	if registry.HasCode(err, protocol.ErrCodeMaterialNotSynced) {
		audit.HistoricalStatus, audit.HistoricalReason = "INCOMPLETE", "original DID document unavailable"
		return nil
	}
	if err != nil || checked.Bindings.RequestHash != audit.RequestHash || evidence.Package.ChallengeID != record.ChallengeID {
		audit.HistoricalReason = "original access evidence failed historical verification"
		return nil
	}
	if !slices.EqualFunc(checked.Grants, record.GrantPath, func(grant *protocol.ParsedGrant, id string) bool {
		return grant.Claims.ID == id
	}) || evidence.Package.Request.Resource != record.Resource || evidence.Package.Request.PrincipalDomain != record.PrincipalDomain {
		audit.HistoricalReason = "original action metadata or grant path disagrees with creation evidence"
		return nil
	}
	route, err := g.validateRequest(evidence.Package.Request)
	if err != nil || g.verifyServiceAuthority(ctx, view.Snapshot, checked) != nil {
		audit.HistoricalReason = "historical resource or authority binding mismatch"
		return nil
	}
	precheck := checkedAction{pkg: evidence.Package, view: view, verified: checked, handler: route}
	_, timeErr := verifyExecutionTime(precheck, record.Context, PreparedAction{Deadline: evidence.Deadline, DeadlineCode: evidence.DeadlineCode}, ActionResult{}, record.DecisionAt.Unix(), policyBundle.Deadline())
	if timeErr != nil ||
		g.authorizePolicy(ctx, policyBundle, precheck, record.Context, evidence.Facts, record.DecisionAt.Unix()) != nil {
		audit.HistoricalReason = "historical deadline, constraints or policy denied the action"
		return nil
	}
	audit.HistoricalStatus, audit.HistoricalReason = "MATCHED", "original decision, fixed-height state, probe and policy match"
	return nil
}

// relatedEffectiveLinks excludes unrelated or already inactive associations
// from the original authorization dependencies.
func relatedEffectiveLinks(view *protocol.SnapshotView, record DecisionRecord) []string {
	subjects := map[string]bool{view.Tasks[record.TaskID].Creator: true, record.Actor: true}
	for _, id := range record.GrantPath {
		grant := view.Grants[id]
		subjects[grant.Issuer], subjects[grant.Grantee] = true, true
	}
	var links []string
	for id, link := range view.Links {
		if (subjects[link.SourceSubject] || subjects[link.TargetSubject]) && view.IsIdentityLinkEffective(id) {
			links = append(links, id)
		}
	}
	slices.Sort(links)
	return links
}

// DeliverPending sends durable receipts outside the repository transaction.
// It confirms each acknowledgement before marking that lease delivered.
func (g *AuthGateway) DeliverPending(ctx context.Context, send func(context.Context, protocol.ReconciliationReceipt) (protocol.ReconciliationReceipt, error)) (int, error) {
	if send == nil {
		return 0, errors.New("receipt sender required")
	}
	keys, err := g.cfg.Store.PendingReceipts(ctx)
	if err != nil {
		return 0, err
	}
	const lease = time.Minute
	count := 0
	var deliveryErrors []error
	for _, key := range keys {
		if ctx.Err() != nil {
			return count, errors.Join(errors.Join(deliveryErrors...), ctx.Err())
		}
		deadline := time.Now().Add(lease - 5*time.Second)
		claim, err := g.cfg.Store.ClaimReceipt(ctx, key, lease)
		if err != nil {
			deliveryErrors = append(deliveryErrors, err)
			continue
		}
		if claim.Token == "" || claim.Delivered {
			continue
		}
		sendCtx, cancel := context.WithDeadline(ctx, deadline)
		echo, sendErr := send(sendCtx, claim.Receipt)
		cancel()
		if sendErr == nil && !reflect.DeepEqual(claim.Receipt, echo) {
			sendErr = registry.NewError(protocol.ErrCodeBindingMismatch, "receipt acknowledgement mismatch")
		}
		confirmCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		marked, finishErr := g.cfg.Store.FinishReceipt(confirmCtx, key, claim.Token, sendErr == nil)
		cancel()
		if !marked && finishErr == nil {
			finishErr = registry.NewError(protocol.ErrCodeStateChanged, "receipt lease expired")
		}
		if err := errors.Join(sendErr, finishErr); err != nil {
			deliveryErrors = append(deliveryErrors, err)
			continue
		}
		count++
	}
	return count, errors.Join(deliveryErrors...)
}

func canonicalIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if strings.TrimSpace(id) != "" {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func keyMatches(partial, full ActionKey) bool {
	return (partial.Actor == "" || partial.Actor == full.Actor) &&
		(partial.TaskID == "" || partial.TaskID == full.TaskID) &&
		(partial.Action == "" || partial.Action == full.Action) &&
		(partial.IdempotencyKey == "" || partial.IdempotencyKey == full.IdempotencyKey)
}
