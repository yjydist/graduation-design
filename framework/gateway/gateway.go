package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"grad/framework/delegation"
	"grad/framework/ledger"
	"grad/framework/policy"
	"grad/protocol"
	"grad/protocol/registry"
)

var idempotencyKeyPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

type actionRoute struct {
	resource, action string
}

// AuthGateway verifies access against a fixed trusted snapshot and atomically
// records its decision with the authorized application effect.
type AuthGateway struct {
	cfg     Config
	actions map[actionRoute]ActionRegistration
}

func New(cfg Config) (*AuthGateway, error) {
	if !protocol.IsHexDigest(cfg.DeploymentID, false) || cfg.Audience == "" || cfg.ServiceDID == "" ||
		cfg.State == nil || cfg.Store == nil || cfg.DIDs == nil || cfg.Policy == nil || cfg.Policy.Digest() == "" {
		return nil, fmt.Errorf("gateway requires a bound deployment, service, audience, state, store, DID resolver and policy")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	cfg.Auditors = slices.Clone(cfg.Auditors)
	cfg.ContextUpdaters = slices.Clone(cfg.ContextUpdaters)
	cfg.PolicyArchive = maps.Clone(cfg.PolicyArchive)
	cfg.Modes = cfg.Modes.Snapshot()
	if err := validateModePolicy(cfg.Modes, cfg.Policy, ""); err != nil {
		return nil, err
	}
	g := &AuthGateway{cfg: cfg, actions: make(map[actionRoute]ActionRegistration)}
	for _, registration := range cfg.Actions {
		route := actionRoute{registration.Resource, registration.Action}
		_, duplicate := g.actions[route]
		if duplicate || registration.Handler == nil || !protocol.IsCanonicalResource(route.resource) ||
			registry.ValidateStringSet([]string{route.action}, 1, false) != nil {
			return nil, fmt.Errorf("invalid or repeated action registration for %s at %s", route.action, route.resource)
		}
		registration.ExemptConstraints = slices.Clone(registration.ExemptConstraints)
		registration.ConstraintErrors = maps.Clone(registration.ConstraintErrors)
		g.actions[route] = registration
	}
	return g, nil
}

// validateModePolicy requires custom modes to have both a verifier and a
// matching compiled policy. Built-in modes are covered by the baseline.
func validateModePolicy(modes *delegation.AuthModeRegistry, active Policy, modeID string) error {
	mapping, modules := modes.PolicyModules()
	if modeID != "" {
		maps.DeleteFunc(mapping, func(id, _ string) bool { return id != modeID })
	}
	if len(mapping) == 0 {
		return nil
	}
	bundle, ok := active.(interface {
		ValidateModeModules(map[string]string, map[string][]byte) error
	})
	if !ok {
		return fmt.Errorf("gateway policy cannot verify custom mode modules")
	}
	return bundle.ValidateModeModules(mapping, modules)
}

// CheckReady checks current state freshness and policy and storage bindings.
func (g *AuthGateway) CheckReady(ctx context.Context) error {
	if err := g.cfg.Store.Ping(ctx); err != nil {
		return storageError("check gateway storage", err)
	}
	view, err := g.cfg.State.AssembleSnapshot(ctx, "", g.cfg.Now())
	if err != nil {
		return err
	}
	if err := g.cfg.Policy.ValidateBinding(g.cfg.DeploymentID, g.cfg.ServiceDID, view.Snapshot.Root); err != nil {
		return err
	}
	_, err = g.cfg.State.CheckFresh(ctx, view)
	return err
}

func (g *AuthGateway) CreateChallenge(ctx context.Context, req protocol.ChallengeRequest) (*protocol.ChallengeResponse, error) {
	if strings.TrimSpace(req.Actor) == "" || strings.TrimSpace(req.TaskID) == "" || !protocol.IsHexDigest(req.RequestHash, false) {
		return nil, registry.NewError(protocol.ErrCodeInvalidSchema, "actor, taskId and requestHash are required")
	}
	nonce, err := protocol.GenerateNonce()
	if err != nil {
		return nil, err
	}
	now, err := g.cfg.Store.Clock(ctx)
	if err != nil {
		return nil, storageError("sample challenge clock", err)
	}
	issuedAt := now.Unix()
	chal := protocol.ChallengeContext{
		ChallengeID: "urn:grad:challenge:" + protocol.NewUUID(), Nonce: nonce, Audience: g.cfg.Audience,
		IssuedAt: issuedAt, ExpiresAt: issuedAt + ChallengeTTLSeconds,
	}
	if err := g.cfg.Store.InsertChallenge(ctx, Challenge{
		ChallengeContext: chal, Actor: req.Actor, TaskID: req.TaskID, RequestHash: req.RequestHash,
	}); err != nil {
		return nil, storageError("persist challenge", err)
	}
	response := protocol.ChallengeResponse(chal)
	return &response, nil
}

func (g *AuthGateway) AuthorizeContext(caller CallerIdentity) bool {
	return caller.DID != "" && caller.Role != "" && slices.Contains(g.cfg.ContextUpdaters, caller)
}

func (g *AuthGateway) AuthorizeAudit(caller CallerIdentity) bool {
	return caller.DID != "" && caller.Role != "" && slices.Contains(g.cfg.Auditors, caller)
}

func (g *AuthGateway) UpdateContext(ctx context.Context, taskID string, req ContextUpdateRequest) (*TrustedContext, error) {
	if strings.TrimSpace(taskID) == "" || strings.TrimSpace(req.SourceID) == "" ||
		req.ExpectedContextVersion < 0 || req.ExpectedContextVersion >= protocol.MaxSafeInt ||
		req.ObservedAt <= 0 || req.AccessDeadline <= req.ObservedAt ||
		!slices.Contains([]string{"NORMAL", "ELEVATED", "BLOCKED"}, req.RiskLevel) {
		return nil, registry.NewError(protocol.ErrCodeInvalidSchema, "invalid trusted context observation")
	}
	observation := TrustedContext{
		TaskID: taskID, ContextVersion: req.ExpectedContextVersion + 1, SourceID: req.SourceID,
		ObservedAt: req.ObservedAt, RiskLevel: req.RiskLevel, AccessDeadline: req.AccessDeadline,
	}
	advanced, err := g.cfg.Store.AdvanceContext(ctx, observation)
	if err != nil {
		return nil, storageError("advance trusted context", err)
	}
	if !advanced {
		return nil, registry.NewError(protocol.ErrCodeStateChanged, "context version changed or the observation is older")
	}
	return &observation, nil
}

// GetDecision exposes a decision only to its actor or an enrolled auditor.
func (g *AuthGateway) GetDecision(ctx context.Context, id string, caller CallerIdentity) (DecisionRecord, error) {
	record, err := g.cfg.Store.Decision(ctx, id)
	if errors.Is(err, ErrNotFound) || (err == nil && (caller.DID == "" || caller.DID != record.Actor) && !g.AuthorizeAudit(caller)) {
		return DecisionRecord{}, registry.NewError("NOT_FOUND", "decision not found")
	}
	if err != nil {
		return DecisionRecord{}, storageError("read decision", err)
	}
	return record, nil
}

// DecisionRecords lists decisions for an already authorized task. An empty
// actor includes every participant in that task.
func (g *AuthGateway) DecisionRecords(ctx context.Context, actor, taskID string) ([]DecisionRecord, error) {
	return g.cfg.Store.DecisionRecords(ctx, actor, taskID)
}

// DecisionError surfaces a committed denial without exposing its evidence.
type DecisionError struct {
	DecisionID string
	Err        error
}

func (e *DecisionError) Error() string               { return e.Err.Error() }
func (e *DecisionError) Unwrap() error               { return e.Err }
func (e *DecisionError) RejectionDecisionID() string { return e.DecisionID }

type checkedAction struct {
	reqID, hash, leafID string
	pkg                 protocol.AccessEvidencePackage
	view                *ledger.StateSnapshot
	verified            *protocol.VerifiedEvidenceResult
	handler             ActionRegistration
}

// Execute first verifies evidence outside transaction locks. It then checks
// the same checkpoint and trusted context under lock and commits a single
// decision with challenge consumption and any application effect.
func (g *AuthGateway) Execute(ctx context.Context, requestID string, pkg protocol.AccessEvidencePackage) (*protocol.ExecuteResponse, error) {
	handler, err := g.validateRequest(pkg.Request)
	if err != nil {
		return nil, err
	}
	if len(pkg.Grants) == 0 {
		return nil, registry.NewError(protocol.ErrCodeInvalidSchema, "access evidence must include a grant chain")
	}
	leaf, err := protocol.ParseCompactJWS(pkg.Grants[len(pkg.Grants)-1], protocol.TypeGrantJWS)
	if err != nil {
		return nil, err
	}
	var claims protocol.GrantClaims
	if err := protocol.DecodeStrictJSON(leaf.PayloadBytes, &claims); err != nil {
		return nil, err
	}
	hash, err := pkg.Request.Hash(false)
	if err != nil {
		return nil, err
	}
	if requestID == "" {
		requestID = "urn:grad:request:" + protocol.NewUUID()
	}
	for range 3 {
		verified, view, err := g.precheck(ctx, requestID, pkg, claims.ID, hash)
		if err != nil {
			return nil, err
		}
		action := checkedAction{requestID, hash, claims.ID, pkg, view, verified, handler}
		preliminary := g.preliminaryPolicy(ctx, action)
		reply, retry, err := g.commit(ctx, action)
		if !retry {
			logPolicyChange(ctx, requestID, preliminary, reply, err)
			return reply, err
		}
	}
	return nil, registry.NewError(protocol.ErrCodeStateChanged, "state checkpoint changed before execution")
}

// preliminaryPolicy samples facts without locks. Missing or changed inputs are
// resolved by the final transaction, which alone can consume a challenge or
// decide the request. The preliminary verdict only diagnoses changed inputs.
func (g *AuthGateway) preliminaryPolicy(ctx context.Context, action checkedAction) string {
	req := action.pkg.Request
	trusted, err := g.cfg.Store.Context(ctx, req.TaskID, false)
	if err != nil {
		return ""
	}
	existing, err := g.cfg.Store.BusinessKey(ctx, keyFor(req))
	if err != nil && !errors.Is(err, ErrNotFound) || existing.RequestHash != "" && existing.RequestHash != action.hash {
		return ""
	}
	prepared, err := g.prepareAction(ctx, action, existing, true)
	if err != nil {
		return ""
	}
	now := g.cfg.Now().Unix()
	if _, err := verifyExecutionTime(action, trusted, prepared, existing.Result, now, g.cfg.Policy.Deadline()); err != nil {
		return ""
	}
	if err := g.authorizePolicy(ctx, g.cfg.Policy, action, trusted, prepared.Facts, now); err != nil {
		return registry.CodeOf(err)
	}
	return DecisionAllow
}

func logPolicyChange(ctx context.Context, requestID, preliminary string, reply *protocol.ExecuteResponse, err error) {
	if preliminary == "" {
		return
	}
	var decisionErr *DecisionError
	if reply == nil && !errors.As(err, &decisionErr) {
		return
	}
	final := registry.CodeOf(err)
	if reply != nil {
		final = reply.Code
	}
	if preliminary != final {
		slog.DebugContext(ctx, "preliminary authorization differs from committed decision", "requestId", requestID,
			"preliminaryCode", preliminary, "finalCode", final)
	}
}

// prepareAction reuses the immutable facts of a committed result when replaying
// its key. A fresh request asks the handler for facts at the current phase.
func (g *AuthGateway) prepareAction(ctx context.Context, action checkedAction, existing BusinessKey, preliminary bool) (PreparedAction, error) {
	if existing.Result.ID == "" {
		req := action.pkg.Request
		return action.handler.Handler.Prepare(ctx, ActionRequest{
			Request: req, TaskDeadline: action.view.Snapshot.Tasks[req.TaskID].Interval.EXP, Preliminary: preliminary,
		})
	}
	prior, err := g.cfg.Store.DecisionEvidence(ctx, existing.DecisionID)
	return PreparedAction{Facts: prior.Facts, Deadline: prior.Deadline, DeadlineCode: prior.DeadlineCode}, err
}

func (g *AuthGateway) validateRequest(req protocol.AccessRequest) (ActionRegistration, error) {
	if err := req.Validate(false); err != nil {
		return ActionRegistration{}, err
	}
	if req.DeploymentID != g.cfg.DeploymentID || req.Audience != g.cfg.Audience {
		return ActionRegistration{}, registry.NewError(protocol.ErrCodeBindingMismatch, "request deployment or audience mismatch")
	}
	handler, registered := g.actions[actionRoute{req.Resource, req.Action}]
	if !registered || !idempotencyKeyPattern.MatchString(req.IdempotencyKey) {
		return ActionRegistration{}, registry.NewError(protocol.ErrCodeInvalidSchema, "unregistered resource/action or invalid idempotencyKey")
	}
	return handler, nil
}

func (g *AuthGateway) precheck(ctx context.Context, requestID string, pkg protocol.AccessEvidencePackage, leafID, hash string) (*protocol.VerifiedEvidenceResult, *ledger.StateSnapshot, error) {
	challenge, err := g.challengeFor(ctx, pkg, hash, false)
	if err != nil {
		return nil, nil, err
	}
	now := g.cfg.Now()
	if now.Unix() >= challenge.ExpiresAt {
		return nil, nil, expiredChallenge()
	}
	view, err := g.cfg.State.AssembleSnapshot(ctx, leafID, now)
	if err != nil {
		return nil, nil, err
	}
	if err := g.cfg.Policy.ValidateBinding(g.cfg.DeploymentID, g.cfg.ServiceDID, view.Snapshot.Root); err != nil {
		return nil, nil, err
	}
	fresh, err := g.cfg.State.CheckFresh(ctx, view)
	if err != nil {
		return nil, nil, err
	}
	verified, err := g.cfg.Operators.VerifyAccessEvidencePackage(ctx, &pkg, view.Snapshot, g.cfg.DIDs, challenge.ChallengeContext, g.cfg.SignatureCache)
	if err != nil {
		var inactive *protocol.InactiveGrantError
		if errors.As(err, &inactive) {
			observation := PrecheckObservation{
				RequestID: requestID, ChallengeID: pkg.ChallengeID, FailedGrantID: inactive.GrantID,
				Code: registry.CodeOf(err), StateSource: view.StateSource,
				Fabric: checkedFabricCheckpoint(view, fresh), Centralized: fresh.Centralized, ObservedAt: g.cfg.Now().UTC(),
			}
			if recordErr := g.cfg.Store.RecordPrecheck(ctx, observation); recordErr != nil {
				return nil, nil, storageError("record inactive grant precheck", recordErr)
			}
		}
		return nil, nil, err
	}
	if err := g.verifyServiceAuthority(ctx, view.Snapshot, verified); err != nil {
		return nil, nil, err
	}
	return verified, view, nil
}

func (g *AuthGateway) verifyServiceAuthority(ctx context.Context, snapshot *protocol.SnapshotView, evidence *protocol.VerifiedEvidenceResult) error {
	rootGrant := evidence.Grants[0].Claims
	if err := g.cfg.Modes.ValidateRoot(ctx, snapshot, rootGrant); err != nil {
		return err
	}
	rule := snapshot.AuthModeRules[rootGrant.AuthorizationMode]
	if rule.IssuerRule == registry.IssuerResourceOwner && rootGrant.Issuer != g.cfg.ServiceDID {
		return registry.NewError(protocol.ErrCodeRootAuthorityInvalid, "root resource authority differs from this service")
	}
	return nil
}

func (g *AuthGateway) challengeFor(ctx context.Context, pkg protocol.AccessEvidencePackage, hash string, lock bool) (Challenge, error) {
	chal, err := g.cfg.Store.Challenge(ctx, pkg.ChallengeID, lock)
	switch {
	case errors.Is(err, ErrNotFound):
		return Challenge{}, registry.NewError(protocol.ErrCodeChallengeUnknown, "challenge not found")
	case err != nil:
		return Challenge{}, storageError("read challenge", err)
	case chal.ConsumedAt != nil:
		return Challenge{}, registry.NewError(protocol.ErrCodeChallengeReplay, "challenge already consumed")
	case chal.Actor != pkg.Request.Actor || chal.TaskID != pkg.Request.TaskID || chal.RequestHash != hash || chal.Audience != pkg.Request.Audience:
		return Challenge{}, registry.NewError(protocol.ErrCodeChallengeMismatch, "challenge binding mismatches request")
	default:
		return chal, nil
	}
}

func expiredChallenge() error {
	return registry.NewError(protocol.ErrCodeChallengeExpired, "challenge expired")
}

var errRetryCheckpoint = errors.New("retry changed checkpoint")

func (g *AuthGateway) commit(ctx context.Context, action checkedAction) (*protocol.ExecuteResponse, bool, error) {
	var decision DecisionRecord
	var result ActionResult
	var rejection error
	err := g.cfg.Store.Write(ctx, func(ctx context.Context) error {
		chal, err := g.challengeFor(ctx, action.pkg, action.hash, true)
		if err != nil {
			return err
		}
		req := action.pkg.Request
		key := keyFor(req)
		if err := g.cfg.Store.LockActionKey(ctx, key); err != nil {
			return err
		}
		_, err = g.cfg.Store.CaseForAction(ctx, key)
		if err == nil {
			return registry.NewError(protocol.ErrCodeStateChanged, "dispatch stopped for reconciliation")
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		existing, err := g.cfg.Store.BusinessKey(ctx, key)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if existing.RequestHash != "" && existing.RequestHash != action.hash {
			return registry.NewError(protocol.ErrCodeIdempotencyConflict, "idempotency key is bound to another request")
		}
		reserved := errors.Is(err, ErrNotFound)
		if reserved {
			if err := g.cfg.Store.BeginBusinessKey(ctx, key, action.hash); err != nil {
				return err
			}
		}
		trusted, err := g.cfg.Store.Context(ctx, req.TaskID, true)
		if errors.Is(err, ErrNotFound) {
			return registry.NewError(protocol.ErrCodeContextStale, "trusted task context missing")
		}
		if err != nil {
			return err
		}
		prepared, prepareErr := g.prepareAction(ctx, action, existing, false)
		if existing.Result.ID != "" && prepareErr != nil {
			return prepareErr
		}
		unchanged, err := g.cfg.State.LockCheckpoint(ctx, action.view)
		if err != nil {
			return err
		}
		if !unchanged {
			return errRetryCheckpoint
		}
		decisionAt, err := g.cfg.Store.Clock(ctx)
		if err != nil {
			return err
		}
		if decisionAt.Unix() >= chal.ExpiresAt {
			return expiredChallenge()
		}
		fresh, err := g.cfg.State.CheckFresh(ctx, action.view)
		if err != nil {
			return err
		}
		deadline, timeErr := verifyExecutionTime(action, trusted, prepared, existing.Result, decisionAt.Unix(), g.cfg.Policy.Deadline())
		if registry.HasCode(timeErr, protocol.ErrCodeContextStale) {
			return timeErr
		}
		decision = g.newDecision(action, trusted, decisionAt, fresh)
		decision.EffectiveDeadline = deadline
		rejection = timeErr
		if rejection == nil {
			rejection = prepareErr
		}
		if rejection == nil {
			rejection = g.authorizePolicy(ctx, g.cfg.Policy, action, trusted, prepared.Facts, decisionAt.Unix())
		}
		evidence := &DecisionEvidence{
			Package: action.pkg, Challenge: chal.ChallengeContext, DIDDocuments: action.verified.DIDDocuments,
			Facts: prepared.Facts, Deadline: prepared.Deadline, DeadlineCode: prepared.DeadlineCode,
		}
		if rejection == nil {
			if existing.Result.ID != "" {
				result = existing.Result
			} else {
				if prepared.Execute == nil {
					return errors.New("action handler did not prepare execution")
				}
				result, err = prepared.Execute(ctx, ActionExecution{decision.DecisionID, decisionAt.Unix()})
				if err != nil {
					return err
				}
				if result.ID == "" || result.ValidUntil < 0 || (result.ValidUntil != 0 && result.ValidUntil <= decisionAt.Unix()) ||
					registry.ValidateStrictJSON(result.Payload) != nil || string(result.Payload) == "null" {
					return errors.New("action handler returned an invalid result")
				}
				if err := g.cfg.Store.CompleteBusinessKey(ctx, BusinessKey{key, action.hash, decision.DecisionID, result}); err != nil {
					return err
				}
			}
			decision.Outcome, decision.Code, decision.ResultID = DecisionAllow, DecisionAllow, result.ID
		} else {
			code := registry.CodeOf(rejection)
			if code == "" {
				return rejection
			}
			decision.Outcome, decision.Code = DecisionDeny, code
			if reserved {
				if err := g.cfg.Store.DiscardBusinessKey(ctx, key); err != nil {
					return err
				}
			}
			// A denial has no reusable effects or replay material.
			evidence = nil
		}
		if err := g.cfg.Store.InsertDecision(ctx, decision, evidence); err != nil {
			return err
		}
		return g.cfg.Store.ConsumeChallenge(ctx, chal.ChallengeID, decision.DecisionID, decisionAt.Unix())
	})
	switch {
	case errors.Is(err, errRetryCheckpoint):
		return nil, true, err
	case err != nil:
		return nil, false, storageError("commit gateway decision", err)
	}
	if g.cfg.ObserveDecision != nil {
		g.cfg.ObserveDecision(decision)
	}
	if rejection != nil {
		return nil, false, &DecisionError{decision.DecisionID, rejection}
	}
	return &protocol.ExecuteResponse{DecisionID: decision.DecisionID, Code: DecisionAllow, Result: result.Payload}, false, nil
}

func (g *AuthGateway) newDecision(action checkedAction, trusted TrustedContext, now time.Time, fresh ledger.FreshnessCheck) DecisionRecord {
	req := action.pkg.Request
	path := make([]string, 0, len(action.verified.Grants))
	for _, grant := range action.verified.Grants {
		path = append(path, grant.Claims.ID)
	}
	return DecisionRecord{
		DecisionID: "urn:grad:decision:" + protocol.NewUUID(), RequestID: action.reqID,
		ChallengeID: action.pkg.ChallengeID, TaskID: req.TaskID, Actor: req.Actor, Action: req.Action, Resource: req.Resource,
		IdempotencyKey: req.IdempotencyKey, RequestHash: action.hash, PolicyDigest: g.cfg.Policy.Digest(), GrantPath: path,
		PrincipalDomain: req.PrincipalDomain, Context: trusted, StateSource: action.view.StateSource,
		Fabric: checkedFabricCheckpoint(action.view, fresh), Centralized: fresh.Centralized, DecisionAt: now.UTC(),
	}
}

// verifyExecutionTime returns the earliest authorization cutoff and the first
// failed check in decision precedence. Challenge and probe freshness have
// separate clocks and checks in the transaction.
func verifyExecutionTime(action checkedAction, trusted TrustedContext, prepared PreparedAction, cached ActionResult, now, policyDeadline int64) (int64, error) {
	if now < trusted.ObservedAt || now >= trusted.AccessDeadline {
		return 0, registry.NewError(protocol.ErrCodeContextStale, "trusted context is outside its validity window")
	}
	deadline := trusted.AccessDeadline
	var rejection error
	check := func(cutoff int64, code, message string) {
		deadline = min(deadline, cutoff)
		if rejection == nil && now >= cutoff {
			rejection = registry.NewError(code, message)
		}
	}
	check(action.view.Snapshot.Tasks[action.pkg.Request.TaskID].Interval.EXP, protocol.ErrCodeTaskInactive, "task expired before decision")
	if prepared.Deadline > 0 {
		code := prepared.DeadlineCode
		if code == "" {
			code = protocol.ErrCodePolicyDenied
		}
		check(prepared.Deadline, code, "action deadline elapsed")
	}
	if cached.ValidUntil > 0 {
		code := action.handler.ResultExpiryCode
		if code == "" {
			code = protocol.ErrCodePolicyDenied
		}
		check(cached.ValidUntil, code, "result deadline elapsed")
	}
	if policyDeadline > 0 {
		check(policyDeadline, protocol.ErrCodePolicyDenied, "result or policy deadline elapsed")
	}
	for _, grant := range action.verified.Grants {
		check(grant.Claims.EXP, protocol.ErrCodeGrantExpired, "a grant expired before decision")
	}
	check(action.verified.LeafCredential.Claims.EXP, protocol.ErrCodeCredentialStatusInvalid, "leaf credential expired before decision")
	for _, cred := range action.verified.AncestorCreds {
		check(cred.Claims.EXP, protocol.ErrCodeCredentialStatusInvalid, "ancestor credential expired before decision")
	}
	for _, cert := range action.verified.TrustPathCerts {
		check(cert.EXP, protocol.ErrCodeDomainCertificationInvalid, "certification expired before decision")
	}
	return deadline, rejection
}

func (g *AuthGateway) authorizePolicy(ctx context.Context, activePolicy Policy, action checkedAction, trusted TrustedContext, facts map[string]json.RawMessage, now int64) error {
	for _, name := range slices.Sorted(maps.Keys(action.verified.EffectiveConstraints)) {
		if slices.Contains(action.handler.ExemptConstraints, name) {
			continue
		}
		rule := action.verified.EffectiveConstraints[name]
		if err := g.cfg.Operators.VerifyValues(protocol.Constraints{name: rule}, facts); err != nil {
			code := action.handler.ConstraintErrors[name]
			if code == "" {
				code = protocol.ErrCodePolicyDenied
			}
			return registry.NewError(code, "trusted action facts exceed delegated constraints")
		}
	}
	req := action.pkg.Request
	decision, err := activePolicy.Evaluate(ctx, policy.Input{
		DeploymentID: req.DeploymentID, ServiceDID: g.cfg.ServiceDID, AuthorizationMode: req.AuthorizationMode,
		Actor: req.Actor, Principal: action.view.Snapshot.Tasks[req.TaskID].Creator, PrincipalDomain: req.PrincipalDomain,
		AuthorityRole: action.verified.RootAuthorityRole, ActorRole: action.verified.LeafCredential.Role, ServiceRole: g.cfg.ServiceRole,
		Now: now, Request: req, Context: policy.Context{Fresh: true, RiskLevel: trusted.RiskLevel}, Facts: facts,
		Verification: policy.Verification{Identity: true, Task: true, Path: true, Constraints: true, BeforeDeadline: true},
	})
	if err != nil {
		return err
	}
	if !decision.Allow {
		return registry.NewError(protocol.ErrCodePolicyDenied, "policy denied action")
	}
	return nil
}

func keyFor(req protocol.AccessRequest) ActionKey {
	return ActionKey{req.Actor, req.TaskID, req.Action, req.IdempotencyKey}
}

func storageError(operation string, err error) error {
	if registry.CodeOf(err) != "" || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return registry.WrapError(protocol.ErrCodeStateUnavailable, operation, err)
}
