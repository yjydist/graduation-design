package domain

import (
	"context"
	"strings"
	"time"

	"grad/procurement/auth"
	"grad/protocol"
	"grad/protocol/registry"
)

type OperationKind string

const (
	ProposePurchase  OperationKind = "PURCHASE"
	ProposeSuspend   OperationKind = "SUSPEND"
	ProposeResume    OperationKind = "RESUME"
	ProposeRevoke    OperationKind = "REVOKE"
	ProposeReassign  OperationKind = "REASSIGN"
	ProposeRetry     OperationKind = "RETRY"
	ProposeAuthority OperationKind = "SET_AUTHORITY"
	ProposeAudit     OperationKind = "AUDIT_RECONCILIATION"

	proposalLifetime    = 15 * time.Minute
	confirmationTimeout = 40 * time.Second
	confirmationLease   = confirmationTimeout + 5*time.Second
)

var (
	ErrProposalExpired = registry.NewError("PROPOSAL_EXPIRED", "operation proposal has expired")
	ErrProposalVersion = registry.NewError("PROPOSAL_VERSION_CONFLICT", "operation proposal has changed")
)

// ProposalTerms is the saved request shown to the user. Exactly one target
// matching Kind is required, including the version of the object inspected.
type ProposalTerms struct {
	Kind           OperationKind            `json:"kind"`
	Draft          *Draft                   `json:"draft,omitempty"`
	Run            *RunProposalTarget       `json:"run,omitempty"`
	Authority      *AuthorityProposalTarget `json:"authority,omitempty"`
	Reconciliation *AuditProposalTarget     `json:"reconciliation,omitempty"`
}

type RunProposalTarget struct {
	RunID              string               `json:"runId"`
	GrantRevision      uint64               `json:"grantRevision"`
	Retry              *DispatchRetryTarget `json:"retry,omitempty"`
	Recipient          string               `json:"recipient,omitempty"`
	PriorGrantID       string               `json:"priorGrantId,omitempty"`
	PriorGrantRevision uint64               `json:"priorGrantRevision,omitempty"`
}

type AuthorityProposalTarget struct {
	DomainID            string  `json:"domainId"`
	ExpectedRevision    uint64  `json:"expectedRevision"`
	PurchasingAuthority *string `json:"purchasingAuthority"`
}

type AuditProposalTarget struct {
	CaseID       string `json:"caseId"`
	SendRevision int64  `json:"sendRevision"`
}

func (terms ProposalTerms) validate(p auth.Principal) error {
	targets := 0
	for _, present := range []bool{terms.Draft != nil, terms.Run != nil, terms.Authority != nil, terms.Reconciliation != nil} {
		if present {
			targets++
		}
	}
	if targets != 1 {
		return registry.Reject(protocol.ErrCodeInvalidSchema)
	}
	var valid bool
	switch terms.Kind {
	case ProposePurchase:
		valid = terms.Draft != nil && validProposalID(terms.Draft.DraftID) && terms.Draft.Version > 0
	case ProposeSuspend, ProposeResume, ProposeRevoke, ProposeReassign:
		valid = terms.Run != nil && validProposalID(terms.Run.RunID) && terms.Run.GrantRevision > 0 && terms.Run.Retry == nil
	case ProposeRetry:
		valid = terms.Run != nil && validProposalID(terms.Run.RunID) && terms.Run.GrantRevision > 0 &&
			terms.Run.Retry != nil && terms.Run.Retry.RunID == terms.Run.RunID && terms.Run.Retry.Round > 0
	case ProposeAuthority:
		valid = terms.Authority != nil && terms.Authority.DomainID == p.DomainID && terms.Authority.ExpectedRevision > 0
	case ProposeAudit:
		valid = terms.Reconciliation != nil && validProposalID(terms.Reconciliation.CaseID) && terms.Reconciliation.SendRevision > 0
	}
	if !valid {
		return registry.Reject(protocol.ErrCodeInvalidSchema)
	}
	return terms.Kind.Authorize(p)
}

// Authorize checks the role before a proposal handler reads target details.
func (kind OperationKind) Authorize(p auth.Principal) error {
	switch kind {
	case ProposePurchase, ProposeSuspend, ProposeResume, ProposeRevoke, ProposeReassign, ProposeRetry:
		if p.DomainID == "A" && p.Role == auth.RoleBuyer {
			return nil
		}
	case ProposeAuthority:
		if p.Role == auth.RoleAdmin {
			return nil
		}
	case ProposeAudit:
		if p.DomainID == "C" && p.Role == auth.RoleAuditor {
			return nil
		}
	}
	return wrongScope()
}

func validProposalID(id string) bool {
	return id != "" && len(id) <= 128 && strings.TrimSpace(id) == id
}

