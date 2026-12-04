package domain

import (
	"context"
	"time"

	"grad/procurement/auth"
	"grad/protocol"
	"grad/protocol/registry"
)

// ToolName labels a deterministic procurement operation, shared by the
// transport's tool registry and the business workflow.
type ToolName string

const (
	InspectWalletTool    ToolName = "inspect_wallet"
	DelegateGrantTool    ToolName = "delegate_grant"
	ReplaceGrantTool     ToolName = "replace_grant"
	RequestQuoteTool     ToolName = "request_quote"
	CreateOrderTool      ToolName = "create_order"
	ReconcileOrderTool   ToolName = "reconcile_order"
	ClaimTaskTool        ToolName = "claim_task"
	FinishTaskTool       ToolName = "finish_task"
	ListTasksTool        ToolName = "list_tasks"
	ListEvidenceTool     ToolName = "list_evidence"
	GetAuthorityTool     ToolName = "get_domain_authority"
	GetDecisionTool      ToolName = "get_decision"
	GetRunProgressTool   ToolName = "get_run_progress"
	ProposePurchaseTool  ToolName = "propose_purchase"
	ProposeRunTool       ToolName = "propose_run_action"
	ProposeAuthorityTool ToolName = "propose_domain_authority"
	ProposeAuditTool     ToolName = "propose_reconciliation_audit"
)

// ToolCommand carries a schema-validated operation. The concrete Arguments
// value matches Name and never contains the signing identity.
type ToolCommand struct {
	Name      ToolName
	Arguments any
}

// ToolReply is the business result and its verified relationships for audit.
// TaskID and RunID must be taken from the authorized workflow, not raw input.
type ToolReply struct {
	Output any
	TaskID string
	RunID  string
}

// ActorLease binds an action to the exact lease returned by claim_task.
type ActorLease struct {
	LeaseID string `json:"leaseId" jsonschema:"Opaque lease ID returned by claim_task."`
}

func (lease ActorLease) matches(claim Dispatch) bool {
	return lease.LeaseID != "" && lease.LeaseID == claim.LeaseID
}

type InspectWalletArgs struct {
	ActorLease
	TaskID string `json:"taskId,omitempty" jsonschema:"Optional task ID filter."`
}

type DelegateGrantArgs struct {
	ActorLease
	ParentGrantID    string `json:"parentGrantId,omitempty" jsonschema:"Parent grant held by the actor for the confirmed task."`
	TaskID           string `json:"taskId,omitempty" jsonschema:"Current task ID."`
	SubjectDID       string `json:"subjectDid,omitempty" jsonschema:"Confirmed recipient's DID."`
	MaxAmountMinor   int64  `json:"maxAmountMinor,omitempty" jsonschema:"Amount ceiling in minor currency units."`
	RemainingDepth   int    `json:"remainingDepth,omitempty" jsonschema:"Remaining delegation depth."`
	ExpiresInSeconds int64  `json:"expiresInSeconds,omitempty" jsonschema:"Requested lifetime, bounded by the parent grant."`
}

type ReplaceGrantArgs struct {
	ActorLease
	OldGrantID     string `json:"oldGrantId,omitempty" jsonschema:"Previous child grant to replace."`
	TaskID         string `json:"taskId,omitempty" jsonschema:"Current task ID."`
	NewSubjectDID  string `json:"newSubjectDid,omitempty" jsonschema:"Confirmed replacement recipient's DID."`
	MaxAmountMinor int64  `json:"maxAmountMinor,omitempty" jsonschema:"Amount ceiling in minor currency units."`
	RemainingDepth int    `json:"remainingDepth,omitempty" jsonschema:"Remaining delegation depth."`
}

type RequestQuoteArgs struct {
	ActorLease
	TaskID    string `json:"taskId,omitempty" jsonschema:"Current task ID."`
	GrantID   string `json:"grantId,omitempty" jsonschema:"Current task's leaf grant."`
	ProductID string `json:"productId,omitempty" jsonschema:"Product ID from the confirmed task."`
	Quantity  int64  `json:"quantity,omitempty" jsonschema:"Quantity from the confirmed task."`
}

type CreateOrderArgs struct {
	ActorLease
	TaskID      string `json:"taskId,omitempty" jsonschema:"Current task ID."`
	GrantID     string `json:"grantId,omitempty" jsonschema:"Current task's leaf grant."`
	QuoteID     string `json:"quoteId" jsonschema:"Quote ID obtained for the current task."`
	AmountMinor int64  `json:"amountMinor" jsonschema:"Exact amount returned by the quote in minor currency units."`
}

type ReconcileOrderArgs struct {
	ActorLease
	TaskID         string `json:"taskId,omitempty" jsonschema:"Current task ID."`
	IdempotencyKey string `json:"idempotencyKey,omitempty" jsonschema:"Identifier of the original order intent."`
}

type ClaimTaskArgs struct{}

type TaskAssignment struct {
	TaskID       string `json:"taskId,omitempty"`
	RunID        string `json:"runId,omitempty"`
	LeaseID      string `json:"leaseId,omitempty"`
	Instructions string `json:"instructions,omitempty"`
}

