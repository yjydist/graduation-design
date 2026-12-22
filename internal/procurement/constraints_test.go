package procurement_test

import (
	"database/sql"
	"slices"
	"testing"

	"grad/internal/procurement"
	"grad/internal/protocol"
	"grad/internal/store"
)

// Each constraint enters the ledger through RegisterTask and is signed into the whole grant path.
func checkDisclosedDepartment(t *testing.T, net testNetwork) {
	ctx := t.Context()
	for _, required := range []string{"procurement", "research"} {
		task := "department-" + required
		constraints := map[string]protocol.Constraint{"disclosed.department": {Equal: &required}}
		if _, err := net.client.CreateConstrainedPath(ctx, task, protocol.ResourcePreauth, 100000, 3, "B1", constraints); err != nil {
			t.Fatal(err)
		}
		if _, err := net.client.CreateConstrainedPath(ctx, resourceTask, protocol.ResourcePreauth, 100000, 3, "B1", constraints); protocol.CodeOf(err) != protocol.StateConflict {
			t.Fatalf("existing task ignored requested constraint: %v", err)
		}
		req := protocol.AccessRequest{TaskID: task, Action: procurement.QuoteRead, Attributes: protocol.Attributes{"productId": "P1", "quantity": 1}}
		wantQuotes := 0
		for _, disclose := range [][]string{{"domain", "role"}, {"domain", "role", "department"}} {
			evidence, err := net.client.Evidence(ctx, "B1", req, disclose)
			if err != nil {
				t.Fatal(err)
			}
			out, err := net.gateway.Execute(ctx, evidence)
			allow := required == "procurement" && slices.Contains(disclose, "department")
			code := protocol.PolicyDenied
			if allow {
				code = "ALLOW"
				wantQuotes++
			}
			if protocol.CodeOf(err) != code || (out.Quote != nil) != allow {
				t.Fatalf("required %s, disclosed %v: %s, quote returned %t", required, disclose, protocol.CodeOf(err), out.Quote != nil)
			}
			wantFields := slices.Clone(disclose)
			slices.Sort(wantFields)
			if !slices.Equal(out.Decision.VerifiedDisclosures, wantFields) {
				t.Fatalf("verified fields %v, want %v", out.Decision.VerifiedDisclosures, wantFields)
			}
			d, err := net.client.DecisionByID(ctx, out.ID)
			if err != nil || d.ID != out.ID || d.Actor != out.Actor || d.TaskID != task || d.Code != code || d.Allow != allow ||
				!slices.Equal(d.VerifiedDisclosures, wantFields) {
				t.Fatalf("missing committed %s decision for %s: %v", code, task, err)
			}
			var quotes int
			err = net.nodes["C"].Local.Wallet.(*store.DB).WithTx(ctx, func(tx *sql.Tx) error {
				return tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM quotes WHERE task_id=?", task).Scan(&quotes)
			})
			if err != nil {
				t.Fatal(err)
			}
			if quotes != wantQuotes {
				t.Fatalf("required %s, disclosed %v: %d quotes, want %d", required, disclose, quotes, wantQuotes)
			}
		}
	}
}
