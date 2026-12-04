package domain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"grad/framework/gateway"
	"grad/procurement/auth"
	"grad/protocol"
	"grad/protocol/registry"
)

type Draft struct {
	DraftID        string `json:"draftId,omitempty"`
	Version        int64  `json:"version"`
	ProductID      string `json:"productId"`
	Quantity       int64  `json:"quantity"`
	Mode           string `json:"mode"`
	MaxAmountMinor int64  `json:"maxAmountMinor"`
	ExpiresAt      int64  `json:"expiresAt"`
	DelegateDID    string `json:"delegateDid"`
	Description    string `json:"description"`
}

func (d Draft) Terms() Terms {
	return Terms{SupplierID: SupplierID, ProductID: d.ProductID, Quantity: d.Quantity, Currency: Currency}
}

func (d Draft) TaskSpec() protocol.TaskSpec {
	return protocol.TaskSpec{
		Resources:   []string{OrdersURI, QuotesURI},
		Actions:     []string{OrderCreate, QuoteRead},
		Description: strings.TrimSpace(d.Description),
		Constraints: protocol.Constraints{
			"supplierId": {Operator: "eq", Value: jsonString(SupplierID)},
			"productId":  {Operator: "eq", Value: jsonString(d.ProductID)},
			"currency":   {Operator: "eq", Value: jsonString(Currency)},
			"quantity":   {Operator: "max", Value: json.RawMessage(fmt.Sprint(d.Quantity))},
		},
	}
}

func jsonString(s string) json.RawMessage {
	encoded, _ := json.Marshal(s)
	return encoded
}

func (d Draft) validate(delegate string, now time.Time) error {
	if err := d.Terms().validate(); err != nil {
		return err
	}
	if (d.Mode != registry.ModeResourcePreauth && d.Mode != registry.ModeDomainAuthority) ||
		d.DelegateDID != delegate || delegate == "" || d.MaxAmountMinor <= 0 || d.MaxAmountMinor > protocol.MaxSafeInt ||
		d.ExpiresAt <= now.Add(registry.ClockError).Unix() || d.ExpiresAt > now.Add(24*time.Hour).Unix() ||
		utf8.RuneCountInString(d.Description) > 512 {
		return registry.NewError(protocol.ErrCodeInvalidSchema, "invalid draft terms, mode, delegate, or expiration")
	}
	spec := d.TaskSpec()
	return spec.Validate()
}

type Run struct {
	RunID          string    `json:"runId"`
	TaskID         string    `json:"taskId"`
	DraftID        string    `json:"draftId"`
	Task           Draft     `json:"task"`
	ConfirmedAt    int64     `json:"confirmedAt"`
	Stage          string    `json:"stage"`
	Status         string    `json:"status"`
	GrantStatus    string    `json:"grantStatus,omitempty"`
	GrantRevision  uint64    `json:"grantRevision,omitempty"`
	AllowedActions []string  `json:"allowedActions"`
	Steps          []RunStep `json:"steps"`
}

func (r Run) GrantID(hop string) string {
	return protocol.DigestBytes([]byte(r.TaskID + "/" + hop))
}

type RunStep struct {
	Stage       string `json:"stage"`
	Status      string `json:"status"`
	OperationID string `json:"operationId,omitempty"`
	TxID        string `json:"txId,omitempty"`
	DecisionID  string `json:"decisionId,omitempty"`
	OrderID     string `json:"orderId,omitempty"`
	Code        string `json:"code,omitempty"`
	At          int64  `json:"at"`
}

// Dispatch activity errors distinguish a resumable authorization from one
// that can no longer be used to start new work.
var (
	ErrDispatchDeferred  = errors.New("dispatch authorization temporarily inactive")
	ErrDispatchRetired   = errors.New("dispatch authorization permanently inactive")
	ErrDispatchReconcile = errors.New("dispatch has an order to reconcile")
)

type Dispatch struct {
	Run
	Actor         string           `json:"actor"`
	GrantID       string           `json:"grantId"`
	Phase         string           `json:"phase"`
	Status        string           `json:"status"`
	LeaseUntil    int64            `json:"leaseUntil,omitempty"`
	ReconcileOnly bool             `json:"reconcileOnly,omitempty"`
	TokenID       string           `json:"-"`
	LeaseID       string           `json:"-"`
	Attempts      DispatchAttempts `json:"-"`
}

