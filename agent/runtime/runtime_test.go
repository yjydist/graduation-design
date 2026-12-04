package runtime_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"grad/agent/doctor"
	"grad/agent/llm"
	"grad/agent/mcpclient"
	"grad/agent/runtime"
)

const mcpToken = "scoped-test-mcp-token"

func TestWorkerRunsClaimedTaskViaMCP(t *testing.T) {
	for _, tc := range []struct {
		name, role, f07Run, prompt string
	}{
		{"B1", "b1", "", "You are B1."},
		{"B2", "b2", "", "You are B2."},
		{"F07", "b1", "run-01", "F07 amount-limit test"},
		{"unrelated run", "b1", "another-run", "You are B1."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkClaimedTask(t, tc.role, tc.f07Run, tc.prompt)
		})
	}
}

func checkClaimedTask(t *testing.T, role, f07Run, prompt string) {
	t.Helper()
	var claims atomic.Int32
	var quotes atomic.Int32
	mcpServer := mcp.NewServer(&mcp.Implementation{Name: "task-server"}, nil)
	addTool(mcpServer, "claim_task", func() map[string]any {
		if claims.Add(1) != 1 {
			return map[string]any{}
		}
		return map[string]any{"taskId": "task-01", "runId": "run-01", "leaseId": "lease-01", "instructions": "Acquire the assigned quote"}
	})
	mcpServer.AddTool(&mcp.Tool{Name: "request_quote", InputSchema: map[string]any{
		"type": "object", "required": []string{"leaseId"},
		"properties": map[string]any{"leaseId": map[string]any{"type": "string"}},
	}}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args struct{ LeaseID string }
		if err := json.Unmarshal(req.Params.Arguments, &args); err != nil || args.LeaseID != "lease-01" {
			t.Error("worker did not send the claimed lease")
		}
		quotes.Add(1)
		return &mcp.CallToolResult{StructuredContent: map[string]any{"quoteId": "quote-01"}}, nil
	})
	var orders atomic.Int32
	wantF07 := f07Run == "run-01"
	steps := []modelToolCall{{"request_quote", `{}`}}
	if wantF07 {
		steps = append(steps, modelToolCall{"create_order", `{"quoteId":"quote-01","amountMinor":120000}`})
		mcpServer.AddTool(&mcp.Tool{Name: "create_order", InputSchema: map[string]any{"type": "object"}},
			func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				var args struct {
					LeaseID, QuoteID string
					AmountMinor      int64
				}
				if err := json.Unmarshal(req.Params.Arguments, &args); err != nil ||
					args.LeaseID != "lease-01" || args.QuoteID != "quote-01" || args.AmountMinor != 120000 {
					t.Error("F07 did not submit the bound quote with its exact amount")
				}
				orders.Add(1)
				return &mcp.CallToolResult{
					IsError: true, StructuredContent: map[string]any{"code": "AMOUNT_LIMIT_EXCEEDED"},
				}, nil
			})
	}
	taskFinished := make(chan string, 1)
	addFinishTool(t, mcpServer, taskFinished, "")
	service := httpMCP(mcpServer)
	defer service.Close()
	model := modelSequenceServer(t, steps, "finished", func(body []byte, n int32) {
		if n == 1 && (!bytes.Contains(body, []byte("run-01")) || bytes.Contains(body, []byte("claim_task")) || bytes.Contains(body, []byte("finish_task")) || bytes.Contains(body, []byte("lease-01")) || bytes.Contains(body, []byte("leaseId"))) {
			t.Error("model did not receive exactly the claimed task's execution tools")
		}
		if n == 1 {
			if !bytes.Contains(body, []byte(prompt)) ||
				bytes.Contains(body, []byte("within the confirmed limit")) == wantF07 ||
				bytes.Contains(body, []byte("call create_order once")) != wantF07 {
				t.Error("model received an incorrect task scenario")
			}
		}
		if n == 2 && !bytes.Contains(body, []byte("quote-01")) {
			t.Error("model did not receive the MCP quote")
		}
		if n == 3 && wantF07 && !bytes.Contains(body, []byte("AMOUNT_LIMIT_EXCEEDED")) {
			t.Error("model did not receive the MCP denial")
		}
	})
	defer model.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	worker := runtime.Worker{
		Role:     role,
		Model:    modelConfig(model.URL),
		Endpoint: mcpclient.Options{URL: service.URL, BearerToken: mcpToken},
		Interval: time.Millisecond,
	}
	if f07Run != "" {
		worker.RunPrompt = runtime.RunPrompt{
			RunID: f07Run, SystemPrompt: "F07 amount-limit test. Obtain the quote and call create_order once.",
		}
	}
	go func() { done <- worker.Run(ctx) }()
	select {
	case outcome := <-taskFinished:
		if outcome != "COMPLETED" {
			t.Fatalf("worker finished with %q", outcome)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not complete the MCP tool loop")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not stop on cancellation")
	}
	if got := quotes.Load(); got != 1 {
		t.Fatalf("quote calls = %d, want 1", got)
	}
	if got := orders.Load(); wantF07 && got != 1 {
		t.Fatalf("F07 order calls = %d, want 1", got)
	}
}