type TaskOutcome string

const (
	TaskCompleted TaskOutcome = "COMPLETED"
	TaskFailed    TaskOutcome = "FAILED"
)

type FinishTaskArgs struct {
	TaskID          string          `json:"taskId" jsonschema:"The claimed task ID."`
	RunID           string          `json:"runId" jsonschema:"The claimed run ID."`
	LeaseID         string          `json:"leaseId" jsonschema:"Opaque lease ID returned by claim_task."`
	Outcome         TaskOutcome     `json:"outcome" jsonschema:"COMPLETED or FAILED. The backend checks durable business state."`
	FailureCategory DispatchFailure `json:"failureCategory,omitempty" jsonschema:"Optional for FAILED: MODEL_ENDED_EARLY, MODEL_REQUEST_FAILED or COMPLETION_UNCERTAIN."`
}

func (args FinishTaskArgs) ValidateOutcome() error {
	if args.Outcome == TaskCompleted && args.FailureCategory == "" {
		return nil
	}
	if args.Outcome == TaskFailed {
		switch args.FailureCategory {
		case "", DispatchModelEndedEarly, DispatchModelRequestFailed, DispatchCompletionUncertain:
			return nil
		}
	}
	return registry.Reject(protocol.ErrCodeInvalidSchema)
}

type ListTasksArgs struct{}

type ListEvidenceArgs struct {
	RunID string `json:"runId" jsonschema:"Authorized procurement run to inspect."`
}

type GetAuthorityArgs struct{}

type GetDecisionArgs struct {
	DecisionID string `json:"decisionId" jsonschema:"Recorded decision ID within the caller's authority."`
}

type GetRunProgressArgs struct {
	RunID string `json:"runId" jsonschema:"Your original procurement run ID."`
}

type ProposePurchaseArgs struct {
	ProductID        string `json:"productId" jsonschema:"Catalog product ID."`
	Quantity         int64  `json:"quantity" jsonschema:"Requested quantity."`
	Mode             string `json:"mode" jsonschema:"RP or BM as requested by the user."`
	MaxAmountMinor   int64  `json:"maxAmountMinor" jsonschema:"Total spending limit in minor currency units (800 yuan is 80000)."`
	ExpiresAt        int64  `json:"expiresAt,omitempty" jsonschema:"Requested deadline in Unix seconds. Supply this or expiresInMinutes."`
	ExpiresInMinutes int64  `json:"expiresInMinutes,omitempty" jsonschema:"Requested lifetime in minutes, up to 1440. Use for relative deadlines instead of expiresAt."`
	Description      string `json:"description" jsonschema:"Short description of the requested purchase."`
}

type ProposeRunArgs struct {
	RunID  string        `json:"runId" jsonschema:"ID of the buyer's existing procurement run."`
	Action OperationKind `json:"action" jsonschema:"SUSPEND, RESUME, REVOKE, REASSIGN or RETRY. RETRY resumes an existing run whose attempts were exhausted."`
}

type ProposeAuthorityArgs struct {
	SubjectDID string `json:"subjectDid,omitempty" jsonschema:"Eligible local service DID to set as purchasing authority."`
	Clear      bool   `json:"clear,omitempty" jsonschema:"Set true only if the user wants to remove the authority. Omit subjectDid when clearing."`
}

type ProposeAuditArgs struct {
	CaseID string `json:"caseId" jsonschema:"ID of the registered reconciliation case to review."`
}

// AssistantToolScopes lists extra tools for browser-bound assistant tokens.
func AssistantToolScopes(role auth.Role) []string {
	switch role {
	case auth.RoleBuyer:
		return []string{string(ProposePurchaseTool), string(ProposeRunTool), string(GetRunProgressTool)}
	case auth.RoleAdmin:
		return []string{string(ProposeAuthorityTool)}
	case auth.RoleAuditor:
		return []string{string(ProposeAuditTool)}
	}
	return nil
}

type proposalToolOperation interface {
	ProposeTool(context.Context, auth.MCPIdentity, ToolCommand) (ToolReply, error)
}

type AuthoritySummary struct {
	DomainID            string   `json:"domainId"`
	ExpectedRevision    uint64   `json:"expectedRevision"`
	PurchasingAuthority *string  `json:"purchasingAuthority"`
	EligibleServiceIDs  []string `json:"eligibleServiceIds"`
}

type authorityReader interface {
	Authority(context.Context) (AuthoritySummary, error)
}

type decisionReader interface {
	Decision(context.Context, auth.Principal, string) (DecisionDetails, error)
}

// ToolTraceOutcome contains only authorized workflow relationships and an outcome.
type ToolTraceOutcome struct {
	TaskID string
	RunID  string
	Code   string
}

// ToolTrace is the redacted audit projection for a run's authorized viewer.
type ToolTrace struct {
	DomainID   string     `json:"domainId"`
	ID         int64      `json:"id"`
	SubjectDID string     `json:"subjectDid"`
	Kind       string     `json:"kind"`
	Tool       string     `json:"tool"`
	TaskID     string     `json:"taskId,omitempty"`
	RunID      string     `json:"runId,omitempty"`
	Code       string     `json:"code"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
}
