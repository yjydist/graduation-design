package procurement_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"grad/internal/accesshttp"
	"grad/internal/demoagent"
	"grad/internal/framework"
	"grad/internal/procurement"
	"grad/internal/protocol"
	"grad/internal/store"
)

type queryPlanDB struct {
	*store.DB
	query string
	args  []any
}

func (db *queryPlanDB) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	db.query, db.args = query, args
	return db.DB.QueryContext(ctx, query, args...)
}

func TestRecentOrdersUseCreationIndexes(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	probe := &queryPlanDB{DB: db}
	commerce, err := procurement.NewCommerce(ctx, probe)
	if err != nil {
		t.Fatal(err)
	}
	for actor, index := range map[string]string{"": "orders_by_time", "B1": "orders_by_actor_time"} {
		if _, err := commerce.Orders(ctx, actor); err != nil {
			t.Fatal(err)
		}
		rows, err := db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+probe.query, probe.args...)
		if err != nil {
			t.Fatal(err)
		}
		var plan string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan += detail
		}
		rows.Close()
		if rows.Err() != nil || !strings.Contains(plan, index) || strings.Contains(plan, "TEMP B-TREE") {
			t.Fatalf("recent orders for %q: %s %v", actor, plan, rows.Err())
		}
	}
}

func TestConsoleHistoryKeepsOlderRowsReachableDuringNewWrites(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	commerce, err := procurement.NewCommerce(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	scene := &procurement.Scene{Local: framework.Node{Domain: "C"}, GatewayStore: commerce}
	add := func(first, last int) {
		t.Helper()
		err := db.WithTx(ctx, func(tx *sql.Tx) error {
			for i := first; i <= last; i++ {
				id := fmt.Sprintf("row-%d", i)
				// All rows share a timestamp, and the stored decisions predate disclosure auditing.
				if _, err := tx.ExecContext(ctx, `INSERT INTO decisions VALUES(?, 'B1', 1, ?)`, id, `{"decisionId":"`+id+`"}`); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO quotes VALUES(?, 'B1', 'task', 'P1', 1, 80000, 30)`, id); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO orders VALUES(?, 'B1', 'task', 'order.create', ?, 'hash', ?, 80000, 1)`, id, id, id); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	add(1, 205)
	for _, actor := range []string{"", "B1"} {
		rows, err := commerce.Orders(ctx, actor)
		if err != nil || len(rows) != 200 || rows[0].ID != "row-205" || rows[199].ID != "row-6" {
			t.Fatalf("recent orders for %q: %d rows, %v", actor, len(rows), err)
		}
	}
	for _, section := range []string{"decisions", "orders"} {
		before, want := "", 205
		if section == "orders" {
			want = 206
		}
		for {
			page, err := scene.AuditHistory(ctx, section, before)
			if err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, row := range page.Decisions {
				ids = append(ids, row.ID)
				if row.VerifiedDisclosures != nil {
					t.Fatalf("legacy decision gained disclosure evidence: %+v", row)
				}
			}
			for _, row := range page.Orders {
				ids = append(ids, row.ID)
			}
			if len(ids) == 0 || len(ids) > 40 {
				t.Fatalf("%s returned invalid page size %d", section, len(ids))
			}
			for _, id := range ids {
				if id != fmt.Sprintf("row-%d", want) {
					t.Fatalf("%s: got %s, want row-%d", section, id, want)
				}
				want--
			}
			if before == "" && section == "decisions" {
				add(206, 206)
			}
			before = page.Before
			if before == "" {
				break
			}
		}
		if want != 0 {
			t.Fatalf("%s omitted %d older rows", section, want)
		}
	}
}

func TestOrderHistoryDoesNotWaitForWriter(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "gateway.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	commerce, err := procurement.NewCommerce(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	err = db.WithTx(t.Context(), func(tx *sql.Tx) error {
		if _, err := tx.Exec("INSERT INTO quotes VALUES('q','buyer','task','P1',1,80000,42)"); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err := commerce.Orders(ctx, "buyer")
		return err
	})
	if err != nil {
		t.Fatalf("order history waited for the writer: %v", err)
	}
}

// Exercise fresh signed challenges through the same entry point used by the HTTP handler.
func checkOrderRetries(t *testing.T, scene *procurement.Scene, gateway procurement.Gateway, now *time.Time) {
	ctx := t.Context()
	task := "retry-check"
	if _, err := scene.CreatePath(ctx, task, protocol.ResourcePreauth, 100000, 3, "B1"); err != nil {
		t.Fatal(err)
	}
	quote, err := scene.Quote(ctx, "B1", task, "P1", 1)
	if err != nil {
		t.Fatal(err)
	}
	req := protocol.AccessRequest{TaskID: task, Action: procurement.OrderCreate, Attributes: protocol.Attributes{"quoteId": quote.Quote.ID}, IdempotencyKey: "one"}
	proof := func() protocol.AccessEvidence {
		t.Helper()
		e, err := scene.Evidence(ctx, "B1", req, nil)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	attempts := []protocol.AccessEvidence{proof(), proof()}
	orders := make([]*procurement.Order, 2)
	var wg sync.WaitGroup
	for i, e := range attempts {
		wg.Go(func() {
			out, err := gateway.Execute(ctx, e)
			if err != nil {
				t.Error(err)
			}
			if out.Order == nil || !protocol.ValidDigest(out.Decision.RequestHash) || out.Order.RequestHash != out.Decision.RequestHash {
				t.Errorf("order missing its audited request hash: %+v", out)
			}
			orders[i] = out.Order
		})
	}
	wg.Wait()
	if orders[0] == nil || orders[1] == nil || orders[0].ID != orders[1].ID {
		t.Fatalf("order retries: %+v", orders)
	}
	expect := func(e protocol.AccessEvidence, code string) procurement.Execution {
		t.Helper()
		out, err := gateway.Execute(ctx, e)
		if protocol.CodeOf(err) != code || out.Decision.Code != code {
			t.Fatalf("want %s, got %+v, %v", code, out, err)
		}
		return out
	}
	expect(attempts[0], protocol.ChallengeReplay)
	req.Attributes["quoteId"] = "changed"
	expect(proof(), protocol.IdempotencyConflict)
	req.Attributes["quoteId"], req.IdempotencyKey = quote.Quote.ID, "two"
	expect(proof(), protocol.StateConflict)
	prior := *now
	defer func() { *now = prior }()
	*now = time.Unix(quote.Quote.Expires, 0)
	if out := expect(proof(), protocol.PolicyDenied); out.Decision.Reason != procurement.QuoteExpired {
		t.Fatal(out)
	}
	if err := scene.SetTaskRisk(ctx, task, framework.Blocked); err != nil {
		t.Fatal(err)
	}
	req.IdempotencyKey = "one"
	if out := expect(proof(), "ALLOW"); out.Order == nil || out.Order.ID != orders[0].ID {
		t.Fatal(out)
	}
	rows, err := scene.GatewayStore.Orders(ctx, orders[0].Actor)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, row := range rows {
		if row.TaskID == task {
			count++
			if row.RequestHash != orders[0].RequestHash {
				t.Fatalf("stored order request hash %q, want %q", row.RequestHash, orders[0].RequestHash)
			}
		}
	}
	if count != 1 {
		t.Fatalf("orders for retry-check: %d", count)
	}
}

func TestOrderReceiptHashOnCommitAndReplay(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	net.addResourceTask(t)
	buyer, c := net.nodes["B"], net.nodes["C"]
	const task = resourceTask
	did, _, err := buyer.BuyerAssignment(ctx, "B1", task)
	if err != nil {
		t.Fatal(err)
	}
	var status int
	client := &http.Client{Transport: testRoundTripper(func(req *http.Request) (*http.Response, error) {
		resp, err := buyer.Peers.Client.Transport.RoundTrip(req)
		if err == nil && req.URL.Path == "/access/execute" {
			status = resp.StatusCode
		}
		return resp, err
	})}
	buyer.Access = procurement.HTTPAccess{Base: buyer.Peers.Base["C"], Client: client, ChallengeToken: procurement.ChallengeTokens(buyer.Peers.Token)}
	round := demoagent.NewRound(buyer, task, did)
	q := round.Call(ctx, "request_quote", `{"productId":"P1"}`)
	if q.Code != "ALLOW" {
		t.Fatal(q)
	}
	first, err := buyer.Order(ctx, "B1", task, q.QuoteID)
	if err != nil || first.Order == nil || !protocol.ValidDigest(first.SubmittedHash) ||
		first.RequestHash != first.SubmittedHash || first.Order.RequestHash != first.SubmittedHash {
		t.Fatalf("first order: %+v, %v", first, err)
	}
	db := c.Local.Wallet.(*store.DB)
	var raw []byte
	if err := db.WithTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, "SELECT receipt FROM access_receipts WHERE request_hash=?", first.SubmittedHash).Scan(&raw)
	}); err != nil {
		t.Fatal(err)
	}
	var stored procurement.Order
	if err := protocol.Decode(raw, &stored); err != nil || stored != *first.Order {
		t.Errorf("committed receipt differs from returned order: %+v, %v", stored, err)
	}
	replay, err := buyer.Order(ctx, "B1", task, q.QuoteID)
	if err != nil || replay.Order == nil || *replay.Order != *first.Order {
		t.Fatalf("replay: %+v, %v", replay, err)
	}

	// Only corrupt the stored receipt. The committed order and its idempotency key stay intact.
	for _, hash := range []string{"", "invalid", protocol.DigestBytes([]byte("another request"))} {
		receipt := *first.Order
		receipt.RequestHash = hash
		raw, err := json.Marshal(receipt)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.WithTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "UPDATE access_receipts SET receipt=? WHERE request_hash=?", raw, first.SubmittedHash)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		status = 0
		out, err := buyer.Order(ctx, "B1", task, q.QuoteID)
		if status != http.StatusServiceUnavailable || protocol.CodeOf(err) != protocol.StateUnavailable ||
			out.Order != nil || !out.HasDecision() || !out.Allow || out.Code != "ALLOW" || out.RequestHash != first.SubmittedHash {
			t.Errorf("receipt hash %q: HTTP %d, decision %s, order %v, error %v", hash, status, out.Code, out.Order, err)
		}
	}
	args := fmt.Sprintf(`{"quoteId":%q}`, q.QuoteID)
	step := round.Call(ctx, "create_order", args)
	if step.Code != "UNCONFIRMED" || step.Execution != nil || step.RequestHash != first.SubmittedHash {
		t.Errorf("unconfirmed replay: %+v", step)
	}
	orders, err := c.GatewayStore.Orders(ctx, did)
	if err != nil || len(orders) != 1 || orders[0] != *first.Order {
		t.Fatalf("expected just the original order, got %+v, %v", orders, err)
	}
}

