package wallet

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"grad/protocol"
	"grad/protocol/registry"
)

const (
	IntentPending        = "PENDING"
	IntentOutcomeUnknown = "OUTCOME_UNKNOWN"
	IntentCompleted      = "COMPLETED"
	IntentFailed         = "FAILED"
	IntentReconciled     = "RECONCILED"
)

var ErrNotFound = errors.New("wallet intent not found")

type IntentKey struct {
	Actor, TaskID, Action, IdempotencyKey string
}

// Intent is the persistence shape owned by the wallet. Only IntentView crosses
// the execution boundary. No signing material is written to the intent store.
type Intent struct {
	IntentID         string
	Request          protocol.AccessRequest
	RequestHash      string
	SendRevision     int64
	Status           string
	ChallengeIDs     []string
	Response         *protocol.ExecuteResponse
	DecisionID       string
	FailureCode      string
	CaseID           string
	Outcome          string
	HistoricalStatus string
	ResultID         string
	ReceiptDigests   map[int64]string
	Superseded       bool `json:",omitempty"`
	Stopped          bool `json:",omitempty"`
}

// IntentStore serializes changes of a given key. During Update the callback
// receives the current intent or its zero value for a missing row. The store
// commits its changed value only when the callback succeeds. Callbacks are local
// and must not perform network I/O.
type IntentStore interface {
	Get(context.Context, IntentKey) (Intent, error)
	Update(context.Context, IntentKey, func(*Intent) error) (Intent, error)
}

type IntentView struct {
	IntentID         string   `json:"intentId"`
	IdempotencyKey   string   `json:"idempotencyKey,omitempty"`
	Action           string   `json:"action"`
	Status           string   `json:"status"`
	SendRevision     int64    `json:"sendRevision"`
	DecisionID       string   `json:"decisionId,omitempty"`
	FailureCode      string   `json:"errorCode,omitempty"`
	CaseID           string   `json:"caseId,omitempty"`
	Outcome          string   `json:"outcome,omitempty"`
	HistoricalStatus string   `json:"historicalStatus,omitempty"`
	ResultID         string   `json:"resultId,omitempty"`
	ChallengeIDs     []string `json:"challengeIds,omitempty"`
}

func (i Intent) View() IntentView {
	return IntentView{
		IntentID: i.IntentID, IdempotencyKey: i.Request.IdempotencyKey, Action: i.Request.Action, Status: i.Status, SendRevision: i.SendRevision,
		DecisionID: i.DecisionID, FailureCode: i.FailureCode, CaseID: i.CaseID, Outcome: i.Outcome,
		HistoricalStatus: i.HistoricalStatus, ResultID: i.ResultID, ChallengeIDs: slices.Clone(i.ChallengeIDs),
	}
}

type MemoryIntentStore struct {
	mu      sync.Mutex
	intents map[IntentKey]Intent
}

func NewMemoryIntentStore() *MemoryIntentStore {
	return &MemoryIntentStore{intents: make(map[IntentKey]Intent)}
}

