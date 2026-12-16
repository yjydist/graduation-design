package demoagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"grad/internal/framework"
	"grad/internal/procurement"
	"grad/internal/protocol"
)

type testBuyer struct {
	orders    atomic.Int32
	interrupt bool
	onOrder   func()
}

func (*testBuyer) BuyerAssignment(_ context.Context, actor, task string) (string, int64, error) {
	if task != "task" || actor != "B1" {
		return "", 0, protocol.Reject(protocol.GrantExpired, "private-grant")
	}
	return "did:" + actor, 100000, nil
}

func approved(actor, task, product, action string) procurement.Execution {
	hash := protocol.DigestBytes([]byte(action))
	total, _ := procurement.ProductPrice(product)
	var amount int64
	if action == procurement.OrderCreate {
		amount = total
	}
	return procurement.Execution{SubmittedHash: hash, Decision: framework.Decision{
		ID: "decision-" + action, Actor: "did:" + actor, TaskID: task, Action: action, Code: "ALLOW", Allow: true, RequestHash: hash,
		CreatedAt: time.Now().Unix(), Business: protocol.Attributes{"product": product, "quantity": 1, "total": total, "amount": amount},
	}}
}

func (*testBuyer) Quote(_ context.Context, actor, task, product string, qty int64) (procurement.Execution, error) {
	out := approved(actor, task, product, procurement.QuoteRead)
	out.Quote = &procurement.Quote{ID: "quote-" + product, Actor: out.Actor, TaskID: task, Product: product, Quantity: qty, Total: out.Business["total"].(int64), Expires: out.CreatedAt + 30}
	return out, nil
}

func (w *testBuyer) Order(ctx context.Context, actor, task, quote string) (procurement.Execution, error) {
	w.orders.Add(1)
	if w.onOrder != nil {
		w.onOrder()
	}
	out := approved(actor, task, strings.TrimPrefix(quote, "quote-"), procurement.OrderCreate)
	if w.interrupt || ctx.Err() != nil {
		return procurement.Execution{SubmittedHash: out.SubmittedHash}, fmt.Errorf("private transport diagnostic")
	}
	if quote == "quote-P2" {
		out.Allow, out.Code, out.Reason = false, protocol.PolicyDenied, procurement.AmountLimitExceeded
		return out, protocol.Deny(out.Reason, "")
	}
	out.Order = &procurement.Order{ID: "order", Actor: out.Actor, TaskID: task, QuoteID: quote, Total: 80000, RequestHash: out.SubmittedHash, CreatedAt: out.CreatedAt}
	return out, nil
}

type replyModel func(context.Context, http.ResponseWriter, conversation)

func testRunner(t *testing.T, model replyModel) (*Runner, Request) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var input conversation
		if req.Method != http.MethodPost || req.URL.Path != "/v1/chat/completions" || req.Header.Get("Authorization") != "Bearer private-example-value" ||
			json.NewDecoder(req.Body).Decode(&input) != nil || input.Name != "local-model" || len(input.Tools) != 3 || input.Choice != "auto" {
			t.Error("invalid model request")
			http.Error(w, "unexpected request", 400)
			return
		}
		model(req.Context(), w, input)
	}))
	t.Cleanup(srv.Close)
	setModel(t)
	t.Setenv("LLM_BASE_URL", srv.URL+"/v1/")
	r := New(Options{Root: t.TempDir(), Allocation: protocol.GenerateNonce(), Wallet: &testBuyer{}})
	t.Cleanup(r.Close)
	return r, Request{RunID: r.next, TaskID: "task", Goal: "private-goal"}
}

func finish(t *testing.T, r *Runner) Run {
	t.Helper()
	select {
	case <-r.current.done:
	case <-time.After(5 * time.Second):
		t.Fatal("model run did not end")
	}
	got, err := r.Status(t.Context())
	if err != nil || got.Run == nil {
		t.Fatalf("missing run: %v", err)
	}
	return *got.Run
}