const DispatchAttemptLimit = 3

type DispatchFailure string

const (
	DispatchReleased            DispatchFailure = "WORKER_RELEASED"
	DispatchLeaseExpired        DispatchFailure = "LEASE_EXPIRED"
	DispatchModelEndedEarly     DispatchFailure = "MODEL_ENDED_EARLY"
	DispatchModelRequestFailed  DispatchFailure = "MODEL_REQUEST_FAILED"
	DispatchCompletionUncertain DispatchFailure = "COMPLETION_UNCERTAIN"
)

// DispatchAttempts tracks retry eligibility independently of business results.
type DispatchAttempts struct {
	Round       int64
	Failures    int
	LastFailure DispatchFailure
	AvailableAt *time.Time
}

func (a DispatchAttempts) Exhausted() bool { return a.Failures >= DispatchAttemptLimit }

// RunFilter matches the buyer's confirmed runs before they are paged.
type RunFilter struct {
	Search, Status, Mode string
	Before               *RunCursor
}

// RunCursor identifies a position in descending confirmation order.
type RunCursor struct {
	ConfirmedAt int64
	RunID       string
}

type RunPage struct {
	Runs []Run
	Next *RunCursor
}

// WorkflowRepository binds every buyer object to its owner and every active
// dispatch to the exact actor token. Claims and completions are compare-and-set.
type WorkflowRepository interface {
	SaveDraft(context.Context, string, Draft) (Draft, error)
	Draft(context.Context, string, string) (Draft, error)
	// Confirm locks the owner's draft and checks its version. It returns an
	// existing run before invoking the constructor for a first confirmation.
	Confirm(ctx context.Context, owner, draftID string, version int64, newRun func(Draft) (Run, error)) (Run, error)
	Run(context.Context, string, string) (Run, error)
	CanReassign(context.Context, string) (bool, error)
	Runs(context.Context, string, RunFilter) (RunPage, error)
	ClaimDispatch(context.Context, string, string, time.Duration) (Dispatch, bool, error)
	DispatchByClaim(context.Context, string, string) (Dispatch, error)
	Dispatches(context.Context, string) ([]Dispatch, error)
	CompleteDispatch(context.Context, Dispatch) error
	FailDispatch(context.Context, Dispatch, DispatchFailure) error
	DeferDispatch(context.Context, Dispatch) error
	RetireDispatch(context.Context, Dispatch) error
}

// Operations verifies current ledger state before each claimed action and
// performs signing, forwarding or execution through the configured framework.
type Operations interface {
	Control(context.Context, auth.Principal, Run, string, string) (Run, error)
	ApproveReassignment(context.Context, auth.Principal, Run, string) error
	Check(context.Context, Dispatch, bool) error
	Invoke(context.Context, Dispatch, ToolCommand) (any, error)
	Completed(context.Context, Dispatch) (bool, error)
	Evidence(context.Context, string) (Evidence, error)
}

type Workflow struct {
	Repository WorkflowRepository
	Operations Operations
	Deployment string
	Domain     string
	Delegate   string
	Now        func() time.Time
}

func (w Workflow) clock() time.Time {
	if w.Now != nil {
		return w.Now().UTC()
	}
	return time.Now().UTC()
}

func (w Workflow) SaveDraft(ctx context.Context, principal auth.Principal, draft Draft) (Draft, error) {
	if principal.DomainID != w.Domain || w.Domain != "A" || principal.Role != auth.RoleBuyer {
		return Draft{}, wrongScope()
	}
	if err := draft.validate(w.Delegate, w.clock()); err != nil {
		return Draft{}, err
	}
	if draft.DraftID == "" && draft.Version == 0 {
		draft.DraftID = protocol.NewUUID()
	}
	return w.Repository.SaveDraft(ctx, principal.SubjectID, draft)
}

