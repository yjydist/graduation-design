package domain

import (
	"context"
	"encoding/json"
	"errors"

	"grad/framework/gateway"
	"grad/framework/wallet"
	"grad/protocol"
	"grad/protocol/registry"
)

const (
	QuoteRead   = "quote.read"
	OrderCreate = "order.create"
	QuotesURI   = "urn:grad:resource:C:quotes"
	OrdersURI   = "urn:grad:resource:C:orders"

	SupplierID = "urn:grad:supplier:C"
	Currency   = "CNY"
	ProductP1  = "urn:grad:product:P1"
	ProductP2  = "urn:grad:product:P2"

	CodeAmountLimit = "AMOUNT_LIMIT_EXCEEDED"
	CodeAmount      = "AMOUNT_MISMATCH"
	CodeQuoteScope  = "QUOTE_SCOPE_MISMATCH"
	CodeQuoteExpiry = "QUOTE_EXPIRED"
	CodePrice       = "PRICE_UNAVAILABLE"
)

var ErrQuoteMissing = errors.New("quote not found")

type Product struct {
	ID             string `json:"productId"`
	UnitPriceMinor int64  `json:"unitPriceMinor"`
}

func Catalog() []Product {
	return []Product{{ProductP1, 80000}, {ProductP2, 120000}}
}

type Terms struct {
	SupplierID string `json:"supplierId"`
	ProductID  string `json:"productId"`
	Quantity   int64  `json:"quantity"`
	Currency   string `json:"currency"`
}

func (t Terms) validate() error {
	if t.SupplierID != SupplierID || t.Currency != Currency || t.Quantity < 1 ||
		(t.ProductID != ProductP1 && t.ProductID != ProductP2) {
		return registry.NewError(protocol.ErrCodeInvalidSchema, "invalid procurement terms")
	}
	return nil
}

type OrderInput struct {
	Terms
	QuoteID     string `json:"quoteId"`
	AmountMinor int64  `json:"amountMinor"`
}

type Quote struct {
	Terms
	QuoteID          string `json:"quoteId"`
	TaskID           string `json:"taskId"`
	Actor            string `json:"actor"`
	UnitPriceMinor   int64  `json:"unitPriceMinor"`
	TotalAmountMinor int64  `json:"totalAmountMinor"`
	IssuedAt         int64  `json:"issuedAt"`
	ValidUntil       int64  `json:"validUntil"`
}

type Order struct {
	Terms
	OrderID          string `json:"orderId"`
	QuoteID          string `json:"quoteId"`
	TaskID           string `json:"taskId"`
	Actor            string `json:"actor"`
	TotalAmountMinor int64  `json:"totalAmountMinor"`
	IdempotencyKey   string `json:"idempotencyKey"`
	Status           string `json:"status"`
	CreatedAt        int64  `json:"createdAt"`
}

// ActionStore reads facts without locks during preliminary authorization. In
// the gateway transaction it locks price and order inputs until commit.
type ActionStore interface {
	Price(context.Context, string) (int64, error)
	Quote(context.Context, string) (Quote, error)
	LockQuote(context.Context, string) (Quote, error)
	CheckOrderAdmission(context.Context, string) error
	InsertQuote(context.Context, Quote, string) error
	InsertOrder(context.Context, Order, string) error
}

type actions struct {
	store ActionStore
}

func Actions(store ActionStore) []gateway.ActionRegistration {
	handler := actions{store: store}
	return []gateway.ActionRegistration{
		{Resource: QuotesURI, Action: QuoteRead, Handler: gateway.ActionHandlerFunc(handler.quote), ExemptConstraints: ExemptActionConstraints(QuotesURI, QuoteRead), ResultExpiryCode: CodeQuoteExpiry},
		{Resource: OrdersURI, Action: OrderCreate, Handler: gateway.ActionHandlerFunc(handler.order), ConstraintErrors: map[string]string{"amountMinor": CodeAmountLimit}},
	}
}

// RetryOrderDenial identifies no-effect outcomes that permit reauthorization
// after a state change or a new quote. The wallet requires a recorded decision
// before it can replace the denied request.
func RetryOrderDenial(code string) bool {
	return code == protocol.ErrCodeAncestorInactive || code == protocol.ErrCodePolicyDenied || code == CodeQuoteExpiry
}

// ExemptActionConstraints places the shared client and server exception on the
// route: price discovery has no amount input and all other terms still apply.
func ExemptActionConstraints(resource, action string) []string {
	if resource == QuotesURI && action == QuoteRead {
		return []string{"amountMinor"}
	}
	return nil
}

// ValidateActionResult confirms the supplier reply belongs to the original
// request before the wallet records successful delivery.
func ValidateActionResult(req protocol.AccessRequest, reply *protocol.ExecuteResponse) error {
	invalid := registry.NewError(protocol.ErrCodeBindingMismatch, "supplier result does not confirm the request")
	if reply == nil || reply.Code != gateway.DecisionAllow || reply.DecisionID == "" {
		return invalid
	}
	switch req.Action {
	case QuoteRead:
		var terms Terms
		var quote Quote
		if protocol.DecodeStrictJSON(req.Payload, &terms) != nil || protocol.DecodeStrictJSON(reply.Result, &quote) != nil ||
			quote.QuoteID == "" || quote.Actor != req.Actor || quote.TaskID != req.TaskID || quote.Terms != terms ||
			quote.IssuedAt <= 0 || quote.ValidUntil <= quote.IssuedAt || quote.ValidUntil-quote.IssuedAt > 300 ||
			terms.Quantity < 1 || quote.UnitPriceMinor < 1 || quote.UnitPriceMinor > protocol.MaxSafeInt/terms.Quantity ||
			quote.TotalAmountMinor != quote.UnitPriceMinor*terms.Quantity {
			return invalid
		}
	case OrderCreate:
		var input OrderInput
		var order Order
		if protocol.DecodeStrictJSON(req.Payload, &input) != nil || protocol.DecodeStrictJSON(reply.Result, &order) != nil ||
			order.OrderID == "" || order.Actor != req.Actor || order.TaskID != req.TaskID || order.Terms != input.Terms ||
			order.QuoteID != input.QuoteID || order.TotalAmountMinor != input.AmountMinor || order.IdempotencyKey != req.IdempotencyKey ||
			order.Status != "CREATED" || order.CreatedAt <= 0 {
			return invalid
		}
	default:
		return invalid
	}
	return nil
}

