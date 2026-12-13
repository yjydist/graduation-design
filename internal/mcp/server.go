// Package mcp exposes a least-privilege Streamable HTTP tool surface.
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"grad/internal/framework"
	"grad/internal/procurement"
	"grad/internal/protocol"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type WalletTools interface {
	Authenticate(context.Context, string, string, ...string) (framework.TokenScope, error)
	WalletView(context.Context, string) (procurement.WalletView, error)
	Node() *framework.Node
	Delegate(context.Context, string, string, string, int64, string) (string, error)
	Replace(context.Context, string, string, string, string, int64, string) (string, error)
	RevokeDelegation(context.Context, string, string) error
	Quote(context.Context, string, string, string, int64) (procurement.Execution, error)
	Order(context.Context, string, string, string) (procurement.Execution, error)
	Decisions(context.Context, string) ([]framework.Decision, error)
}

type scopeKey struct{}

type delegationRequest struct {
	Task        string `json:"taskId"`
	Target      string `json:"target"`
	Amount      int64  `json:"maxAmount"`
	OperationID string `json:"operationId"`
}

type replacementRequest struct {
	OperationID string `json:"operationId"`
	Task        string `json:"taskId"`
	Old         string `json:"oldActor"`
	Target      string `json:"target"`
	Amount      int64  `json:"maxAmount"`
}

type grantRequest struct {
	ID string `json:"grantId"`
}

type quoteRequest struct {
	Task     string `json:"taskId"`
	Product  string `json:"productId"`
	Quantity int64  `json:"quantity"`
}

type orderRequest struct {
	Task  string `json:"taskId"`
	Quote string `json:"quoteId"`
}

type grantReceipt struct {
	ID string `json:"grantId"`
}
type decisionsReceipt struct {
	Decisions []framework.Decision `json:"decisions"`
}

type catalogReceipt struct {
	Items []procurement.CatalogItem `json:"items"`
}

