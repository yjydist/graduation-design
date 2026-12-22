package procurement_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"grad/internal/demoagent"
	"grad/internal/procurement"
	"grad/internal/protocol"
)

func TestBuyerAssignmentRequiresCurrentDeliveredPath(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapWithRoster(t, &now, procurement.TwoBuyers)
	buyer, issuer := net.nodes["B"], net.client
	const task = "assigned"
	if _, err := issuer.CreatePath(ctx, task, protocol.ResourcePreauth, 130000, 3, "B1"); err != nil {
		t.Fatal(err)
	}
	check := func(actor string, want int64) {
		t.Helper()
		did, amount, err := buyer.BuyerAssignment(ctx, actor, task)
		if want == 0 {
			if err == nil || did != "" || amount != 0 {
				t.Fatalf("unexpected assignment for %s", actor)
			}
			return
		}
		if err != nil || amount != want || !strings.HasSuffix(did, ":subjects:"+actor) {
			t.Fatalf("assignment %s %d: %v", did, amount, err)
		}
	}
	check("A1", 0)
	check("B1", 130000)
	check("B2", 0)
	if _, err := issuer.Replace(ctx, "A1", task, "B1", "B2", 90000, "assign"); err != nil {
		t.Fatal(err)
	}
	check("B1", 0)
	check("B2", 90000)
	now = now.Add(7 * time.Hour)
	check("B2", 0)
}

func TestManagementAuditDistinguishesVerifiedBuyers(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapWithRoster(t, &now, procurement.TwoBuyers)
	net.addResourceTask(t)
	issuer, buyer := net.client, net.nodes["B"]

	const task = resourceTask
	if _, err := issuer.Delegate(ctx, "A1", task, "B2", 100000, "audit"); err != nil {
		t.Fatal(err)
	}
	q, err := buyer.Quote(ctx, "B1", task, "P2", 1)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := protocol.ReadRecord[protocol.Identity](net.ledger.GetState, "identity/"+q.Actor)
	if err != nil {
		t.Fatal(err)
	}
	if commitment, err := buyer.Local.Wallet.AccountCommitment(ctx, "B", "B1"); err != nil || commitment == "" || commitment != identity.AccountCommitment {
		t.Fatalf("local account commitment does not match the registered buyer: %v", err)
	}
	over, err := buyer.Order(ctx, "B1", task, q.Quote.ID)
	if protocol.CodeOf(err) != protocol.PolicyDenied || over.Reason != procurement.AmountLimitExceeded {
		t.Fatalf("expected a verified policy denial: %v", err)
	}
	other, err := buyer.Quote(ctx, "B2", task, "P1", 1)
	if err != nil || other.Actor == q.Actor {
		t.Fatalf("second buyer: %v", err)
	}
	if err := issuer.GrantStatus(ctx, task+"-G1", protocol.Revoked); err != nil {
		t.Fatal(err)
	}
	early, err := buyer.Quote(ctx, "B1", task, "P1", 1)
	if protocol.CodeOf(err) != protocol.AncestorInactive || !early.HasDecision() || early.Actor != "" {
		t.Fatalf("expected refusal before holder verification: %v", err)
	}
	for i, want := range []procurement.Execution{early, other, over, q} {
		got, err := net.client.DecisionByID(ctx, want.ID)
		if err != nil || got.ID != want.ID || got.Actor != want.Actor || got.Code != want.Code || got.RequestHash != want.RequestHash {
			t.Fatalf("audit row %d: %+v, expected %+v: %v", i, got, want.Decision, err)
		}
	}
}

type countedAccess struct {
	procurement.Access
	orders    atomic.Int32
	loseReply atomic.Bool
}

func (a *countedAccess) Execute(ctx context.Context, proof protocol.AccessEvidence) (procurement.Execution, error) {
	out, err := a.Access.Execute(ctx, proof)
	if proof.Request.Action == procurement.OrderCreate {
		a.orders.Add(1)
		if a.loseReply.Load() && err == nil {
			return procurement.Execution{}, errors.New("private transport diagnostic")
		}
	}
	return out, err
}

