package exp

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	"grad/internal/lifecycle"
	tool "grad/internal/mcp"
	"grad/internal/protocol"
	"grad/internal/service"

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
	tasks := []string{service.ResourceTask, service.AuthorityTask}
	if opts.Endpoint != "" {
		return functionalModel(ctx, session, tasks, out, opts)
	}
	for i, mode := range modes {
		for _, product := range []string{"P1", "P2"} {
			quote, code, err := mcpCall(ctx, session, "request_quote", map[string]any{"taskId": tasks[i], "productId": product, "quantity": 1})
			if err != nil || code != "ALLOW" || quote.Quote == nil {
				return suiteReport{}, fmt.Errorf("quote %s/%s: %s %v", mode, product, code, err)
			}
			order, code, err := mcpCall(ctx, session, "create_order", map[string]any{"taskId": tasks[i], "quoteId": quote.Quote.ID})
			if err != nil || code != expected(product) || product == "P1" && order.Order == nil {
				return suiteReport{}, fmt.Errorf("order %s/%s = %s %v", mode, product, code, err)
			}
			rows = append(rows, []string{mode, product, strconv.FormatInt(quote.Quote.Total, 10),
				"request_quote", "create_order", expected(product), code, "deterministic"})
		}
	}
	file := "functional.csv"
	return suiteReport{"Exp-1", len(rows) - 1, []string{file}}, saveCSV(out, file, rows)
}

func mcpCall(ctx context.Context, session *sdk.ClientSession, name string, args any) (service.Execution, string, error) {
	result, err := session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return service.Execution{}, "", err
	}
	raw, err := json.Marshal(result.StructuredContent)
	if err != nil {
		return service.Execution{}, "", err
	}
	if result.IsError {
		var failure struct {
			Code string `json:"code"`
		}
		if err := protocol.Decode(raw, &failure); err != nil {
			return service.Execution{}, "", err
		}
		return service.Execution{}, failure.Code, nil
	}
	var execution service.Execution
	if err := protocol.Decode(raw, &execution); err != nil {
		return execution, "", err
	}
	return execution, execution.Decision.Code, nil
}