type OperationProposal struct {
	ID        string        `json:"proposalId"`
	Version   int64         `json:"version"`
	Terms     ProposalTerms `json:"terms"`
	ExpiresAt time.Time     `json:"expiresAt"`
}

// PresentedProposal lets a current session recover cards and confirmation
// receipts after the workbench navigation or HTTP response was interrupted.
type PresentedProposal struct {
	OperationProposal
	Receipt *OperationReceipt `json:"receipt,omitempty"`
}

// ProposalScope is derived from trusted authentication. No bearer or browser
// credential becomes part of persisted proposal terms or the public card.
type ProposalScope struct {
	Principal auth.Principal
	Session   auth.SessionBinding
}

type ProposalRef struct {
	ID      string `json:"proposalId"`
	Version int64  `json:"version"`
}

// OperationReceipt contains only the public outcome and evidence identifiers
// needed to follow the original request.
type OperationReceipt struct {
	Status         string  `json:"status"`
	Code           string  `json:"code,omitempty"`
	RunID          string  `json:"runId,omitempty"`
	OperationID    string  `json:"operationId,omitempty"`
	TxID           string  `json:"txId,omitempty"`
	ValidationCode *string `json:"validationCode,omitempty"`
	CaseID         string  `json:"caseId,omitempty"`
	CheckNo        int64   `json:"checkNo,omitempty"`
	OrderID        string  `json:"orderId,omitempty"`
	DecisionID     string  `json:"decisionId,omitempty"`
}

// ProposalClaim retains the original business key across retries and process
// restarts. Only the current lease can publish a receipt or release the claim.
type ProposalClaim struct {
	Proposal OperationProposal
	Key      string
	LeaseID  string
	Receipt  *OperationReceipt
}

// ProposalRepository admits a confirmed version before the associated business
// call. Claim returns an empty lease while a concurrent caller is executing.
// An admitted proposal is recoverable after expiry with its original key.
type ProposalRepository interface {
	CreateProposal(context.Context, ProposalScope, string, ProposalTerms, time.Duration) (OperationProposal, error)
	ClaimProposal(context.Context, ProposalScope, ProposalRef, time.Duration) (ProposalClaim, error)
	FinishProposal(context.Context, ProposalScope, ProposalClaim, *OperationReceipt) error
}

// ProposalService stores trusted proposal terms and confirms them via an
// idempotent business operation. Apply must recover by the supplied key before
// admitting work against the saved target version. A receipt settles the card;
// an error leaves the admitted operation available for recovery.
type ProposalService struct {
	Repository ProposalRepository
	Apply      func(context.Context, ProposalScope, ProposalClaim) (OperationReceipt, error)
}

func (s ProposalService) Prepare(ctx context.Context, scope ProposalScope, requestTokenID string, terms ProposalTerms) (OperationProposal, error) {
	if scope.Session == (auth.SessionBinding{}) || requestTokenID == "" {
		return OperationProposal{}, auth.ErrSessionRequired
	}
	if err := terms.validate(scope.Principal); err != nil {
		return OperationProposal{}, err
	}
	return s.Repository.CreateProposal(ctx, scope, requestTokenID, terms, proposalLifetime)
}

func (s ProposalService) Confirm(ctx context.Context, scope ProposalScope, ref ProposalRef) (OperationReceipt, error) {
	if scope.Session == (auth.SessionBinding{}) {
		return OperationReceipt{}, auth.ErrSessionRequired
	}
	if !validProposalID(ref.ID) || ref.Version < 1 {
		return OperationReceipt{}, registry.Reject(protocol.ErrCodeInvalidSchema)
	}
	for {
		claim, err := s.Repository.ClaimProposal(ctx, scope, ref, confirmationLease)
		if err != nil {
			return OperationReceipt{}, err
		}
		if claim.Receipt != nil {
			return *claim.Receipt, nil
		}
		if claim.LeaseID != "" {
			return s.execute(ctx, scope, claim)
		}
		timer := time.NewTimer(50 * time.Millisecond)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return OperationReceipt{}, ctx.Err()
		}
	}
}

func (s ProposalService) execute(ctx context.Context, scope ProposalScope, claim ProposalClaim) (OperationReceipt, error) {
	var receipt OperationReceipt
	err := claim.Proposal.Terms.validate(scope.Principal)
	if err == nil {
		attempt, cancel := context.WithTimeout(ctx, confirmationTimeout)
		receipt, err = s.Apply(attempt, scope, claim)
		cancel()
	}
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err != nil {
		// A retry uses the original admission and key even when this call lost
		// the response. Expired leases also permit recovery after process loss.
		_ = s.Repository.FinishProposal(finishCtx, scope, claim, nil)
		return OperationReceipt{}, err
	}
	return receipt, s.Repository.FinishProposal(finishCtx, scope, claim, &receipt)
}