func tool(w http.ResponseWriter, id, name, args string) {
	fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"type":"function","id":%q,"function":{"name":%q,"arguments":%q}}]},"finish_reason":"tool_calls"}]}`, id, name, args)
}

func TestAtomicStartAndCancel(t *testing.T) {
	var launches atomic.Int32
	started := make(chan struct{}, 8)
	r, in := testRunner(t, func(ctx context.Context, _ http.ResponseWriter, _ conversation) {
		launches.Add(1)
		started <- struct{}{}
		<-ctx.Done()
	})
	ctx := t.Context()
	bad := in
	bad.TaskID = "expired"
	if _, err := r.Start(ctx, bad); protocol.CodeOf(err) != protocol.GrantExpired || launches.Load() != 0 {
		t.Fatalf("assignment: %v", err)
	}
	var group sync.WaitGroup
	for range 16 {
		group.Go(func() {
			s, err := r.Start(ctx, in)
			if err != nil || s.Run.RunID != in.RunID || s.Run.Actor != "B1" || s.NextRunID == in.RunID {
				t.Errorf("start: %v", err)
			}
		})
	}
	group.Wait()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("model did not start")
	}
	bad = in
	bad.Goal = "other"
	if _, err := r.Start(ctx, bad); protocol.CodeOf(err) != protocol.StateConflict {
		t.Fatal("changed input accepted")
	}
	next := bad
	next.RunID = r.next
	var clash *protocol.Error
	if _, err := r.Start(ctx, next); !errors.As(err, &clash) || clash.Code != protocol.StateConflict || clash.Reason != "RUN_BUSY" {
		t.Fatalf("second run: %v", err)
	}
	if _, err := r.Cancel(ctx, next.RunID); protocol.CodeOf(err) != protocol.StateConflict {
		t.Fatal("cancelled unrelated run")
	}
	for range 2 {
		group.Go(func() {
			s, err := r.Cancel(ctx, in.RunID)
			if err != nil || s.Run.Status != "cancelled" {
				t.Errorf("cancel: %v", err)
			}
		})
	}
	group.Wait()
	if s, err := r.Start(ctx, in); err != nil || s.Run.Status != "cancelled" || launches.Load() != 1 {
		t.Fatal("restarted cancelled request")
	}
	if _, err := r.Start(ctx, next); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Start(ctx, in); !errors.As(err, &clash) || clash.Code != protocol.StateConflict || clash.Reason != "RUN_CONFLICT" {
		t.Fatalf("stale run: %v", err)
	}
	r.Close()
	if r.current.run.Status != "cancelled" {
		t.Fatal("close did not drain this run")
	}
	if _, err := r.Start(ctx, in); protocol.CodeOf(err) != protocol.StateUnavailable {
		t.Fatal("closed service accepted run")
	}
}

func TestAcceptedCancelKeepsReceiptAfterNextStart(t *testing.T) {
	r, next := testRunner(t, func(ctx context.Context, _ http.ResponseWriter, _ conversation) {
		<-ctx.Done()
	})
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	firstCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	first := &session{run: Run{RunID: "first", TaskID: "task", Actor: "B1", Status: "running"},
		cancel: cancel, done: make(chan struct{})}
	r.current = first
	reply := make(chan State, 1)
	go func() {
		state, err := r.Cancel(ctx, "first")
		if err != nil {
			t.Errorf("accepted cancellation: %v", err)
		}
		reply <- state
	}()
	<-firstCtx.Done()

	// The order completes during cancellation. Start the next run while the
	// first run's terminal activity is still being delivered.
	order, err := r.opt.Wallet.Order(ctx, "B1", "task", "quote-P1")
	if err != nil {
		t.Error(err)
	}
	r.mu.Lock()
	first.run.Steps = []Step{{Tool: "create_order", Code: "ALLOW", Execution: &order}}
	first.run.Status = "cancelled"
	r.mu.Unlock()
	second, err := r.Start(ctx, next)
	close(first.done)
	got := <-reply
	if err != nil {
		t.Fatal(err)
	}
	if got.NextRunID != next.RunID || got.Run == nil || got.Run.RunID != "first" || got.Run.Status != "cancelled" || len(got.Run.Steps) != 1 {
		t.Fatalf("missing original cancellation: %+v", got)
	}
	if out := got.Run.Steps[0].Execution; out == nil || out.Order == nil || out.Order.ID != "order" || out.Order.Total != 80000 {
		t.Fatalf("missing confirmed order: %+v", out)
	}
	if _, err := r.Cancel(ctx, "first"); protocol.CodeOf(err) != protocol.StateConflict {
		t.Fatalf("new cancellation of superseded run: %v", err)
	}
	current, err := r.Status(ctx)
	if err != nil || current.Run == nil || current.Run.RunID != next.RunID || current.Run.Status != "running" || current.NextRunID != second.NextRunID {
		t.Fatalf("unexpected current run: %+v %v", current, err)
	}
}

func TestModelTerminationAndRedaction(t *testing.T) {
	for _, tc := range []struct {
		name, status, stage string
		steps               int
	}{
		{"no order", "completed", "", 0},
		{"malformed", "failed", "model", 0},
		{"limit", "failed", "tool_limit", 12},
		{"timeout", "timeout", "", 0},
		{"model", "failed", "model", 0},
		{"oversized", "failed", "model", 0},
		{"wrong type", "failed", "model", 0},
		{"empty ID", "failed", "model", 0},
		{"repeated ID", "failed", "model", 1},
		{"unknown", "failed", "tools", 1},
		{"extra argument", "failed", "tools", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var launches atomic.Int32
			r, in := testRunner(t, func(ctx context.Context, w http.ResponseWriter, _ conversation) {
				n := launches.Add(1)
				switch tc.name {
				case "no order":
					fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"private-stop"},"finish_reason":"stop"}]}`)
				case "malformed":
					fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant"}}]}invalid`)
				case "limit":
					tool(w, fmt.Sprint(n), "list_catalog", "{}")
				case "timeout":
					<-ctx.Done()
				case "model":
					http.Error(w, "private-unavailable", 503)
				case "oversized":
					fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q}}]}`, strings.Repeat("x", maxResponse))
				case "wrong type":
					fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"type":"custom","id":"foreign"}]}}]}`)
				case "empty ID":
					tool(w, "", "list_catalog", "{}")
				case "repeated ID":
					tool(w, "same", "list_catalog", "{}")
				case "unknown":
					tool(w, "id", "private-tool", "{}")
				case "extra argument":
					tool(w, "id", "request_quote", `{"productId":"P1","taskId":"private-other"}`)
				}
			})
			var log bytes.Buffer
			r.opt.Logger = slog.New(slog.NewTextHandler(&log, nil))
			if tc.status == "timeout" {
				r.timeout = 100 * time.Millisecond
			}
			if launches.Load() != 0 {
				t.Fatal("startup triggered a model request")
			}
			if _, err := r.Start(t.Context(), in); err != nil {
				t.Fatal(err)
			}
			run := finish(t, r)
			r.Close()
			raw, _ := json.Marshal(r.snapshot())
			if run.Status != tc.status || run.Stage != tc.stage || len(run.Steps) != tc.steps || strings.Contains(string(raw)+log.String(), "private") {
				t.Errorf("unexpected outcome %+v or private output", run)
			}
			if r.opt.Wallet.(*testBuyer).orders.Load() != 0 {
				t.Fatal("unrequested order")
			}
		})
	}
}

