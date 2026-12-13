package exp

import (
	"testing"

	"grad/internal/framework"
	"grad/internal/procurement"
	"grad/internal/protocol"
)

func TestRiskDenialRequiresSpecificReason(t *testing.T) {
	for _, risk := range []string{framework.Elevated, framework.Blocked} {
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
	allow := framework.Decision{ID: "allow", Allow: true, Code: "ALLOW", Risk: framework.Normal,
		RequestHash: protocol.DigestBytes([]byte("allow request")), ChainHash: protocol.DigestBytes([]byte("chain"))}
	deny := framework.Decision{ID: "deny", Code: protocol.PolicyDenied, Risk: framework.Normal,
		RequestHash: protocol.DigestBytes([]byte("deny request")), ChainHash: allow.ChainHash}
	if err := checkSecurityAudit([]framework.Decision{allow, deny}, allow, deny); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		edit func(*framework.Decision)
	}{
		{"missing refusal", func(row *framework.Decision) { row.ID = "different" }},
		{"incorrect outcome", func(row *framework.Decision) { row.Allow = true }},
		{"incorrect code", func(row *framework.Decision) { row.Code = protocol.Unauthorized }},
		{"invalid request hash", func(row *framework.Decision) { row.RequestHash = "" }},
		{"different chain hash", func(row *framework.Decision) { row.ChainHash = protocol.DigestBytes([]byte("different chain")) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stored := deny
			tc.edit(&stored)
			if err := checkSecurityAudit([]framework.Decision{allow, stored}, allow, deny); err == nil {
				t.Fatal("audit accepted an unmatched refusal")
			}
		})
	}
}
