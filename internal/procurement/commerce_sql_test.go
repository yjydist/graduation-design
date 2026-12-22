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

func TestTargetedAuditIncludesRecordsOutsideDisplay(t *testing.T) {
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
	client := procurement.NewClient(map[string]*procurement.Domain{"C": {GatewayStore: commerce}}, nil)
	if rows, err := client.OrdersForTask(ctx, "task"); err != nil || rows == nil || len(rows) != 0 {
		t.Fatalf("empty task should have a known empty result: %+v, %v", rows, err)
	}
	for _, bad := range []string{"", "bad/id"} {
		if _, err := client.OrdersForTask(ctx, bad); protocol.CodeOf(err) != protocol.InvalidSchema {
			t.Fatalf("accepted order lookup for %q: %v", bad, err)
		}
	}
	err = db.WithTx(ctx, func(tx *sql.Tx) error {
		for i := range 206 {
			task := "task"
			if i == 205 {
				task = "other"
			}
			id := fmt.Sprintf("row-%d", i)
			if _, err := tx.ExecContext(ctx, `INSERT INTO decisions VALUES(?, 'B1', 1, ?)`, id, `{"decisionId":"`+id+`","taskId":"`+task+`"}`); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO quotes VALUES(?, 'B1', ?, 'P1', 1, 80000, 30)`, id, task); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO orders VALUES(?, 'B1', ?, 'order.create', ?, ?, ?, 80000, 1)`, id, task, id, protocol.DigestBytes([]byte(id)), id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := client.OrderCount(ctx); err != nil || n != 206 {
		t.Fatalf("count %d: %v", n, err)
	}
	view, err := commerce.TaskEvidence(ctx, "task", "B1")
	if err != nil || len(view) != 200 || view[0].ID != "row-204" || view[199].ID != "row-5" {
		t.Fatalf("bounded evidence: %d, %v", len(view), err)
	}
	if d, err := client.DecisionByID(ctx, "row-0"); err != nil || d.ID != "row-0" || d.TaskID != "task" {
		t.Fatalf("missing earliest decision: %+v, %v", d, err)
	}
	rows, err := client.OrdersForTask(ctx, "task")
	if err != nil || len(rows) != 205 || rows[0].ID != "row-204" || rows[204].QuoteID != "row-0" {
		t.Fatalf("full task audit: %d, %v", len(rows), err)
	}
	if err := db.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE orders SET request_hash='' WHERE id='row-1'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	prefix, err := client.OrdersForTask(ctx, "task")
	if err == nil || len(prefix) != 203 || prefix[0] != rows[0] {
		t.Fatalf("incomplete read: %d, %v", len(prefix), err)
	}
}

func TestOrderAuditDoesNotWaitForWriter(t *testing.T) {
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
		_, err := commerce.OrdersForTask(ctx, "task")
		return err
	})
	if err != nil {
		t.Fatalf("order history waited for the writer: %v", err)
	}
}

// Exercise fresh signed challenges through the same entry point used by the HTTP handler.
func checkOrderRetries(t *testing.T, net testNetwork, now *time.Time) {
	domain, gateway := net.client, net.gateway
	ctx := t.Context()
	task := "retry-check"
	if _, err := domain.CreatePath(ctx, task, protocol.ResourcePreauth, 100000, 3, "B1"); err != nil {
		t.Fatal(err)
	}
	quote, err := domain.Quote(ctx, "B1", task, "P1", 1)
	if err != nil {
		t.Fatal(err)
	}
	req := protocol.AccessRequest{TaskID: task, Action: procurement.OrderCreate, Attributes: protocol.Attributes{"quoteId": quote.Quote.ID}, IdempotencyKey: "one"}
	proof := func() protocol.AccessEvidence {
		t.Helper()
		e, err := domain.Evidence(ctx, "B1", req, nil)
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
	if err := domain.SetTaskRisk(ctx, task, procurement.Blocked); err != nil {
		t.Fatal(err)
	}
	req.IdempotencyKey = "one"
	if out := expect(proof(), "ALLOW"); out.Order == nil || out.Order.ID != orders[0].ID {
		t.Fatal(out)
	}
	stored, err := domain.OrdersForTask(ctx, task)
	if err != nil || len(stored) != 1 || stored[0] != *orders[0] {
		t.Fatalf("expected one original order: %+v, %v", stored, err)
	}
}

func TestTaskEvidenceRequiresMatchingQuoteDecisionAndOrder(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	net.addResourceTask(t)
	c := net.nodes["C"]
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	q, err := net.client.Quote(ctx, "B1", resourceTask, "P1", 1)
	check(err)
	out, err := net.client.Order(ctx, "B1", resourceTask, q.Quote.ID)
	check(err)
	db := c.Local.Wallet.(*store.DB)
	// A full page of unrelated decisions must not hide this task's order.
	for range 201 {
		check(db.RecordDecision(ctx, framework.Decision{ID: protocol.GenerateNonce(), TaskID: "other"}))
	}
	operator := net.client
	read := func(wantOrders int, want ...framework.Decision) {
		t.Helper()
		view, err := operator.ObserveTask(ctx, resourceTask)
		if err != nil || len(view.Evidence) != len(want) {
			t.Fatalf("task evidence: decisions=%d, want %d, err=%v", len(view.Evidence), len(want), err)
		}
		orders := 0
		for i, got := range view.Evidence {
			d := want[i]
			if got.Quote != nil || got.ID != d.ID || got.Code != d.Code || got.Actor != d.Actor ||
				got.Action != d.Action || got.TaskID != d.TaskID || got.RequestHash != d.RequestHash {
				t.Fatalf("evidence %d lost its decision or included a quote: %+v", i, got)
			}
			if got.Order != nil {
				orders++
				if !got.Allow || got.Action != procurement.OrderCreate || got.RequestHash != got.Order.RequestHash || *got.Order != *out.Order {
					t.Fatalf("order attached to the wrong decision: %+v", got)
				}
			}
		}
		if orders != wantOrders {
			t.Fatalf("confirmed %d orders, want %d", orders, wantOrders)
		}
	}
	change := func(query string, args ...any) {
		t.Helper()
		check(db.WithTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, query, args...)
			return err
		}))
	}
	read(1, out.Decision, q.Decision)
	key, err := protocol.Digest([]string{out.Actor, resourceTask, procurement.OrderCreate, q.Quote.ID})
	check(err)
	wrong := protocol.DigestBytes([]byte("another request"))
	for _, field := range []struct {
		query         string
		id            string
		bad, original any
	}{
		{"UPDATE quotes SET total=? WHERE id=?", q.Quote.ID, q.Quote.Total + 1, q.Quote.Total},
		{"UPDATE quotes SET product=? WHERE id=?", q.Quote.ID, "P2", q.Quote.Product},
		{"UPDATE quotes SET quantity=? WHERE id=?", q.Quote.ID, 2, q.Quote.Quantity},
		{"UPDATE quotes SET expires=? WHERE id=?", q.Quote.ID, out.Order.CreatedAt, q.Quote.Expires},
		{"UPDATE orders SET actor=? WHERE id=?", out.Order.ID, "another buyer", out.Actor},
		{"UPDATE orders SET idem=? WHERE id=?", out.Order.ID, wrong, key},
	} {
		change(field.query, field.bad, field.id)
		read(0, out.Decision, q.Decision)
		change(field.query, field.original, field.id)
		read(1, out.Decision, q.Decision)
	}
	// Equal stored digests do not prove that the buyer requested this quote.
	change("UPDATE orders SET request_hash=? WHERE id=?", wrong, out.Order.ID)
	read(0, out.Decision, q.Decision)
	tampered := out.Decision
	tampered.RequestHash = wrong
	write := func(d framework.Decision) {
		t.Helper()
		raw, err := protocol.MarshalCanonical(d)
		check(err)
		change("UPDATE decisions SET decision=? WHERE id=?", raw, d.ID)
	}
	write(tampered)
	read(0, tampered, q.Decision)
	write(out.Decision)
	change("UPDATE orders SET request_hash=? WHERE id=?", out.RequestHash, out.Order.ID)
	read(1, out.Decision, q.Decision)

	retry, err := net.client.Order(ctx, "B1", resourceTask, q.Quote.ID)
	check(err)
	if retry.ID == out.ID || retry.RequestHash != out.RequestHash || retry.Order == nil || *retry.Order != *out.Order {
		t.Fatal("expected distinct decisions for one committed order")
	}
	read(1, retry.Decision, out.Decision, q.Decision)
	change("DELETE FROM decisions WHERE id=?", retry.ID)
	change("DELETE FROM decisions WHERE id=?", out.ID)
	read(0, q.Decision)
}