func Handler(domain string, wallet WalletTools, logger *slog.Logger) http.Handler {
	role := map[string]string{"A": "delegate", "B": "buyer"}[domain]
	tag := "[" + domain + "-MCP]"
	server := sdk.NewServer(&sdk.Implementation{Name: "grad-" + strings.ToLower(domain), Version: "1.0"}, nil)
	allowed := make(map[string]bool)
	install(server, allowed, "inspect_wallet", "Inspect the authenticated wallet", func(ctx context.Context, scope framework.TokenScope, _ struct{}) (procurement.WalletView, error) {
		return wallet.WalletView(ctx, scope.Actor)
	})
	if role != "" {
		install(server, allowed, "list_tasks", "List procurement tasks. Pass next as after to continue.", func(ctx context.Context, _ framework.TokenScope, in struct {
			After string `json:"after,omitempty"`
		}) (framework.RegisteredTasks, error) {
			return wallet.Node().CurrentTasks(ctx, in.After)
		})
	}
	if role == "delegate" {
		install(server, allowed, "list_grants", "List grants. Pass next as after to continue with the same task filter.", func(ctx context.Context, _ framework.TokenScope, in struct {
			Task  string `json:"taskId,omitempty"`
			After string `json:"after,omitempty"`
		}) (framework.GrantPage, error) {
			return wallet.Node().GrantPage(ctx, in.Task, in.After)
		})
		install(server, allowed, "delegate_grant", "Delegate a purchase limit to a B buyer. Reuse operationId only to retry this issuance.", func(ctx context.Context, scope framework.TokenScope, in delegationRequest) (grantReceipt, error) {
			id, err := wallet.Delegate(ctx, scope.Actor, in.Task, in.Target, in.Amount, in.OperationID)
			return grantReceipt{id}, err
		})
		install(server, allowed, "replace_grant", "Atomically replace the active buyer delegation. Reuse operationId only to retry this replacement.", func(ctx context.Context, scope framework.TokenScope, in replacementRequest) (grantReceipt, error) {
			id, err := wallet.Replace(ctx, scope.Actor, in.Task, in.Old, in.Target, in.Amount, in.OperationID)
			return grantReceipt{id}, err
		})
		install(server, allowed, "revoke_grant", "Revoke a grant you issued, received, or rooted. To stop a downstream branch, revoke the grant you issued.", func(ctx context.Context, scope framework.TokenScope, in grantRequest) (grantReceipt, error) {
			return grantReceipt{in.ID}, wallet.RevokeDelegation(ctx, scope.Actor, in.ID)
		})
	}
	if role == "buyer" {
		install(server, allowed, "list_catalog", "List products and unit prices", func(context.Context, framework.TokenScope, struct{}) (catalogReceipt, error) {
			return catalogReceipt{procurement.CatalogItems()}, nil
		})
		install(server, allowed, "request_quote", "Request a catalog quotation", func(ctx context.Context, scope framework.TokenScope, in quoteRequest) (procurement.Execution, error) {
			return wallet.Quote(ctx, scope.Actor, in.Task, in.Product, in.Quantity)
		})
		install(server, allowed, "create_order", "Create an order using your quote", func(ctx context.Context, scope framework.TokenScope, in orderRequest) (procurement.Execution, error) {
			return wallet.Order(ctx, scope.Actor, in.Task, in.Quote)
		})
		install(server, allowed, "query_decisions", "List decisions for your wallet", func(ctx context.Context, scope framework.TokenScope, _ struct{}) (decisionsReceipt, error) {
			decisions, err := wallet.Decisions(ctx, scope.Actor)
			return decisionsReceipt{decisions}, err
		})
	}
	server.AddReceivingMiddleware(func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
			if method != "tools/call" {
				return next(ctx, method, req)
			}
			call, ok := req.(*sdk.CallToolRequest)
			scope, scoped := ctx.Value(scopeKey{}).(framework.TokenScope)
			if !ok || !scoped || scope.Role != role || !allowed[call.Params.Name] {
				return toolFailure(protocol.Reject(protocol.Unauthorized, "")), nil
			}
			start := time.Now()
			result, err := next(ctx, method, req)
			code := protocol.CodeOf(err)
			if response, ok := result.(*sdk.CallToolResult); ok && response.IsError {
				code = protocol.PolicyDenied
				if structured, ok := response.StructuredContent.(map[string]string); ok {
					code = structured["code"]
				}
			}
			if logger != nil {
				logger.InfoContext(ctx, tag, "actor", scope.Actor, "tool", call.Params.Name, "code", code,
					"elapsed_ms", float64(time.Since(start))/float64(time.Millisecond))
			}
			return result, err
		}
	})
	stream := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server },
		&sdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || token == "" || role == "" {
			unauthorized(w)
			return
		}
		scope, err := wallet.Authenticate(r.Context(), domain, token, role)
		if err != nil || scope.Role != role || scope.Domain != domain {
			unauthorized(w)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, protocol.MaxJSONBytes)
		stream.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), scopeKey{}, scope)))
	})
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	json.NewEncoder(w).Encode(map[string]string{"code": protocol.Unauthorized})
}

func install[Input, Output any](server *sdk.Server, allowed map[string]bool, name, description string,
	call func(context.Context, framework.TokenScope, Input) (Output, error)) {
	allowed[name] = true
	sdk.AddTool(server, &sdk.Tool{Name: name, Description: description},
		func(ctx context.Context, _ *sdk.CallToolRequest, input Input) (*sdk.CallToolResult, any, error) {
			scope, ok := ctx.Value(scopeKey{}).(framework.TokenScope)
			if !ok {
				return toolFailure(protocol.Reject(protocol.Unauthorized, "")), nil, nil
			}
			output, err := call(ctx, scope, input)
			if err != nil {
				// A nil typed output preserves the structured error result.
				return toolFailure(err), nil, nil
			}
			return nil, output, nil
		})
}

func toolFailure(err error) *sdk.CallToolResult {
	code := protocol.CodeOf(err)
	fields := map[string]string{"code": code}
	var rejection *protocol.Error
	if errors.As(err, &rejection) {
		if rejection.Reason != "" {
			fields["reason"] = rejection.Reason
		}
		if rejection.Object != "" {
			fields["failedObject"] = rejection.Object
		}
	}
	return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: code}}, StructuredContent: fields, IsError: true}
}
