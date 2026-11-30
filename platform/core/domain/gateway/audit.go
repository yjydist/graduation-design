package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"grad/platform/core/domain/policy"
	"grad/platform/core/ledger"
	"grad/platform/internal/gatewaymodel"
	"grad/protocol"
	"grad/protocol/registry"
)

// Shared audit and reconciliation wire protocol DTOs from grad/protocol.
type (
	OrderOutcomeCaseRequest     = protocol.OrderOutcomeCaseRequest
	OrderOutcomeCaseResponse    = protocol.OrderOutcomeCaseResponse
	AuditOrderOutcomeRequest    = protocol.AuditOrderOutcomeRequest
	OrderOutcomeReceipt         = protocol.OrderOutcomeReceipt
	OrderOutcomeReceiptResponse = protocol.OrderOutcomeReceiptResponse
	AuditOrderOutcomeResponse   = protocol.AuditOrderOutcomeResponse
)

// VerifyReceiptEcho verifies that an acknowledged receipt matches the canonical
// JSON representation of the persisted receipt.
func VerifyReceiptEcho(sent, ack OrderOutcomeReceipt) error {
	sentBytes, err := json.Marshal(sent)
	if err != nil {
		return err
	}
	ackBytes, err := json.Marshal(ack)
	if err != nil {
		return err
	}
	if !bytes.Equal(sentBytes, ackBytes) {
		return fmt.Errorf("receipt acknowledgement binding mismatch")
	}
	return nil
}