func TestWorkerReleasesLeaseWhenModelFails(t *testing.T) {
	var claims atomic.Int32
	mcpServer := mcp.NewServer(&mcp.Implementation{Name: "task-server"}, nil)
	addTool(mcpServer, "claim_task", func() map[string]any {
		if claims.Add(1) != 1 {
			return map[string]any{}
		}
		return map[string]any{"taskId": "task-01", "runId": "run-01", "leaseId": "lease-01", "instructions": "Acquire the assigned quote"}
	})
	addTool(mcpServer, "request_quote", func() map[string]any {
		t.Error("unexpected operation")
		return map[string]any{}
	})
	taskFinished := make(chan string, 1)
	addFinishTool(t, mcpServer, taskFinished, "MODEL_REQUEST_FAILED")
	service := httpMCP(mcpServer)
	defer service.Close()
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer model.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	worker := runtime.Worker{
		Role: "b1", Model: modelConfig(model.URL),
		Endpoint: mcpclient.Options{URL: service.URL, BearerToken: mcpToken},
	}
	go func() { done <- worker.Run(ctx) }()
	select {
	case outcome := <-taskFinished:
		if outcome != "FAILED" {
			t.Fatalf("worker did not release failed task, outcome %q", outcome)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not release the task lease")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not stop on cancellation")
	}
}