// Use the real B wallet, HTTP gateway and SQLite receipts. Only the ledger
// transport is replaced with the in-process registry fixture.
func TestRoundMatchesGatewayEvidence(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	net.addResourceTask(t)
	buyer, gateway := net.nodes["B"], net.nodes["C"]
	access := &countedAccess{Access: buyer.Access}
	buyer.Access = access
	const task = resourceTask
	did, limit, err := buyer.BuyerAssignment(ctx, "B1", task)
	if err != nil || limit != 100000 {
		t.Fatalf("assignment %d: %v", limit, err)
	}
	type args = map[string]any
	quote := func(product string) args { return args{"productId": product} }
	order := func(id string) args { return args{"quoteId": id} }
	begin := func(t *testing.T) func(string, args, string) demoagent.Step {
		round := demoagent.NewRound(buyer, task, did)
		return func(name string, input args, code string) demoagent.Step {
			t.Helper()
			raw, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			step := round.Call(ctx, name, string(raw))
			if step.Code != code || step.Tool != name {
				t.Fatalf("step = %+v, want %s %s", step, name, code)
			}
			return step
		}
	}
	call := begin(t)
	call("list_catalog", args{}, "ALLOW")
	for _, invalid := range []args{
		{"taskId": authorityTask, "productId": "P1", "quantity": 1},
		{"productId": "P1", "quantity": 2},
		{"productId": "P3"},
		{"taskId": task, "productId": "P1"},
	} {
		if s := call("request_quote", invalid, "TOOL_REJECTED"); s.Execution != nil || s.RequestHash != "" {
			t.Fatal("false gateway refusal")
		}
	}
	call("create_order", order("invented"), "TOOL_REJECTED")
	if evidence, err := gateway.GatewayStore.TaskEvidence(ctx, task, did); err != nil || len(evidence) != 0 {
		t.Fatalf("out-of-scope access %v, %v", evidence, err)
	}
	p2 := call("request_quote", quote("P2"), "ALLOW")
	if p2.Execution == nil || p2.Execution.Quote.Total != 120000 || p2.RequestHash != p2.Execution.RequestHash {
		t.Fatal(p2)
	}
	call("create_order", args{"taskId": authorityTask, "quoteId": p2.QuoteID}, "TOOL_REJECTED")
	other := begin(t)
	other("create_order", order(p2.QuoteID), "TOOL_REJECTED")
	if access.orders.Load() != 0 {
		t.Fatal("cross-task or cross-round order dispatched")
	}
	denied := call("create_order", order(p2.QuoteID), protocol.PolicyDenied)
	if denied.Execution == nil || denied.Execution.Reason != procurement.AmountLimitExceeded || denied.Execution.ID == p2.Execution.ID ||
		denied.Execution.Action != procurement.OrderCreate || denied.RequestHash == p2.RequestHash || denied.Execution.Order != nil {
		t.Fatal(denied)
	}

	p1 := other("request_quote", quote("P1"), "ALLOW")
	different := other("request_quote", quote("P2"), "ALLOW")
	ok := other("create_order", order(p1.QuoteID), "ALLOW")
	retry := other("create_order", order(p1.QuoteID), "ALLOW")
	other("create_order", order(different.QuoteID), "TOOL_REJECTED")
	if ok.Execution.Order.ID != retry.Execution.Order.ID || access.orders.Load() != 2 {
		t.Fatal("confirmed order replayed")
	}

	concurrent := demoagent.NewRound(buyer, task, did)
	first := concurrent.Call(ctx, "request_quote", `{"productId":"P1"}`)
	if first.Code != "ALLOW" {
		t.Fatal(first)
	}
	data, err := json.Marshal(order(first.QuoteID))
	if err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	for range 4 {
		group.Go(func() {
			if step := concurrent.Call(ctx, "create_order", string(data)); step.Code != "ALLOW" {
				t.Errorf("concurrent order: %+v", step)
			}
		})
	}
	group.Wait()
	if access.orders.Load() != 3 {
		t.Fatal("concurrent order replayed")
	}

	access.loseReply.Store(true)
	lost := begin(t)
	firstQuote := lost("request_quote", quote("P1"), "ALLOW")
	secondQuote := lost("request_quote", quote("P1"), "ALLOW")
	unknown := lost("create_order", order(firstQuote.QuoteID), "UNCONFIRMED")
	lost("create_order", order(firstQuote.QuoteID), "TOOL_REJECTED")
	lost("create_order", order(secondQuote.QuoteID), "TOOL_REJECTED")
	lost("request_quote", quote("P2"), "TOOL_REJECTED")
	orders, err := gateway.GatewayStore.OrdersForTask(ctx, task)
	if err != nil || len(orders) != 3 || orders[0].Actor != did || unknown.Execution != nil || orders[0].RequestHash != unknown.RequestHash ||
		orders[0].QuoteID != firstQuote.QuoteID || access.orders.Load() != 4 {
		t.Fatalf("unknown order: %+v, %v %v", unknown, orders, err)
	}
	run := demoagent.Run{TaskID: task, Actor: "B1", Steps: []demoagent.Step{firstQuote, secondQuote, unknown},
		Result: &demoagent.Result{Index: 2, State: "pending"}}
	view, err := net.client.ObserveTask(ctx, task)
	if err != nil {
		t.Fatal(err)
	}
	result := run.Reconcile(view.Evidence).Result
	if result.State != "approved" || result.Reconciled == nil || result.Reconciled.Order == nil ||
		*result.Reconciled.Order != orders[0] || run.Result.State != "pending" || access.orders.Load() != 4 {
		t.Fatalf("lost response not resolved from selected quote: %+v", result)
	}
	access.loseReply.Store(false)

	revoked := begin(t)
	before := revoked("request_quote", quote("P1"), "ALLOW")
	if err := net.client.GrantStatus(ctx, task+"-G1", protocol.Revoked); err != nil {
		t.Fatal(err)
	}
	early := revoked("create_order", order(before.QuoteID), protocol.AncestorInactive)
	if early.Execution == nil || early.Execution.Actor != "" || early.Execution.Reason != protocol.Revoked ||
		early.Execution.RequestHash != "" || !protocol.ValidDigest(early.RequestHash) || len(early.Execution.VerifiedDisclosures) != 0 {
		t.Fatalf("early denial: %+v", early)
	}
}

func TestEvidenceDoesNotSharePurchaseInputs(t *testing.T) {
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	net.addResourceTask(t)
	req := protocol.AccessRequest{TaskID: resourceTask, Action: procurement.QuoteRead, Attributes: protocol.Attributes{"quantity": 1, "productId": "P1"}}
	first, err := net.client.Evidence(t.Context(), "B1", req, nil)
	if err != nil {
		t.Fatal(err)
	}
	first.Request.Attributes["quantity"] = 2
	second, err := net.client.Evidence(t.Context(), "B1", req, nil)
	if err != nil {
		t.Fatal(err)
	}
	if second.Request.Attributes["quantity"] != 1 {
		t.Fatal("changed proof affected the next request")
	}
	out, err := net.client.Access.Execute(t.Context(), second)
	if err != nil || out.Quote == nil || out.Quote.Total != 80000 {
		t.Fatalf("single unit quote: %+v %v", out.Quote, err)
	}
}