func normalizeUniqueSortedStrings(items []string) []string {
	if len(items) == 0 {
		return []string{}
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, s := range items {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			continue
		}
		if _, ok := seen[trimmed]; ok {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	slices.Sort(out)
	return out
}

func didWebHost(did string) string {
	if !strings.HasPrefix(did, "did:web:") {
		return ""
	}
	rest := strings.TrimPrefix(did, "did:web:")
	host, _, _ := strings.Cut(rest, ":")
	if idx := strings.Index(strings.ToLower(host), "%3a"); idx >= 0 {
		host = host[:idx]
	}
	return host
}

func (s *Service) authorizeAuditor(caller CallerIdentity) (string, error) {
	if caller.Role != "C_AUDITOR" && caller.Role != "C-AUDITOR" {
		return "", registry.NewError(protocol.ErrCodeAuditForbidden, "caller lacks C_AUDITOR role")
	}
	if caller.DID == "" || didWebHost(caller.DID) == "" || didWebHost(caller.DID) != didWebHost(s.cfg.ServiceDID) {
		return "", registry.NewError(protocol.ErrCodeAuditForbidden, "auditor certificate does not belong to resource domain")
	}
	if len(s.cfg.AuditorDIDs) > 0 && !slices.Contains(s.cfg.AuditorDIDs, caller.DID) {
		return "", registry.NewError(protocol.ErrCodeAuditForbidden, "caller DID is not in configured C auditor set")
	}
	if s.cfg.VerifierID != "" {
		return s.cfg.VerifierID, nil
	}
	return caller.DID, nil
}

func authorizeRecoveryCaller(caller CallerIdentity, actor string) error {
	if caller.Role != "B_RECOVERY" && caller.Role != "RECOVERY" {
		return registry.NewError(protocol.ErrCodeAuditForbidden, "caller lacks B_RECOVERY role")
	}
	if caller.DID == "" || actor == "" {
		return registry.NewError(protocol.ErrCodeAuditForbidden, "authenticated recovery DID required")
	}
	callerHost := didWebHost(caller.DID)
	actorHost := didWebHost(actor)
	if callerHost == "" || actorHost == "" || callerHost != actorHost {
		return registry.NewError(protocol.ErrCodeAuditForbidden, fmt.Sprintf("recovery caller domain %q does not match actor domain %q", callerHost, actorHost))
	}
	return nil
}

// RegisterOrderOutcomeCase idempotently registers an ambiguous order.create reconciliation case
// submitted by an authenticated B_RECOVERY caller after send stop (sendRevision >= 2).
func (s *Service) RegisterOrderOutcomeCase(
	ctx context.Context,
	caller CallerIdentity,
	req OrderOutcomeCaseRequest,
) (*OrderOutcomeCaseResponse, error) {
	if strings.TrimSpace(req.CaseID) == "" || req.SendRevision < 1 || strings.TrimSpace(req.DeploymentID) == "" || !hex64Re.MatchString(req.RequestHash) {
		return nil, registry.NewError(protocol.ErrCodeInvalidSchema, "caseId, sendRevision >= 1, deploymentId, and requestHash are required")
	}
	if req.DeploymentID != s.cfg.DeploymentID {
		return nil, registry.NewError(protocol.ErrCodeBindingMismatch, fmt.Sprintf("deploymentId %q != %q", req.DeploymentID, s.cfg.DeploymentID))
	}
	if err := authorizeRecoveryCaller(caller, req.Request.Actor); err != nil {
		return nil, err
	}
	if err := req.Request.Validate(false); err != nil {
		return nil, err
	}
	if req.Request.Action != protocol.ActionOrderCreate {
		return nil, registry.NewError(protocol.ErrCodeInvalidSchema, "order-outcome-cases requires order.create request")
	}
	if !idempotencyKeyRe.MatchString(req.Request.IdempotencyKey) {
		return nil, registry.NewError(protocol.ErrCodeInvalidSchema, "invalid request.idempotencyKey")
	}
	if req.Request.DeploymentID != s.cfg.DeploymentID {
		return nil, registry.NewError(protocol.ErrCodeBindingMismatch, "request.deploymentId mismatch")
	}
	computedHash, err := req.Request.Hash(false)
	if err != nil {
		return nil, err
	}
	if computedHash != req.RequestHash {
		return nil, registry.NewError(protocol.ErrCodeBindingMismatch, "requestHash does not match canonical request digest")
	}

	reqJSONBytes, err := json.Marshal(req.Request)
	if err != nil {
		return nil, registry.WrapError(protocol.ErrCodeInvalidSchema, "marshal request", err)
	}
	normalizedChals := normalizeUniqueSortedStrings(req.ChallengeIDs)

	candidate := gatewaymodel.OutcomeCase{
		CaseID: req.CaseID, SendRevision: req.SendRevision, Actor: req.Request.Actor, TaskID: req.Request.TaskID,
		IdempotencyKey: req.Request.IdempotencyKey, RequestHash: req.RequestHash, ChallengeIDs: normalizedChals,
		RequestJSON: string(reqJSONBytes), CreatedAt: s.now().Unix(),
	}
	err = s.store.Write(ctx, func(ctx context.Context) error {
		stored, err := s.store.LockOutcomeCase(ctx, candidate.CaseID)
		if errors.Is(err, gatewaymodel.ErrNotFound) {
			if candidate.SendRevision < 2 {
				return registry.NewError(protocol.ErrCodeStateChanged, "send stop revision >= 2 is required")
			}
			inserted, err := s.store.InsertOutcomeCase(ctx, candidate)
			if err != nil || inserted {
				return err
			}
			stored, err = s.store.LockOutcomeCase(ctx, candidate.CaseID)
			if errors.Is(err, gatewaymodel.ErrNotFound) {
				return registry.NewError(protocol.ErrCodeStateChanged, "order outcome case already registered under a different caseId")
			}
			if err != nil {
				return err
			}
			return sameOutcomeCase(stored, candidate)
		}
		if err != nil {
			return err
		}
		return sameOutcomeCase(stored, candidate)
	})
	if err != nil {
		return nil, auditStorageError("register order outcome case", err)
	}
	return &OrderOutcomeCaseResponse{
		CaseID: candidate.CaseID, SendRevision: candidate.SendRevision, DeploymentID: s.cfg.DeploymentID,
		Actor: candidate.Actor, TaskID: candidate.TaskID, IdempotencyKey: candidate.IdempotencyKey,
		RequestHash: candidate.RequestHash, ChallengeIDs: candidate.ChallengeIDs, Status: "REGISTERED",
	}, nil
}

func sameOutcomeCase(stored, expected gatewaymodel.OutcomeCase) error {
	if stored.Actor != expected.Actor || stored.TaskID != expected.TaskID ||
		stored.IdempotencyKey != expected.IdempotencyKey || stored.SendRevision != expected.SendRevision ||
		stored.RequestHash != expected.RequestHash || !slices.Equal(normalizeUniqueSortedStrings(stored.ChallengeIDs), expected.ChallengeIDs) {
		return registry.NewError(protocol.ErrCodeIdempotencyConflict, "caseId already bound to different request or challenge list")
	}
	return nil
}

// AuditOrderOutcome verifies caller authorization, locks all candidate challenges and business
// rows without mutating business state, performs historical h < r audit when CREATED, and
// atomically records the audit row and durable outbox receipt.
func (s *Service) AuditOrderOutcome(
	ctx context.Context,
	caller CallerIdentity,
	req AuditOrderOutcomeRequest,
) (*AuditOrderOutcomeResponse, error) {
	// Authorize C auditor BEFORE inspecting request details or touching any business table.
	verifierID, err := s.authorizeAuditor(caller)
	if err != nil {
		return nil, err
	}

	return s.auditOrderOutcome(ctx, verifierID, req)
}

// DefaultAuditorDID is the supplier's standard audit verifier identity.
const DefaultAuditorDID = "did:web:c.local:auditors:c1"

// AuditOrderOutcomeForPeer permits the authenticated recovery peer to audit its
// own previously registered B1 case. The audit record identifies C's verifier.
func (s *Service) AuditOrderOutcomeForPeer(ctx context.Context, caller CallerIdentity, brokerDID string, req AuditOrderOutcomeRequest) (*AuditOrderOutcomeResponse, error) {
	if req.Request == nil || brokerDID == "" || req.Request.Actor != brokerDID || req.CaseID == "" ||
		req.DeploymentID != s.cfg.DeploymentID || req.Request.DeploymentID != s.cfg.DeploymentID {
		return nil, registry.NewError(protocol.ErrCodeBindingMismatch, "original B1 case required")
	}
	if err := authorizeRecoveryCaller(caller, brokerDID); err != nil {
		return nil, err
	}
	exists, err := s.HasOrderOutcomeCase(ctx, req.CaseID, brokerDID, req.Request.TaskID, req.RequestHash)
	if err != nil {
		return nil, auditStorageError("read original B1 case", err)
	}
	if !exists {
		return nil, registry.NewError(protocol.ErrCodeBindingMismatch, "original B1 case required")
	}
	verifierID := s.cfg.VerifierID
	if verifierID == "" {
		verifierID = DefaultAuditorDID
	}
	return s.auditOrderOutcome(ctx, verifierID, req)
}

func (s *Service) auditOrderOutcome(ctx context.Context, verifierID string, req AuditOrderOutcomeRequest) (*AuditOrderOutcomeResponse, error) {

	if req.DeploymentID != "" && req.DeploymentID != s.cfg.DeploymentID {
		return nil, registry.NewError(protocol.ErrCodeBindingMismatch, "deploymentId mismatch")
	}

	actor := strings.TrimSpace(req.Actor)
	taskID := strings.TrimSpace(req.TaskID)
	idempotencyKey := strings.TrimSpace(req.IdempotencyKey)
	reqHash := strings.TrimSpace(req.RequestHash)
	if req.Request != nil {
		if err := req.Request.Validate(false); err != nil {
			return nil, err
		}
		if req.Request.Action != protocol.ActionOrderCreate {
			return nil, registry.NewError(protocol.ErrCodeInvalidSchema, "audit only supports order.create requests")
		}
		if req.Request.DeploymentID != s.cfg.DeploymentID {
			return nil, registry.NewError(protocol.ErrCodeBindingMismatch, "request.deploymentId mismatch")
		}
		computedHash, err := req.Request.Hash(false)
		if err != nil {
			return nil, err
		}
		if reqHash != "" && reqHash != computedHash {
			return nil, registry.NewError(protocol.ErrCodeBindingMismatch, "requestHash mismatches canonical request")
		}
		actor = req.Request.Actor
		taskID = req.Request.TaskID
		idempotencyKey = req.Request.IdempotencyKey
		reqHash = computedHash
	}

	binding := auditBinding{
		key:         gatewaymodel.ActionKey{Actor: actor, TaskID: taskID, IdempotencyKey: idempotencyKey, Action: protocol.ActionOrderCreate},
		requestHash: reqHash,
	}
	var review assessedOrderOutcome
	err := s.store.Write(ctx, func(ctx context.Context) error {
		resolved, err := s.resolveAuditCase(ctx, strings.TrimSpace(req.CaseID), binding)
		if err != nil {
			return err
		}
		review, err = s.assessOrderOutcome(ctx, resolved, req.ChallengeIDs)
		if err != nil {
			return err
		}
		review.response.VerifierID = verifierID
		if review.creation != nil {
			return nil
		}
		return s.recordOutcomeAudit(ctx, review.response)
	})
	if err != nil {
		return nil, auditStorageError("audit order outcome", err)
	}
	if review.creation != nil {
		if err := s.replayCommittedOrder(ctx, review); err != nil {
			return nil, auditStorageError("audit committed order creation", err)
		}
	}
	return review.response, nil
}

// The original order, quote and creation decision are immutable. Replay reads
// their evidence and Fabric history after releasing the initial business locks.
func (s *Service) replayCommittedOrder(ctx context.Context, review assessedOrderOutcome) error {
	response := review.response
	history, err := s.auditHistoricalCreation(ctx, review.creation.Order, review.creation.DecisionID, response.RequestHash)
	if err != nil {
		return err
	}
	response.CreationDecisionID = history.CreationDecisionID
	response.HistoricalStatus, response.HistoricalReason = history.Status, history.Reason
	response.DecisionBlock, response.RevocationBlock = history.DecisionBlock, history.RevocationBlock
	return s.store.Write(ctx, func(ctx context.Context) error {
		return s.recordOutcomeAudit(ctx, response)
	})
}

type auditBinding struct {
	key         gatewaymodel.ActionKey
	requestHash string
}

type resolvedAuditCase struct {
	auditBinding
	id           string
	sendRevision int64
	stopped      bool
	challengeIDs []string
}

func (s *Service) resolveAuditCase(ctx context.Context, id string, binding auditBinding) (resolvedAuditCase, error) {
	resolved := resolvedAuditCase{auditBinding: binding, id: id, sendRevision: 1}
	var record gatewaymodel.OutcomeCase
	lookupErr := gatewaymodel.ErrNotFound
	key := binding.key
	if id != "" {
		record, lookupErr = s.store.LockOutcomeCase(ctx, id)
	} else if key.Actor != "" && key.TaskID != "" && key.IdempotencyKey != "" {
		record, lookupErr = s.store.LockOutcomeCaseForOrder(ctx, key)
	}
	switch {
	case lookupErr == nil:
		if (key.Actor != "" && key.Actor != record.Actor) ||
			(key.TaskID != "" && key.TaskID != record.TaskID) ||
			(key.IdempotencyKey != "" && key.IdempotencyKey != record.IdempotencyKey) ||
			(binding.requestHash != "" && binding.requestHash != record.RequestHash) {
			return resolvedAuditCase{}, registry.NewError(protocol.ErrCodeIdempotencyConflict, "audit request mismatches registered case")
		}
		key.Actor, key.TaskID, key.IdempotencyKey = record.Actor, record.TaskID, record.IdempotencyKey
		resolved.key, resolved.requestHash = key, record.RequestHash
		resolved.id, resolved.sendRevision, resolved.challengeIDs = record.CaseID, record.SendRevision, record.ChallengeIDs
		resolved.stopped = record.SendRevision >= 2
	case !errors.Is(lookupErr, gatewaymodel.ErrNotFound):
		return resolvedAuditCase{}, lookupErr
	}
	if key.Actor == "" || key.TaskID == "" || !idempotencyKeyRe.MatchString(key.IdempotencyKey) || !hex64Re.MatchString(resolved.requestHash) {
		return resolvedAuditCase{}, registry.NewError(protocol.ErrCodeInvalidSchema, "registered caseId or (actor, taskId, idempotencyKey, requestHash) required")
	}
	if resolved.id == "" {
		resolved.id = "urn:grad:audit:" + protocol.NewUUID()
	}
	return resolved, nil
}

type assessedOrderOutcome struct {
	response *AuditOrderOutcomeResponse
	creation *gatewaymodel.AuditedOrder
}

func (s *Service) assessOrderOutcome(ctx context.Context, caseInfo resolvedAuditCase, suppliedIDs []string) (assessedOrderOutcome, error) {
	key := caseInfo.key
	boundIDs, err := s.store.ListBoundChallengeIDs(ctx, key.Actor, key.TaskID, caseInfo.requestHash)
	if err != nil {
		return assessedOrderOutcome{}, err
	}
	allIDs := normalizeUniqueSortedStrings(slices.Concat(suppliedIDs, caseInfo.challengeIDs, boundIDs))
	locked, err := s.store.LockBoundChallenges(ctx, allIDs)
	if err != nil {
		return assessedOrderOutcome{}, err
	}
	auditAt, err := s.store.ClockEpochSeconds(ctx)
	if err != nil {
		return assessedOrderOutcome{}, err
	}
	if s.cfg.NowFn != nil {
		auditAt = s.cfg.NowFn().Unix()
	}
	business, err := s.store.ReadLockedBusinessKey(ctx, key)
	businessFound := err == nil
	if err != nil && !errors.Is(err, gatewaymodel.ErrNotFound) {
		return assessedOrderOutcome{}, err
	}
	order, err := s.store.LockOrderForAudit(ctx, key)
	orderFound := err == nil
	if err != nil && !errors.Is(err, gatewaymodel.ErrNotFound) {
		return assessedOrderOutcome{}, err
	}
	response := &AuditOrderOutcomeResponse{
		CaseID: caseInfo.id, SendRevision: caseInfo.sendRevision, DeploymentID: s.cfg.DeploymentID,
		Actor: key.Actor, TaskID: key.TaskID, IdempotencyKey: key.IdempotencyKey, RequestHash: caseInfo.requestHash,
		Outcome: "UNKNOWN", HistoricalStatus: "NO_DECISION", AuditAt: auditAt, LockedChallengeIDs: allIDs,
	}
	if orderFound {
		if !businessFound || business.Status != BusinessKeyCompleted || business.RequestHash != caseInfo.requestHash ||
			business.ResourceID == nil || *business.ResourceID != order.Order.OrderID || order.Order.Status != OrderCreated {
			response.HistoricalReason = "business_keys and orders state are inconsistent"
			return assessedOrderOutcome{response: response}, nil
		}
		response.Outcome, response.OrderID = OrderCreated, &order.Order.OrderID
		return assessedOrderOutcome{response: response, creation: &order}, nil
	}

	allowed, err := s.store.HasAllowedDecision(ctx, key)
	if err != nil {
		return assessedOrderOutcome{}, err
	}
	if allowed || businessFound {
		response.HistoricalReason = "allow decision or in-progress business key exists without order row"
		return assessedOrderOutcome{response: response}, nil
	}
	terminated, err := s.challengesTerminated(ctx, response, locked)
	if err != nil {
		return assessedOrderOutcome{}, err
	}
	switch {
	case !caseInfo.stopped:
		response.HistoricalReason = "send stop not verified"
	case terminated:
		response.Outcome, response.HistoricalReason = "NOT_CREATED", "all challenges terminated without order creation"
	default:
		response.HistoricalReason = "executable or unverified challenge remains"
	}
	return assessedOrderOutcome{response: response}, nil
}

func (s *Service) challengesTerminated(ctx context.Context, audit *AuditOrderOutcomeResponse, locked []gatewaymodel.Challenge) (bool, error) {
	if len(locked) == 0 || len(locked) != len(audit.LockedChallengeIDs) {
		return false, nil
	}
	for _, ch := range locked {
		if ch.Actor != audit.Actor || ch.TaskID != audit.TaskID || ch.RequestHash != audit.RequestHash {
			return false, nil
		}
		if ch.ConsumedAt == nil {
			if audit.AuditAt < ch.ExpiresAt {
				return false, nil
			}
			continue
		}
		if ch.DecisionID == nil || *ch.DecisionID == "" {
			return false, nil
		}
		outcome, err := s.store.GetDecisionOutcome(ctx, *ch.DecisionID)
		if errors.Is(err, gatewaymodel.ErrNotFound) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if outcome != DecisionDeny {
			return false, nil
		}
		audit.DenialDecisionIDs = append(audit.DenialDecisionIDs, *ch.DecisionID)
	}
	return true, nil
}

func (s *Service) recordOutcomeAudit(ctx context.Context, audit *AuditOrderOutcomeResponse) error {
	checkNo, err := s.store.NextAuditCheck(ctx, audit.CaseID)
	if err != nil {
		return err
	}
	audit.CheckNo = checkNo
	audit.Receipt = OrderOutcomeReceipt{
		CaseID: audit.CaseID, CheckNo: checkNo, SendRevision: audit.SendRevision, DeploymentID: audit.DeploymentID,
		Actor: audit.Actor, TaskID: audit.TaskID, RequestHash: audit.RequestHash, Outcome: audit.Outcome,
		OrderID: audit.OrderID, CreationDecisionID: audit.CreationDecisionID, HistoricalStatus: audit.HistoricalStatus, AuditAt: audit.AuditAt,
	}
	return s.store.InsertAudit(ctx, *audit)
}

func auditStorageError(operation string, err error) error {
	if registry.CodeOf(err) != "" {
		return err
	}
	return registry.WrapError(protocol.ErrCodeStateUnavailable, operation, err)
}

// HistoricalAuditResult describes the evidence available for one committed order.
type HistoricalAuditResult struct {
	CreationDecisionID *string
	Status             string
	Reason             string
	DecisionBlock      *int64
	RevocationBlock    *int64
}

func (s *Service) auditHistoricalCreation(ctx context.Context, ord OrderPayload, decID, reqHash string) (HistoricalAuditResult, error) {
	if strings.TrimSpace(decID) == "" {
		return HistoricalAuditResult{Status: "INCOMPLETE", Reason: "order creation decisionId missing"}, nil
	}
	d1, err := s.store.GetDecision(ctx, decID, "", true)
	if errors.Is(err, gatewaymodel.ErrNotFound) {
		return HistoricalAuditResult{Status: "INCOMPLETE", Reason: fmt.Sprintf("creation decision %q missing", decID)}, nil
	}
	if err != nil {
		return HistoricalAuditResult{}, err
	}
	if d1.StateSource == ledger.SourceCentralized {
		return HistoricalAuditResult{CreationDecisionID: &d1.DecisionID, Status: "INCOMPLETE",
			Reason: "centralized decision is linked by registry revision; Fabric historical replay is not applicable"}, nil
	}
	review := HistoricalAuditResult{CreationDecisionID: &d1.DecisionID, DecisionBlock: &d1.BlockNumber}
	report := func(status, reason string) (HistoricalAuditResult, error) {
		review.Status, review.Reason = status, reason
		return review, nil
	}

	if d1.Outcome != DecisionAllow || d1.Actor != ord.Actor || d1.TaskID != ord.TaskID ||
		d1.Action != protocol.ActionOrderCreate || d1.IdempotencyKey != ord.IdempotencyKey ||
		d1.OrderID == nil || *d1.OrderID != ord.OrderID || d1.QuoteID == nil || *d1.QuoteID != ord.QuoteID {
		return report("MISMATCH", "creation decision metadata conflicts with order")
	}

	// Verify challenge request hash and expiry at decisionAt.
	challenge, err := s.store.GetChallenge(ctx, d1.ChallengeID, false)
	if errors.Is(err, gatewaymodel.ErrNotFound) {
		return report("INCOMPLETE", "creation decision challenge row missing")
	}
	if err != nil {
		return HistoricalAuditResult{}, err
	}
	if challenge.RequestHash != reqHash || d1.DecisionAt >= challenge.ExpiresAt {
		return report("MISMATCH", "creation decision challenge binding or expiry invalid")
	}

	// Verify quote snapshot against order and decisionAt.
	q, err := s.store.GetQuote(ctx, ord.QuoteID, false)
	if errors.Is(err, gatewaymodel.ErrNotFound) {
		return report("INCOMPLETE", "referenced quote row missing")
	}
	if err != nil {
		return HistoricalAuditResult{}, err
	}
	if q.TaskID != d1.TaskID || q.Actor != d1.Actor || q.SupplierID != ord.SupplierID ||
		q.ProductID != ord.ProductID || q.Quantity != ord.Quantity || q.Currency != ord.Currency ||
		q.TotalAmountMinor != ord.TotalAmountMinor || d1.DecisionAt >= q.ValidUntil {
		return report("MISMATCH", "quote terms conflict with order or expired before decisionAt")
	}

	// Verify original probe lease and context/effective deadlines (no renewal on historical replay).
	if d1.ProbeDeadline <= 0 || d1.DecisionAt >= d1.ProbeDeadline {
		return report("MISMATCH", fmt.Sprintf("decisionAt %d >= original probeDeadline %d", d1.DecisionAt, d1.ProbeDeadline))
	}
	if d1.ContextRiskLevel == policy.RiskBlocked || d1.DecisionAt < d1.ContextObservedAt || d1.DecisionAt >= d1.ContextAccessDeadline {
		return report("MISMATCH", "decision violated recorded context riskLevel or accessDeadline")
	}
	if d1.EffectiveDeadline <= 0 || d1.DecisionAt >= d1.EffectiveDeadline {
		return report("MISMATCH", "decisionAt exceeded effectiveDeadline")
	}

	history := s.reviewHistoricalLedger(ctx, d1)
	review.RevocationBlock = history.revocationBlock
	if history.status != "" {
		return report(history.status, history.reason)
	}
	snap := history.snapshot

	// Replay original signed package using only archived DID documents and historical h-state.
	evidence, err := s.store.GetDecisionEvidence(ctx, d1.DecisionID)
	if errors.Is(err, gatewaymodel.ErrNotFound) {
		return report("INCOMPLETE", "original cryptographic evidence unavailable")
	}
	if err != nil {
		return HistoricalAuditResult{}, err
	}
	if evidence.CheckedMonoNs == nil {
		return report("INCOMPLETE", "original monotonic check evidence missing")
	}
	if *evidence.CheckedMonoNs < d1.ProbeSentMonoNs || *evidence.CheckedMonoNs >= d1.ProbeDeadlineMonoNs {
		return report("MISMATCH", "decision exceeded original monotonic probe deadline")
	}
	pkg, pErr := protocol.ParseAccessEvidencePackage(evidence.PackageJSON)
	var docs map[string]json.RawMessage
	if pErr != nil || json.Unmarshal(evidence.DIDDocuments, &docs) != nil {
		return report("MISMATCH", "archived evidence is malformed")
	}
	archivedHash, hErr := pkg.Request.Hash(false)
	if hErr != nil || archivedHash != reqHash || pkg.ChallengeID != d1.ChallengeID {
		return report("MISMATCH", "archived request binding mismatch")
	}
	if len(pkg.TrustPaths) == 0 {
		return report("INCOMPLETE", "historical certification body unavailable")
	}
	provided := make(map[string]bool, len(pkg.TrustPaths))
	for _, tp := range pkg.TrustPaths {
		if tp.DomainCertification != "" {
			provided[tp.Issuer] = true
		}
	}
	for _, credential := range snap.Credentials {
		if !provided[credential.Issuer] {
			return report("INCOMPLETE", "required historical domain certification body unavailable")
		}
	}
	resolver, rErr := protocol.NewArchivedDIDResolver(docs, protocol.RootPreseed{
		DID:               snap.Root.DID,
		KeyID:             snap.Root.KeyID,
		KeyVersion:        snap.Root.KeyVersion,
		PublicKeyHex:      snap.Root.PublicKey,
		DIDDocumentDigest: snap.Root.DocumentDigest,
		RawDocument:       docs[snap.Root.DID],
	})
	if rErr != nil {
		st := "MISMATCH"
		if registry.HasCode(rErr, protocol.ErrCodeMaterialNotSynced) {
			st = "INCOMPLETE"
		}
		return report(st, rErr.Error())
	}
	verified, vErr := protocol.VerifyAccessEvidencePackage(ctx, pkg, snap, resolver, challenge.ChallengeContext)
	if vErr != nil {
		st := "MISMATCH"
		if registry.HasCode(vErr, protocol.ErrCodeMaterialNotSynced) {
			st = "INCOMPLETE"
		}
		return report(st, vErr.Error())
	}
	if err := verifyRootAuthority(snap, verified, s.cfg.ServiceDID); err != nil {
		return report("MISMATCH", err.Error())
	}
	actualPath := make([]string, len(verified.Grants))
	for i, g := range verified.Grants {
		actualPath[i] = g.Claims.ID
	}
	if !slices.Equal(actualPath, d1.GrantPath) {
		return report("MISMATCH", "archived grant path mismatch")
	}

	var polBundle *policy.VerifiedBundle
	if s.cfg.PolicyArchive != nil {
		if b, ok := s.cfg.PolicyArchive[d1.PolicyDigest]; ok {
			polBundle = b
		}
	}
	if polBundle == nil && s.cfg.Policy != nil && s.cfg.Policy.Digest() == d1.PolicyDigest {
		polBundle = s.cfg.Policy
	}
	if polBundle == nil || polBundle.Digest() != d1.PolicyDigest {
		return report("INCOMPLETE", fmt.Sprintf("policy bundle %q unavailable for historical replay", d1.PolicyDigest))
	}
	if err := polBundle.ValidateBinding(s.cfg.DeploymentID, s.cfg.ServiceDID, snap.Root); err != nil {
		return report("INCOMPLETE", "historical policy bundle binding mismatch")
	}

	mode, buyerDomain := pkg.Request.AuthorizationMode, pkg.Request.PrincipalDomain
	authorityRole := verified.RootAuthorityRole
	serviceRole := authorityRole
	if mode == protocol.ModeBuyerMandate {
		serviceRole = policy.SupplierServiceRole
	}
	attributes := map[string]string{}
	for k, v := range verified.LeafCredential.Disclosed {
		if k != "domain" && k != "role" {
			attributes[k] = v
		}
	}
	polDec, polErr := polBundle.EvaluateFacts(ctx, policy.SupplierFacts{
		AuthorizationMode:   mode,
		BuyerDomain:         buyerDomain,
		AuthorityRole:       authorityRole,
		ServiceDID:          s.cfg.ServiceDID,
		ServiceRole:         serviceRole,
		Resource:            pkg.Request.Resource,
		ProductID:           ord.ProductID,
		Quantity:            ord.Quantity,
		Action:              d1.Action,
		AmountMinor:         ord.TotalAmountMinor,
		MaxPathAmountMinor:  verified.MinMaxAmountMinor,
		NowUnix:             d1.DecisionAt,
		VerifiedCrypto:      true,
		TaskActive:          true,
		PathActive:          true,
		ContextFresh:        d1.DecisionAt < d1.ContextAccessDeadline,
		ContextRiskLevel:    d1.ContextRiskLevel,
		WithinTimeAndBounds: d1.DecisionAt < d1.EffectiveDeadline && ord.TotalAmountMinor <= verified.MinMaxAmountMinor,
		Attributes:          attributes,
	})
	if polErr != nil || !polDec.Allow {
		return report("MISMATCH", fmt.Sprintf("historical policy replay denied (%s): %v", polDec.Code, polErr))
	}

	reason := fmt.Sprintf("historical checks matched at h=%d", d1.BlockNumber)
	if review.RevocationBlock != nil {
		reason = fmt.Sprintf("historical checks matched at h=%d < r=%d", d1.BlockNumber, *review.RevocationBlock)
	}
	return report("MATCHED", reason)
}

// historicalFinding expresses why replay cannot establish a matching decision.
type historicalFinding struct {
	status string
	reason string
}

type historicalLedgerReview struct {
	historicalFinding
	snapshot        *protocol.SnapshotView
	revocationBlock *int64
}

func (s *Service) reviewHistoricalLedger(ctx context.Context, d1 DecisionRecord) historicalLedgerReview {
	var history historicalLedgerReview
	report := func(status, reason string) historicalLedgerReview {
		history.historicalFinding = historicalFinding{status: status, reason: reason}
		return history
	}
	hist, ok := s.cfg.State.(ledger.HistoricalStateSource)
	if !ok {
		return report("INCOMPLETE", "state source does not support historical replay")
	}
	if len(d1.GrantPath) == 0 {
		return report("INCOMPLETE", "creation decision missing grantPath")
	}
	leafGrantID := d1.GrantPath[len(d1.GrantPath)-1]
	decTime := time.Unix(d1.DecisionAt, 0)

	// Locate relevant deactivation at or after h for the h < r comparison.
	checkInactive := func(kind, id string) historicalFinding {
		if strings.TrimSpace(id) == "" {
			return historicalFinding{}
		}
		rBlock, _, found, lookupErr := hist.FindInactiveBlock(ctx, kind, id, d1.BlockNumber)
		if lookupErr != nil {
			return historicalFinding{status: "INCOMPLETE", reason: fmt.Sprintf("lookup deactivation for %s %s: %v", kind, id, lookupErr)}
		}
		if found {
			if history.revocationBlock == nil || rBlock < *history.revocationBlock {
				history.revocationBlock = &rBlock
			}
			if rBlock <= d1.BlockNumber {
				return historicalFinding{status: "MISMATCH", reason: fmt.Sprintf("%s %q became inactive at block r=%d <= decision block h=%d", kind, id, rBlock, d1.BlockNumber)}
			}
		}
		return historicalFinding{}
	}

	for _, gid := range d1.GrantPath {
		if finding := checkInactive(registry.KeyKindGrant, gid); finding.status != "" {
			return report(finding.status, finding.reason)
		}
	}
	for _, subject := range []struct{ kind, id string }{
		{registry.KeyKindTask, d1.TaskID},
		{registry.KeyKindDomain, d1.DomainID},
		{registry.KeyKindIdentity, d1.Actor},
	} {
		if finding := checkInactive(subject.kind, subject.id); finding.status != "" {
			return report(finding.status, finding.reason)
		}
	}

	histSnap, err := hist.AssembleHistoricalSnapshot(ctx, leafGrantID, d1.BlockNumber, decTime)
	if err != nil {
		if registry.HasCode(err, protocol.ErrCodeStateUnavailable) {
			return report("INCOMPLETE", err.Error())
		}
		return report("MISMATCH", fmt.Sprintf("historical snapshot at h=%d rejected: %v", d1.BlockNumber, err))
	}
	if histSnap.Fabric == nil || histSnap.Fabric.BlockHash != d1.BlockHash {
		gotHash := ""
		if histSnap.Fabric != nil {
			gotHash = histSnap.Fabric.BlockHash
		}
		return report("MISMATCH", fmt.Sprintf("historical block %d hash %q != decision blockHash %q", d1.BlockNumber, gotHash, d1.BlockHash))
	}
	snap := histSnap.Snapshot
	if snap == nil || snap.Root.DID != d1.RootDID || int64(snap.Root.KeyVersion) != d1.RootKeyVersion {
		return report("MISMATCH", "historical T root authority mismatches decision record")
	}
	if dom, ok := snap.Domains[d1.DomainID]; !ok || dom.Status != registry.Active || int64(dom.Revision) != d1.DomainRevision || dom.Certification != d1.CertificationID {
		return report("MISMATCH", "historical domain or certification pointer mismatches decision record")
	}
	if cert, ok := snap.Certifications[d1.CertificationID]; !ok || cert.Status != registry.Active || cert.Digest != d1.CertificationDigest {
		return report("MISMATCH", "historical certification record mismatches decision digest")
	}
	if task, ok := snap.Tasks[d1.TaskID]; !ok || task.Status != registry.Active || task.Interval.EXP <= d1.DecisionAt || task.Interval.NBF > d1.DecisionAt {
		return report("MISMATCH", "historical task invalid at decisionAt")
	}
	for _, idName := range slices.Sorted(maps.Keys(snap.Identities)) {
		idRec := snap.Identities[idName]
		if finding := checkInactive(registry.KeyKindIdentity, idName); finding.status != "" {
			return report(finding.status, finding.reason)
		}
		if idRec.Status != registry.Active {
			return report("MISMATCH", fmt.Sprintf("historical identity %q status %s at h=%d", idName, idRec.Status, d1.BlockNumber))
		}
	}

	history.snapshot = snap
	return history
}