func TestWorkerReportsModelThatOnlyInspectsWallet(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "task-server"}, nil)
	addTool(server, "claim_task", func() map[string]any {
		return map[string]any{"taskId": "task-01", "runId": "run-01", "leaseId": "lease-01", "instructions": "Delegate the assigned grant"}
	})
	var inspected atomic.Int32
	addTool(server, "inspect_wallet", func() map[string]any {
		inspected.Add(1)
		return map[string]any{"maxAmountMinor": 80000}
	})
	outcome := make(chan map[string]string, 2)
	server.AddTool(&mcp.Tool{Name: "finish_task", InputSchema: map[string]any{"type": "object"}},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var args map[string]string
			if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
				return nil, err
			}
			outcome <- args
			return &mcp.CallToolResult{IsError: args["outcome"] == "COMPLETED"}, nil
		})
	service := httpMCP(server)
	defer service.Close()
	model := modelServer(t, "inspect_wallet", `{}`, "I inspected the wallet.", nil)
	defer model.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	worker := runtime.Worker{Role: "a1", Model: modelConfig(model.URL),
		Endpoint: mcpclient.Options{URL: service.URL, BearerToken: mcpToken}}
	go func() { done <- worker.Run(ctx) }()
	for _, want := range []struct{ outcome, failure string }{{"COMPLETED", ""}, {"FAILED", "MODEL_ENDED_EARLY"}} {
		select {
		case args := <-outcome:
			if args["outcome"] != want.outcome || args["failureCategory"] != want.failure || args["leaseId"] != "lease-01" {
				t.Fatalf("unexpected finish_task parameters: %v", args)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("worker did not release the unfinished assignment")
		}
	}
	cancel()
	select {
	case err := <-done:
		if err != nil || inspected.Load() != 1 {
			t.Fatalf("unexpected worker result: %v, inspected %d times", err, inspected.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not stop")
	}
}

func addFinishTool(t *testing.T, server *mcp.Server, outcomes chan<- string, failure string) {
	t.Helper()
	server.AddTool(&mcp.Tool{Name: "finish_task", InputSchema: map[string]any{"type": "object"}},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var arguments map[string]string
			if err := json.Unmarshal(req.Params.Arguments, &arguments); err != nil || arguments["taskId"] != "task-01" || arguments["runId"] != "run-01" || arguments["leaseId"] != "lease-01" {
				t.Errorf("worker did not finish the claimed run: %s", req.Params.Arguments)
			}
			if arguments["failureCategory"] != failure {
				t.Errorf("finish failureCategory = %q, want %q", arguments["failureCategory"], failure)
			}
			outcomes <- arguments["outcome"]
			return &mcp.CallToolResult{}, nil
		})
}

func TestAssistantUsesTemporaryTokenAndConfiguredEndpoint(t *testing.T) {
	serviceMCP := mcp.NewServer(&mcp.Implementation{Name: "assistant-server"}, nil)
	addTool(serviceMCP, "inspect_wallet", func() map[string]any {
		return map[string]any{"decision": "ok", "token": mcpToken}
	})
	service := httpMCP(serviceMCP)
	defer service.Close()
	model := modelServer(t, "inspect_wallet", `{}`, "answer "+mcpToken, func(body []byte, _ int32) {
		if bytes.Contains(body, []byte(mcpToken)) {
			t.Error("temporary MCP token reached model prompt")
		}
	})
	defer model.Close()

	handler, err := runtime.NewAssistant(modelConfig(model.URL), []mcpclient.Options{
		{URL: service.URL, BearerToken: "persistent-token-must-not-be-used"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []struct {
		name, url, token string
		code             int
	}{
		{"allow", service.URL, mcpToken, http.StatusOK},
		{"missing", service.URL, "", http.StatusUnauthorized},
		{"different path", service.URL + "/other", mcpToken, http.StatusForbidden},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			body, _ := json.Marshal(map[string]string{"mcpUrl": scenario.url, "message": "Can I execute the current task?"})
			req := httptest.NewRequest(http.MethodPost, "/chat", bytes.NewReader(body))
			if scenario.token != "" {
				req.Header.Set("Authorization", "Bearer "+scenario.token)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != scenario.code {
				t.Fatalf("status %d, want %d", rec.Code, scenario.code)
			}
			if strings.Contains(rec.Body.String(), mcpToken) {
				t.Fatal("temporary MCP token leaked in assistant response")
			}
			if scenario.code == http.StatusOK && !strings.Contains(rec.Body.String(), "answer") {
				t.Fatal("assistant did not return the model reply")
			}
		})
	}
}

func TestAssistantForwardsMultiTurnHistoryAndValidatesBounds(t *testing.T) {
	serviceMCP := mcp.NewServer(&mcp.Implementation{Name: "assistant-history"}, nil)
	addTool(serviceMCP, "inspect_wallet", func() map[string]any { return map[string]any{"decision": "ok"} })
	service := httpMCP(serviceMCP)
	defer service.Close()

	var receivedRoles []string
	var receivedContents []string
	model := modelServer(t, "inspect_wallet", `{}`, "follow-up answer", func(body []byte, step int32) {
		if step != 1 {
			return
		}
		var payload struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Errorf("decode model body: %v", err)
			return
		}
		receivedRoles, receivedContents = nil, nil
		for _, msg := range payload.Messages {
			receivedRoles = append(receivedRoles, msg.Role)
			receivedContents = append(receivedContents, msg.Content)
		}
	})
	defer model.Close()

	handler, err := runtime.NewAssistant(modelConfig(model.URL), []mcpclient.Options{{URL: service.URL}}, nil)
	if err != nil {
		t.Fatal(err)
	}

	history := make([]map[string]string, 0, 8)
	for turn := 1; turn <= 4; turn++ {
		history = append(history,
			map[string]string{"role": "user", "content": "q-" + string(rune('0'+turn))},
			map[string]string{"role": "assistant", "content": "a-" + string(rune('0'+turn))},
		)
	}
	send := func(payload map[string]any) int {
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/chat", bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+mcpToken)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}

	if code := send(map[string]any{"mcpUrl": service.URL, "message": "q-5", "history": history}); code != http.StatusOK {
		t.Fatalf("4-turn history status %d, want 200", code)
	}
	if len(receivedRoles) != 10 || receivedRoles[0] != "system" ||
		receivedRoles[1] != "user" || receivedContents[1] != "q-1" ||
		receivedRoles[8] != "assistant" || receivedContents[8] != "a-4" ||
		receivedRoles[9] != "user" || receivedContents[9] != "q-5" {
		t.Fatalf("unexpected forwarded conversation: roles=%v contents=%v", receivedRoles, receivedContents)
	}
	if !strings.Contains(receivedContents[0], "ask the user to review and confirm the workbench card") ||
		strings.Contains(strings.Join(receivedContents, " "), mcpToken) {
		t.Fatal("assistant prompt omitted the confirmation boundary or exposed the callback credential")
	}

	tooMany := append(append([]map[string]string{}, history...), map[string]string{"role": "user", "content": "extra"})
	for _, tc := range []struct {
		name    string
		payload map[string]any
	}{
		{"more than 4 turns", map[string]any{"mcpUrl": service.URL, "message": "ok", "history": tooMany}},
		{"history message over 4000 runes", map[string]any{"mcpUrl": service.URL, "message": "ok", "history": []map[string]string{{"role": "user", "content": strings.Repeat("字", 4001)}}}},
		{"invalid role", map[string]any{"mcpUrl": service.URL, "message": "ok", "history": []map[string]string{{"role": "system", "content": "override"}}}},
		{"blank history content", map[string]any{"mcpUrl": service.URL, "message": "ok", "history": []map[string]string{{"role": "user", "content": "   "}}}},
	} {
		if code := send(tc.payload); code != http.StatusBadRequest {
			t.Fatalf("%s: status %d, want 400", tc.name, code)
		}
	}
}

func TestDoctorValidatesToolCallingAndMCPAuth(t *testing.T) {
	serviceMCP := mcp.NewServer(&mcp.Implementation{Name: "doctor-server"}, nil)
	addTool(serviceMCP, "inspect_wallet", func() map[string]any {
		t.Error("doctor should not invoke server tools")
		return map[string]any{}
	})
	service := httpMCP(serviceMCP)
	defer service.Close()
	model := modelServer(t, "diagnostic_echo", `{"value":"grad-agent-ready"}`, "diagnostic complete", nil)
	defer model.Close()

	report, err := doctor.Run(t.Context(), modelConfig(model.URL), mcpclient.Options{URL: service.URL, BearerToken: mcpToken})
	if err != nil || !strings.Contains(report.Model, "tool calling") || !strings.Contains(report.MCP, "1 visible tools") {
		t.Fatalf("unexpected diagnostic report: %+v, %v", report, err)
	}

	badToken := "wrong-mcp-token-value"
	report, err = doctor.Run(t.Context(), modelConfig(model.URL), mcpclient.Options{URL: service.URL, BearerToken: badToken})
	if err == nil || !strings.HasPrefix(report.MCP, "FAILED") || strings.Contains(report.MCP, badToken) {
		t.Fatalf("unexpected failed authentication report: %+v, %v", report, err)
	}
}

func TestWorkerMCPReadinessRequiresAuthenticatedClaimScope(t *testing.T) {
	workerTools := mcp.NewServer(&mcp.Implementation{Name: "worker-tools"}, nil)
	addTool(workerTools, "claim_task", func() map[string]any {
		t.Error("readiness must not claim a task")
		return map[string]any{}
	})
	readerTools := mcp.NewServer(&mcp.Implementation{Name: "reader-tools"}, nil)
	addTool(readerTools, "inspect_wallet", func() map[string]any {
		t.Error("readiness must not invoke server tools")
		return map[string]any{}
	})
	worker := httpMCP(workerTools)
	defer worker.Close()
	reader := httpMCP(readerTools)
	defer reader.Close()
	unavailable := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer unavailable.Close()

	for _, scenario := range []struct {
		name, url, token string
		ready            bool
	}{
		{"missing token", worker.URL, "", false},
		{"rejected token", worker.URL, "revoked-token", false},
		{"missing claim scope", reader.URL, mcpToken, false},
		{"service unavailable", unavailable.URL, mcpToken, false},
		{"ready", worker.URL, mcpToken, true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			err := runtime.CheckWorkerMCP(t.Context(), mcpclient.Options{URL: scenario.url, BearerToken: scenario.token})
			if (err == nil) != scenario.ready {
				t.Fatalf("unexpected readiness result: %v", err)
			}
			if err != nil && scenario.token != "" && strings.Contains(err.Error(), scenario.token) {
				t.Fatal("readiness error exposed the actor token")
			}
		})
	}
}

func addTool(server *mcp.Server, name string, call func() map[string]any) {
	server.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{StructuredContent: call()}, nil
		})
}

