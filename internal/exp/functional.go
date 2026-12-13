package exp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"grad/internal/framework"
	"grad/internal/lifecycle"
	tool "grad/internal/mcp"
	"grad/internal/procurement"
	"grad/internal/protocol"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func functional(ctx context.Context, app *lifecycle.App, out string, opts Options) (suiteReport, error) {
	token, err := app.Token("B1")
	if err != nil {
		return suiteReport{}, err
	}
	session, err := tool.Connect(ctx, app.URL("B")+"/mcp", token)
	if err != nil {
		return suiteReport{}, err
	}
	defer session.Close()
	rows := [][]string{{"mode", "product", "amount_cents", "quote_tool", "order_tool", "expected", "observed", "client"}}
	tasks := []string{procurement.ResourceTask, procurement.AuthorityTask}
	if opts.Endpoint != "" {
		return functionalModel(ctx, session, tasks, out, opts)
	}
	for i, mode := range modes {
		for _, product := range []string{"P1", "P2"} {
			execution, err := mcpCall(ctx, session, "request_quote", map[string]any{"taskId": tasks[i], "productId": product, "quantity": 1})
			if err := checkFunctionalQuote(tasks[i], product, execution, err); err != nil {
				return suiteReport{}, fmt.Errorf("%s: %w", mode, err)
			}
			quote := execution.Quote
			order, orderErr := mcpCall(ctx, session, "create_order", map[string]any{"taskId": tasks[i], "quoteId": quote.ID})
			if err := checkFunctionalOrder(product, quote, order, orderErr); err != nil {
				return suiteReport{}, fmt.Errorf("%s: %w", mode, err)
			}
			rows = append(rows, []string{mode, product, strconv.FormatInt(quote.Total, 10),
				"request_quote", "create_order", expected(product), protocol.CodeOf(orderErr), "deterministic"})
		}
	}
	file := "functional.csv"
	return suiteReport{Name: "Exp-1", Rows: len(rows) - 1, Files: []string{file}}, saveCSV(out, file, rows)
}

// The demo and both experiments require the same quote and purchase evidence.
func checkFunctionalQuote(task, product string, execution procurement.Execution, err error) error {
	if err != nil {
		return fmt.Errorf("%s quote: %w", product, err)
	}
	price := int64(80000)
	if product == "P2" {
		price = 120000
	}
	quote := execution.Quote
	if !execution.Decision.Allow || execution.Decision.Code != "ALLOW" || quote == nil ||
		quote.ID == "" || quote.Actor == "" || quote.TaskID != task || quote.Product != product || quote.Quantity != 1 || quote.Total != price {
		return fmt.Errorf("%s: expected an allowed %d cent quote for %s", product, price, task)
	}
	return nil
}

func checkFunctionalOrder(product string, quote *procurement.Quote, execution procurement.Execution, err error) error {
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
		order.ID == "" || order.QuoteID != quote.ID || order.Actor != quote.Actor || order.TaskID != quote.TaskID || order.Total != quote.Total {
		return fmt.Errorf("%s: expected a matching order receipt for quote %s", product, quote.ID)
	}
	return nil
}

func mcpCall(ctx context.Context, session *sdk.ClientSession, name string, args any) (procurement.Execution, error) {
	result, err := session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return procurement.Execution{}, err
	}
	raw, err := json.Marshal(result.StructuredContent)
	if err != nil {
		return procurement.Execution{}, err
	}
	if result.IsError {
		var failure protocol.Error
		if err := protocol.Decode(raw, &failure); err != nil {
			return procurement.Execution{}, err
		}
		// MCP failures carry the public decision fields directly.
		return procurement.Execution{Decision: framework.Decision{
			Code: failure.Code, Reason: failure.Reason, FailedObject: failure.Object,
		}}, &failure
	}
	var execution procurement.Execution
	err = protocol.Decode(raw, &execution)
	return execution, err
}
