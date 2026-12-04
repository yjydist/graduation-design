package node

import (
	"context"
	"slices"
	"strings"
	"time"

	"grad/framework/identity"
	"grad/procurement/auth"
	"grad/procurement/domain"
	"grad/protocol"
	"grad/protocol/registry"
)

// proposalInput carries user-supplied goals. The node resolves their current
// target versions and the delegate from trusted service state.
type proposalInput struct {
	kind      domain.OperationKind
	draft     domain.Draft
	runID     string
	authority *string
	caseID    string
}

// ProposeTool resolves model-supplied goals under the authenticated assistant
// grant. Only the browser confirmation service can apply a proposal.
func (rt *runtime) ProposeTool(ctx context.Context, identity auth.MCPIdentity, command domain.ToolCommand) (domain.ToolReply, error) {
	if identity.Kind != auth.TokenUser || identity.Assistant == nil || identity.DeploymentID != rt.cfg.DeploymentID ||
		!slices.Contains(domain.AssistantToolScopes(identity.Role), string(command.Name)) {
		return domain.ToolReply{}, auth.ErrScopeForbidden
	}
	var input proposalInput
	switch args := command.Arguments.(type) {
	case domain.ProposePurchaseArgs:
		if (args.ExpiresAt == 0) == (args.ExpiresInMinutes == 0) || args.ExpiresInMinutes < 0 || args.ExpiresInMinutes > 1440 {
			return domain.ToolReply{}, registry.Reject(protocol.ErrCodeInvalidSchema)
		}
		mode := args.Mode
		switch mode {
		case "RP":
			mode = registry.ModeResourcePreauth
		case "BM":
			mode = registry.ModeDomainAuthority
		}
		deadline := args.ExpiresAt
		if args.ExpiresInMinutes != 0 {
			deadline = time.Now().Add(time.Duration(args.ExpiresInMinutes) * time.Minute).Unix()
		}
		input = proposalInput{kind: domain.ProposePurchase, draft: domain.Draft{ProductID: args.ProductID,
			Quantity: args.Quantity, Mode: mode, MaxAmountMinor: args.MaxAmountMinor, ExpiresAt: deadline,
			Description: auth.RedactMCPBearers(args.Description)}}
	case domain.ProposeRunArgs:
		switch args.Action {
		case domain.ProposeSuspend, domain.ProposeResume, domain.ProposeRevoke, domain.ProposeReassign, domain.ProposeRetry:
			input = proposalInput{kind: args.Action, runID: args.RunID}
		default:
			return domain.ToolReply{}, registry.Reject(protocol.ErrCodeInvalidSchema)
		}
	case domain.ProposeAuthorityArgs:
		if args.Clear == (args.SubjectDID != "") {
			return domain.ToolReply{}, registry.Reject(protocol.ErrCodeInvalidSchema)
		}
		input = proposalInput{kind: domain.ProposeAuthority}
		if !args.Clear {
			input.authority = &args.SubjectDID
		}
	case domain.ProposeAuditArgs:
		input = proposalInput{kind: domain.ProposeAudit, caseID: args.CaseID}
	default:
		return domain.ToolReply{}, registry.Reject(protocol.ErrCodeInvalidSchema)
	}
	scope := domain.ProposalScope{Principal: identity.Assistant.Principal, Session: identity.Assistant.Session}
	card, err := rt.prepareProposal(ctx, scope, identity.TokenID, input)
	if err != nil {
		return domain.ToolReply{}, err
	}
	reply := domain.ToolReply{Output: card}
	if card.Terms.Run != nil {
		reply.RunID = card.Terms.Run.RunID
	}
	return reply, nil
}

