package mcp

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"grad/internal/protocol"
	"grad/internal/service"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type testWallet struct {
	*service.Cluster
	secret string
	role   string
	actor  string
}

func (w testWallet) Authenticate(_ context.Context, domain, token string, _ ...string) (service.TokenScope, error) {
	if token != w.secret {
		return service.TokenScope{}, protocol.Reject(protocol.Unauthorized, "")
	}
	role, actor := w.role, w.actor
	if role == "" {
		role, actor = "buyer", "B1"
	}
	return service.TokenScope{Domain: domain, Actor: actor, DID: "did:web:" + strings.ToLower(domain) + ".local:subjects:" + actor, Role: role}, nil
}

func (w testWallet) WalletView(_ context.Context, actor string) (service.WalletView, error) {
	role := w.role
	if role == "" {
		role = "buyer"
	}
	return service.WalletView{Actor: actor, DID: "did:web:a.local:subjects:" + actor, Role: role}, nil
}

func (w testWallet) ListTasks(context.Context) ([]protocol.Task, error) {
	return []protocol.Task{{ID: "task", Mode: protocol.ResourcePreauth}}, nil
}

func (w testWallet) Delegate(_ context.Context, actor, task, target string, _ int64) (string, error) {
	return actor + "-" + task + "-" + target, nil
}

func (w testWallet) Replace(_ context.Context, actor, task, _, target string, _ int64) (string, error) {
	return actor + "-" + task + "-replaced-" + target, nil
}

func (w testWallet) RevokeDelegation(context.Context, string, string) error {
	return nil
}

func (w testWallet) Quote(_ context.Context, actor, task, product string, q int64) (service.Execution, error) {
	return service.Execution{Quote: &service.Quote{ID: "quote", Actor: actor, TaskID: task, Product: product, Quantity: q, Total: 80000},
		Decision: service.Decision{Allow: true, Code: "ALLOW"}}, nil
}

func (w testWallet) Order(_ context.Context, actor, task, quote string) (service.Execution, error) {
	return service.Execution{}, protocol.Reject(protocol.AmountLimitExceeded, "")
}

func TestBearerToolsAndRedactedLogs(t *testing.T) {
	secret := protocol.GenerateNonce()
	var log bytes.Buffer
	handler := Handler("B", testWallet{secret: secret}, slog.New(slog.NewTextHandler(&log, nil)))
	server := httptest.NewServer(handler)
	defer server.Close()
	if _, err := Connect(t.Context(), server.URL, "wrong"); err == nil {
		t.Fatal("accepted invalid bearer")
	}
	session, err := Connect(t.Context(), server.URL, secret)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	tools, err := session.ListTools(t.Context(), nil)
	if err != nil || len(tools.Tools) != 4 {
		t.Fatalf("tools = %+v %v", tools, err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == "delegate_grant" {
			t.Fatal("B wallet can see A tools")
		}
	}
	response, err := session.CallTool(t.Context(), &sdk.CallToolParams{Name: "request_quote", Arguments: map[string]any{
		"taskId": "task", "productId": "P1", "quantity": 1,
	}})
	if err != nil || response.IsError {
		t.Fatalf("quote = %+v %v", response, err)
	}
	response, err = session.CallTool(t.Context(), &sdk.CallToolParams{Name: "delegate_grant", Arguments: map[string]any{"token": secret}})
	if err != nil || !response.IsError || !strings.Contains(response.Content[0].(*sdk.TextContent).Text, protocol.Unauthorized) {
		t.Fatalf("cross-role call = %+v %v", response, err)
	}
	response, err = session.CallTool(t.Context(), &sdk.CallToolParams{Name: "create_order", Arguments: map[string]any{
		"taskId": "task", "quoteId": "quote",
	}})
	if err != nil || !response.IsError || response.StructuredContent.(map[string]any)["code"] != protocol.AmountLimitExceeded {
		t.Fatalf("order rejection = %+v %v", response, err)
	}

	if strings.Contains(log.String(), secret) || !strings.Contains(log.String(), "request_quote") {
		t.Fatalf("unexpected audit log: %s", log.String())
	}
	request := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	out := httptest.NewRecorder()
	handler.ServeHTTP(out, request)
	if out.Code != http.StatusUnauthorized {
		t.Fatalf("missing token = %d", out.Code)
	}
}

func TestDelegateDomainToolsAndIsolation(t *testing.T) {
	secret := protocol.GenerateNonce()
	var log bytes.Buffer
	handler := Handler("A", testWallet{secret: secret, role: "delegate", actor: "A1"}, slog.New(slog.NewTextHandler(&log, nil)))
	server := httptest.NewServer(handler)
	defer server.Close()
	session, err := Connect(t.Context(), server.URL, secret)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	tools, err := session.ListTools(t.Context(), nil)
	if err != nil || len(tools.Tools) != 5 {
		t.Fatalf("tools = %+v %v", tools, err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == "create_order" || tool.Name == "request_quote" {
			t.Fatalf("A wallet exposed B tool %s", tool.Name)
		}
	}
	for _, call := range []struct {
		name string
		args map[string]any
	}{
		{"inspect_wallet", map[string]any{}},
		{"list_tasks", map[string]any{}},
		{"delegate_grant", map[string]any{"taskId": "task", "target": "B2", "maxAmount": 100000}},
		{"replace_grant", map[string]any{"taskId": "task", "oldActor": "B1", "target": "B2", "maxAmount": 100000}},
		{"revoke_grant", map[string]any{"grantId": "task-G1"}},
	} {
		response, err := session.CallTool(t.Context(), &sdk.CallToolParams{Name: call.name, Arguments: call.args})
		if err != nil || response.IsError {
			t.Fatalf("%s = %+v %v", call.name, response, err)
		}
	}
	response, err := session.CallTool(t.Context(), &sdk.CallToolParams{Name: "create_order", Arguments: map[string]any{
		"taskId": "task", "quoteId": "quote",
	}})
	if err != nil || !response.IsError || !strings.Contains(response.Content[0].(*sdk.TextContent).Text, protocol.Unauthorized) {
		t.Fatalf("cross-role call = %+v %v", response, err)
	}
	if strings.Contains(log.String(), secret) || !strings.Contains(log.String(), "delegate_grant") {
		t.Fatalf("unexpected audit log: %s", log.String())
	}
}
