// Package registry implements management operation admission and status projection,
// identity registration and recovery dual-proof coordination, and controlled outbox/receipt
// delivery synchronization backed by PostgreSQL.
package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"grad/platform/core/ledger"
	"grad/platform/internal/registrymodel"
	"grad/protocol"
	preg "grad/protocol/registry"
)

var errOperationQueryForbidden = errors.New("operation query forbidden")

type OperationView = registrymodel.OperationView

// OutcomeHandler persists the latest journal observation for an accepted operation.
type OutcomeHandler func(stage, status, txID string, commit *ledger.CommitEvidence, failure *string, delivered bool) error

// OperationSubmitBackend executes pre-acceptance revision lookup and asynchronous
// endorse/broadcast/commit recovery steps on behalf of Service.
type OperationSubmitBackend interface {
	CurrentRevision(ctx context.Context, kind, id string) (uint64, bool, error)
	SubmitAsync(
		ctx context.Context,
		opKey, opID string,
		caller preg.Management,
		method string,
		input json.RawMessage,
		onUpdate OutcomeHandler,
	)
}

func revisionTarget(method string, input json.RawMessage) (string, string, *uint64, error) {
	var v struct {
		ID               string             `json:"id"`
		SubjectID        string             `json:"subjectId"`
		DomainID         string             `json:"domainId"`
		ExpectedRevision *uint64            `json:"expectedRevision"`
		Old              preg.Mutation      `json:"old"`
		Certification    preg.Certification `json:"certification"`
	}
	if err := json.Unmarshal(input, &v); err != nil {
		return "", "", nil, err
	}
	kind, id := "", v.ID
	switch method {
	case "CertifyDomain":
		kind = preg.KeyKindDomain
		id = v.Certification.Domain
	case "SetDomainStatus", "SetPurchasingAuthority":
		kind = preg.KeyKindDomain
		if id == "" {
			id = v.DomainID
		}
	case "RotateIdentity", "SetIdentityStatus", "RecoverIdentity", "UpdateAuthorityIdentity":
		kind = preg.KeyKindIdentity
		if id == "" {
			id = v.SubjectID
		}
	case "RevokeCertification":
		kind = preg.KeyKindCertification
	case "RevokeCredential":
		kind = preg.KeyKindCredential
	case "CancelTask":
		kind = preg.KeyKindTask
	case "ReplaceGrant":
		return preg.KeyKindGrant, v.Old.ID, &v.Old.ExpectedRevision, nil
	case "RevokeGrant", "SuspendGrant", "ResumeGrant":
		kind = preg.KeyKindGrant
	case "ApproveIdentityLink", "RevokeIdentityLink":
		kind = preg.KeyKindLink
	default:
		return "", "", nil, nil
	}
	return kind, id, v.ExpectedRevision, nil
}

// Service provides synchronous pre-acceptance version checks, idempotent admission,
// operation status projection, auditor scoping, crash recovery, and DUPLICATE_TXID-safe
// commit outcome recording.
type Service struct {
	store        OperationStore
	deploymentID string
	rootMgmt     preg.Management
	backend      OperationSubmitBackend

	mu                sync.RWMutex
	wakeRecovery      chan struct{}
	running           map[string]bool
	operationAuditors map[preg.Management]bool
}

// NewService binds operation admission to a store and optional submission backend.
// The host runs RunRecovery for the lifetime of the service to submit queued operations.
func NewService(store OperationStore, deploymentID string, rootMgmt preg.Management, backend OperationSubmitBackend) *Service {
	return &Service{
		store:             store,
		deploymentID:      deploymentID,
		rootMgmt:          rootMgmt,
		backend:           backend,
		wakeRecovery:      make(chan struct{}, 1),
		running:           make(map[string]bool),
		operationAuditors: make(map[preg.Management]bool),
	}
}

// HasBackend reports whether the service has a configured submission backend.
func (s *Service) HasBackend() bool {
	return s != nil && s.backend != nil
}

