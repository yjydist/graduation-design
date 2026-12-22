package exp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"

	"grad/internal/demoagent"
	"grad/internal/lifecycle"
	"grad/internal/procurement"
	"grad/internal/protocol"
)

func functional(ctx context.Context, app *lifecycle.App, out string, opts Options) (suiteReport, error) {
	buyer, err := app.Scene.WalletView(ctx, "B1")
	if err != nil {
		return suiteReport{}, err
	}
	return functionalCases(ctx, app.Scene, buyer.DID, out, opts)
}

type orderHistory interface {
	AuditHistory(context.Context, string, string) (procurement.AuditPage, error)
}

type functionalScene interface {
	purchaseScene
	orderHistory
}

func functionalCases(ctx context.Context, scene functionalScene, did, out string, opts Options) (suiteReport, error) {
	rows := [][]string{{"mode", "product", "amount_cents", "quote_tool", "order_tool", "expected", "observed", "client"}}
	if (opts.Endpoint == "") != (opts.Model == "") {
		return suiteReport{}, errors.New("both model and endpoint are required")
	}
	client := "deterministic"
	var model demoagent.Model
	if opts.Endpoint != "" {
		client = "openai-compatible"
		model = demoagent.Model{Endpoint: opts.Endpoint, Name: opts.Model, APIKey: os.Getenv("OPENAI_API_KEY")}
	}
	for _, mode := range modes {
		task := "functional-" + protocol.GenerateNonce()[:10]
		if _, err := scene.CreatePath(ctx, task, mode, 100000, 3, "B1"); err != nil {
			return suiteReport{}, fmt.Errorf("prepare %s path: %w", mode, err)
		}
		for _, product := range []string{"P1", "P2"} {
			quote, order, err := functionalPurchase(ctx, scene, did, task, product, model)
			if err != nil {
				return suiteReport{}, fmt.Errorf("%s %s: %w", mode, product, err)
			}
			if product == "P2" {
				if err := checkDeniedOrders(ctx, scene, task, map[string]bool{quote.ID: true}); err != nil {
					return suiteReport{}, fmt.Errorf("%s P2: %w", mode, err)
				}
			}
			rows = append(rows, []string{mode, product, strconv.FormatInt(quote.Total, 10), "request_quote", "create_order", expected(product), order.Code, client})
		}
	}
	file := "functional.csv"
	return suiteReport{Name: "Exp-1", Rows: len(rows) - 1, Files: []string{file}}, saveCSV(out, file, rows)
}

// A denial has no receipt. Independently check every committed order for
// this task against the rejected quotes before reporting success.
func checkDeniedOrders(ctx context.Context, history orderHistory, task string, denied map[string]bool) error {
	seen := make(map[string]bool)
	for before := ""; ; {
		page, err := history.AuditHistory(ctx, "orders", before)
		if err != nil {
			return fmt.Errorf("read orders for %s: %w", task, err)
		}
		for _, order := range page.Orders {
			if order.TaskID == task && denied[order.QuoteID] {
				return fmt.Errorf("order committed for denied quote %s in task %s", order.QuoteID, task)
			}
		}
		if page.Before == "" {
			return nil
		}
		if seen[page.Before] {
			return fmt.Errorf("repeated order history cursor for %s", task)
		}
		seen[page.Before] = true
		before = page.Before
	}
}