func (w Workflow) Draft(ctx context.Context, principal auth.Principal, id string) (Draft, error) {
	if principal.DomainID != w.Domain || principal.Role != auth.RoleBuyer {
		return Draft{}, wrongScope()
	}
	return w.Repository.Draft(ctx, principal.SubjectID, id)
}

func (w Workflow) Confirm(ctx context.Context, principal auth.Principal, id string, version int64) (Run, error) {
	if principal.DomainID != w.Domain || principal.Role != auth.RoleBuyer {
		return Run{}, wrongScope()
	}
	return w.Repository.Confirm(ctx, principal.SubjectID, id, version, func(draft Draft) (Run, error) {
		now := w.clock()
		if err := draft.validate(w.Delegate, now); err != nil {
			return Run{}, err
		}
		return Run{
			RunID: protocol.NewUUID(), TaskID: protocol.DigestBytes([]byte(w.Deployment + "/" + principal.SubjectID + "/" + id)),
			DraftID: id, Task: draft, ConfirmedAt: now.Unix(), Stage: "REGISTER_TASK", Status: "PENDING",
			Steps: []RunStep{{Stage: "CONFIRMED", Status: "CONFIRMED", At: now.Unix()}}, AllowedActions: []string{},
		}, nil
	})
}

func (w Workflow) Run(ctx context.Context, principal auth.Principal, id string) (Run, error) {
	if principal.DomainID != w.Domain || principal.Role != auth.RoleBuyer {
		return Run{}, wrongScope()
	}
	run, err := w.Repository.Run(ctx, principal.SubjectID, id)
	if err == nil && run.GrantStatus == registry.Active && run.Status == "WAITING_AGENT" {
		var eligible bool
		eligible, err = w.Repository.CanReassign(ctx, run.RunID)
		if eligible {
			run.AllowedActions = append(run.AllowedActions, "reassign")
		}
	}
	return run, err
}

func (w Workflow) Dispatches(ctx context.Context, principal auth.Principal) ([]Dispatch, error) {
	if principal.DomainID != w.Domain || w.Domain != "B" || principal.Role != auth.RoleAdmin {
		return nil, wrongScope()
	}
	return w.Repository.Dispatches(ctx, "")
}

func (w Workflow) Control(ctx context.Context, principal auth.Principal, id, method, key string) (Run, error) {
	run, err := w.Run(ctx, principal, id)
	if err != nil {
		return Run{}, err
	}
	switch method {
	case "SuspendGrant", "ResumeGrant", "RevokeGrant":
		return w.Operations.Control(ctx, principal, run, method, key)
	default:
		return Run{}, registry.NewError(protocol.ErrCodeInvalidSchema, "invalid run control")
	}
}

type Evidence struct {
	Identity    []IdentityEvidence       `json:"identity"`
	Disclosures []DisclosureEvidence     `json:"disclosures"`
	Delegations []DelegationEvidence     `json:"delegations"`
	Purchase    PurchaseEvidence         `json:"purchase"`
	Decisions   []gateway.DecisionRecord `json:"decisions"`
}

// DecisionDetails combines a public decision record with its historical trust facts.
type DecisionDetails struct {
	gateway.DecisionRecord
	Trust DecisionTrust `json:"trust"`
}

// DecisionTrust describes public facts at the decision's original checkpoint.
type DecisionTrust struct {
	DomainID            string `json:"domainId,omitempty"`
	RootDID             string `json:"rootDid,omitempty"`
	RootKeyVersion      uint64 `json:"rootKeyVersion,omitempty"`
	DomainRevision      uint64 `json:"domainRevision,omitempty"`
	CertificationID     string `json:"certificationId,omitempty"`
	CertificationDigest string `json:"certificationDigest,omitempty"`
	IdentityIssuer      string `json:"identityIssuer,omitempty"`
	EffectiveDeadline   int64  `json:"effectiveDeadline,omitempty"`
}

type IdentityEvidence struct {
	SubjectID           string `json:"subjectId"`
	DomainID            string `json:"domainId"`
	Kind                string `json:"kind"`
	Status              string `json:"status,omitempty"`
	KeyVersion          uint64 `json:"keyVersion,omitempty"`
	IssuerDID           string `json:"issuerDid,omitempty"`
	CertificationID     string `json:"certificationId,omitempty"`
	CertificationDigest string `json:"certificationDigest,omitempty"`
	DecisionID          string `json:"decisionId,omitempty"`
}