func (rt *runtime) prepareProposal(ctx context.Context, scope domain.ProposalScope, tokenID string, input proposalInput) (domain.OperationProposal, error) {
	p := scope.Principal
	if p.DomainID != rt.cfg.DomainID {
		return domain.OperationProposal{}, registry.Reject(protocol.ErrCodePolicyDenied)
	}
	if err := input.kind.Authorize(p); err != nil {
		return domain.OperationProposal{}, err
	}
	w := rt.workbenchWorkflow()
	terms := domain.ProposalTerms{Kind: input.kind}
	switch input.kind {
	case domain.ProposePurchase:
		draft := input.draft
		draft.DraftID, draft.Version, draft.DelegateDID = "", 0, w.Delegate
		if strings.TrimSpace(draft.Description) == "" {
			return domain.OperationProposal{}, registry.Reject(protocol.ErrCodeInvalidSchema)
		}
		saved, err := w.SaveDraft(ctx, p, draft)
		if err != nil {
			return domain.OperationProposal{}, err
		}
		terms.Draft = &saved
	case domain.ProposeSuspend, domain.ProposeResume, domain.ProposeRevoke, domain.ProposeReassign:
		run, err := w.Run(ctx, p, input.runID)
		if err != nil {
			return domain.OperationProposal{}, err
		}
		if !slices.Contains(run.AllowedActions, strings.ToLower(string(input.kind))) {
			return domain.OperationProposal{}, registry.Reject(protocol.ErrCodeStateChanged)
		}
		terms.Run = &domain.RunProposalTarget{RunID: run.RunID, GrantRevision: run.GrantRevision}
		if input.kind == domain.ProposeReassign {
			source, err := rt.reassignmentSource(ctx, p, run)
			if err != nil {
				return domain.OperationProposal{}, err
			}
			terms.Run.Recipient = seedSubject(rt, "B2")
			terms.Run.PriorGrantID = source.child.ID
			terms.Run.PriorGrantRevision = source.child.Revision
		}
	case domain.ProposeAuthority:
		current, err := rt.Authority(ctx)
		if err != nil {
			return domain.OperationProposal{}, err
		}
		if input.authority != nil && !slices.Contains(current.EligibleServiceIDs, *input.authority) {
			return domain.OperationProposal{}, registry.Reject(protocol.ErrCodeRootAuthorityInvalid)
		}
		terms.Authority = &domain.AuthorityProposalTarget{DomainID: current.DomainID, ExpectedRevision: current.ExpectedRevision,
			PurchasingAuthority: input.authority}
	case domain.ProposeRetry:
		run, err := w.Run(ctx, p, input.runID)
		if err != nil {
			return domain.OperationProposal{}, err
		}
		if run.GrantStatus != registry.Active || run.Status != "WAITING_AGENT" || time.Now().Unix() >= run.Task.ExpiresAt {
			return domain.OperationProposal{}, registry.Reject(protocol.ErrCodeStateChanged)
		}
		target, err := rt.retryCandidate(ctx, run)
		if err != nil {
			return domain.OperationProposal{}, err
		}
		terms.Run = &domain.RunProposalTarget{RunID: run.RunID, GrantRevision: run.GrantRevision, Retry: &target}
	case domain.ProposeAudit:
		if rt.gateway == nil || !rt.gateway.AuthorizeAudit(gatewayAuditCaller(p)) {
			return domain.OperationProposal{}, registry.Reject(registry.ErrCodeAuditForbidden)
		}
		c, err := rt.gatewayStore.Case(ctx, input.caseID)
		if err != nil {
			return domain.OperationProposal{}, auditCaseError(err)
		}
		terms.Reconciliation = &domain.AuditProposalTarget{CaseID: c.CaseID, SendRevision: c.SendRevision}
	default:
		return domain.OperationProposal{}, registry.Reject(protocol.ErrCodeInvalidSchema)
	}
	return rt.proposalService().Prepare(ctx, scope, tokenID, terms)
}

func (rt *runtime) workbenchWorkflow() domain.Workflow {
	return domain.Workflow{
		Repository: rt.workflow, Operations: rt, Deployment: rt.cfg.DeploymentID,
		Domain: rt.cfg.DomainID, Delegate: seedSubject(rt, "A1"),
	}
}

func (rt *runtime) proposalService() domain.ProposalService {
	return domain.ProposalService{Repository: rt.proposals, Apply: rt.applyProposal}
}

func (rt *runtime) editPurchaseProposal(ctx context.Context, scope domain.ProposalScope, ref domain.ProposalRef, draft domain.Draft) (domain.OperationProposal, error) {
	if err := domain.ProposePurchase.Authorize(scope.Principal); err != nil {
		return domain.OperationProposal{}, err
	}
	if strings.TrimSpace(draft.Description) == "" {
		return domain.OperationProposal{}, registry.Reject(protocol.ErrCodeInvalidSchema)
	}
	return rt.proposals.EditPurchaseProposal(ctx, scope, ref, func(ctx context.Context, prior domain.Draft) (domain.Draft, error) {
		draft.DraftID, draft.Version, draft.DelegateDID = prior.DraftID, prior.Version, prior.DelegateDID
		return rt.workbenchWorkflow().SaveDraft(ctx, scope.Principal, draft)
	})
}