// SetOperationAuditors installs exact, host-approved certificate bindings.
// A role asserted in headers or a certificate alone never grants operation audit access.
// An auditor may read only operations belonging to its own MSP.
func (s *Service) SetOperationAuditors(auditors []preg.Management) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.operationAuditors = make(map[preg.Management]bool, len(auditors))
	for _, auditor := range auditors {
		if auditor.Valid() {
			s.operationAuditors[auditor] = true
		}
	}
}

// ResolveManagementCaller resolves an authenticated mTLS certificate fingerprint and MSP ID
// to a bound management identity via the backend signer table or approved operation auditors.
func (s *Service) ResolveManagementCaller(fingerprint, mspID string) (preg.Management, bool) {
	if s == nil || fingerprint == "" {
		return preg.Management{}, false
	}
	caller := preg.Management{MSPID: mspID, CertificateSHA256: fingerprint}
	if resolver, ok := s.backend.(interface {
		ManagementForFingerprint(string) (preg.Management, bool)
	}); ok {
		if resolved, found := resolver.ManagementForFingerprint(fingerprint); found {
			return resolved, resolved.Valid()
		}
		// Audit credentials need not have access to a Fabric signing key.
		s.mu.RLock()
		defer s.mu.RUnlock()
		for auditor := range s.operationAuditors {
			if auditor.CertificateSHA256 == fingerprint {
				return auditor, true
			}
		}
		return preg.Management{}, false
	}
	return caller, caller.Valid()
}

