package store

import (
	"sync"
	"testing"
	"time"

	"grad/internal/protocol"
	"grad/internal/service"
)

func TestFinalizeIdempotencyAndExpiry(t *testing.T) {
	db, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var now int64 = 10
	ctx := t.Context()
	check := func(service.DecisionFacts) error { return nil }
	makeAttempt := func(req protocol.AccessRequest) service.Finalization {
		t.Helper()
		hash, err := protocol.Digest(req)
		if err != nil {
			t.Fatal(err)
		}
		challenge := protocol.Challenge{ID: protocol.GenerateNonce(), Nonce: protocol.GenerateNonce(),
			ChallengeRequest: protocol.ChallengeRequest{Actor: req.Actor, TaskID: req.TaskID, Audience: req.Audience, RequestHash: hash},
			Window:           protocol.Window{NotBefore: now, Expires: now + 30}}
		if err := db.PutChallenge(ctx, challenge); err != nil {
			t.Fatal(err)
		}
		return service.Finalization{Request: req, Challenge: challenge, GrantExpires: 200,
			Clock:    func() time.Time { return time.Unix(now, 0) },
			Decision: service.Decision{ID: protocol.GenerateNonce(), Actor: req.Actor, TaskID: req.TaskID, Action: req.Action}}
	}
	quoteReq := protocol.AccessRequest{Actor: "B1", TaskID: "task", Audience: "C", Action: protocol.QuoteRead, Product: "P1", Quantity: 1}
	quotation := makeAttempt(quoteReq)
	quotation.Quote = &service.Quote{ID: "q1", Actor: "B1", TaskID: "task", Product: "P1", Quantity: 1, Total: 80000}
	execution, err := db.Finalize(ctx, quotation, check)
	if err != nil || execution.Quote.Expires != 40 {
		t.Fatalf("quote = %+v, %v", execution, err)
	}
	order := protocol.AccessRequest{Actor: "B1", TaskID: "task", Audience: "C", Action: protocol.OrderCreate, QuoteID: "q1", IdempotencyKey: "one"}
	attempts := []service.Finalization{makeAttempt(order), makeAttempt(order)}
	orders := make([]*service.Order, 2)
	var concurrent sync.WaitGroup
	for i, request := range attempts {
		concurrent.Go(func() {
			out, err := db.Finalize(ctx, request, check)
			if err != nil {
				t.Error(err)
			}
			orders[i] = out.Order
		})
	}
	concurrent.Wait()
	if orders[0] == nil || orders[1] == nil || orders[0].ID != orders[1].ID {
		t.Fatalf("order retries returned %+v", orders)
	}
	attempts[0].Decision.ID = "replay"
	if _, err := db.Finalize(ctx, attempts[0], check); protocol.CodeOf(err) != protocol.ChallengeReplay {
		t.Fatalf("replayed challenge = %v", err)
	}
	order.QuoteID = "altered"
	if _, err := db.Finalize(ctx, makeAttempt(order), check); protocol.CodeOf(err) != protocol.IdempotencyConflict {
		t.Fatalf("conflicting order = %v", err)
	}
	order.QuoteID, order.IdempotencyKey = "q1", "second"
	atExpiry := makeAttempt(order)
	atExpiry.GrantExpires = now
	if _, err := db.Finalize(ctx, atExpiry, check); protocol.CodeOf(err) != protocol.GrantExpired {
		t.Fatalf("expired grant = %v", err)
	}
	now = 40
	if _, err := db.Finalize(ctx, makeAttempt(order), check); protocol.CodeOf(err) != protocol.QuoteExpired {
		t.Fatalf("expired quote = %v", err)
	}
	all, err := db.Orders(ctx, "B1")
	if err != nil || len(all) != 1 {
		t.Fatalf("orders = %+v, %v", all, err)
	}
	decisions, err := db.Decisions(ctx, "B1")
	if err != nil || len(decisions) != 7 {
		t.Fatalf("audit count = %d, %v", len(decisions), err)
	}
}
