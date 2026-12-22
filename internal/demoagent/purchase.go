package demoagent

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	"grad/internal/procurement"
	"grad/internal/protocol"
)

// BuyerWallet issues B1's requests and returns the gateway decision, if known.
type BuyerWallet interface {
	Quote(context.Context, string, string, string, int64) (procurement.Execution, error)
	Order(context.Context, string, string, string) (procurement.Execution, error)
}

// Step is recorded before returning a tool response. A missing execution
// means no gateway decision could be attributed to this call.
type Step struct {
	Tool        string                 `json:"tool"`
	Code        string                 `json:"code"`
	ProductID   string                 `json:"productId,omitempty"`
	QuoteID     string                 `json:"quoteId,omitempty"`
	RequestHash string                 `json:"requestHash,omitempty"`
	Execution   *procurement.Execution `json:"execution,omitempty"`
	// Keep the exact quote selected from this round, even after later quotes.
	ordered *procurement.Quote
}

const (
	toolRejected = "TOOL_REJECTED"
	// OrderTimeout bounds how long an admitted order can delay shutdown.
	OrderTimeout = 15 * time.Second
)

// Round owns one task's quotes. The model cannot choose an identity, task,
// quantity or order amount. Serializing calls makes the first order final.
type Round struct {
	mu        sync.Mutex
	wallet    BuyerWallet
	task, did string
	quotes    map[string]procurement.Quote
	order     *Step
}

func NewRound(wallet BuyerWallet, taskID, did string) *Round {
	return &Round{wallet: wallet, task: taskID, did: did, quotes: make(map[string]procurement.Quote)}
}

// Call accepts only exact JSON objects. A rejected call never copies untrusted
// arguments into the status log. Only verified gateway evidence sets Execution.
func (r *Round) Call(ctx context.Context, name, arguments string) Step {
	return r.call(ctx, name, arguments, "")
}

func (r *Round) call(ctx context.Context, name, arguments, product string) Step {
	r.mu.Lock()
	defer r.mu.Unlock()
	step := Step{Tool: "unknown", Code: toolRejected}
	switch name {
	case "list_catalog", "request_quote", "create_order":
		step.Tool = name
	default:
		return step
	}
	var args map[string]string
	if ctx.Err() != nil || r.did == "" || !protocol.ValidRecordID(r.task) ||
		protocol.Decode([]byte(arguments), &args) != nil || args == nil {
		return step
	}
	switch name {
	case "list_catalog":
		if len(args) == 0 && product == "" && r.order == nil {
			step.Code = "ALLOW"
		}
	case "request_quote":
		id := args["productId"]
		price, found := procurement.ProductPrice(id)
		if len(args) != 1 || !found || r.order != nil || product != "" && (product != id || len(r.quotes) > 0) {
			return step
		}
		step.ProductID = id
		out, err := r.wallet.Quote(ctx, "B1", r.task, id, 1)
		expected := procurement.Quote{Actor: r.did, TaskID: r.task, Product: id, Quantity: 1, Total: price}
		step.observe(procurement.QuoteRead, expected, out, err)
		if step.Code == "ALLOW" {
			step.QuoteID = out.Quote.ID
			r.quotes[step.QuoteID] = *out.Quote
		}
	case "create_order":
		q, ok := r.quotes[args["quoteId"]]
		if len(args) != 1 || !ok || product != "" && q.Product != product {
			return step
		}
		if r.order != nil {
			if r.order.QuoteID == q.ID && r.order.Code == "ALLOW" {
				return *r.order
			}
			return step
		}
		// Drain an admitted order even on cancellation. The run deadline
		// still applies, and an inconclusive reply never permits a retry.
		until := time.Now().Add(OrderTimeout)
		if limit, ok := ctx.Deadline(); ok && limit.Before(until) {
			until = limit
		}
		orderCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), until)
		defer cancel()
		step.ProductID, step.QuoteID = q.Product, q.ID
		out, err := r.wallet.Order(orderCtx, "B1", r.task, q.ID)
		step.observe(procurement.OrderCreate, q, out, err)
		r.order = &step
	}
	return step
}

func (s *Step) observe(action string, q procurement.Quote, out procurement.Execution, err error) {
	if protocol.ValidDigest(out.SubmittedHash) {
		s.RequestHash = out.SubmittedHash
	}
	var failure *protocol.Error
	consistent := err == nil && out.Allow || !out.Allow && errors.As(err, &failure) &&
		failure.Code == out.Code && failure.Reason == out.Reason && failure.Object == out.FailedObject
	if !consistent || !matchesExecution(action, q, out, s.RequestHash) {
		s.Code = protocol.StateUnavailable
		if action == procurement.OrderCreate && (out.SubmittedHash != "" || out.HasDecision() || err == nil) {
			s.Code, s.ordered = "UNCONFIRMED", &q
		}
		return
	}
	s.Code, s.Execution = out.Code, &out
}

// A decision is evidence for this call only when it agrees with the wallet's
// request and any receipt. Early refusals precede holder verification.
func matchesExecution(action string, q procurement.Quote, out procurement.Execution, submitted string) bool {
	d := out.Decision
	if !protocol.ValidDigest(submitted) || !protocol.ValidRecordID(d.ID) || d.CreatedAt <= 0 ||
		d.StateMillis < 0 || d.CryptoMillis < 0 || d.TransactionMillis < 0 || slices.Contains(d.VerifiedDisclosures, "") ||
		d.TaskID != q.TaskID || d.Action != action || d.Allow != (d.Code == "ALLOW") {
		return false
	}
	if !d.Allow {
		if out.Quote != nil || out.Order != nil || !protocol.IsRejectionCode(d.Code) {
			return false
		}
		if d.Actor == "" {
			return d.RequestHash == "" && d.GrantID == "" && d.ChainHash == "" &&
				len(d.VerifiedDisclosures) == 0 && len(d.Business) == 0
		}
	}
	if d.Actor != q.Actor || d.RequestHash != submitted {
		return false
	}
	if !d.Allow && len(d.Business) == 0 {
		return true
	}
	amount := int64(0)
	if action == procurement.OrderCreate {
		amount = q.Total
	}
	if len(d.Business) != 4 || d.Business["product"] != q.Product ||
		!matchesNumber(d.Business["amount"], amount) || !matchesNumber(d.Business["total"], q.Total) ||
		!matchesNumber(d.Business["quantity"], q.Quantity) {
		return false
	}
	if !d.Allow {
		return true
	}
	if action == procurement.QuoteRead {
		v := out.Quote
		return out.Order == nil && v != nil && protocol.ValidRecordID(v.ID) && v.Actor == q.Actor && v.TaskID == q.TaskID &&
			v.Product == q.Product && v.Quantity == q.Quantity && v.Total == q.Total && v.Expires > d.CreatedAt
	}
	o := out.Order
	return out.Quote == nil && o != nil && protocol.ValidRecordID(o.ID) && o.Actor == q.Actor && o.TaskID == q.TaskID &&
		o.QuoteID == q.ID && o.Total == q.Total && o.RequestHash == d.RequestHash && o.CreatedAt > 0 && o.CreatedAt < q.Expires
}

// HTTP preserves exact JSON numbers, while a local gateway uses int64.
func matchesNumber(value any, expected int64) bool {
	if n, ok := value.(json.Number); ok {
		actual, err := n.Int64()
		return err == nil && actual == expected
	}
	return value == expected || value == int(expected)
}