// IsOperationAuditor reports whether the exact (mspID, fingerprint) binding is registered
// as an approved operation auditor.
func (s *Service) IsOperationAuditor(fingerprint, mspID string) bool {
	if s == nil || fingerprint == "" || mspID == "" {
		return false
	}
	candidate := preg.Management{MSPID: mspID, CertificateSHA256: fingerprint}
	if !candidate.Valid() {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.operationAuditors[candidate]
}

// ManagementOperationID identifies a management operation and its Fabric journal entry.
// Each method has one route within the deployment and authenticated caller scope.
func ManagementOperationID(deployment string, caller preg.Management, method, key string) string {
	scope, _ := json.Marshal([]string{deployment, caller.MSPID, caller.CertificateSHA256, method, key})
	return "management:" + preg.Digest(scope)
}

// Submit accepts a typed management request using the same journal as the API layer.
func (s *Service) Submit(ctx context.Context, caller preg.Management, method, key string, input any) (*OperationView, error) {
	if !caller.Valid() {
		return nil, preg.NewError(preg.ErrCodeIdentityManagementForbidden, "verified management caller required")
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return nil, preg.WrapError(preg.ErrCodeInvalidSchema, "encode management request", err)
	}
	return s.Accept(ctx, key, caller, method, raw, true)
}

// Operation reads the original transaction for its owner or an authorized local auditor.
func (s *Service) Operation(ctx context.Context, caller preg.Management, opID string) (*OperationView, error) {
	if s == nil || s.store == nil {
		return nil, preg.NewError(preg.ErrCodeStateUnavailable, "operation store unavailable")
	}
	if !caller.Valid() {
		return nil, preg.NewError(preg.ErrCodeIdentityManagementForbidden, "verified management caller required")
	}
	if err := s.authorizeOperationQuery(ctx, opID, caller); err != nil {
		if errors.Is(err, errOperationQueryForbidden) {
			return nil, preg.NewError(preg.ErrCodeIdentityManagementForbidden, "operation query forbidden")
		}
		if preg.CodeOf(err) != "" {
			return nil, err
		}
		return nil, preg.WrapError(preg.ErrCodeStateUnavailable, "operation authorization store unavailable", err)
	}
	return s.GetOperation(ctx, opID)
}

// Accept submits a management operation with pre-acceptance expectedRevision validation
// and idempotency deduplication. Returns the accepted or deduplicated OperationView on success,
// or a typed protocol.Error on rejection.
func (s *Service) Accept(
	ctx context.Context,
	opKey string,
	caller preg.Management,
	method string,
	input json.RawMessage,
	triggerBackend bool,
) (*OperationView, error) {
	if s == nil || s.store == nil {
		return nil, preg.NewError(preg.ErrCodeStateUnavailable, "operation store unavailable")
	}
	if opKey == "" || method == "" {
		return nil, preg.NewError(preg.ErrCodeInvalidSchema, "operationKey and method required")
	}

	// Recovery accepts the complete dual-proof bundle, never raw caller-supplied ledger mutations.
	var recovery *protocol.RecoveryDualProofBundle
	hashInput := input
	if method == "RecoverIdentity" {
		var err error
		recovery, input, err = s.parseRecoveryRequest(input)
		if err != nil {
			return nil, err
		}
		hashInput, err = protocol.MarshalJCS(recovery)
		if err != nil {
			if preg.CodeOf(err) == "" {
				return nil, preg.WrapError(preg.ErrCodeInvalidSchema, "canonicalize recovery bundle", err)
			}
			return nil, err
		}
	}

	// Trust management endpoints are restricted to T (rootMgmt) at the admission boundary.
	if (method == "CertifyDomain" || method == "RevokeCertification" || method == "SetDomainStatus" || method == "UpdateAuthorityIdentity") &&
		s.rootMgmt.Valid() && caller != s.rootMgmt {
		return nil, preg.NewError(preg.ErrCodeTrustManagementForbidden, fmt.Sprintf("caller %s not permitted for %s", caller, method))
	}

	canonInput, err := protocol.CanonicalizeJSON(input)
	if err != nil {
		if preg.CodeOf(err) == "" {
			return nil, preg.WrapError(preg.ErrCodeInvalidSchema, "canonicalize management request", err)
		}
		return nil, err
	}
	if recovery == nil {
		hashInput = canonInput
	}
	scope := registrymodel.OperationScope{DeploymentID: s.deploymentID, Caller: caller, Method: method, Key: opKey}
	req := registrymodel.OperationRequest{
		OperationScope: scope,
		ID:             ManagementOperationID(s.deploymentID, caller, method, opKey),
		PayloadHash:    preg.Digest(hashInput),
		Input:          canonInput,
	}
	view, err := s.admit(ctx, req, recovery)
	if err != nil {
		if preg.CodeOf(err) == "" {
			return nil, preg.WrapError(preg.ErrCodeStateUnavailable, "accept management operation", err)
		}
		return nil, err
	}
	if triggerBackend && view.Status == "PENDING" && s.backend != nil {
		select {
		case s.wakeRecovery <- struct{}{}:
		default:
		}
	}
	return view, nil
}

func (s *Service) admit(ctx context.Context, req registrymodel.OperationRequest, recovery *protocol.RecoveryDualProofBundle) (*OperationView, error) {
	view, err := s.acceptedOperation(ctx, req)
	if view != nil || err != nil {
		return view, err
	}

	// Perform preflight before acquiring the operation and challenge locks. The
	// chaincode still checks the expected revision when endorsing the original request.
	preflight := s.preflight(ctx, req, recovery)
	err = s.store.WriteOperation(ctx, req.ID, func(writeCtx context.Context) error {
		var err error
		view, err = s.acceptedOperation(writeCtx, req)
		if view != nil || err != nil {
			return err
		}
		if preflight != nil {
			return preflight
		}
		if recovery != nil {
			if err := s.consumeRecoveryChallenge(writeCtx, req.ID, recovery); err != nil {
				return err
			}
		}
		txID := "pending:" + preg.Digest([]byte(req.ID))[:24]
		if err := s.store.InsertOperation(writeCtx, req, txID); err != nil {
			return err
		}
		view = &OperationView{OperationID: req.ID, OperationKey: req.Key, Method: req.Method, TxID: txID, Stage: "ACCEPT", Status: "PENDING"}
		return nil
	})
	return view, err
}

func (s *Service) acceptedOperation(ctx context.Context, req registrymodel.OperationRequest) (*OperationView, error) {
	item, err := s.store.OperationByKey(ctx, req.OperationScope)
	if item == nil || err != nil {
		return nil, err
	}
	if item.PayloadHash != req.PayloadHash {
		return nil, preg.NewError(preg.ErrCodeIdempotencyConflict, fmt.Sprintf("operationKey %q reused with different payload", req.Key))
	}
	return visibleOperation(&item.OperationView), nil
}

func (s *Service) preflight(ctx context.Context, req registrymodel.OperationRequest, recovery *protocol.RecoveryDualProofBundle) error {
	if s.backend != nil {
		kind, id, expected, err := revisionTarget(req.Method, req.Input)
		if err != nil {
			return preg.WrapError(preg.ErrCodeInvalidSchema, "invalid revision target", err)
		}
		if expected != nil {
			curRev, found, err := s.backend.CurrentRevision(ctx, kind, id)
			if err != nil {
				if preg.CodeOf(err) == "" {
					return preg.WrapError(preg.ErrCodeStateUnavailable, "current revision lookup failed", err)
				}
				return err
			}
			if found && curRev != *expected {
				return preg.NewError(preg.ErrCodeStateChanged,
					fmt.Sprintf("pre-acceptance revision conflict: expected %d, current %d", *expected, curRev))
			}
		}
	}
	if recovery == nil {
		return nil
	}
	validator, ok := s.backend.(recoveryAuthorizer)
	if !ok {
		return preg.NewError(preg.ErrCodeStateUnavailable, "recovery authority verifier unavailable")
	}
	return validator.AuthorizeRecovery(ctx, req.Caller, recovery)
}

func hasValidCommit(txID string, commit *ledger.CommitEvidence) bool {
	return txID != "" && commit != nil && commit.Code == "VALID" && commit.Hash != "" && commit.ObservedPeer != ""
}

// RecordOutcome updates an operation row monotonically while protecting terminal CONFIRMED
// and FAILED outcomes against late DUPLICATE_TXID overwrites. Only CONFIRMED opens delivery.
func (s *Service) RecordOutcome(
	ctx context.Context,
	opID, stage, statusStr, txID string,
	commit *ledger.CommitEvidence,
	failCode *string,
	delivered bool,
) error {
	if s == nil || s.store == nil {
		return nil
	}
	return s.store.WriteOperation(ctx, opID, func(writeCtx context.Context) error {
		current, err := s.store.LockOperationStatus(writeCtx, s.deploymentID, opID)
		if err != nil {
			return err
		}
		if (current == "CONFIRMED" || current == "FAILED") && commit != nil && commit.Code == "DUPLICATE_TXID" {
			return nil
		}
		switch current {
		case "FAILED":
			return nil
		case "CONFIRMED":
			if statusStr == "CONFIRMED" && delivered {
				return s.store.MarkOperationDelivered(writeCtx, s.deploymentID, opID)
			}
			return nil
		}
		if statusStr == "CONFIRMED" && !hasValidCommit(txID, commit) {
			return preg.NewError(preg.ErrCodeInvalidState, "confirmed operation requires original VALID commit evidence")
		}
		view := OperationView{
			OperationID: opID,
			Stage:       stage,
			Status:      statusStr,
			TxID:        txID,
			FailureCode: failCode,
			Delivered:   statusStr == "CONFIRMED" && delivered,
		}
		if commit != nil {
			view.BlockNumber, view.BlockHash = int64(commit.Number), commit.Hash
			view.ValidationCode, view.ObservedPeer, view.TransactionIndex = &commit.Code, &commit.ObservedPeer, &commit.Index
		}
		if statusStr == "FAILED" && failCode == nil {
			code := preg.ErrCodeCommitInvalid
			if commit != nil && commit.Code == "MVCC_READ_CONFLICT" {
				code = preg.ErrCodeStateChanged
			} else if stage == "ENDORSE" {
				code = preg.ErrCodeEndorsementRejected
			}
			view.FailureCode = &code
		}
		return s.store.UpdateOperation(writeCtx, s.deploymentID, view)
	})
}

// GetOperation returns the current persisted original transaction observation.
func (s *Service) GetOperation(ctx context.Context, opID string) (*OperationView, error) {
	if s == nil || s.store == nil {
		return nil, preg.NewError(preg.ErrCodeStateUnavailable, "operation store unavailable")
	}
	view, err := s.store.Operation(ctx, s.deploymentID, opID)
	if err != nil {
		return nil, err
	}
	return visibleOperation(view), nil
}

func visibleOperation(view *OperationView) *OperationView {
	if view.Status != "FAILED" {
		view.FailureCode = nil
	}
	return view
}

func (s *Service) submitPending(ctx context.Context, key, id string, caller preg.Management, method string, input json.RawMessage) {
	s.mu.Lock()
	if s.running[id] {
		s.mu.Unlock()
		return
	}
	s.running[id] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.running, id)
		s.mu.Unlock()
	}()

	if method == "RecoverIdentity" {
		if err := s.verifyRecoveryAdmission(ctx, key, id, caller, input); err != nil {
			if preg.HasCode(err, preg.ErrCodeRecoveryProofInvalid) {
				code := preg.ErrCodeRecoveryProofInvalid
				err = s.RecordOutcome(ctx, id, "ACCEPT", "FAILED", "", nil, &code, false)
			}
			if err != nil && ctx.Err() == nil {
				slog.ErrorContext(ctx, "verify recovery admission", "operationId", id, "error", err)
			}
			return
		}
	}
	s.backend.SubmitAsync(ctx, key, id, caller, method, input, func(stage, status, txID string, commit *ledger.CommitEvidence, fail *string, delivered bool) error {
		err := s.RecordOutcome(ctx, id, stage, status, txID, commit, fail, delivered)
		if err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "record management outcome", "operationId", id, "error", err)
		}
		return err
	})
}

