package exp

import (
	"context"
	"fmt"
	"testing"

	"grad/internal/framework"
	"grad/internal/procurement"
	"grad/internal/protocol"
	"grad/internal/store"
)

func TestRiskDenialRequiresSpecificReason(t *testing.T) {
	for _, risk := range []string{procurement.Elevated, procurement.Blocked} {
		for _, reason := range []string{"TASK_RISK_" + risk, procurement.QuoteExpired, procurement.AmountLimitExceeded, ""} {
			out := procurement.Execution{Decision: framework.Decision{Risk: risk, Code: protocol.PolicyDenied, Reason: reason}}
			err := checkRiskDenial(risk, out, protocol.Deny(reason, "quote"))
			if (err == nil) != (reason == "TASK_RISK_"+risk) {
				t.Fatalf("risk %s, reason %q: %v", risk, reason, err)
			}
		}
	}
}

func TestSecurityAuditMatchesAllowAndDeny(t *testing.T) {
	allow := framework.Decision{ID: "allow", Allow: true, Code: "ALLOW", Risk: procurement.Normal,
		RequestHash: protocol.DigestBytes([]byte("allow request")), ChainHash: protocol.DigestBytes([]byte("chain"))}
	deny := framework.Decision{ID: "deny", Code: protocol.PolicyDenied, Risk: procurement.Normal,
		RequestHash: protocol.DigestBytes([]byte("deny request")), ChainHash: allow.ChainHash}
	records := map[string]framework.Decision{"allow": allow, "deny": deny}
	read := func(_ context.Context, id string) (framework.Decision, error) { return records[id], nil }
	if err := checkSecurityAudit(t.Context(), read, allow, deny); err != nil {
		t.Fatal(err)
	}
	malformed := deny
	malformed.ID = "invalid/id"
	records[malformed.ID] = malformed
	if err := checkSecurityAudit(t.Context(), read, malformed); err == nil {
		t.Fatal("accepted an invalid decision ID")
	}
	for _, tc := range []struct {
		name string
		edit func(*framework.Decision)
	}{
		{"missing refusal", func(row *framework.Decision) { row.ID = "different" }},
		{"incorrect outcome", func(row *framework.Decision) { row.Allow = true }},
		{"incorrect code", func(row *framework.Decision) { row.Code = protocol.Unauthorized }},
		{"other task", func(row *framework.Decision) { row.TaskID = "another" }},
		{"invalid request hash", func(row *framework.Decision) { row.RequestHash = "" }},
		{"different chain hash", func(row *framework.Decision) { row.ChainHash = protocol.DigestBytes([]byte("different chain")) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stored := deny
			tc.edit(&stored)
			records["deny"] = stored
			if err := checkSecurityAudit(t.Context(), read, allow, deny); err == nil {
				t.Fatal("audit accepted an unmatched refusal")
			}
		})
	}
}

func TestSecurityAuditReadsAllThreeDecisionsPast200Rows(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	history, err := procurement.NewCommerce(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	want := []framework.Decision{
		{ID: "allowed", Allow: true, Code: "ALLOW"},
		{ID: "expired", Code: protocol.PolicyDenied, Reason: procurement.QuoteExpired},
		{ID: "over", Code: protocol.PolicyDenied, Reason: procurement.AmountLimitExceeded},
	}
	for i := range want {
		d := &want[i]
		d.Risk, d.GrantID = procurement.Normal, "grant"
		d.RequestHash, d.ChainHash = protocol.DigestBytes([]byte(d.ID)), protocol.DigestBytes([]byte("chain"))
		if err := db.RecordDecision(ctx, *d); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 201 {
		if err := db.RecordDecision(ctx, framework.Decision{ID: fmt.Sprintf("other-%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := checkSecurityAudit(ctx, history.DecisionByID, want...); err != nil {
		t.Fatal(err)
	}
	want[2].ID = "absent"
	if err := checkSecurityAudit(ctx, history.DecisionByID, want...); err == nil {
		t.Fatal("accepted a missing decision")
	}
}

type roleFixture struct {
	procurement.Topology
	fault  string
	grants []protocol.Grant
}

func (s *roleFixture) GrantTree(context.Context, string) ([]protocol.Grant, error) {
	return s.grants, nil
}

func (s *roleFixture) Delegate(ctx context.Context, actor, task, target string, limit int64, _ string) (string, error) {
	if actor == "B1" {
		switch s.fault {
		case "unavailable":
			return "", protocol.Reject(protocol.StateUnavailable, "B1")
		case "unrelated auth":
			return "", protocol.Reject(protocol.Unauthorized, "")
		case "new grant":
			s.grants = append(s.grants, protocol.Grant{})
		}
		return "", protocol.Reject(protocol.Unauthorized, actor)
	}
	issuer, _ := s.WalletView(ctx, actor)
	buyer, _ := s.WalletView(ctx, target)
	issued := protocol.Grant{GrantClaims: protocol.GrantClaims{ID: "new", TaskID: task, Issuer: issuer.DID, Subject: buyer.DID}, State: protocol.State{Status: protocol.Active}}
	if s.fault == "wrong issuer" {
		issued.Issuer = "wrong"
	}
	if s.fault == "wrong limit" {
		limit++
	}
	issued.Rights.Constraints = map[string]protocol.Constraint{"business.amount": {Max: &limit}}
	s.grants = append(s.grants, issued)
	return issued.ID, nil
}

func TestDelegateRoleEvidence(t *testing.T) {
	for _, fault := range []string{"none", "unavailable", "unrelated auth", "new grant", "wrong issuer", "wrong limit"} {
		t.Run(fault, func(t *testing.T) {
			ctx := t.Context()
			scene := &roleFixture{Topology: procurement.Topology{Roster: procurement.TwoBuyers, Ports: map[string]int{"A": 18101, "B": 18102}}, fault: fault, grants: []protocol.Grant{{GrantClaims: protocol.GrantClaims{ID: "first", TaskID: "task"}}}}
			recorded := false
			err := checkDelegateRoles(ctx, scene, "task", func(goal, label, want string, err error) error {
				recorded = goal == "SG2" && label == "delegate-cross-role" && want == protocol.Unauthorized && protocol.CodeOf(err) == want
				return nil
			})
			if (err == nil) != (fault == "none") || err == nil && !recorded {
				t.Fatalf("recorded %t, error %v", recorded, err)
			}
		})
	}
}