type DisclosureEvidence struct {
	SubjectID         string `json:"subjectId"`
	DomainID          string `json:"domainId"`
	Role              string `json:"role"`
	IssuerDID         string `json:"issuerDid,omitempty"`
	CredentialID      string `json:"credentialId,omitempty"`
	SubjectKeyVersion uint64 `json:"subjectKeyVersion,omitempty"`
	IssuerKeyVersion  uint64 `json:"issuerKeyVersion,omitempty"`
	Status            string `json:"status,omitempty"`
	DecisionID        string `json:"decisionId,omitempty"`
}

type DelegationEvidence struct {
	GrantID        string `json:"grantId"`
	ParentID       string `json:"parentId,omitempty"`
	RootID         string `json:"rootId,omitempty"`
	Issuer         string `json:"issuer"`
	Grantee        string `json:"grantee"`
	Mode           string `json:"mode"`
	Status         string `json:"status"`
	Revision       uint64 `json:"revision,omitempty"`
	RemainingDepth *uint8 `json:"remainingDepth,omitempty"`
	NBF            int64  `json:"nbf,omitempty"`
	EXP            int64  `json:"exp,omitempty"`
	MaxAmountMinor *int64 `json:"maxAmountMinor,omitempty"`
	DecisionID     string `json:"decisionId,omitempty"`
}

type PurchaseEvidence struct {
	TaskID    string  `json:"taskId"`
	ProductID string  `json:"productId"`
	Quantity  int64   `json:"quantity"`
	Quotes    []Quote `json:"quotes"`
	Orders    []Order `json:"orders"`
}

func (w Workflow) Evidence(ctx context.Context, principal auth.Principal, id string) (Evidence, error) {
	run, err := w.Run(ctx, principal, id)
	if err != nil {
		return Evidence{}, err
	}
	evidence, err := w.Operations.Evidence(ctx, run.TaskID)
	evidence.Purchase.TaskID = run.TaskID
	evidence.Purchase.ProductID = run.Task.ProductID
	evidence.Purchase.Quantity = run.Task.Quantity
	return evidence, err
}