// ResumePending recovers requests accepted before a crash using their exact persisted input.
func (s *Service) ResumePending(ctx context.Context) error {
	if s == nil || s.backend == nil || s.store == nil {
		return preg.NewError(preg.ErrCodeStateUnavailable, "management submission store or backend unavailable")
	}
	pending, err := s.store.PendingOperations(ctx, s.deploymentID)
	if err != nil {
		return err
	}
	// A temporarily invisible original transaction must not block unrelated recovery.
	var workers sync.WaitGroup
	slots := make(chan struct{}, 4)
	for _, item := range pending {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			workers.Wait()
			return ctx.Err()
		}
		workers.Go(func() {
			defer func() { <-slots }()
			attempt, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			caller := preg.Management{MSPID: item.CallerMSPID, CertificateSHA256: item.CallerFingerprint}
			s.submitPending(attempt, item.Key, item.ID, caller, item.Method, item.Input)
		})
	}
	workers.Wait()
	return ctx.Err()
}

// RunRecovery is a host-owned durable queue consumer that continuously resumes pending operations.
func (s *Service) RunRecovery(ctx context.Context) error {
	if s == nil || s.backend == nil || s.store == nil {
		return preg.NewError(preg.ErrCodeStateUnavailable, "management submission store or backend unavailable")
	}
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := s.ResumePending(ctx); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			slog.ErrorContext(ctx, "resume management operations", "deploymentId", s.deploymentID, "error", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.wakeRecovery:
		case <-ticker.C:
		}
	}
}

func (s *Service) authorizeOperationQuery(ctx context.Context, opID string, caller preg.Management) error {
	owner, err := s.store.OperationOwner(ctx, s.deploymentID, opID)
	if err != nil {
		return err
	}
	if caller == owner {
		return nil
	}
	s.mu.RLock()
	allowed := s.operationAuditors[caller] && caller.MSPID == owner.MSPID
	s.mu.RUnlock()
	if !allowed {
		return errOperationQueryForbidden
	}
	return nil
}