func (m *MemoryIntentStore) Get(ctx context.Context, key IntentKey) (Intent, error) {
	if err := ctx.Err(); err != nil {
		return Intent{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	intent, ok := m.intents[key]
	if !ok {
		return Intent{}, ErrNotFound
	}
	return cloneIntent(intent), nil
}

func (m *MemoryIntentStore) Update(ctx context.Context, key IntentKey, apply func(*Intent) error) (Intent, error) {
	if err := ctx.Err(); err != nil {
		return Intent{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Intent{}, err
	}
	intent := cloneIntent(m.intents[key])
	if err := apply(&intent); err != nil {
		return Intent{}, err
	}
	if err := ctx.Err(); err != nil {
		return Intent{}, err
	}
	if intent.IntentID != "" {
		m.intents[key] = cloneIntent(intent)
	}
	return intent, nil
}

func cloneIntent(intent Intent) Intent {
	intent.Request.Payload = slices.Clone(intent.Request.Payload)
	intent.ChallengeIDs = slices.Clone(intent.ChallengeIDs)
	intent.ReceiptDigests = maps.Clone(intent.ReceiptDigests)
	if intent.Response != nil {
		response := *intent.Response
		response.Result = slices.Clone(response.Result)
		intent.Response = &response
	}
	return intent
}

type ActionInput struct {
	Resource string          `json:"resource"`
	Action   string          `json:"action"`
	Payload  json.RawMessage `json:"payload"`
}

// InvokeAction authorizes and sends one scoped action. Any uncertain outcome
// keeps the original immutable request locked until reconciliation completes.
func (s *ExecutionScope) InvokeAction(ctx context.Context, input ActionInput) (*protocol.ExecuteResponse, error) {
	return s.invokeAction(ctx, input, s.IdempotencyKey(input.Action), false, "")
}

// InvokeRetryableAction can resend an uncertain request or reauthorize a
// completed or policy-denied request with a fresh challenge.
// The host may use it only for actions whose receiver durably deduplicates the
// immutable request and returns the original result for the same business key.
func (s *ExecutionScope) InvokeRetryableAction(ctx context.Context, input ActionInput) (*protocol.ExecuteResponse, error) {
	return s.invokeAction(ctx, input, s.IdempotencyKey(input.Action), true, "")
}

// InvokeRenewableAction advances to a new key only after the gateway records
// an expiry denial for the previous key. The original key remains retryable
// after an unconfirmed send, including when its response was lost.
func (s *ExecutionScope) InvokeRenewableAction(ctx context.Context, input ActionInput, expiryCode string) (*protocol.ExecuteResponse, error) {
	if expiryCode == "" {
		return nil, invalid("renewable action requires an expiry code")
	}
	for key := s.IdempotencyKey(input.Action); ; key = "act-" + protocol.DigestBytes([]byte("renew/" + key))[:40] {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		reply, err := s.invokeAction(ctx, input, key, true, expiryCode)
		var refusal *GatewayFailure
		if !errors.As(err, &refusal) || refusal.Code != expiryCode || refusal.DecisionID == "" {
			return reply, err
		}
	}
}

func (s *ExecutionScope) invokeAction(ctx context.Context, input ActionInput, idempotencyKey string, retryable bool, expiryCode string) (*protocol.ExecuteResponse, error) {
	grant, signer, err := s.currentGrant(ctx)
	if err != nil {
		return nil, err
	}
	w, b := s.wallet, s.binding
	leaf := grant.chain[len(grant.chain)-1].Claims
	if !slices.Contains(leaf.Resources, input.Resource) || !slices.Contains(leaf.Actions, input.Action) || !slices.Contains(leaf.Audiences, w.cfg.Audience) ||
		!slices.Contains(grant.evidence.TaskSpec.Resources, input.Resource) || !slices.Contains(grant.evidence.TaskSpec.Actions, input.Action) {
		return nil, binding("action is outside the execution scope")
	}
	request := protocol.AccessRequest{
		DeploymentID: w.cfg.DeploymentID, Actor: b.Actor, PrincipalDomain: leaf.PrincipalDomain,
		AuthorizationMode: b.AuthorizationMode, TaskID: b.TaskID, Audience: w.cfg.Audience,
		Resource: input.Resource, Action: input.Action, IdempotencyKey: idempotencyKey, Payload: slices.Clone(input.Payload),
	}
	// Scope membership above checks both the leaf and the task. This local
	// precheck applies the task's constraints before asking for a challenge.
	constraints := grant.evidence.TaskSpec.Constraints
	if w.cfg.ExemptConstraints != nil {
		constraints = maps.Clone(constraints)
		for _, name := range w.cfg.ExemptConstraints(input.Resource, input.Action) {
			delete(constraints, name)
		}
	}
	if len(constraints) > 0 {
		var values map[string]json.RawMessage
		if err := protocol.DecodeStrictJSON(request.Payload, &values); err != nil {
			return nil, binding("invalid values for the bound task")
		}
		if err := w.cfg.Operators.VerifyValues(constraints, values); err != nil {
			return nil, binding("action payload exceeds the bound task")
		}
	}
	// A confirmed no-effect denial may be followed by an immutable request
	// under a new key. The previous row is sealed before publishing its
	// successor, so a concurrent retry cannot send the old request.
	key := IntentKey{Actor: b.Actor, TaskID: b.TaskID, Action: input.Action, IdempotencyKey: idempotencyKey}
	var intent Intent
	var requestHash string
	for {
		request.IdempotencyKey = key.IdempotencyKey
		requestHash, err = request.Hash(false)
		if err != nil {
			return nil, invalid("invalid scoped request")
		}
		intent, err = w.cfg.Store.Update(ctx, key, func(intent *Intent) error {
			if intent.IntentID == "" {
				*intent = Intent{IntentID: "urn:grad:intent:" + protocol.NewUUID(), Request: request,
					RequestHash: requestHash, SendRevision: 1, Status: IntentPending}
			}
			if intent.Superseded {
				return nil
			}
			if intent.Stopped {
				return registry.Reject(protocol.ErrCodeGrantInactive)
			}
			if intent.RequestHash != requestHash {
				if w.canSupersede(*intent) {
					intent.Superseded = true
					return nil
				}
				return registry.NewError(protocol.ErrCodeIdempotencyConflict, "original action request is immutable")
			}
			w.reopenUnconfirmed(intent)
			// Reopen older intents that recorded this pre-decision rejection as final.
			if intent.Status == IntentFailed && retryablePreDecision(intent.FailureCode, intent.DecisionID) {
				intent.Status, intent.FailureCode = IntentPending, ""
			}
			return nil
		})
		if err != nil {
			return nil, safeError(err, "reserve immutable action intent")
		}
		if !intent.Superseded {
			break
		}
		key = key.successor()
	}
	switch intent.Status {
	case IntentCompleted:
		if intent.Response == nil {
			return nil, unknown()
		}
		if !retryable {
			return intent.Response, nil
		}
	case IntentFailed:
		// Policy is evaluated against current context on every attempt, and
		// a committed denial leaves the business key available for execution.
		retryDenial := retryable && intent.FailureCode == protocol.ErrCodePolicyDenied ||
			w.cfg.RetryCommittedDenial != nil && w.cfg.RetryCommittedDenial(intent.Request, intent.FailureCode)
		if !retryDenial || intent.DecisionID == "" || intent.CaseID != "" || intent.Response != nil {
			return nil, &GatewayFailure{Code: intent.FailureCode, DecisionID: intent.DecisionID, Rejected: true}
		}
	case IntentPending:
	case IntentOutcomeUnknown:
		if !retryable || intent.CaseID != "" {
			return nil, unknown()
		}
	default:
		return nil, unknown()
	}

	chal, err := w.cfg.Gateway.CreateChallenge(ctx, protocol.ChallengeRequest{Actor: b.Actor, TaskID: b.TaskID, RequestHash: requestHash})
	if err != nil {
		return nil, safeError(err, "gateway challenge failed")
	}
	if chal == nil || chal.ChallengeID == "" || chal.Audience != request.Audience || chal.ExpiresAt <= chal.IssuedAt ||
		chal.ExpiresAt-chal.IssuedAt > 30 || protocol.ValidateNonce(chal.Nonce) != nil {
		return nil, binding("gateway issued an invalid challenge")
	}
	pkg := protocol.AccessEvidencePackage{
		Request: request, TaskSpec: grant.evidence.TaskSpec, AncestorCredentials: grant.evidence.AncestorCredentials,
		Grants: grant.evidence.Grants, TrustPaths: grant.evidence.TrustPaths,
	}
	if _, _, err := protocol.AssembleAccessEvidencePackage(&pkg, signer.Presentation, signer.KeyID, signer.PrivateKey,
		protocol.ChallengeContext(*chal), w.cfg.Now().Unix(), false); err != nil {
		return nil, safeError(err, "assemble signed access evidence")
	}
	if err := s.verifyBinding(ctx, true); err != nil {
		return nil, err
	}
	sending, err := w.cfg.Store.Update(ctx, key, func(record *Intent) error {
		if record.IntentID != intent.IntentID || record.SendRevision != intent.SendRevision ||
			record.Status != intent.Status || record.CaseID != "" || record.Superseded || record.Stopped {
			return registry.NewError(protocol.ErrCodeStateChanged, "another send or stop owns the action")
		}
		if len(record.ChallengeIDs) > 0 {
			record.SendRevision++
		}
		if record.Status == IntentFailed {
			record.DecisionID, record.FailureCode = "", ""
		}
		record.ChallengeIDs = append(record.ChallengeIDs, chal.ChallengeID)
		record.Status = IntentOutcomeUnknown
		return nil
	})
	if err != nil {
		return nil, safeError(err, "persist dispatch intent")
	}
	// The read and write above only fence wallet mutations. The receiver
	// also fences execution against a concurrent reconciliation registration.
	current, err := w.cfg.Store.Get(ctx, key)
	if err != nil {
		return nil, safeError(err, "verify dispatch revision")
	}
	if current.SendRevision != sending.SendRevision || current.Status != IntentOutcomeUnknown || current.CaseID != "" {
		return nil, unknown()
	}
	reply, callErr := w.cfg.Gateway.Execute(ctx, pkg)
	var refusal *GatewayFailure
	definite := errors.As(callErr, &refusal) && refusal.Rejected && refusal.Code != "" &&
		refusal.Code != protocol.ErrCodeStateChanged && refusal.Code != protocol.ErrCodeChallengeReplay &&
		!echoesSecret(refusal.Code+refusal.DecisionID, signer, pkg)
	success := callErr == nil && verifyNoSecrets(reply, signer, pkg) &&
		(w.cfg.ValidateActionResult == nil || w.cfg.ValidateActionResult(request, reply) == nil)
	expired := definite && expiryCode != "" && refusal.Code == expiryCode && refusal.DecisionID != ""
	if !success && !definite {
		return nil, unknown()
	}
	// A denial of the retry does not settle an uncertain original send.
	if definite && !expired && intent.Status == IntentOutcomeUnknown && intent.Response == nil {
		return nil, &GatewayFailure{Code: refusal.Code, DecisionID: refusal.DecisionID, Rejected: true}
	}
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, err = w.cfg.Store.Update(persistCtx, key, func(record *Intent) error {
		if record.SendRevision != sending.SendRevision || record.Status != IntentOutcomeUnknown {
			return unknown()
		}
		if success {
			record.Status, record.DecisionID, record.Response = IntentCompleted, reply.DecisionID, reply
		} else if expired {
			record.Status, record.DecisionID, record.FailureCode = IntentFailed, refusal.DecisionID, refusal.Code
		} else if record.Response != nil {
			// A refused replay leaves the earlier committed result intact.
			// Retryable callers still have to reauthorize it on the next call.
			record.Status = IntentCompleted
		} else if retryablePreDecision(refusal.Code, refusal.DecisionID) {
			// The gateway stopped before a decision. The same request can
			// be sent with a fresh challenge once the caller can proceed.
			record.Status = IntentPending
		} else {
			record.Status, record.DecisionID, record.FailureCode = IntentFailed, refusal.DecisionID, refusal.Code
		}
		return nil
	})
	if err != nil {
		return nil, unknown()
	}
	if definite {
		return nil, &GatewayFailure{Code: refusal.Code, DecisionID: refusal.DecisionID, Rejected: true}
	}
	return reply, nil
}

// canSupersede admits a different payload only after the host recognizes
// an authoritative denial. An uncertain send always keeps its original key.
func (w *AgentWallet) canSupersede(intent Intent) bool {
	return intent.Status == IntentFailed && intent.DecisionID != "" && intent.CaseID == "" && intent.Response == nil &&
		w.cfg.RetryCommittedDenial != nil && w.cfg.RetryCommittedDenial(intent.Request, intent.FailureCode)
}

func (key IntentKey) successor() IntentKey {
	key.IdempotencyKey = "act-" + protocol.DigestBytes([]byte("after-denial/" + key.IdempotencyKey))[:40]
	return key
}

func retryablePreDecision(code, decisionID string) bool {
	return decisionID == "" && (code == protocol.ErrCodeAncestorInactive || code == protocol.ErrCodeChallengeExpired)
}

func (s *ExecutionScope) intentKey(action string) IntentKey {
	return IntentKey{s.binding.Actor, s.binding.TaskID, action, s.IdempotencyKey(action)}
}

// InspectIntent reads a past action within the authenticated scope without
// exposing the raw request, grant, or credentials.
func (s *ExecutionScope) InspectIntent(ctx context.Context, action string) (IntentView, error) {
	if err := s.verifyBinding(ctx, false); err != nil {
		return IntentView{}, err
	}
	return s.wallet.InspectStoredIntent(ctx, s.intentKey(action))
}

// InspectStoredIntent follows the current attempt independently of an
// execution lease. The host must authorize the caller for the supplied key.
func (w *AgentWallet) InspectStoredIntent(ctx context.Context, key IntentKey) (IntentView, error) {
	for {
		intent, err := w.cfg.Store.Get(ctx, key)
		if errors.Is(err, ErrNotFound) {
			return IntentView{}, ErrNotFound
		}
		if err != nil {
			return IntentView{}, safeError(err, "read scoped action intent")
		}
		if !intent.Superseded {
			w.reopenUnconfirmed(&intent)
			return intent.View(), nil
		}
		key = key.successor()
	}
}

// reopenUnconfirmed also handles intent rows completed before the host
// installed a result validator. Preserve all original candidate challenges.
func (w *AgentWallet) reopenUnconfirmed(intent *Intent) {
	if intent.Status == IntentCompleted && w.cfg.ValidateActionResult != nil &&
		(intent.Response == nil || w.cfg.ValidateActionResult(intent.Request, intent.Response) != nil) {
		intent.Status, intent.DecisionID, intent.Response = IntentOutcomeUnknown, "", nil
	}
}

// StopUnsentAction closes an existing intent before it crosses the send
// boundary. The host must retire new execution for the binding first. An
// action already at that boundary retains its outcome and remains reconcilable.
func (s *ExecutionScope) StopUnsentAction(ctx context.Context, action string) (IntentView, error) {
	if err := s.verifyBinding(ctx, false); err != nil {
		return IntentView{}, err
	}
	return s.wallet.StopUnsentIntent(ctx, s.intentKey(action))
}

// StopUnsentIntent seals the current attempt against future sends. This store
// operation is also available to the host that owns the store and has
// stopped authorizing new sends independently of any execution lease.
func (w *AgentWallet) StopUnsentIntent(ctx context.Context, key IntentKey) (IntentView, error) {
	_, intent, err := w.updateCurrentIntent(ctx, key, func(record *Intent) error {
		if record.Status == IntentPending {
			record.Status = IntentFailed
			record.FailureCode = protocol.ErrCodeGrantInactive
		}
		if record.Status == IntentFailed {
			record.Stopped = true
		}
		return nil
	})
	if err != nil && !errors.Is(err, ErrNotFound) {
		return IntentView{}, safeError(err, "stop unsent action")
	}
	return intent.View(), err
}

// updateCurrentIntent follows sealed attempts under the same per-key lock
// that arbitrates sends. It never creates a record at a missing key.
func (w *AgentWallet) updateCurrentIntent(ctx context.Context, key IntentKey, apply func(*Intent) error) (IntentKey, Intent, error) {
	for {
		intent, err := w.cfg.Store.Update(ctx, key, func(record *Intent) error {
			if record.IntentID == "" {
				return ErrNotFound
			}
			if record.Superseded {
				return nil
			}
			w.reopenUnconfirmed(record)
			return apply(record)
		})
		if err != nil || !intent.Superseded {
			return key, intent, err
		}
		key = key.successor()
	}
}

// ReconcileAction registers a receiver-side fence for the current uncertain
// attempt. An optional key must identify this scope or its current attempt.
func (s *ExecutionScope) ReconcileAction(ctx context.Context, action string, requestedKey ...string) (IntentView, error) {
	if err := s.verifyBinding(ctx, false); err != nil {
		return IntentView{}, err
	}
	if len(requestedKey) > 1 {
		return IntentView{}, invalid("at most one intent key can be supplied")
	}
	var attempt string
	if len(requestedKey) == 1 {
		attempt = requestedKey[0]
	}
	return s.wallet.reconcileStoredIntent(ctx, s.intentKey(action), attempt)
}

// ReconcileStoredIntent reuses the exact persisted request and send revision.
// The host must authorize the key. This path cannot sign or send an action
// and can recover after the execution lease has been retired.
func (w *AgentWallet) ReconcileStoredIntent(ctx context.Context, key IntentKey) (IntentView, error) {
	return w.reconcileStoredIntent(ctx, key, "")
}

func (w *AgentWallet) reconcileStoredIntent(ctx context.Context, key IntentKey, requested string) (IntentView, error) {
	base := key.IdempotencyKey
	key, intent, err := w.updateCurrentIntent(ctx, key, func(record *Intent) error {
		if requested != "" && requested != base && requested != record.Request.IdempotencyKey {
			return registry.Reject(protocol.ErrCodeTaskScopeMismatch)
		}
		switch record.Status {
		case IntentOutcomeUnknown:
			if record.CaseID == "" {
				record.CaseID = "urn:grad:reconciliation:" + protocol.NewUUID()
				record.SendRevision++
			}
			return nil
		case IntentCompleted, IntentFailed, IntentReconciled:
			return nil
		default:
			return binding("no uncertain scoped action to reconcile")
		}
	})
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return IntentView{}, binding("no uncertain scoped action to reconcile")
		}
		return IntentView{}, safeError(err, "prepare scoped reconciliation")
	}
	view := intent.View()
	if intent.Status != IntentOutcomeUnknown {
		return view, nil
	}
	challenges := slices.Clone(intent.ChallengeIDs)
	slices.Sort(challenges)
	challenges = slices.Compact(challenges)
	request := protocol.ReconciliationCaseRequest{
		CaseID: intent.CaseID, SendRevision: intent.SendRevision, DeploymentID: w.cfg.DeploymentID,
		Request: intent.Request, RequestHash: intent.RequestHash, ChallengeIDs: challenges,
	}
	registered, err := w.cfg.Gateway.RegisterReconciliationCase(ctx, request)
	if err != nil {
		return view, safeError(err, "register scoped reconciliation")
	}
	if registered == nil || registered.DeploymentID != request.DeploymentID || registered.CaseID != request.CaseID ||
		registered.SendRevision != request.SendRevision || registered.RequestHash != request.RequestHash ||
		registered.Status != "REGISTERED" || registered.Actor != key.Actor || registered.TaskID != key.TaskID ||
		registered.Action != key.Action || registered.IdempotencyKey != key.IdempotencyKey {
		return view, binding("reconciliation acknowledgement does not match this action")
	}
	acknowledged := slices.Clone(registered.ChallengeIDs)
	slices.Sort(acknowledged)
	if !slices.Equal(slices.Compact(acknowledged), challenges) {
		return view, binding("reconciliation acknowledgement does not match this action")
	}
	return view, nil
}

// ApplyReconciliationReceipt is called only from a receiver that has verified
// the resource sender's mTLS identity. It applies the immutable observation
// monotonically and never reopens a finalized action.
func (w *AgentWallet) ApplyReconciliationReceipt(ctx context.Context, receipt protocol.ReconciliationReceipt) (*protocol.ReconciliationReceiptResponse, error) {
	if receipt.DeploymentID != w.cfg.DeploymentID || receipt.Actor == "" || receipt.TaskID == "" ||
		receipt.Action == "" || receipt.IdempotencyKey == "" || receipt.CaseID == "" || receipt.SendRevision < 2 || receipt.CheckNo < 1 ||
		!protocol.IsHexDigest(receipt.RequestHash, false) {
		return nil, binding("invalid receipt binding")
	}
	switch receipt.Outcome {
	case "CREATED":
		if receipt.ResultID == nil || *receipt.ResultID == "" || receipt.CreationDecisionID == nil || *receipt.CreationDecisionID == "" {
			return nil, binding("creation receipt lacks original identifiers")
		}
	case "NOT_CREATED", "UNKNOWN":
		if receipt.ResultID != nil || receipt.CreationDecisionID != nil {
			return nil, binding("negative receipt carries result identifiers")
		}
	default:
		return nil, binding("unrecognized receipt outcome")
	}
	digest, err := protocol.DigestValueJCS(receipt)
	if err != nil {
		return nil, invalid("invalid receipt")
	}
	key := IntentKey{receipt.Actor, receipt.TaskID, receipt.Action, receipt.IdempotencyKey}
	intent, err := w.cfg.Store.Update(ctx, key, func(intent *Intent) error {
		if intent.RequestHash != receipt.RequestHash || intent.CaseID != receipt.CaseID || intent.SendRevision != receipt.SendRevision {
			return binding("receipt differs from the scoped action")
		}
		if recorded, exists := intent.ReceiptDigests[receipt.CheckNo]; exists {
			if recorded != digest {
				return registry.NewError(protocol.ErrCodeIdempotencyConflict, "receipt check is immutable")
			}
			return nil
		}
		if intent.ReceiptDigests == nil {
			intent.ReceiptDigests = make(map[int64]string)
		}
		intent.ReceiptDigests[receipt.CheckNo] = digest
		if intent.Status == IntentReconciled {
			if receipt.Outcome != "UNKNOWN" && (intent.Outcome != receipt.Outcome ||
				(receipt.ResultID != nil && intent.ResultID != *receipt.ResultID) ||
				(receipt.CreationDecisionID != nil && intent.DecisionID != *receipt.CreationDecisionID)) {
				return registry.NewError(protocol.ErrCodeIdempotencyConflict, "receipt disagrees with final outcome")
			}
			return nil
		}
		if intent.Status != IntentOutcomeUnknown {
			return binding("receipt targets an action not awaiting reconciliation")
		}
		if receipt.Outcome != "UNKNOWN" {
			intent.Status, intent.Outcome = IntentReconciled, receipt.Outcome
			intent.HistoricalStatus = receipt.HistoricalStatus
			if receipt.ResultID != nil {
				intent.ResultID = *receipt.ResultID
			}
			if receipt.CreationDecisionID != nil {
				intent.DecisionID = *receipt.CreationDecisionID
			}
		}
		return nil
	})
	if err != nil {
		return nil, safeError(err, "apply scoped reconciliation receipt")
	}
	return &protocol.ReconciliationReceiptResponse{Status: "RECORDED", ClientActionStatus: intent.Status, Receipt: receipt}, nil
}

func unknown() error {
	return registry.NewError(IntentOutcomeUnknown, "action outcome unknown; reconciliation required")
}
