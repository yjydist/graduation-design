package exp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"grad/internal/accesshttp"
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

func TestDelegateRoleEvidence(t *testing.T) {
	for _, fault := range []string{"none", "missing route", "transport", "unrelated auth", "new grant", "wrong issuer", "wrong limit"} {
		t.Run(fault, func(t *testing.T) {
			ctx := t.Context()
			scene := &procurement.Scene{Roster: procurement.TwoBuyers, Ports: map[string]int{"A": 18101, "B": 18102}}
			issuer, _ := scene.WalletView(ctx, "A1")
			buyer, _ := scene.WalletView(ctx, "B2")
			var mu sync.Mutex
			grants := []protocol.Grant{{GrantClaims: protocol.GrantClaims{ID: "first", TaskID: "task"}}}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if r.URL.Path == "/scene/grants" && r.URL.Query().Get("task") == "task" {
					accesshttp.WriteJSON(w, http.StatusOK, framework.GrantPage{Grants: grants})
					return
				}
				if r.URL.Path != "/scene/delegate" || fault == "missing route" {
					http.NotFound(w, r)
					return
				}
				var in struct {
					Actor, Target, Task string
					Limit               int64
				}
				if json.NewDecoder(r.Body).Decode(&in) != nil || in.Task != "task" || in.Target != "B2" || in.Limit != 100000 {
					t.Error("invalid delegation control")
				}
				if in.Actor == "B1" {
					switch fault {
					case "transport":
						http.Error(w, "unavailable", 503)
						return
					case "unrelated auth":
						accesshttp.WriteError(w, protocol.Reject(protocol.Unauthorized, ""))
						return
					case "new grant":
						grants = append(grants, protocol.Grant{})
					}
					accesshttp.WriteError(w, protocol.Reject(protocol.Unauthorized, "B1"))
					return
				}
				if in.Actor != "A1" {
					t.Error("expected A1 as control")
				}
				issued := protocol.Grant{GrantClaims: protocol.GrantClaims{ID: "new", TaskID: "task", Issuer: issuer.DID, Subject: buyer.DID}, State: protocol.State{Status: protocol.Active}}
				if fault == "wrong limit" {
					in.Limit++
				}
				issued.Rights.Constraints = map[string]protocol.Constraint{"business.amount": {Max: &in.Limit}}
				if fault == "wrong issuer" {
					issued.Issuer = "wrong"
				}
				grants = append(grants, issued)
				accesshttp.WriteJSON(w, 200, issued.ID)
			}))
			defer srv.Close()
			scene.Peers = &procurement.DomainHTTP{Base: map[string]string{"A": srv.URL}, Client: srv.Client()}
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