func TestModelOrderAndInterruption(t *testing.T) {
	for _, tc := range []string{"allow", "over limit", "interrupted", "cancel during order"} {
		t.Run(tc, func(t *testing.T) {
			product := "P1"
			if tc == "over limit" {
				product = "P2"
			}
			r, in := testRunner(t, func(ctx context.Context, w http.ResponseWriter, c conversation) {
				last := c.Messages[len(c.Messages)-1]
				switch len(c.Messages) {
				case 2:
					if last.Role != "user" || !strings.Contains(last.Content, `"maxCents":100000`) || !strings.Contains(last.Content, "private-goal") {
						t.Error("goal or signed ceiling not supplied")
					}
					tool(w, "catalog", "list_catalog", "{}")
				case 4:
					var items []procurement.CatalogItem
					if last.Role != "tool" || last.ToolID != "catalog" || protocol.Decode([]byte(last.Content), &items) != nil ||
						!slices.Equal(items, procurement.CatalogItems()) {
						t.Errorf("unexpected catalog tool response: %+v", last)
					}
					tool(w, "quote", "request_quote", `{"productId":"`+product+`"}`)
				case 6:
					call := c.Messages[4].Calls[0]
					if call.Type != "function" || call.ID != "quote" || last.Role != "tool" || last.ToolID != call.ID ||
						!strings.Contains(last.Content, "quote-"+product) || strings.Contains(last.Content, "did:") || strings.Contains(last.Content, "requestHash") {
						t.Error("quote tool call or projection incorrect")
					}
					tool(w, "order", "create_order", `{"quoteId":"quote-`+product+`"}`)
				default:
					t.Error("continued after submitting order")
				}
			})
			wallet := r.opt.Wallet.(*testBuyer)
			wallet.interrupt = tc == "interrupted"
			if tc == "cancel during order" {
				wallet.onOrder = func() {
					r.mu.Lock()
					r.current.cancel()
					r.mu.Unlock()
				}
			}
			if _, err := r.Start(t.Context(), in); err != nil {
				t.Fatal(err)
			}
			run := finish(t, r)
			if len(run.Steps) != 3 || wallet.orders.Load() != 1 {
				t.Fatalf("bad order path %+v", run)
			}
			order := run.Steps[2]
			switch tc {
			case "interrupted":
				if run.Stage != "tools" || order.Code != "UNCONFIRMED" || order.Execution != nil || !protocol.ValidDigest(order.RequestHash) {
					t.Fatal(run)
				}
			case "over limit":
				if run.Status != "completed" || order.Execution == nil || order.Code != protocol.PolicyDenied || order.Execution.Reason != procurement.AmountLimitExceeded || order.Execution.Order != nil {
					t.Fatal(run)
				}
			default:
				if order.Execution == nil || order.Execution.Order == nil || (tc == "allow" && run.Status != "completed") || (tc == "cancel during order" && run.Status != "cancelled") {
					t.Fatal(run)
				}
			}
		})
	}
}