// applyProposal reuses the keys and optimistic checks of the original
// operations. A prior admission is recovered before a fresh target check.
func (rt *runtime) applyProposal(ctx context.Context, scope domain.ProposalScope, claim domain.ProposalClaim) (domain.OperationReceipt, error) {
	terms := claim.Proposal.Terms
	p := scope.Principal
	switch terms.Kind {
	case domain.ProposePurchase:
		draft := terms.Draft
		run, err := rt.workbenchWorkflow().Confirm(ctx, p, draft.DraftID, draft.Version)
		return domain.OperationReceipt{Status: run.Status, RunID: run.RunID}, err
	case domain.ProposeSuspend, domain.ProposeResume, domain.ProposeRevoke, domain.ProposeReassign:
		return rt.applyRunProposal(ctx, p, claim)
	case domain.ProposeRetry:
		return rt.retryRun(ctx, p, claim)
	case domain.ProposeAuthority:
		target := terms.Authority
		const method = "SetDomainAuthority"
		id := identity.ManagementOperationID(rt.cfg.DeploymentID, p.Management, method, claim.Key)
		op, err := rt.writes.GetOperation(ctx, id)
		if registry.HasCode(err, registry.ErrCodeOperationUnknown) {
			var did string
			if target.PurchasingAuthority != nil {
				did = *target.PurchasingAuthority
			}
			op, err = rt.SetAuthority(ctx, p, claim.Key, target.ExpectedRevision, did)
		}
		if err != nil {
			return domain.OperationReceipt{}, err
		}
		receipt := domain.OperationReceipt{Status: op.Status, OperationID: op.OperationID, TxID: op.TxID, ValidationCode: op.ValidationCode}
		if op.FailureCode != nil {
			receipt.Code = *op.FailureCode
		}
		return receipt, nil
	case domain.ProposeAudit:
		return rt.auditProposal(ctx, scope, claim)
	default:
		return domain.OperationReceipt{}, registry.Reject(protocol.ErrCodeInvalidSchema)
	}
}

func (rt *runtime) applyRunProposal(ctx context.Context, p auth.Principal, claim domain.ProposalClaim) (domain.OperationReceipt, error) {
	terms := claim.Proposal.Terms
	run, err := rt.workbenchWorkflow().Run(ctx, p, terms.Run.RunID)
	if err != nil {
		return domain.OperationReceipt{}, err
	}
	stale := func() bool {
		return run.GrantRevision != terms.Run.GrantRevision ||
			!slices.Contains(run.AllowedActions, strings.ToLower(string(terms.Kind)))
	}
	if terms.Kind == domain.ProposeReassign {
		prior, found, err := rt.workflow.Reassignment(ctx, run.RunID)
		if err != nil {
			return domain.OperationReceipt{}, err
		}
		if found && prior.RequestKey != claim.Key {
			return domain.OperationReceipt{}, registry.Reject(protocol.ErrCodeIdempotencyConflict)
		}
		if !found && (stale() || terms.Run.Recipient != seedSubject(rt, "B2")) {
			return domain.OperationReceipt{}, registry.Reject(protocol.ErrCodeStateChanged)
		}
		err = rt.approveReassignment(ctx, p, run, claim.Key, terms.Run)
		return domain.OperationReceipt{Status: "ACCEPTED", RunID: run.RunID}, err
	}
	method := map[domain.OperationKind]string{
		domain.ProposeSuspend: "SuspendGrant", domain.ProposeResume: "ResumeGrant", domain.ProposeRevoke: "RevokeGrant",
	}[terms.Kind]
	_, found, err := rt.workflow.GrantControl(ctx, p.SubjectID, run.RunID, claim.Key)
	if err != nil {
		return domain.OperationReceipt{}, err
	}
	if !found && stale() {
		return domain.OperationReceipt{}, registry.Reject(protocol.ErrCodeStateChanged)
	}
	settled, err := rt.Control(ctx, p, run, method, claim.Key)
	if err != nil {
		return domain.OperationReceipt{}, err
	}
	receipt := domain.OperationReceipt{Status: "CONFIRMED", RunID: run.RunID, ValidationCode: new("VALID")}
	for _, step := range slices.Backward(settled.Steps) {
		if step.Stage == method {
			receipt.TxID = step.TxID
			break
		}
	}
	return receipt, nil
}
