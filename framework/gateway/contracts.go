// Package gateway authorizes and records authenticated cross-domain actions.
package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"grad/framework/delegation"
	"grad/framework/ledger"
	"grad/framework/policy"
	"grad/protocol"
	"grad/protocol/registry"
)

const (
	ChallengeTTLSeconds = int64(30)
	DecisionAllow       = "ALLOW"
	DecisionDeny        = "DENY"
)

var ErrNotFound = errors.New("gateway record not found")

// ActionHandler prepares policy facts and business work. Preliminary preparation
// uses unlocked reads. Final preparation may lock application rows through ctx.
// Prepare cannot perform external I/O or write application changes. Execute is
// called at most once for a key, after final authorization in the transaction.
type ActionHandler interface {
	Prepare(context.Context, ActionRequest) (PreparedAction, error)
}

// ActionHandlerFunc adapts a function to the ActionHandler contract.
type ActionHandlerFunc func(context.Context, ActionRequest) (PreparedAction, error)

func (f ActionHandlerFunc) Prepare(ctx context.Context, req ActionRequest) (PreparedAction, error) {
	return f(ctx, req)
}

// ActionRegistration binds one resource/action pair. A handler projects signed
// constraint names into trusted Facts. ExemptConstraints identifies constraints
// that apply only to other actions. ResultExpiryCode classifies replay of an
// expired idempotent result.
type ActionRegistration struct {
	Resource, Action  string
	Handler           ActionHandler
	ExemptConstraints []string
	ConstraintErrors  map[string]string
	ResultExpiryCode  string
}

type ActionRequest struct {
	Request      protocol.AccessRequest
	TaskDeadline int64
	Preliminary  bool
}

type PreparedAction struct {
	Facts        map[string]json.RawMessage
	Deadline     int64
	DeadlineCode string
	Execute      func(context.Context, ActionExecution) (ActionResult, error)
}

type ActionExecution struct {
	DecisionID string
	DecisionAt int64
}

type ActionResult struct {
	ID         string          `json:"id"`
	Payload    json.RawMessage `json:"payload"`
	ValidUntil int64           `json:"validUntil,omitempty"`
}

// Policy is the verified policy for this deployment and resource service.
type Policy interface {
	Digest() string
	ValidateBinding(deploymentID, serviceDID string, root registry.RootRecord) error
	Deadline() int64
	Evaluate(context.Context, policy.Input) (policy.Decision, error)
}

type CallerIdentity struct {
	DID, Role string
}

type Config struct {
	DeploymentID, Audience, ServiceDID, ServiceRole string
	Store                                           Store
	State                                           ledger.StateSource
	DIDs                                            protocol.DIDResolver
	Operators                                       *protocol.OperatorRegistry
	Modes                                           *delegation.AuthModeRegistry
	SignatureCache                                  *protocol.SignatureCache
	Policy                                          Policy
	PolicyArchive                                   map[string]Policy
	Actions                                         []ActionRegistration
	Auditors                                        []CallerIdentity
	ContextUpdaters                                 []CallerIdentity
	AuthorizeRecovery                               func(CallerIdentity, string) bool
	Now                                             func() time.Time
	ObserveDecision                                 func(DecisionRecord)
}

// ContextUpdateRequest advances trusted risk observations by one version.
type ContextUpdateRequest struct {
	ExpectedContextVersion int64  `json:"expectedContextVersion"`
	SourceID               string `json:"sourceId"`
	ObservedAt             int64  `json:"observedAt"`
	RiskLevel              string `json:"riskLevel"`
	AccessDeadline         int64  `json:"accessDeadline"`
}

type TrustedContext struct {
	TaskID         string `json:"taskId"`
	ContextVersion int64  `json:"contextVersion"`
	SourceID       string `json:"sourceId"`
	ObservedAt     int64  `json:"observedAt"`
	RiskLevel      string `json:"riskLevel"`
	AccessDeadline int64  `json:"accessDeadline"`
}

type Challenge struct {
	protocol.ChallengeContext
	Actor, TaskID, RequestHash string
	ConsumedAt                 *int64
	DecisionID                 *string
}

type ChallengeKey struct {
	Actor, TaskID, RequestHash string
}