func TestRoundBindingsAndSingleOrder(t *testing.T) {
	ctx := t.Context()
	w := &testBuyer{}
	r := NewRound(w, "task", "did:B1")
	for _, args := range []string{`{"productId":"P1","quantity":1}`, `{"productId":"P1","productId":"P2"}`, `{"productId":"P1","actor":"B2"}`, `{"productId":"P1","taskId":"task"}`, `{"productId":"P3"}`, `null`} {
		step := r.Call(ctx, "request_quote", args)
		if step.Code != toolRejected || step.Execution != nil {
			t.Fatal(step)
		}
	}
	if step := r.Call(ctx, "request_quote", `{"productId":"P1"}`); step.Code != "ALLOW" {
		t.Fatal(step)
	}
	order := `{"quoteId":"quote-P1"}`
	for _, task := range []string{"task", "other"} {
		if step := NewRound(w, task, "did:B1").Call(ctx, "create_order", order); step.Code != toolRejected {
			t.Fatal(step)
		}
	}
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			if step := r.Call(ctx, "create_order", order); step.Code != "ALLOW" || step.Execution.Order == nil {
				t.Error(step)
			}
		})
	}
	group.Wait()
	if w.orders.Load() != 1 {
		t.Fatal("repeated order submitted")
	}
}