// A different business handler still goes through the gateway's policy, constraints and audit.
func checkGatewayContract(t *testing.T, scene *procurement.Scene, g framework.Gateway) {
	ctx := t.Context()
	task := "gateway-contract"
	if _, err := scene.CreatePath(ctx, task, protocol.ResourcePreauth, 100000, 3, "B1"); err != nil {
		t.Fatal(err)
	}
	req := protocol.AccessRequest{TaskID: task, Action: procurement.QuoteRead, Attributes: protocol.Attributes{"productId": "P1", "quantity": 1}}
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "CREATE TABLE deliveries (body TEXT)")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	amount := 100001
	var refuseWrite bool
	g.Store = db.WithBusiness(func(tx *sql.Tx) framework.BusinessHandler {
		return func(ctx context.Context, req protocol.AccessRequest, audit framework.Decision) (framework.Operation, error) {
			return framework.Operation{Facts: protocol.Attributes{"amount": amount}, Apply: func() (json.RawMessage, error) {
				if _, err := tx.ExecContext(ctx, "INSERT INTO deliveries VALUES(?)", req.TaskID); err != nil {
					return nil, err
				}
				if refuseWrite {
					return json.RawMessage(`"uncommitted"`), protocol.Deny("DELIVERY_REFUSED", req.TaskID)
				}
				return json.RawMessage(`"delivered"`), nil
			}}, nil
		}
	})
	g.Policy = policyFunc(func(_ context.Context, input map[string]any) error {
		if input["risk"] == framework.Blocked {
			return protocol.Reject(protocol.PolicyDenied, "risk")
		}
		return nil
	})
	mux := http.NewServeMux()
	accesshttp.Register(mux, g, func(*http.Request, string) bool { return true })
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	wallet := *scene
	wallet.Access = procurement.HTTPAccess{Base: server.URL, Client: server.Client()}
	proof := func() protocol.AccessEvidence {
		e, err := wallet.Evidence(ctx, "B1", req, nil)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	expect := func(e protocol.AccessEvidence, code string) {
		t.Helper()
		raw, err := protocol.MarshalCanonical(e)
		if err != nil {
			t.Fatal(err)
		}
		resp := httptest.NewRecorder()
		mux.ServeHTTP(resp, httptest.NewRequest(http.MethodPost, "/access/execute", bytes.NewReader(raw)))
		var out framework.Outcome
		if err := protocol.Decode(resp.Body.Bytes(), &out); err != nil || out.Decision.Code != code || !out.HasDecision() {
			t.Fatalf("expected %s, got %s: %v", code, resp.Body, err)
		}
		if code == "ALLOW" && (resp.Code != http.StatusOK || string(out.Receipt) != `"delivered"`) {
			t.Fatalf("receipt: %s", resp.Body)
		}
		if code != "ALLOW" && (resp.Code < 400 || len(out.Receipt) != 0) {
			t.Fatalf("denial: %s", resp.Body)
		}
	}
	e := proof()
	expect(e, protocol.PolicyDenied)
	expect(e, protocol.ChallengeReplay)
	amount = 1
	e = proof()
	expect(e, "ALLOW")
	expect(e, protocol.ChallengeReplay)
	refuseWrite = true
	e = proof()
	expect(e, protocol.PolicyDenied)
	expect(e, protocol.ChallengeReplay)
	refuseWrite = false
	if err := db.SetRisk(ctx, task, framework.Blocked); err != nil {
		t.Fatal(err)
	}
	expect(proof(), protocol.PolicyDenied)
	if err := db.WithTx(ctx, func(tx *sql.Tx) error {
		var writes int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM deliveries").Scan(&writes); err != nil {
			return err
		}
		if writes != 1 {
			t.Fatalf("committed business writes: %d", writes)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rows, err := g.Store.Decisions(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, d := range rows {
		if d.TaskID == task {
			count++
		}
	}
	if count != 7 {
		t.Fatalf("audited decisions: %d", count)
	}
}

type policyFunc func(context.Context, map[string]any) error

func (p policyFunc) Authorize(ctx context.Context, input map[string]any) error { return p(ctx, input) }

func TestPurchaseIdempotencyColumns(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := procurement.NewCommerce(ctx, db); err != nil {
		t.Fatal(err)
	}
	for table, columns := range map[string]string{"orders": "actor,task_id,action,idem", "access_receipts": "actor,task,action,idem"} {
		rows, err := db.QueryContext(ctx, `SELECT group_concat(c.name, ',' ORDER BY c.seqno)
			FROM pragma_index_list(?) AS i, pragma_index_info(i.name) AS c
			WHERE i."unique" = 1 GROUP BY i.name`, table)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for rows.Next() {
			var got string
			if err := rows.Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got == columns {
				found = true
			}
		}
		rows.Close()
		if rows.Err() != nil || !found {
			t.Fatalf("%s missing unique key %s: %v", table, columns, rows.Err())
		}
	}
}
