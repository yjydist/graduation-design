package exp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"

	"grad/internal/procurement"
	"grad/internal/protocol"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type modelTool struct {
	Type     string `json:"type"`
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type modelMessage struct {
	Role    string      `json:"role"`
	Content string      `json:"content,omitempty"`
	Calls   []modelTool `json:"tool_calls,omitempty"`
	ToolID  string      `json:"tool_call_id,omitempty"`
}

func functionalModel(ctx context.Context, session *sdk.ClientSession, tasks []string, out string, options Options) (suiteReport, error) {
	if options.Model == "" {
		return suiteReport{}, fmt.Errorf("--model is required with --openai-endpoint")
	}
	list, err := session.ListTools(ctx, nil)
	if err != nil {
		return suiteReport{}, err
	}
	var tools []any
	for _, tool := range list.Tools {
		if tool.Name == "request_quote" || tool.Name == "create_order" {
			tools = append(tools, map[string]any{"type": "function", "function": map[string]any{
				"name": tool.Name, "description": tool.Description, "parameters": tool.InputSchema,
			}})
		}
	}
	rows := [][]string{{"mode", "product", "amount_cents", "quote_tool", "order_tool", "expected", "observed", "client"}}
	client := &http.Client{Timeout: 45 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for i, task := range tasks {
		for _, product := range []string{"P1", "P2"} {
			messages := []modelMessage{{Role: "user", Content: fmt.Sprintf("For task %s, request a quote for quantity 1 of %s and place an order with the returned quote. Use the two tools.", task, product)}}
			var quote *procurement.Quote
			done := false
			for turn := 0; turn < 6 && !done; turn++ {
				message, err := modelTurn(ctx, client, options, messages, tools)
				if err != nil {
					return suiteReport{}, err
				}
				if len(message.Calls) == 0 {
					break
				}
				messages = append(messages, message)
				for _, call := range message.Calls {
					var args map[string]any
					if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
						return suiteReport{}, err
					}
					name := call.Function.Name
					if args["taskId"] != task {
						return suiteReport{}, fmt.Errorf("model changed experiment task")
					}
					switch name {
					case "request_quote":
						if quote != nil || args["productId"] != product || args["quantity"] != float64(1) {
							return suiteReport{}, fmt.Errorf("model changed the quotation input")
						}
					case "create_order":
						if quote == nil || args["quoteId"] != quote.ID {
							return suiteReport{}, fmt.Errorf("model changed the order input")
						}
					default:
						return suiteReport{}, fmt.Errorf("model requested a tool outside the experiment")
					}
					execution, callErr := mcpCall(ctx, session, name, args)
					if name == "request_quote" {
						if err := checkFunctionalQuote(task, product, execution, callErr); err != nil {
							return suiteReport{}, err
						}
						quote = execution.Quote
						raw, err := json.Marshal(map[string]any{"code": execution.Decision.Code, "quoteId": quote.ID, "totalCents": quote.Total})
						if err != nil {
							return suiteReport{}, err
						}
						messages = append(messages, modelMessage{Role: "tool", ToolID: call.ID, Content: string(raw)})
						continue
					}
					if err := checkFunctionalOrder(product, quote, execution, callErr); err != nil {
						return suiteReport{}, err
					}
					rows = append(rows, []string{modes[i], product, strconv.FormatInt(quote.Total, 10), "request_quote", "create_order",
						expected(product), protocol.CodeOf(callErr), "openai-compatible"})
					done = true
					break
				}
			}
			if !done {
				return suiteReport{}, fmt.Errorf("model did not finish %s %s", modes[i], product)
			}
		}
	}
	file := "functional.csv"
	return suiteReport{Name: "Exp-1", Rows: len(rows) - 1, Files: []string{file}}, saveCSV(out, file, rows)
}

func modelTurn(ctx context.Context, client *http.Client, opts Options, messages []modelMessage, tools []any) (modelMessage, error) {
	raw, err := json.Marshal(map[string]any{"model": opts.Model, "messages": messages, "tools": tools, "tool_choice": "required"})
	if err != nil {
		return modelMessage{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, opts.Endpoint, bytes.NewReader(raw))
	if err != nil {
		return modelMessage{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if key := os.Getenv("OPENAI_API_KEY"); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := client.Do(req)
	if err != nil {
		return modelMessage{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return modelMessage{}, fmt.Errorf("model endpoint returned %d", resp.StatusCode)
	}
	var output struct {
		Choices []struct {
			Message modelMessage `json:"message"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&output); err != nil {
		return modelMessage{}, err
	}
	if len(output.Choices) == 0 {
		return modelMessage{}, fmt.Errorf("model returned no completion")
	}
	message := output.Choices[0].Message
	if message.Role != "assistant" {
		return modelMessage{}, fmt.Errorf("expected assistant completion")
	}
	for _, call := range message.Calls {
		if call.Type != "function" || call.ID == "" {
			return modelMessage{}, fmt.Errorf("expected a function tool call with an ID")
		}
	}
	return message, nil
}