type ActionKey struct {
	Actor, TaskID, Action, IdempotencyKey string
}

type BusinessKey struct {
	ActionKey
	RequestHash string
	DecisionID  string
	Result      ActionResult
}

type DecisionRecord struct {
	DecisionID        string                      `json:"decisionId"`
	RequestID         string                      `json:"requestId"`
	ChallengeID       string                      `json:"challengeId"`
	TaskID            string                      `json:"taskId"`
	Actor             string                      `json:"actor"`
	Action            string                      `json:"action"`
	Resource          string                      `json:"resource"`
	IdempotencyKey    string                      `json:"idempotencyKey"`
	RequestHash       string                      `json:"requestHash"`
	Outcome           string                      `json:"outcome"`
	Code              string                      `json:"code"`
	ResultID          string                      `json:"resultId,omitempty"`
	PolicyDigest      string                      `json:"policyDigest"`
	GrantPath         []string                    `json:"grantPath"`
	PrincipalDomain   string                      `json:"principalDomain"`
	Context           TrustedContext              `json:"context"`
	StateSource       string                      `json:"stateSource"`
	Fabric            *ledger.FabricCheckpoint    `json:"fabric,omitempty"`
	Centralized       *ledger.CentralSnapshotMeta `json:"centralized,omitempty"`
	DecisionAt        time.Time                   `json:"decisionAt"`
	EffectiveDeadline int64                       `json:"effectiveDeadline,omitempty"`
}

// DecisionEvidence is internal historical replay material. It is omitted from
// observation responses because the package contains disclosures and proofs.
type DecisionEvidence struct {
	Package      protocol.AccessEvidencePackage
	Challenge    protocol.ChallengeContext
	DIDDocuments map[string]json.RawMessage
	Facts        map[string]json.RawMessage
	Deadline     int64
	DeadlineCode string
}

type ReceiptKey struct {
	CaseID  string
	CheckNo int64
}

type ReceiptClaim struct {
	Receipt   protocol.ReconciliationReceipt
	Token     string
	Delivered bool
}

// Store owns one deployment's data. Write binds a READ COMMITTED transaction to
// ctx for all callback calls, including application and ledger adapter calls.
// LockActiveChallenges takes existing challenge row locks in ascending ID order.
type Store interface {
	Ping(context.Context) error
	Write(context.Context, func(context.Context) error) error
	Clock(context.Context) (time.Time, error)
	InsertChallenge(context.Context, Challenge) error
	Challenge(context.Context, string, bool) (Challenge, error)
	LockActiveChallenges(context.Context, ChallengeKey) ([]Challenge, error)
	ConsumeChallenge(context.Context, string, string, int64) error
	LockActionKey(context.Context, ActionKey) error
	BusinessKey(context.Context, ActionKey) (BusinessKey, error)
	BeginBusinessKey(context.Context, ActionKey, string) error
	DiscardBusinessKey(context.Context, ActionKey) error
	CompleteBusinessKey(context.Context, BusinessKey) error
	AdvanceContext(context.Context, TrustedContext) (bool, error)
	Context(context.Context, string, bool) (TrustedContext, error)
	RecordPrecheck(context.Context, PrecheckObservation) error
	PrecheckObservations(context.Context, string) ([]PrecheckObservation, error)
	InsertDecision(context.Context, DecisionRecord, *DecisionEvidence) error
	Decision(context.Context, string) (DecisionRecord, error)
	DecisionEvidence(context.Context, string) (DecisionEvidence, error)
	DecisionRecords(context.Context, string, string) ([]DecisionRecord, error)
	Case(context.Context, string) (protocol.ReconciliationCaseRequest, error)
	CaseForAction(context.Context, ActionKey) (protocol.ReconciliationCaseRequest, error)
	InsertCase(context.Context, protocol.ReconciliationCaseRequest) error
	InsertAudit(context.Context, protocol.AuditReconciliationResponse) error
	NextAuditCheck(context.Context, string) (int64, error)
	PendingReceipts(context.Context) ([]ReceiptKey, error)
	ClaimReceipt(context.Context, ReceiptKey, time.Duration) (ReceiptClaim, error)
	FinishReceipt(context.Context, ReceiptKey, string, bool) (bool, error)
}
