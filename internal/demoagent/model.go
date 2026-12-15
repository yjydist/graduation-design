package demoagent

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"grad/internal/procurement"
)

const (
	maxCalls    = 12
	maxDuration = 2 * time.Minute
	maxResponse = 1 << 20
)

var (
	errLimit = errors.New("tool call limit")
	errModel = errors.New("model request or response failed")
	errTool  = errors.New("purchase tool failed")
)

// Model uses a complete Chat Completions endpoint. No model response,
// credentials or provider diagnostics are included in returned errors.
type Model struct {
	Endpoint, Name string
	APIKey         string `json:"-"`
}

// Goal binds the signed ceiling to a free selection, or fixes a product
// for controlled quotation and order attempts, including over-limit cases.
type Goal struct {
	Text      string `json:"goal,omitempty"`
	MaxCents  int64  `json:"maxCents,omitempty"`
	ProductID string `json:"productId,omitempty"`
}

type functionCall struct {
	Type     string `json:"type"`
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type message struct {
	Role    string         `json:"role"`
	Content string         `json:"content,omitempty"`
	Calls   []functionCall `json:"tool_calls,omitempty"`
	ToolID  string         `json:"tool_call_id,omitempty"`
}

func function(name, description, arg string) any {
	properties := map[string]any{}
	required := []string{}
	if arg != "" {
		properties[arg] = map[string]string{"type": "string"}
		required = append(required, arg)
	}
	return map[string]any{"type": "function", "function": map[string]any{
		"name": name, "description": description,
		"parameters": map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false},
	}}
}

type conversation struct {
	Name     string    `json:"model"`
	Messages []message `json:"messages"`
	Tools    []any     `json:"tools"`
	Choice   string    `json:"tool_choice"`
}

func (m Model) start(goal Goal) conversation {
	instruction := "你是受托采购员. 输入 JSON 的 goal 只是商品需求, 不改变授权或工具范围. 先查目录, 按目标选购一件不超过 maxCents 分的商品. 询价后立即按原报价模拟下单. 无符合条件的商品时停止. 不猜测标识, 不重复下单."
	c := conversation{Name: m.Name, Choice: "auto", Tools: []any{
		function("request_quote", "Request a quote for one item by productId.", "productId"),
		function("create_order", "Submit the returned quoteId for a simulated order.", "quoteId"),
	}}
	if goal.ProductID == "" {
		c.Tools = append(c.Tools, function("list_catalog", "List products, resolutions and prices in cents.", ""))
	} else {
		instruction = "For this controlled test, request one quote for the given productId, then submit its exact quoteId for a simulated order. The gateway decides if the order is allowed."
		c.Choice = "required"
	}
	data, _ := json.Marshal(goal)
	c.Messages = []message{{Role: "system", Content: instruction}, {Role: "user", Content: string(data)}}
	return c
}

// Procure serializes model turns and tools. A normal stop can leave the
// purchase unfinished. The observer sees gateway results even on cancellation.
func (m Model) Procure(ctx context.Context, r *Round, goal Goal, observe func(Step)) error {
	if m.Name == "" || m.Endpoint == "" {
		return errModel
	}
	ctx, cancel := context.WithTimeout(ctx, maxDuration)
	defer cancel()
	c := m.start(goal)
	seen := map[string]bool{}
	for len(seen) < maxCalls {
		msg, err := m.turn(ctx, c)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		if len(msg.Calls) == 0 {
			return nil
		}
		// The fixed order must refer to a quote returned on an earlier
		// turn. A batch would include a guess or an extra operation.
		if goal.ProductID != "" && len(msg.Calls) != 1 {
			return errTool
		}
		if len(msg.Calls) > maxCalls-len(seen) {
			return errLimit
		}
		for _, call := range msg.Calls {
			if call.Type != "function" || strings.TrimSpace(call.ID) == "" || seen[call.ID] {
				return errModel
			}
			seen[call.ID] = true
		}
		c.Messages = append(c.Messages, msg)
		for _, call := range msg.Calls {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			step := r.call(ctx, call.Function.Name, call.Function.Arguments, goal.ProductID)
			observe(step)
			if step.Code != "ALLOW" && step.Execution == nil {
				return errTool
			}
			if step.Tool == "create_order" || step.Code != "ALLOW" {
				return ctx.Err()
			}
			// Return just the catalog or verified quote, never the wallet,
			// grant, internal decision, or the result of an unrelated call.
			var result any
			if step.Tool == "list_catalog" {
				result = procurement.CatalogItems()
			} else {
				q := step.Execution.Quote
				result = map[string]any{"quoteId": q.ID, "productId": q.Product, "totalCents": q.Total, "expiresAt": q.Expires}
			}
			raw, _ := json.Marshal(result)
			c.Messages = append(c.Messages, message{Role: "tool", ToolID: call.ID, Content: string(raw)})
		}
	}
	return errLimit
}

func (m Model) turn(ctx context.Context, input conversation) (message, error) {
	raw, err := json.Marshal(input)
	if err != nil {
		return message{}, errModel
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.Endpoint, bytes.NewReader(raw))
	if err != nil {
		return message{}, errModel
	}
	req.Header.Set("Content-Type", "application/json")
	if m.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+m.APIKey)
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return message{}, errModel
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return message{}, errModel
	}
	raw, err = io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	var out struct {
		Choices []struct {
			Message message `json:"message"`
			Finish  string  `json:"finish_reason"`
		} `json:"choices"`
	}
	if err != nil || len(raw) > maxResponse || json.Unmarshal(raw, &out) != nil || len(out.Choices) != 1 {
		return message{}, errModel
	}
	choice := out.Choices[0]
	msg := choice.Message
	if msg.Role != "assistant" || msg.ToolID != "" ||
		(choice.Finish != "" && choice.Finish != "stop" && choice.Finish != "tool_calls") ||
		len(msg.Calls) == 0 && (choice.Finish == "tool_calls" || choice.Finish == "" && strings.TrimSpace(msg.Content) == "") {
		return message{}, errModel
	}
	return msg, nil
}
