package policy

import (
	"testing"

	"grad/internal/procurement"
	"grad/internal/protocol"
)

func TestProcurement(t *testing.T) {
	engine, err := New(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		risk, action, domain, role string
		amount                     int64
		code                       string
	}{
		{procurement.Normal, procurement.OrderCreate, "B", "buyer", 80000, "ALLOW"},
		{procurement.Normal, procurement.OrderCreate, "B", "buyer", 120000, protocol.PolicyDenied},
		{procurement.Normal, procurement.QuoteRead, "B", "buyer", 120000, "ALLOW"},
		{procurement.Elevated, procurement.QuoteRead, "B", "buyer", 80000, "ALLOW"},
		{procurement.Elevated, procurement.OrderCreate, "B", "buyer", 80000, protocol.PolicyDenied},
		{procurement.Blocked, procurement.QuoteRead, "B", "buyer", 80000, protocol.PolicyDenied},
		{procurement.Blocked, procurement.OrderCreate, "B", "buyer", 80000, protocol.PolicyDenied},
		{procurement.Normal, procurement.OrderCreate, "A", "buyer", 80000, protocol.PolicyDenied},
		{procurement.Normal, procurement.OrderCreate, "B", "delegate", 80000, protocol.PolicyDenied},
	} {
		err := engine.Authorize(t.Context(), map[string]any{"actorDomain": tc.domain, "role": tc.role,
			"action": tc.action, "risk": tc.risk, "business": map[string]any{"total": tc.amount}, "constraints": map[string]any{"business.amount": map[string]int{"max": 100000}}})
		if code := protocol.CodeOf(err); code != tc.code {
			t.Errorf("%s %s %s %s %d: %s, want %s", tc.risk, tc.action, tc.domain, tc.role, tc.amount, code, tc.code)
		}
	}
}