func (h actions) quote(ctx context.Context, input gateway.ActionRequest) (gateway.PreparedAction, error) {
	var terms Terms
	if err := protocol.DecodeStrictJSON(input.Request.Payload, &terms); err != nil {
		return gateway.PreparedAction{}, err
	}
	if err := terms.validate(); err != nil {
		return gateway.PreparedAction{}, err
	}
	price, err := h.store.Price(ctx, terms.ProductID)
	if err != nil {
		return gateway.PreparedAction{}, err
	}
	if price <= 0 || terms.Quantity > protocol.MaxSafeInt/price {
		return gateway.PreparedAction{}, registry.NewError(CodePrice, "catalog price unavailable")
	}
	return gateway.PreparedAction{
		Facts: facts(terms, 0),
		Execute: func(ctx context.Context, execution gateway.ActionExecution) (gateway.ActionResult, error) {
			quote := Quote{
				Terms: terms, QuoteID: protocol.NewUUID(), TaskID: input.Request.TaskID, Actor: input.Request.Actor,
				UnitPriceMinor: price, TotalAmountMinor: price * terms.Quantity,
				IssuedAt: execution.DecisionAt, ValidUntil: min(execution.DecisionAt+300, input.TaskDeadline),
			}
			if err := h.store.InsertQuote(ctx, quote, execution.DecisionID); err != nil {
				return gateway.ActionResult{}, err
			}
			raw, err := json.Marshal(quote)
			return gateway.ActionResult{ID: quote.QuoteID, Payload: raw, ValidUntil: quote.ValidUntil}, err
		},
	}, nil
}

func (h actions) order(ctx context.Context, input gateway.ActionRequest) (gateway.PreparedAction, error) {
	var orderInput OrderInput
	if err := protocol.DecodeStrictJSON(input.Request.Payload, &orderInput); err != nil {
		return gateway.PreparedAction{}, err
	}
	if err := orderInput.Terms.validate(); err != nil {
		return gateway.PreparedAction{}, err
	}
	readQuote := h.store.Quote
	if !input.Preliminary {
		if err := h.store.CheckOrderAdmission(ctx, input.Request.TaskID); err != nil {
			return gateway.PreparedAction{}, err
		}
		readQuote = h.store.LockQuote
	}
	quote, err := readQuote(ctx, orderInput.QuoteID)
	if errors.Is(err, ErrQuoteMissing) || (err == nil &&
		(quote.Actor != input.Request.Actor || quote.TaskID != input.Request.TaskID || quote.Terms != orderInput.Terms)) {
		return gateway.PreparedAction{}, registry.NewError(CodeQuoteScope, "quote is outside the current execution scope")
	}
	if err != nil {
		return gateway.PreparedAction{}, err
	}
	if quote.TotalAmountMinor != orderInput.AmountMinor {
		return gateway.PreparedAction{}, registry.NewError(CodeAmount, "amount does not match the quote")
	}
	return gateway.PreparedAction{
		Facts: facts(quote.Terms, quote.TotalAmountMinor), Deadline: quote.ValidUntil, DeadlineCode: CodeQuoteExpiry,
		Execute: func(ctx context.Context, execution gateway.ActionExecution) (gateway.ActionResult, error) {
			order := Order{
				Terms: quote.Terms, OrderID: protocol.NewUUID(), QuoteID: quote.QuoteID, TaskID: quote.TaskID,
				Actor: quote.Actor, TotalAmountMinor: quote.TotalAmountMinor, IdempotencyKey: input.Request.IdempotencyKey,
				Status: "CREATED", CreatedAt: execution.DecisionAt,
			}
			if err := h.store.InsertOrder(ctx, order, execution.DecisionID); err != nil {
				return gateway.ActionResult{}, err
			}
			raw, err := json.Marshal(order)
			return gateway.ActionResult{ID: order.OrderID, Payload: raw}, err
		},
	}, nil
}

func facts(terms Terms, amount int64) map[string]json.RawMessage {
	raw, _ := json.Marshal(struct {
		Terms
		Amount int64 `json:"amountMinor"`
	}{terms, amount})
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	return fields
}

// AmountLimit projects the effective procurement amount limit.
func AmountLimit(constraints protocol.Constraints) *int64 {
	constraint := constraints["amountMinor"]
	var limit int64
	if constraint.Operator != protocol.OperatorMax || json.Unmarshal(constraint.Value, &limit) != nil || limit <= 0 {
		return nil
	}
	return &limit
}

type WalletInspection struct {
	wallet.GrantView
	MaxAmountMinor *int64 `json:"maxAmountMinor,omitempty"`
}

// InspectWallet projects the narrowed amount limit for a claimed procurement task.
func InspectWallet(ctx context.Context, scope *wallet.ExecutionScope) (WalletInspection, error) {
	grant, err := scope.Inspect(ctx)
	if err != nil {
		return WalletInspection{}, err
	}
	return WalletInspection{GrantView: grant, MaxAmountMinor: AmountLimit(grant.EffectiveConstraints)}, nil
}
