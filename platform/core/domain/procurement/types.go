// Package procurement implements the workbench domain logic across domains A, B, and C:
// browser session authentication, purchasing-authority management, grant issuance and
// verified outbox/receipt delivery, procurement draft/run lifecycle coordination, and
// Domain B dispatch execution without inbound HTTP or L4 agent coupling.
package procurement

import (
	"context"
	"time"

	"grad/platform/core/domain/auth"
	"grad/platform/core/domain/dispatch"
	domreg "grad/platform/core/domain/registry"
	"grad/platform/core/domain/wallet"
	"grad/platform/internal/workbenchmodel"
	preg "grad/protocol/registry"
)

type Draft = workbenchmodel.Draft
type Run = workbenchmodel.Run
type ToolTrace = workbenchmodel.ToolTrace
type RunStep = workbenchmodel.RunStep
type DispatchStatusView = workbenchmodel.DispatchStatusView

const (
	StageTask       = "REGISTER_TASK"
	StageRoot       = "DELIVER_G0"
	StageDelegation = "DELIVER_G1"
	StageDispatch   = "EXECUTE"

	RunPending = workbenchmodel.RunPending
	RunFailed  = workbenchmodel.RunFailed
	RunStopped = workbenchmodel.RunStopped
	RunDenied  = workbenchmodel.RunDenied
	RunUnknown = workbenchmodel.RunUnknown
	RunDecided = workbenchmodel.RunDecided

	DefaultAudience   = "https://c.local"
	DefaultSupplierID = workbenchmodel.DefaultSupplierID
	DefaultCurrency   = workbenchmodel.DefaultCurrency

	MaxChatMessageLength      = 4000
	MaxDraftDescriptionLength = workbenchmodel.MaxDraftDescriptionLength
	MaxDraftLifetime          = workbenchmodel.MaxDraftLifetime
	DefaultDraftLifetime      = time.Hour
	DefaultDraftAmountMinor   = 100000

	SetPurchasingAuthorityMethod = "SetPurchasingAuthority"
)

var (
	ErrDraftVersionConflict = preg.NewError("DRAFT_VERSION_CONFLICT", "draft version changed")
	ErrNotFound             = workbenchmodel.ErrNotFound
	ErrUnavailable          = workbenchmodel.ErrUnavailable
)

// PurchasingAuthority describes a domain's current purchasing authority configuration and eligible services.
type PurchasingAuthority struct {
	DomainID            string   `json:"domainId"`
	ExpectedRevision    uint64   `json:"expectedRevision"`
	PurchasingAuthority *string  `json:"purchasingAuthority"`
	EligibleServiceIDs  []string `json:"eligibleServiceIds"`
}

// StageResult reports the outcome of advancing one procurement stage.
type StageResult struct {
	Operation *domreg.OperationView
	GrantID   string
	Status    string
	Code      string
	Traces    []ToolTrace
}

type GrantActor = domreg.GrantActor

type GrantRecipient = domreg.GrantRecipient
type RootGrantRequest = domreg.RootGrantRequest
type GrantDelivery = domreg.GrantDelivery
type RootGrantResponse = domreg.RootGrantResponse
type RootGrantReceipt = domreg.RootGrantReceipt

// DelegateRunInput supplies confirmed parameters to an L4 A1 delegation runner.
type DelegateRunInput struct {
	RunID          string
	TaskID         string
	Mode           string
	ParentGrantID  string
	ChildGrantID   string
	RecipientDID   string
	MaxAmountMinor int64
	OnToolTrace    func(ToolTrace)
}

// AuthorityVerifier validates whether a local principal is active and authorized by the registry.
type AuthorityVerifier interface {
	VerifyPrincipal(ctx context.Context, principal auth.Principal) error
}

// AuthorityReader extends AuthorityVerifier with purchasing-authority queries and eligibility checks.
type AuthorityReader interface {
	AuthorityVerifier
	ReadPurchasingAuthority(ctx context.Context, principal auth.Principal) (PurchasingAuthority, error)
	CheckPurchasingAuthority(ctx context.Context, principal auth.Principal, subject string) error
}

// DraftAdvisor produces a buyer-facing draft proposal from natural language chat input.
type DraftAdvisor interface {
	SuggestDraft(ctx context.Context, message string, previous *Draft) (Draft, string, error)
}

// DelegateRunner executes the L4 A1 agent delegation loop over server-bound wallet operations.
type DelegateRunner interface {
	RunDelegate(ctx context.Context, ops *wallet.BoundOperations, req DelegateRunInput) (ModelRunResult, error)
}

// PeerClient abstracts outbound mTLS inter-domain calls between A, B, and C.
type PeerClient interface {
	RequestRoot(ctx context.Context, req RootGrantRequest) (RootGrantResponse, error)
	AckRootReceipt(ctx context.Context, grantID, digest string) error
	EnsureContext(ctx context.Context, taskID string) error
	SubmitDispatch(ctx context.Context, req DispatchRequest) (DispatchStatusView, error)
	GetDispatch(ctx context.Context, runID string) (DispatchStatusView, error)
	RequestDispatchProbe(ctx context.Context, req ProbeRequest) (ProbeResponse, error)
}

type ModelRunResult = workbenchmodel.ModelRunResult
type DispatchRun = dispatch.DispatchRun
type DispatchRequest = dispatch.DispatchRequest
type ProbeRequest = dispatch.ProbeRequest
type ProbeResponse = dispatch.ProbeResponse

// GrantReader resolves an original grant anchor for procurement control.
type GrantReader func(context.Context, string) (preg.Grant, error)

// ProcurementGrants coordinates issuer and recipient material for an A-domain run.
type ProcurementGrants interface {
	Now() time.Time
	IssueRoot(context.Context, string, string, RootGrantRequest) (*domreg.OperationView, *GrantDelivery, error)
	Receive(context.Context, GrantRecipient, GrantDelivery) (wallet.GrantBundle, string, error)
	MarkReceived(context.Context, GrantDelivery, string) error
	Load(context.Context, GrantRecipient, string) (wallet.GrantBundle, error)
	Published(context.Context, GrantRecipient, string) (*GrantDelivery, error)
	ResumeChild(context.Context, string, string) (*domreg.OperationView, *GrantDelivery, error)
}