func (w Workflow) InvokeTool(ctx context.Context, principal auth.MCPIdentity, command ToolCommand) (ToolReply, error) {
	if principal.DeploymentID != w.Deployment || principal.DomainID != w.Domain || principal.TokenID == "" {
		return ToolReply{}, wrongScope()
	}
	if principal.Kind == auth.TokenUser {
		browser := auth.Principal{DomainID: w.Domain, SubjectID: principal.SubjectDID, Role: principal.Role}
		switch command.Name {
		case ListTasksTool:
			if browser.Role == auth.RoleAdmin && w.Domain == "B" {
				items, err := w.Dispatches(ctx, browser)
				return ToolReply{Output: items}, err
			}
			if browser.Role != auth.RoleBuyer || w.Domain != "A" {
				return ToolReply{}, wrongScope()
			}
			page, err := w.Repository.Runs(ctx, browser.SubjectID, RunFilter{})
			return ToolReply{Output: page.Runs}, err
		case ListEvidenceTool:
			input := command.Arguments.(ListEvidenceArgs)
			evidence, err := w.Evidence(ctx, browser, input.RunID)
			reply := ToolReply{Output: evidence}
			if err == nil {
				reply.RunID, reply.TaskID = input.RunID, evidence.Purchase.TaskID
			}
			return reply, err
		case GetAuthorityTool:
			if browser.Role != auth.RoleAdmin {
				return ToolReply{}, wrongScope()
			}
			reader, ok := w.Operations.(authorityReader)
			if !ok {
				return ToolReply{}, registry.Reject(registry.ErrCodeStateUnavailable)
			}
			view, err := reader.Authority(ctx)
			return ToolReply{Output: view}, err
		case GetDecisionTool:
			if !(browser.Role == auth.RoleAuditor && w.Domain == "C") && !(browser.Role == auth.RoleBuyer && w.Domain == "A") {
				return ToolReply{}, wrongScope()
			}
			reader, ok := w.Operations.(decisionReader)
			if !ok {
				return ToolReply{}, registry.Reject(registry.ErrCodeStateUnavailable)
			}
			view, err := reader.Decision(ctx, browser, command.Arguments.(GetDecisionArgs).DecisionID)
			return ToolReply{Output: view.DecisionRecord, TaskID: view.TaskID}, err
		case GetRunProgressTool:
			if principal.Assistant == nil {
				return ToolReply{}, wrongScope()
			}
			progress, err := w.Progress(ctx, browser, command.Arguments.(GetRunProgressArgs).RunID)
			return ToolReply{Output: progress, RunID: progress.RunID}, err
		case ProposePurchaseTool, ProposeRunTool, ProposeAuthorityTool, ProposeAuditTool:
			operations, ok := w.Operations.(proposalToolOperation)
			if !ok || principal.Assistant == nil || !slices.Contains(AssistantToolScopes(browser.Role), string(command.Name)) {
				return ToolReply{}, wrongScope()
			}
			return operations.ProposeTool(ctx, principal, command)
		default:
			return ToolReply{}, wrongScope()
		}
	}
	if principal.Kind != auth.TokenActor || w.Operations == nil {
		return ToolReply{}, wrongScope()
	}
	if command.Name == ClaimTaskTool {
		return w.claimTask(ctx, principal)
	}
	claim, err := w.Repository.DispatchByClaim(ctx, principal.SubjectDID, principal.TokenID)
	if err != nil {
		return ToolReply{}, err
	}
	if command.Name == FinishTaskTool {
		args := command.Arguments.(FinishTaskArgs)
		if err := args.ValidateOutcome(); err != nil {
			return ToolReply{}, err
		}
		if args.TaskID != claim.TaskID || args.RunID != claim.RunID || args.LeaseID != claim.LeaseID {
			return ToolReply{}, wrongScope()
		}
		reply := ToolReply{TaskID: claim.TaskID, RunID: claim.RunID}
		if args.Outcome == TaskCompleted {
			confirmed, err := w.Operations.Completed(ctx, claim)
			if err != nil {
				return reply, err
			}
			if !confirmed {
				return reply, registry.NewError(protocol.ErrCodeStateChanged, "task outcome is not confirmed")
			}
			err = w.Repository.CompleteDispatch(ctx, claim)
		} else {
			failure := args.FailureCategory
			if failure == "" {
				failure = DispatchReleased
			}
			err = w.Repository.FailDispatch(ctx, claim, failure)
		}
		reply.Output = map[string]bool{"acknowledged": true}
		return reply, err
	}
	lease, ok := command.Arguments.(interface{ matches(Dispatch) bool })
	if !ok || !lease.matches(claim) {
		return ToolReply{}, wrongScope()
	}
	reply := ToolReply{TaskID: claim.TaskID, RunID: claim.RunID}
	if !commandAllowed(claim, command) || !commandMatches(claim, command) {
		return reply, wrongScope()
	}
	if err := w.Operations.Check(ctx, claim, !claim.ReconcileOnly && command.Name != ReconcileOrderTool); err != nil {
		return reply, err
	}
	reply.Output, err = w.Operations.Invoke(ctx, claim, command)
	return reply, err
}