// The controlled model must actually request both operations. An early
// stop, including for the over-limit product, is not a gateway denial.
func functionalPurchase(ctx context.Context, wallet demoagent.BuyerWallet, did, task, product string, model demoagent.Model) (*procurement.Quote, procurement.Execution, error) {
	var quoted, ordered procurement.Execution
	var err error
	if model.Endpoint == "" {
		quoted, err = wallet.Quote(ctx, "B1", task, product, 1)
	} else {
		var steps []demoagent.Step
		round := demoagent.NewRound(wallet, task, did)
		err = model.Procure(ctx, round, demoagent.Goal{ProductID: product}, func(step demoagent.Step) { steps = append(steps, step) })
		if err != nil {
			return nil, ordered, err
		}
		if len(steps) != 2 || steps[0].Execution == nil || steps[1].Execution == nil || steps[0].Tool != "request_quote" || steps[1].Tool != "create_order" {
			return nil, ordered, fmt.Errorf("model did not complete quotation and order (tool calls=%d)", len(steps))
		}
		quoted, ordered = *steps[0].Execution, *steps[1].Execution
	}
	if err := checkFunctionalQuote(did, task, product, quoted, err); err != nil {
		return nil, ordered, err
	}
	quote := quoted.Quote
	if model.Endpoint == "" {
		ordered, err = wallet.Order(ctx, "B1", task, quote.ID)
	} else if !ordered.Allow {
		err = &protocol.Error{Code: ordered.Code, Reason: ordered.Reason, Object: ordered.FailedObject}
	}
	if err := checkFunctionalOrder(product, quote, ordered, err); err != nil {
		return nil, ordered, err
	}
	// Both Exp-1 clients submit through the wallet. Exp-4 times the gateway directly.
	if product == "P1" && ordered.SubmittedHash == "" {
		return nil, ordered, errors.New("P1: expected a valid matching request hash from wallet, decision and order")
	}
	return quote, ordered, nil
}

// Direct gateway calls have no wallet metadata. Whenever the wallet supplies
// its request digest, the decision must identify that exact request.
func matchesRequest(execution procurement.Execution) bool {
	return protocol.ValidDigest(execution.RequestHash) &&
		(execution.SubmittedHash == "" || execution.SubmittedHash == execution.RequestHash)
}

// A successful call needs a decision and a receipt for the same buyer and task.
func checkFunctionalQuote(did, task, product string, execution procurement.Execution, err error) error {
	if err != nil {
		return fmt.Errorf("%s quote: %w", product, err)
	}
	price := int64(80000)
	if product == "P2" {
		price = 120000
	}
	quote := execution.Quote
	if !execution.Decision.Allow || execution.Decision.Code != "ALLOW" || !matchesRequest(execution) || quote == nil || execution.Order != nil ||
		execution.Actor != did || execution.TaskID != task || execution.Action != procurement.QuoteRead ||
		quote.ID == "" || quote.Expires <= execution.CreatedAt || did == "" || quote.Actor != did ||
		quote.TaskID != task || quote.Product != product || quote.Quantity != 1 || quote.Total != price {
		return fmt.Errorf("%s: expected an allowed %d cent quote for %s", product, price, task)
	}
	return nil
}

func checkFunctionalOrder(product string, quote *procurement.Quote, execution procurement.Execution, err error) error {
	if quote == nil || quote.Product != product || execution.Actor != quote.Actor || execution.TaskID != quote.TaskID ||
		execution.Action != procurement.OrderCreate || execution.Quote != nil || !matchesRequest(execution) {
		return errors.Join(errors.New("order decision does not match product, buyer, task, action or request"), err)
	}
	if product == "P2" {
		var denial *protocol.Error
		if errors.As(err, &denial) {
			if !execution.Allow && execution.Order == nil && denial.Code == protocol.PolicyDenied &&
				denial.Reason == procurement.AmountLimitExceeded && execution.Code == denial.Code && execution.Reason == denial.Reason {
				return nil
			}
			return fmt.Errorf("%s: expected amount-limit denial without a receipt, got %s (%q)", product, denial.Code, denial.Reason)
		}
		return fmt.Errorf("%s: expected amount-limit denial, got %v", product, err)
	}
	if err != nil {
		return fmt.Errorf("%s order: %w", product, err)
	}
	order := execution.Order
	if !execution.Decision.Allow || execution.Decision.Code != "ALLOW" || order == nil ||
		order.RequestHash != execution.RequestHash ||
		order.ID == "" || order.QuoteID != quote.ID || order.Actor != quote.Actor || order.TaskID != quote.TaskID || order.Total != quote.Total {
		return fmt.Errorf("%s: expected a matching order receipt for quote %s", product, quote.ID)
	}
	return nil
}
