package node

import (
	"context"
	"errors"

	"grad/framework/gateway"
	frameworkdb "grad/framework/storage/postgres"
	"grad/procurement/auth"
	"grad/procurement/domain"
	appdb "grad/procurement/storage/postgres"
	"grad/protocol"
	"grad/protocol/registry"
)

func gatewayAuditCaller(p auth.Principal) gateway.CallerIdentity {
	return gateway.CallerIdentity{DID: p.SubjectID, Role: string(p.Role)}
}

func (rt *runtime) ReadReconciliationAudit(ctx context.Context, p auth.Principal, caseID string, checkNo int64) (*protocol.AuditReconciliationResponse, error) {
	if rt.cfg.DomainID != "C" || p.DomainID != "C" || p.Role != auth.RoleAuditor ||
		rt.gateway == nil || !rt.gateway.AuthorizeAudit(gatewayAuditCaller(p)) {
		return nil, registry.Reject(registry.ErrCodeAuditForbidden)
	}
	audit, err := rt.gatewayStore.ReconciliationAudit(ctx, caseID, checkNo)
	return &audit, auditCaseError(err)
}

func auditCaseError(err error) error {
	if errors.Is(err, gateway.ErrNotFound) {
		return registry.NewError("NOT_FOUND", "reconciliation case not found")
	}
	return err
}

type proposedAuditKey struct{}

type proposedAudit struct {
	scope domain.ProposalScope
	claim domain.ProposalClaim
}

func (rt *runtime) auditProposal(ctx context.Context, scope domain.ProposalScope, claim domain.ProposalClaim) (domain.OperationReceipt, error) {
	target := claim.Proposal.Terms.Reconciliation
	ctx = context.WithValue(ctx, proposedAuditKey{}, proposedAudit{scope: scope, claim: claim})
	audit, err := rt.AuditReconciliation(ctx, scope.Principal, target.CaseID)
	if err != nil {
		return domain.OperationReceipt{}, err
	}
	return auditReceipt(*audit), nil
}

func auditReceipt(audit protocol.AuditReconciliationResponse) domain.OperationReceipt {
	receipt := domain.OperationReceipt{Status: audit.Outcome, CaseID: audit.CaseID, CheckNo: audit.CheckNo}
	if audit.ResultID != nil {
		receipt.OrderID = *audit.ResultID
	}
	if audit.CreationDecisionID != nil {
		receipt.DecisionID = *audit.CreationDecisionID
	}
	return receipt
}

// proposalAuditStore saves the confirmed card receipt in the same C transaction
// as the immutable audit. An interrupted reply cannot create a second check
// with the same confirmation. Regular audits retain their original lifecycle.
type proposalAuditStore struct {
	*frameworkdb.GatewayStore
	proposals *appdb.ProposalStore
}

func (s proposalAuditStore) InsertAudit(ctx context.Context, audit protocol.AuditReconciliationResponse) error {
	if proposal, ok := ctx.Value(proposedAuditKey{}).(proposedAudit); ok {
		target := proposal.claim.Proposal.Terms.Reconciliation
		if target.CaseID != audit.CaseID || target.SendRevision != audit.SendRevision {
			return registry.Reject(protocol.ErrCodeStateChanged)
		}
		receipt := auditReceipt(audit)
		if err := s.proposals.FinishProposal(ctx, proposal.scope, proposal.claim, &receipt); err != nil {
			return err
		}
	}
	return s.GatewayStore.InsertAudit(ctx, audit)
}
