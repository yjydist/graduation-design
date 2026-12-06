package exp

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tool "grad/internal/mcp"
	"grad/internal/protocol"
	"grad/internal/service"
)

func TestReportFormatsAndRedaction(t *testing.T) {
	dir := t.TempDir()
	report := summary{Instance: "verify-test", Channel: "authchannel", StartedAt: time.Unix(1, 0).UTC(),
		Suites: []suiteReport{{Name: "Exp-1", Rows: 1, Files: []string{"functional.csv"}}}}
	if err := writeSummary(dir, report); err != nil {
		t.Fatal(err)
	}
	if err := saveCSV(dir, "functional.csv", [][]string{{"product", "code"}, {"P2", "AMOUNT_LIMIT_EXCEEDED"}}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "summary.json"))
	if err != nil {
		t.Fatal(err)
	}
	var parsed summary
	if json.Unmarshal(raw, &parsed) != nil || len(parsed.Suites) != 1 || parsed.Suites[0].Rows != 1 {
		t.Fatalf("summary: %s", raw)
	}
	wire, err := os.ReadFile(filepath.Join(dir, "functional.csv"))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(bytes.NewReader(wire)).ReadAll()
	if err != nil || len(rows) != 2 || rows[1][1] != "AMOUNT_LIMIT_EXCEEDED" {
		t.Fatalf("csv: %s (%v)", wire, err)
	}
	for _, secret := range [][]byte{[]byte("Bearer "), []byte("privateKey"), []byte("nonce"), []byte("salt"), []byte("Authorization")} {
		if bytes.Contains(raw, secret) || bytes.Contains(wire, secret) {
			t.Fatalf("report exposes %q", secret)
		}
	}
	mean, p50, p95 := stats([]float64{5, 1, 3, 2, 4})
	if mean != 3 || p50 != 3 || p95 != 5 {
		t.Fatalf("statistics = %f %f %f", mean, p50, p95)
	}
}

type stubMCPWallet struct {
	token string
}

func (w stubMCPWallet) Authenticate(_ context.Context, domain, token string, _ ...string) (service.TokenScope, error) {
	if token != w.token {
		return service.TokenScope{}, protocol.Reject(protocol.Unauthorized, "")
	}
	return service.TokenScope{Domain: domain, Actor: "B1", DID: "did:web:127.0.0.1%3A18102:subjects:B1", Role: "buyer"}, nil
}
func (w stubMCPWallet) WalletView(_ context.Context, actor string) (service.WalletView, error) {
	return service.WalletView{Actor: actor, DID: "did:web:127.0.0.1%3A18102:subjects:B1", Role: "buyer"}, nil
}
func (w stubMCPWallet) ListTasks(context.Context) ([]protocol.Task, error)                 { return nil, nil }
func (w stubMCPWallet) Delegate(context.Context, string, string, string, int64) (string, error) {
	return "", nil
}
func (w stubMCPWallet) Replace(context.Context, string, string, string, string, int64) (string, error) {
	return "", nil
}
func (w stubMCPWallet) RevokeDelegation(context.Context, string, string) error { return nil }
func (w stubMCPWallet) Decisions(context.Context, string) ([]service.Decision, error) {
	return nil, nil
}
func (w stubMCPWallet) Quote(_ context.Context, actor, task, product string, quantity int64) (service.Execution, error) {
	price := int64(80000)
	if product == "P2" {
		price = 120000
	}
	return service.Execution{
		Quote:    &service.Quote{ID: task + "-" + product + "-quote", Actor: actor, TaskID: task, Product: product, Quantity: quantity, Total: price * quantity},
		Decision: service.Decision{Allow: true, Code: "ALLOW"},
	}, nil
}
func (w stubMCPWallet) Order(_ context.Context, actor, task, quote string) (service.Execution, error) {
	if strings.Contains(quote, "-P2-") {
		return service.Execution{}, protocol.Reject(protocol.AmountLimitExceeded, "")
	}
	return service.Execution{
		Order:    &service.Order{ID: "order-" + quote, Actor: actor, TaskID: task, QuoteID: quote, Total: 80000},
		Decision: service.Decision{Allow: true, Code: "ALLOW"},
	}, nil
}

func TestFunctionalModelOffline(t *testing.T) {
	mcpToken := protocol.GenerateNonce()
	apiKey := "sk-offline-test-key"
	t.Setenv("OPENAI_API_KEY", apiKey)

	mcpServer := httptest.NewServer(tool.Handler("B", stubMCPWallet{token: mcpToken}, nil))
	defer mcpServer.Close()

	tamper := false
	modelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+apiKey {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req struct {
			Model    string         `json:"model"`
			Messages []modelMessage `json:"messages"`
			Tools    []any          `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if req.Model != "mock-llm" || len(req.Tools) != 2 {
			http.Error(w, "unexpected model or tool schema", http.StatusBadRequest)
			return
		}
		var task, product string
		fmt.Sscanf(req.Messages[0].Content, "For task %s request a quote for quantity 1 of %s", &task, &product)
		task = strings.TrimSuffix(task, ",")
		var call modelTool
		if len(req.Messages) == 1 {
			if tamper {
				product = "P2"
			}
			call.ID = "call-quote"
			call.Function.Name = "request_quote"
			call.Function.Arguments = fmt.Sprintf(`{"taskId":%q,"productId":%q,"quantity":1}`, task, product)
		} else {
			var toolResp struct {
				QuoteID string `json:"quoteId"`
			}
			if err := json.Unmarshal([]byte(req.Messages[len(req.Messages)-1].Content), &toolResp); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			call.ID = "call-order"
			call.Function.Name = "create_order"
			call.Function.Arguments = fmt.Sprintf(`{"taskId":%q,"quoteId":%q}`, task, toolResp.QuoteID)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": modelMessage{Role: "assistant", Calls: []modelTool{call}}}},
		})
	}))
	defer modelServer.Close()

	session, err := tool.Connect(t.Context(), mcpServer.URL, mcpToken)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	out := t.TempDir()
	tasks := []string{service.ResourceTask, service.AuthorityTask}
	opts := Options{Endpoint: modelServer.URL, Model: "mock-llm"}
	report, err := functionalModel(t.Context(), session, tasks, out, opts)
	if err != nil || report.Name != "Exp-1" || report.Rows != 4 {
		t.Fatalf("functionalModel = %+v, %v", report, err)
	}
	wire, err := os.ReadFile(filepath.Join(out, "functional.csv"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(wire, []byte(apiKey)) || bytes.Contains(wire, []byte(mcpToken)) {
		t.Fatalf("functional.csv exposed secrets: %s", wire)
	}
	rows, err := csv.NewReader(bytes.NewReader(wire)).ReadAll()
	if err != nil || len(rows) != 5 || rows[1][7] != "openai-compatible" || rows[2][6] != protocol.AmountLimitExceeded {
		t.Fatalf("functional.csv rows = %+v, %v", rows, err)
	}

	tamper = true
	if _, err := functionalModel(t.Context(), session, tasks, out, opts); err == nil {
		t.Fatal("accepted tampered model tool arguments")
	}
	if _, err := functionalModel(t.Context(), session, tasks, out, Options{Endpoint: modelServer.URL}); err == nil {
		t.Fatal("accepted missing model flag")
	}
}