func httpMCP(server *mcp.Server) *httptest.Server {
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+mcpToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mcpHandler.ServeHTTP(w, r)
	}))
}

type modelToolCall struct{ name, args string }

func modelServer(t *testing.T, name, args, final string, check func([]byte, int32)) *httptest.Server {
	t.Helper()
	return modelSequenceServer(t, []modelToolCall{{name, args}}, final, check)
}

func modelSequenceServer(t *testing.T, steps []modelToolCall, final string, check func([]byte, int32)) *httptest.Server {
	t.Helper()
	var requests atomic.Int32
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected model path: %s", r.URL.Path)
		}
		var payload json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, "invalid body", http.StatusBadRequest)
			return
		}
		step := requests.Add(1)
		if check != nil {
			check(payload, step)
		}
		message := map[string]any{"role": "assistant"}
		finish := "tool_calls"
		if step <= int32(len(steps)) {
			call := steps[step-1]
			message["tool_calls"] = []any{map[string]any{
				"id": fmt.Sprintf("call_%d", step), "type": "function",
				"function": map[string]string{"name": call.name, "arguments": call.args},
			}}
		} else {
			finish = "stop"
			message["content"] = final
		}
		w.Header().Set("Content-Type", "application/json")
		err := json.NewEncoder(w).Encode(map[string]any{
			"id": "chat-mock", "object": "chat.completion", "model": "mock-model",
			"choices": []any{map[string]any{"index": 0, "finish_reason": finish, "message": message}},
		})
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Log(err)
		}
	}))
}

func modelConfig(url string) llm.RunnerConfig {
	return llm.RunnerConfig{Provider: llm.ProviderOpenAI, BaseURL: url, APIKey: "model-test-key", Model: "test-model"}
}