func TestRoundRejectsMismatchedGatewayEvidence(t *testing.T) {
	hash := protocol.DigestBytes([]byte("original"))
	want := procurement.Quote{ID: "Q1", Actor: "buyer-did", TaskID: "T", Quantity: 1, Product: "P1", Total: 80000}
	fixture := func() procurement.Execution {
		return procurement.Execution{
			SubmittedHash: hash,
			Decision: framework.Decision{ID: "D1", Code: "ALLOW", Allow: true, RequestHash: hash,
				TaskID: want.TaskID, Actor: want.Actor, Action: procurement.OrderCreate,
				Business: protocol.Attributes{"product": "P1", "amount": 80000, "total": 80000, "quantity": 1}},
			Order: &procurement.Order{ID: "O1", Actor: want.Actor, TaskID: want.TaskID, QuoteID: "Q1", Total: 80000, RequestHash: hash},
		}
	}
	if !matchesExecution(procurement.OrderCreate, want, fixture(), nil) {
		t.Fatal("valid receipt rejected")
	}
	for name, change := range map[string]func(*procurement.Execution){
		"task":     func(e *procurement.Execution) { e.TaskID = "T2" },
		"action":   func(e *procurement.Execution) { e.Action = procurement.QuoteRead },
		"actor":    func(e *procurement.Execution) { e.Actor = "" },
		"amount":   func(e *procurement.Execution) { e.Business["amount"] = 0 },
		"quantity": func(e *procurement.Execution) { e.Business["quantity"] = "1" },
		"quote":    func(e *procurement.Execution) { e.Order.QuoteID = "Q2" },
		"order":    func(e *procurement.Execution) { e.Order.ID = "" },
		"digest":   func(e *procurement.Execution) { e.Order.RequestHash = "other" },
		"receipt":  func(e *procurement.Execution) { e.Order = nil },
	} {
		out := fixture()
		change(&out)
		var step Step
		step.observe(procurement.OrderCreate, want, out, nil)
		if step.Code != "UNCONFIRMED" || step.Execution != nil || step.RequestHash != hash {
			t.Errorf("%s: %+v", name, step)
		}
	}
}

func TestControlRejectsActorAndWrongAllocation(t *testing.T) {
	r, in := testRunner(t, func(_ context.Context, w http.ResponseWriter, _ conversation) {
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"stop"}}]}`)
	})
	b := r.Handler("admin", http.NotFoundHandler())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("X-Grad-Allocation", r.opt.Allocation)
		b.ServeHTTP(w, req)
	}))
	defer srv.Close()
	ctx := t.Context()
	if _, err := NewClient(srv.URL, "admin", "other").Start(ctx, in); err == nil {
		t.Fatal("wrong allocation accepted")
	}
	if _, err := NewClient(srv.URL, "wrong", r.opt.Allocation).Start(ctx, in); protocol.CodeOf(err) != protocol.Unauthorized {
		t.Fatal("missing credential check")
	}
	c := NewClient(srv.URL, "admin", r.opt.Allocation)
	if _, err := c.exchange(ctx, "runs", map[string]string{"actor": "B1", "taskId": in.TaskID, "goal": in.Goal, "runId": in.RunID}); protocol.CodeOf(err) != protocol.InvalidSchema {
		t.Fatalf("obsolete actor accepted: %v", err)
	}
	if state, err := c.Status(ctx); err != nil || state.Run != nil {
		t.Fatal("invalid run launched")
	}
	if state, err := c.Start(ctx, in); err != nil || state.Run.Actor != "B1" {
		t.Fatal(err)
	}
	finish(t, r)
}

type blockedOrderActivity struct {
	slog.Handler
	blocked, release chan struct{}
}

func (h blockedOrderActivity) Handle(context.Context, slog.Record) error {
	select {
	case <-h.blocked:
	default:
		close(h.blocked)
		<-h.release
	}
	return nil
}

func TestCancelReturnsWhileOrderActivityIsPending(t *testing.T) {
	r, in := testRunner(t, func(_ context.Context, w http.ResponseWriter, c conversation) {
		if len(c.Messages) == 2 {
			tool(w, "quote", "request_quote", `{"productId":"P1"}`)
		} else {
			tool(w, "order", "create_order", `{"quoteId":"quote-P1"}`)
		}
	})
	h := blockedOrderActivity{Handler: slog.Default().Handler(), blocked: make(chan struct{}), release: make(chan struct{})}
	defer close(h.release)
	r.opt.Wallet.(*testBuyer).onOrder = func() {
		r.opt.Logger = slog.New(h)
		r.current.cancel()
	}
	ctx, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	if _, err := r.Start(ctx, in); err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.blocked:
	case <-ctx.Done():
		t.Fatal("order was never logged")
	}
	result, err := r.Cancel(ctx, in.RunID)
	if err != nil || result.Run.Status != "cancelled" || len(result.Run.Steps) != 2 || result.Run.Steps[1].Execution.Order == nil {
		t.Fatalf("missing order receipt before activity completion: %+v %v", result, err)
	}
}