// claimTask passes over retired and deferred work while bounding the number
// of authorization checks charged to a single MCP request.
func (w Workflow) claimTask(ctx context.Context, principal auth.MCPIdentity) (ToolReply, error) {
	for range 16 {
		claim, found, err := w.Repository.ClaimDispatch(ctx, principal.SubjectDID, principal.TokenID, 2*time.Minute)
		if err != nil || !found {
			return ToolReply{Output: TaskAssignment{}}, err
		}
		cleanup := context.WithoutCancel(ctx)
		if claim.Attempts.Failures > 0 && !claim.ReconcileOnly {
			finished, err := w.Operations.Completed(ctx, claim)
			if err != nil {
				return ToolReply{}, errors.Join(err, w.Repository.DeferDispatch(cleanup, claim))
			}
			if finished {
				if err := w.Repository.CompleteDispatch(cleanup, claim); err != nil {
					return ToolReply{}, err
				}
				continue
			}
		}
		err = w.Operations.Check(ctx, claim, !claim.ReconcileOnly)
		switch {
		case errors.Is(err, ErrDispatchRetired):
			if err := w.Repository.RetireDispatch(cleanup, claim); err != nil {
				return ToolReply{}, err
			}
			claim.ReconcileOnly = true
		case errors.Is(err, ErrDispatchReconcile):
			// B's recovery process checks the original intent without an actor lease.
			if err := w.Repository.DeferDispatch(cleanup, claim); err != nil {
				return ToolReply{}, err
			}
			continue
		case errors.Is(err, ErrDispatchDeferred):
			if err := w.Repository.DeferDispatch(cleanup, claim); err != nil {
				return ToolReply{}, err
			}
			continue
		case err != nil:
			return ToolReply{}, errors.Join(err, w.Repository.DeferDispatch(cleanup, claim))
		}
		if claim.ReconcileOnly {
			finished, err := w.Operations.Completed(ctx, claim)
			if err != nil {
				return ToolReply{}, errors.Join(err, w.Repository.DeferDispatch(cleanup, claim))
			}
			if finished {
				if err := w.Repository.CompleteDispatch(cleanup, claim); err != nil {
					return ToolReply{}, err
				}
				continue
			}
		}
		return ToolReply{TaskID: claim.TaskID, RunID: claim.RunID, Output: TaskAssignment{
			TaskID: claim.TaskID, RunID: claim.RunID, LeaseID: claim.LeaseID, Instructions: assignmentInstructions(claim),
		}}, nil
	}
	return ToolReply{Output: TaskAssignment{}}, nil
}

func assignmentInstructions(claim Dispatch) string {
	if claim.ReconcileOnly {
		return "Use reconcile_order to resolve the existing order intent. Do not start a new order or quote."
	}
	if claim.Phase == "REASSIGN" {
		return "The buyer approved replacement of this task's former B1 grant by B2. Call replace_grant with {} to use the exact recorded approval."
	}
	if claim.Phase == "DELEGATE" {
		return fmt.Sprintf("Inspect task %s then delegate held grant %s to the approved execution recipient.", claim.TaskID, claim.GrantID)
	}
	return fmt.Sprintf("Execute task %s using grant %s. Request a quote for %d unit(s) of %s, then use its exact total. If the quote response is uncertain, call request_quote again. If the order outcome is uncertain, call reconcile_order with the same task until its receipt arrives.", claim.TaskID, claim.GrantID, claim.Task.Quantity, claim.Task.ProductID)
}

func commandAllowed(claim Dispatch, command ToolCommand) bool {
	if claim.ReconcileOnly {
		return command.Name == ReconcileOrderTool
	}
	if command.Name == InspectWalletTool {
		return true
	}
	switch claim.Phase {
	case "DELEGATE":
		return command.Name == DelegateGrantTool
	case "REASSIGN":
		return command.Name == ReplaceGrantTool
	case "EXECUTE":
		return command.Name == RequestQuoteTool || command.Name == CreateOrderTool || command.Name == ReconcileOrderTool
	default:
		return false
	}
}

func commandMatches(claim Dispatch, command ToolCommand) bool {
	var task string
	var grant string
	switch args := command.Arguments.(type) {
	case InspectWalletArgs:
		task = args.TaskID
	case DelegateGrantArgs:
		task, grant = args.TaskID, args.ParentGrantID
	case ReplaceGrantArgs:
		task = args.TaskID
	case RequestQuoteArgs:
		task, grant = args.TaskID, args.GrantID
		if (args.ProductID != "" && args.ProductID != claim.Task.ProductID) || (args.Quantity != 0 && args.Quantity != claim.Task.Quantity) {
			return false
		}
	case CreateOrderArgs:
		task, grant = args.TaskID, args.GrantID
	case ReconcileOrderArgs:
		task = args.TaskID
	default:
		return false
	}
	return (task == "" || task == claim.TaskID) && (grant == "" || grant == claim.GrantID)
}

func wrongScope() error {
	return registry.NewError(protocol.ErrCodePolicyDenied, "operation is outside the current procurement scope")
}