func TestWalletSignsForSelectedGateway(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	net.addResourceTask(t)
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	commerce, err := procurement.NewCommerce(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	gateway := net.gateway
	gateway.Store = commerce
	buyer := net.nodes["B"]
	buyer.Access = net.gateway
	client := *net.client
	client.Access = gateway
	quote, err := client.Quote(ctx, "B1", resourceTask, "P1", 1)
	if err != nil || quote.Quote == nil {
		t.Fatalf("isolated challenge: %+v, %v", quote, err)
	}
	order, err := client.Order(ctx, "B1", resourceTask, quote.Quote.ID)
	if err != nil || order.Order == nil || order.Actor != quote.Actor {
		t.Fatalf("isolated order: %+v, %v", order, err)
	}
	stored, err := commerce.OrdersForTask(ctx, resourceTask)
	if err != nil || len(stored) != 1 || stored[0] != *order.Order {
		t.Fatalf("selected gateway: %+v, %v", stored, err)
	}
	if evidence, err := net.nodes["C"].GatewayStore.TaskEvidence(ctx, resourceTask, order.Actor); err != nil || len(evidence) != 0 {
		t.Fatalf("default gateway processed isolated request: %+v, %v", evidence, err)
	}

	if local, err := buyer.Quote(ctx, "B1", resourceTask, "P1", 1); err != nil || local.Quote == nil || local.Actor != quote.Actor {
		t.Fatalf("local signing: %+v, %v", local, err)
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
	access := buyer.Access.(procurement.HTTPAccess)
	base := access.Client.Transport
	client := &http.Client{Transport: testRoundTripper(func(req *http.Request) (*http.Response, error) {
		resp, err := base.RoundTrip(req)
		if err == nil && req.URL.Path == "/access/execute" {
			status = resp.StatusCode
		}
		return resp, err
	})}
	access.Client = client
	buyer.Access = access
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
	records, err := c.GatewayStore.OrdersForTask(ctx, task)
	if err != nil || len(records) != 1 || records[0] != *first.Order {
		t.Fatalf("expected just the original order, got %+v, %v", records, err)
	}
}

// A different business handler still goes through the gateway's policy, constraints and audit.
func checkGatewayContract(t *testing.T, client *procurement.Client, g framework.Gateway) {
	ctx := t.Context()
	task := "gateway-contract"
	if _, err := client.CreatePath(ctx, task, protocol.ResourcePreauth, 100000, 3, "B1"); err != nil {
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
	g.Store = db.WithBusiness("AVAILABLE", func(tx *sql.Tx) framework.BusinessHandler {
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
		if input["risk"] != "AVAILABLE" {
			return protocol.Reject(protocol.PolicyDenied, "risk")
		}
		return nil
	})
	mux := http.NewServeMux()
	accesshttp.Register(mux, g, func(*http.Request, string) bool { return true })
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	wallet := *client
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
	if err := db.SetRisk(ctx, task, "FROZEN"); err != nil {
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
	rows, err := db.TaskDecisions(ctx, task)
	if err != nil || len(rows) != 7 {
		t.Fatalf("audited decisions: %d, %v", len(rows), err)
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
