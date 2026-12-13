package framework

import (
	"testing"

	"grad/internal/protocol"
)

func TestConstraintSources(t *testing.T) {
	department := "procurement"
	limit := int64(5)
	grant := protocol.Grant{GrantClaims: protocol.GrantClaims{Rights: protocol.Rights{Constraints: map[string]protocol.Constraint{
		"disclosed.department": {Equal: &department}, "business.amount": {Max: &limit}, "request.quantity": {Max: &limit},
	}}}}
	request := map[string]any{"department": department, "quantity": 3, "amount": 1}
	for _, sample := range []struct {
		disclosed map[string]any
		amount    int64
		allow     bool
	}{
		{map[string]any{"department": department}, 3, true}, {nil, 3, false}, {map[string]any{"department": "other"}, 3, false}, {map[string]any{"department": department}, 6, false},
	} {
		err := CheckConstraints(grant, request, sample.disclosed, map[string]any{"amount": sample.amount})
		if (err == nil) != sample.allow {
			t.Errorf("disclosed %v amount %d: %v", sample.disclosed, sample.amount, err)
		}
	}
}
