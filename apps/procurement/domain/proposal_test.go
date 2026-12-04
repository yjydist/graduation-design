package domain

import (
	"testing"

	"grad/procurement/auth"
	"grad/protocol"
	"grad/protocol/registry"
)

func TestProposalTermsBindOneRoleAndVersionedTarget(t *testing.T) {
	buyer := auth.Principal{DomainID: "A", Role: auth.RoleBuyer}
	admin := auth.Principal{DomainID: "B", Role: auth.RoleAdmin}
	auditor := auth.Principal{DomainID: "C", Role: auth.RoleAuditor}
	purchase := ProposalTerms{Kind: ProposePurchase, Draft: &Draft{DraftID: "draft", Version: 1}}
	suspend := ProposalTerms{Kind: ProposeSuspend, Run: &RunProposalTarget{RunID: "run", GrantRevision: 2}}
	authority := ProposalTerms{Kind: ProposeAuthority, Authority: &AuthorityProposalTarget{DomainID: "B", ExpectedRevision: 1}}
	audit := ProposalTerms{Kind: ProposeAudit, Reconciliation: &AuditProposalTarget{CaseID: "case", SendRevision: 1}}

	for _, scenario := range []struct {
		name      string
		principal auth.Principal
		terms     ProposalTerms
		code      string
	}{
		{name: "purchase", principal: buyer, terms: purchase},
		{name: "suspend", principal: buyer, terms: suspend},
		{name: "authority", principal: admin, terms: authority},
		{name: "audit", principal: auditor, terms: audit},
		{name: "buyer role cannot audit", principal: buyer, terms: audit, code: protocol.ErrCodePolicyDenied},
		{name: "admin role cannot purchase", principal: admin, terms: purchase, code: protocol.ErrCodePolicyDenied},
		{name: "admin cannot propose for another domain", principal: auth.Principal{DomainID: "C", Role: auth.RoleAdmin}, terms: authority, code: protocol.ErrCodeInvalidSchema},
		{name: "union rejects unused targets", principal: buyer, terms: ProposalTerms{Kind: ProposePurchase, Draft: purchase.Draft, Run: suspend.Run}, code: protocol.ErrCodeInvalidSchema},
		{name: "missing target revision", principal: buyer, terms: ProposalTerms{Kind: ProposePurchase, Draft: &Draft{DraftID: "draft"}}, code: protocol.ErrCodeInvalidSchema},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			err := scenario.terms.validate(scenario.principal)
			if registry.CodeOf(err) != scenario.code || (err != nil && scenario.code == "") {
				t.Fatalf("proposal validation returned %v, expected code %q", err, scenario.code)
			}
		})
	}
}
