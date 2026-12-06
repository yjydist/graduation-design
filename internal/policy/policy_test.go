package policy

import (
	"testing"

	"grad/internal/protocol"
	"grad/internal/service"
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
		{service.Normal, protocol.OrderCreate, "B", "buyer", 80000, "ALLOW"},
		{service.Normal, protocol.OrderCreate, "B", "buyer", 120000, protocol.AmountLimitExceeded},
		{service.Normal, protocol.QuoteRead, "B", "buyer", 120000, "ALLOW"},
		{service.Elevated, protocol.QuoteRead, "B", "buyer", 80000, "ALLOW"},
		{service.Elevated, protocol.OrderCreate, "B", "buyer", 80000, protocol.PolicyDenied},
		{service.Blocked, protocol.QuoteRead, "B", "buyer", 80000, protocol.PolicyDenied},
		{service.Blocked, protocol.OrderCreate, "B", "buyer", 80000, protocol.PolicyDenied},
		{service.Normal, protocol.OrderCreate, "A", "buyer", 80000, protocol.PolicyDenied},
		{service.Normal, protocol.OrderCreate, "B", "delegate", 80000, protocol.PolicyDenied},
	} {
		err := engine.Authorize(t.Context(), service.PolicyInput{ActorDomain: tc.domain, ResponsibleDomain: "B", Role: tc.role,
			Action: tc.action, Risk: tc.risk, Total: tc.amount, Maximum: 100000})
		if code := protocol.CodeOf(err); code != tc.code {
			t.Errorf("%s %s %s %s %d: %s, want %s", tc.risk, tc.action, tc.domain, tc.role, tc.amount, code, tc.code)
		}
	}
}
