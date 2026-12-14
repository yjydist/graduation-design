package exp

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"grad/internal/framework"
	tool "grad/internal/mcp"
	"grad/internal/procurement"
	"grad/internal/protocol"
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
}

func TestStatisticsNearestRank(t *testing.T) {
	twenty := make([]float64, 20)
	for i := range twenty {
		twenty[i] = float64(len(twenty) - i)
	}
	for _, tc := range []struct {
		name           string
		samples        []float64
		mean, p50, p95 float64
	}{
		{"empty", nil, 0, 0, 0},
		{"single", []float64{7}, 7, 7, 7},
		{"unsorted", []float64{5, 1, 3, 2, 4}, 3, 3, 5},
		{"twenty", twenty, 10.5, 10, 19},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mean, p50, p95 := stats(tc.samples)
			if mean != tc.mean || p50 != tc.p50 || p95 != tc.p95 {
				t.Fatalf("statistics = (%v, %v, %v), want (%v, %v, %v)", mean, p50, p95, tc.mean, tc.p50, tc.p95)
			}
		})
	}
}

func TestRevocationReports(t *testing.T) {
	start := time.Unix(1, 0)
	rounds := []revocationRound{
		measureRevocation(start, start.Add(2*time.Millisecond), start.Add(5*time.Millisecond),
			framework.EventNotice{Block: 1, ObservedUnixNs: start.Add(-time.Millisecond).UnixNano()}),
		measureRevocation(start, start.Add(4*time.Millisecond), start.Add(9*time.Millisecond),
			framework.EventNotice{Block: 2, ObservedUnixNs: start.Add(3 * time.Millisecond).UnixNano()}),
		measureRevocation(start, start.Add(6*time.Millisecond), start.Add(12*time.Millisecond),
			framework.EventNotice{Block: 3, ObservedUnixNs: start.Add(10 * time.Millisecond).UnixNano()}),
	}
	rounds[0].code, rounds[1].code = protocol.AncestorInactive, protocol.AncestorInactive
	rounds[2].code, rounds[2].allowed = "ALLOW", true
	dir := t.TempDir()
	details, distributions := revocationRows(rounds)
	wantDetails := [][]string{
		{"round", "request_to_confirmation_ms", "request_to_event_ms", "event_after_confirmation_ms", "request_to_result_ms", "code", "block", "allowed_after_event"},
		{"1", "2.000", "0.000", "0.000", "5.000", protocol.AncestorInactive, "1", "0"},
		{"2", "4.000", "3.000", "0.000", "9.000", protocol.AncestorInactive, "2", "0"},
		{"3", "6.000", "10.000", "4.000", "12.000", "ALLOW", "3", "1"},
	}
	wantDistributions := [][]string{
		{"metric", "rounds", "mean_ms", "p50_ms", "p95_ms", "max_ms", "allowed_after_event"},
		{"request_to_confirmation_ms", "3", "4.000", "4.000", "6.000", "6.000", "1"},
		{"request_to_event_ms", "3", "4.333", "3.000", "10.000", "10.000", "1"},
		{"event_after_confirmation_ms", "3", "1.333", "0.000", "4.000", "4.000", "1"},
		{"request_to_result_ms", "3", "8.667", "9.000", "12.000", "12.000", "1"},
	}
	assertCSV(t, dir, "revocation.csv", details, wantDetails)
	assertCSV(t, dir, "revocation_summary.csv", distributions, wantDistributions)
}

func TestRevocationAuditCountsOrderDespiteDeniedResponse(t *testing.T) {
	for _, code := range []string{protocol.AncestorInactive, protocol.PolicyDenied, protocol.StateUnavailable, "ALLOW"} {
		t.Run(code, func(t *testing.T) {
			access := procurement.Execution{Decision: framework.Decision{Code: code, Allow: code == "ALLOW"}}
			var resultErr error
			if !access.Decision.Allow {
				resultErr = protocol.Reject(code, "grant")
			}
			if code == protocol.StateUnavailable {
				access = procurement.Execution{} // No gateway receipt.
			}
			orders := []procurement.Order{{TaskID: "current"}}
			var unrelated revocationRound
			if err := unrelated.checkResult("other", access, resultErr, orders); (err == nil) != (code == protocol.AncestorInactive) ||
				unrelated.allowed != access.Decision.Allow {
				t.Fatalf("unrelated order affected result: %+v, %v", unrelated, err)
			}
			round := revocationRound{response: 5 * time.Millisecond}
			if err := round.checkResult("current", access, resultErr, orders); err == nil {
				t.Fatal("accepted a committed order after revocation")
			}
			details, summary := revocationRows([]revocationRound{round})
			if details[1][4] != "5.000" || details[1][5] != code || details[1][7] != "1" {
				t.Fatalf("lost timing, response or order evidence: %v", details)
			}
			for _, row := range summary[1:] {
				if row[6] != "1" {
					t.Fatalf("incorrect allowed_after_event: %v", row)
				}
			}
		})
	}
}

func TestComparisonReportSeparatesOutcomes(t *testing.T) {
	samples := []measurement{
		{decision: framework.Decision{Code: "ALLOW", StateMillis: 1, CryptoMillis: 2, TransactionMillis: 1}, committedTransactionMillis: 3, total: 6},
		{decision: framework.Decision{Code: protocol.PolicyDenied, StateMillis: 11, CryptoMillis: 20, TransactionMillis: 1}, committedTransactionMillis: 2, total: 33},
		{decision: framework.Decision{Code: "ALLOW", StateMillis: 3, CryptoMillis: 4, TransactionMillis: 1}, committedTransactionMillis: 5, total: 12},
	}
	rows := append([][]string{comparisonHeader}, comparisonRows("B1", samples)...)
	want := [][]string{
		{"configuration", "outcome", "phase", "samples", "mean_ms", "p50_ms", "p95_ms"},
		{"B1", "ALLOW", "state", "2", "2.000", "1.000", "3.000"},
		{"B1", "ALLOW", "crypto", "2", "3.000", "2.000", "4.000"},
		{"B1", "ALLOW", "committed_transaction", "2", "4.000", "3.000", "5.000"},
		{"B1", "ALLOW", "total", "2", "9.000", "6.000", "12.000"},
		{"B1", protocol.PolicyDenied, "state", "1", "11.000", "11.000", "11.000"},
		{"B1", protocol.PolicyDenied, "crypto", "1", "20.000", "20.000", "20.000"},
		{"B1", protocol.PolicyDenied, "committed_transaction", "1", "2.000", "2.000", "2.000"},
		{"B1", protocol.PolicyDenied, "total", "1", "33.000", "33.000", "33.000"},
	}
	assertCSV(t, t.TempDir(), "comparison.csv", rows, want)
}

type depthFixture struct {
	t        *testing.T
	hops     map[string]int
	requests map[string]int
}

func (f depthFixture) WalletView(context.Context, string) (procurement.WalletView, error) {
	return procurement.WalletView{Actor: "B1", DID: "buyer-did"}, nil
}

func (f depthFixture) CreatePath(_ context.Context, task, mode string, limit int64, hops int, target string) (string, error) {
	f.t.Helper()
	if mode != protocol.ResourcePreauth || limit != 100000 || target != "B1" || f.hops[task] != 0 {
		f.t.Fatalf("unexpected path fixture: %s %s %d %d %s", task, mode, limit, hops, target)
	}
	f.hops[task] = hops
	return task + "-leaf", nil
}

func (f depthFixture) Evidence(_ context.Context, actor string, request protocol.AccessRequest, disclose []string) (protocol.AccessEvidence, error) {
	f.t.Helper()
	hops := f.hops[request.TaskID]
	if actor != "B1" || request.Action != procurement.QuoteRead || request.Attributes["productId"] != "P1" ||
		request.Attributes["quantity"] != 1 || disclose != nil || hops == 0 {
		f.t.Fatalf("unexpected %d-hop proof request by %s: %+v", hops, actor, request)
	}
	f.requests[request.TaskID]++
	return protocol.AccessEvidence{Request: request, LeafID: request.TaskID + "-leaf", Grants: make([]string, hops)}, nil
}

func (f depthFixture) Verify(_ context.Context, leaf string, _ int64) (framework.VerificationResult, error) {
	return framework.VerificationResult{Snapshot: protocol.VerifiedChainSnapshot{
		Identities:     map[string]protocol.Identity{"C0": {}, "B1": {}},
		Certifications: map[string]protocol.Certification{"C": {}, "B": {}},
	}}, nil
}

func TestDepthReportUsesOneBuyerQuotePath(t *testing.T) {
	paths := depthFixture{t: t, hops: make(map[string]int), requests: make(map[string]int)}
	processed := make(map[string]int)
	execute := func(_ context.Context, evidence protocol.AccessEvidence) (procurement.Execution, error) {
		processed[evidence.Request.TaskID]++
		return procurement.Execution{Decision: framework.Decision{Allow: true, Code: "ALLOW", Actor: "buyer-did"}, Quote: &procurement.Quote{ID: "quote", Actor: "buyer-did", Product: "P1", TaskID: evidence.Request.TaskID, Quantity: 1, Total: 80000}}, nil
	}
	rows, err := depthRows(t.Context(), paths, execute, paths, "depth", 3)
	header := []string{"hops", "samples", "mean_ms", "p50_ms", "p95_ms", "evidence_bytes", "observed", "identities", "certifications"}
	if err != nil || len(rows) != 5 || !slices.Equal(rows[0], header) {
		t.Fatalf("depth rows = %v (%v)", rows, err)
	}
	for i, hops := range []int{1, 2, 4, 8} {
		task := fmt.Sprintf("depth-%d", hops)
		row := rows[i+1]
		if paths.hops[task] != hops || paths.requests[task] != 5 || processed[task] != 5 ||
			len(row) != len(header) || row[0] != fmt.Sprint(hops) || row[1] != "3" || row[6] != "ALLOW" || row[7] != "2" || row[8] != "2" {
			t.Fatalf("unexpected %d-hop measurement: row %v, proofs %d, executions %d", hops, row, paths.requests[task], processed[task])
		}
	}
	for _, invalid := range []string{"empty", "wrong-actor", "wrong-price"} {
		bad := func(ctx context.Context, e protocol.AccessEvidence) (procurement.Execution, error) {
			got, err := execute(ctx, e)
			switch invalid {
			case "empty":
				got.Quote = &procurement.Quote{}
			case "wrong-actor":
				got.Quote.Actor = "B2"
			case "wrong-price":
				got.Quote.Total = 1
			}
			return got, err
		}
		if _, err := depthRows(t.Context(), paths, bad, paths, invalid, 3); err == nil {
			t.Fatalf("accepted %s quote", invalid)
		}
	}
	deny := func(context.Context, protocol.AccessEvidence) (procurement.Execution, error) {
		return procurement.Execution{Decision: framework.Decision{Code: protocol.PolicyDenied}}, protocol.Reject(protocol.PolicyDenied, "")
	}
	if _, err := depthRows(t.Context(), paths, deny, paths, "deny", 3); err == nil {
		t.Fatal("depth report accepted a denied quote")
	}
}

func assertCSV(t *testing.T, dir, name string, rows, want [][]string) {
	t.Helper()
	if err := saveCSV(dir, name, rows); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	got, err := csv.NewReader(file).ReadAll()
	if err != nil || !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("%s = %v (%v), want %v", name, got, err, want)
	}
}

type stubMCPWallet struct {
	token string
}

func (w stubMCPWallet) Authenticate(_ context.Context, domain, token string, _ ...string) (framework.TokenScope, error) {
	if token != w.token {
		return framework.TokenScope{}, protocol.Reject(protocol.Unauthorized, "")
	}
	return framework.TokenScope{Domain: domain, Actor: "B1", DID: "did:web:127.0.0.1%3A18102:subjects:B1", Role: "buyer"}, nil
}
func (w stubMCPWallet) WalletView(_ context.Context, actor string) (procurement.WalletView, error) {
	return procurement.WalletView{Actor: actor, DID: "did:web:127.0.0.1%3A18102:subjects:B1", Role: "buyer"}, nil
}

type modelTasks struct{ framework.WalletStore }

func (modelTasks) TaskPage(context.Context, int64, int) (framework.TaskPage, error) {
	return framework.TaskPage{}, nil
}
func (stubMCPWallet) Node() *framework.Node {
	return &framework.Node{Wallet: modelTasks{}}
}
func (w stubMCPWallet) Delegate(context.Context, string, string, string, int64, string) (string, error) {
	return "", nil
}
func (w stubMCPWallet) Replace(context.Context, string, string, string, string, int64, string) (string, error) {
	return "", nil
}
func (w stubMCPWallet) RevokeDelegation(context.Context, string, string) error { return nil }
func (w stubMCPWallet) Decisions(context.Context, string) ([]framework.Decision, error) {
	return nil, nil
}
func (w stubMCPWallet) Quote(_ context.Context, actor, task, product string, quantity int64) (procurement.Execution, error) {
	price := int64(80000)
	if product == "P2" {
		price = 120000
	}
	return procurement.Execution{
		Quote:    &procurement.Quote{ID: task + "-" + product + "-quote", Actor: actor, TaskID: task, Product: product, Quantity: quantity, Total: price * quantity},
		Decision: framework.Decision{Allow: true, Code: "ALLOW"},
	}, nil
}
func (w stubMCPWallet) Order(_ context.Context, actor, task, quote string) (procurement.Execution, error) {
	if strings.Contains(quote, "-P2-") {
		return procurement.Execution{}, protocol.Deny(procurement.AmountLimitExceeded, "")
	}
	return procurement.Execution{
		Order:    &procurement.Order{ID: "order-" + quote, Actor: actor, TaskID: task, QuoteID: quote, Total: 80000},
		Decision: framework.Decision{Allow: true, Code: "ALLOW"},
	}, nil
}

func TestFunctionalRejectsIncompletePurchaseEvidence(t *testing.T) {
	quote := &procurement.Quote{ID: "quote", Actor: "B1", TaskID: "task", Product: "P1", Quantity: 1, Total: 80001}
	allowed := procurement.Execution{Decision: framework.Decision{Allow: true, Code: "ALLOW"}, Quote: quote}
	if err := checkFunctionalQuote("task", "P1", allowed, nil); err == nil {
		t.Error("accepted incorrect quote amount")
	}
	if err := checkFunctionalOrder("P1", quote, allowed, nil); err == nil {
		t.Error("accepted a missing order receipt")
	}
	for _, reason := range []string{procurement.AmountLimitExceeded, procurement.QuoteExpired, "TASK_RISK_BLOCKED"} {
		denied := procurement.Execution{Decision: framework.Decision{Code: protocol.PolicyDenied, Reason: reason}}
		err := checkFunctionalOrder("P2", quote, denied, protocol.Deny(reason, ""))
		if (err == nil) != (reason == procurement.AmountLimitExceeded) {
			t.Errorf("denial %s: %v", reason, err)
		}
	}
}

func TestFunctionalModelOffline(t *testing.T) {
	mcpToken := protocol.GenerateNonce()
	apiKey := "sk-offline-test-key"
	t.Setenv("OPENAI_API_KEY", apiKey)

	mcpServer := httptest.NewServer(tool.Handler("B", stubMCPWallet{token: mcpToken}, nil))
	defer mcpServer.Close()

	tamper := false
	callType := "function"
	modelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+apiKey {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req struct {
			Model    string `json:"model"`
			Messages []struct {
				Content string `json:"content"`
				ToolID  string `json:"tool_call_id"`
				Calls   []struct {
					ID   string `json:"id"`
					Type string `json:"type"`
				} `json:"tool_calls"`
			} `json:"messages"`
			Tools []any `json:"tools"`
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
		var id, name, arguments string
		if len(req.Messages) == 1 {
			if tamper {
				product = "P2"
			}
			id = "call-quote"
			name = "request_quote"
			arguments = fmt.Sprintf(`{"taskId":%q,"productId":%q,"quantity":1}`, task, product)
		} else {
			if len(req.Messages) != 3 || len(req.Messages[1].Calls) != 1 ||
				req.Messages[1].Calls[0].Type != "function" || req.Messages[1].Calls[0].ID != "call-quote" ||
				req.Messages[2].ToolID != "call-quote" {
				http.Error(w, "missing tool call type or ID", http.StatusBadRequest)
				return
			}
			var toolResp struct {
				QuoteID string `json:"quoteId"`
			}
			if err := json.Unmarshal([]byte(req.Messages[len(req.Messages)-1].Content), &toolResp); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			id = "call-order"
			name = "create_order"
			arguments = fmt.Sprintf(`{"taskId":%q,"quoteId":%q}`, task, toolResp.QuoteID)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{
				"role": "assistant", "tool_calls": []any{map[string]any{
					"type": callType, "id": id, "function": map[string]string{"name": name, "arguments": arguments},
				}},
			}}},
		})
	}))
	defer modelServer.Close()

	session, err := tool.Connect(t.Context(), mcpServer.URL, mcpToken)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	out := t.TempDir()
	tasks := []string{procurement.ResourceTask, procurement.AuthorityTask}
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
	if err != nil || len(rows) != 5 || rows[1][7] != "openai-compatible" || rows[2][6] != protocol.PolicyDenied {
		t.Fatalf("functional.csv rows = %+v, %v", rows, err)
	}

	callType = "custom"
	if _, err := functionalModel(t.Context(), session, tasks, out, opts); err == nil {
		t.Fatal("accepted non-function tool call")
	}
	callType = "function"
	tamper = true
	if _, err := functionalModel(t.Context(), session, tasks, out, opts); err == nil {
		t.Fatal("accepted tampered model tool arguments")
	}
	if _, err := functionalModel(t.Context(), session, tasks, out, Options{Endpoint: modelServer.URL}); err == nil {
		t.Fatal("accepted missing model flag")
	}
}

func TestEventObserverWaitEvent(t *testing.T) {
	token := protocol.GenerateNonce()
	suspended := framework.EventNotice{
		TxID: "tx-suspend", Block: 17, Kind: "domain", ID: "B", Status: protocol.Suspended,
		ObservedUnixNs: time.Unix(1000, 500).UnixNano(),
	}
	want := framework.EventNotice{
		TxID:           "tx-match",
		Block:          19,
		Kind:           "domain",
		ID:             "B",
		Status:         protocol.Active,
		ObservedUnixNs: suspended.ObservedUnixNs - 100,
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/events" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch calls.Add(1) {
		case 1:
			json.NewEncoder(w).Encode([]framework.EventNotice{suspended})
		case 2:
			json.NewEncoder(w).Encode([]framework.EventNotice{
				{TxID: "tx-stale", Block: 16, Kind: "domain", ID: "B", Status: protocol.Active, ObservedUnixNs: suspended.ObservedUnixNs},
				{TxID: "tx-other-kind", Block: 18, Kind: "grant", ID: "B", Status: protocol.Active, ObservedUnixNs: suspended.ObservedUnixNs},
				{TxID: "tx-other-id", Block: 18, Kind: "domain", ID: "A", Status: protocol.Active, ObservedUnixNs: suspended.ObservedUnixNs},
				{TxID: "tx-other-status", Block: 18, Kind: "domain", ID: "B", Status: protocol.Suspended, ObservedUnixNs: suspended.ObservedUnixNs},
			})
		case 3:
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			json.NewEncoder(w).Encode([]framework.EventNotice{want})
		}
	}))
	defer server.Close()

	observer := eventObserver{log: &procurement.DomainHTTP{Base: map[string]string{"C": server.URL}, Token: token, Client: server.Client()}}
	if got, err := observer.waitEvent(t.Context(), "domain", "B", protocol.Suspended); err != nil || got != suspended {
		t.Fatalf("waitEvent suspension = %+v, %v, want %+v", got, err, suspended)
	}
	got, err := observer.waitEvent(t.Context(), "domain", "B", protocol.Active)
	if err != nil || got != want {
		t.Fatalf("waitEvent = %+v, %v, want %+v", got, err, want)
	}
	if calls.Load() < 4 {
		t.Fatalf("expected retries across stale and transient responses, got %d calls", calls.Load())
	}

	unauthorized := &procurement.DomainHTTP{Base: map[string]string{"C": server.URL}, Token: protocol.GenerateNonce(), Client: server.Client()}
	if _, err := unauthorized.Events(t.Context()); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("unauthorized fetch = %v, want HTTP 403", err)
	}
}

func TestCentralizedBaselineVerify(t *testing.T) {
	now := int64(1000)
	window := protocol.Window{NotBefore: 900, Expires: 1100}
	digest := protocol.DigestBytes([]byte("anchor"))
	rootDID := "did:web:127.0.0.1%3A18100"
	issuerA := "did:web:127.0.0.1%3A18101"
	actorA0 := issuerA + ":subjects:A0"
	actorA1 := issuerA + ":subjects:A1"
	issuerC := "did:web:127.0.0.1%3A18103"
	actorC0 := issuerC + ":subjects:C0"
	rights := protocol.Rights{
		Resources: []string{procurement.Catalog},
		Actions:   []string{procurement.QuoteRead},
		Audiences: []string{"C"},
	}
	task := protocol.Task{
		ID:              "c0-task",
		Mode:            protocol.DomainAuthority,
		PrincipalDomain: "A",
		Delegate:        actorA1,
		ResourceDomain:  "C",
		ResourceOwner:   actorC0,
		AuthorityScope:  procurement.PurchaseScope,
		Rights:          rights,
		Window:          window,
		State:           protocol.State{Status: protocol.Active, Revision: 1},
	}
	taskDigest, err := task.Digest()
	if err != nil {
		t.Fatal(err)
	}
	grant := protocol.Grant{
		GrantClaims: protocol.GrantClaims{
			ID:                "c0-task-G0",
			Issuer:            actorA0,
			Subject:           actorA1,
			IssuerCredential:  actorA0 + "-1",
			SubjectCredential: actorA1 + "-1",
			TaskID:            task.ID,
			TaskDigest:        taskDigest,
			Rights:            rights,
			Window:            window,
			Depth:             0,
		},
		Digest: digest,
		State:  protocol.State{Status: protocol.Active, Revision: 1},
	}
	view := protocol.VerifiedChainSnapshot{
		Root: protocol.Root{
			ApplicationKey: protocol.ApplicationKey{DID: rootDID, KeyID: rootDID + "#key-1", KeyVersion: 1, DocumentDigest: digest},
			Modes:          []string{protocol.ResourcePreauth, protocol.DomainAuthority},
		},
		Task:   task,
		Grants: []protocol.Grant{grant},
		Domains: map[string]protocol.Domain{
			"A": {ID: "A", DID: issuerA, Certification: "cert-A", Authorities: map[string]string{procurement.PurchaseScope: actorA0}, State: protocol.State{Status: protocol.Active, Revision: 1}},
			"C": {ID: "C", DID: issuerC, Certification: "cert-C", Authorities: map[string]string{procurement.PurchaseScope: actorC0}, State: protocol.State{Status: protocol.Active, Revision: 1}},
		},
		Certifications: map[string]protocol.Certification{
			"A": {CertificationClaims: protocol.CertificationClaims{ID: "cert-A", Issuer: rootDID, Domain: "A", Window: window, Scopes: []protocol.IssuerScope{{Issuer: issuerA, KeyVersion: 1, Claims: []string{"domain", "role"}}}}, Digest: digest, State: protocol.State{Status: protocol.Active, Revision: 1}},
			"C": {CertificationClaims: protocol.CertificationClaims{ID: "cert-C", Issuer: rootDID, Domain: "C", Window: window, Scopes: []protocol.IssuerScope{{Issuer: issuerC, KeyVersion: 1, Claims: []string{"domain", "role"}}}}, Digest: digest, State: protocol.State{Status: protocol.Active, Revision: 1}},
		},
		Identities: map[string]protocol.Identity{
			issuerA: {ApplicationKey: protocol.ApplicationKey{DID: issuerA, KeyID: issuerA + "#key-1", KeyVersion: 1, DocumentDigest: digest}, Domain: "A", Role: "issuer", State: protocol.State{Status: protocol.Active, Revision: 1}},
			actorA0: {ApplicationKey: protocol.ApplicationKey{DID: actorA0, KeyID: actorA0 + "#key-1", KeyVersion: 1, DocumentDigest: digest}, Domain: "A", Role: "owner", State: protocol.State{Status: protocol.Active, Revision: 1}},
			actorA1: {ApplicationKey: protocol.ApplicationKey{DID: actorA1, KeyID: actorA1 + "#key-1", KeyVersion: 1, DocumentDigest: digest}, Domain: "A", Role: "delegate", State: protocol.State{Status: protocol.Active, Revision: 1}},
		},
		Credentials: map[string]protocol.Credential{
			actorA0 + "-1": {ID: actorA0 + "-1", Subject: actorA0, Issuer: issuerA, SubjectVersion: 1, IssuerVersion: 1, Digest: digest, Window: window, State: protocol.State{Status: protocol.Active, Revision: 1}},
			actorA1 + "-1": {ID: actorA1 + "-1", Subject: actorA1, Issuer: issuerA, SubjectVersion: 1, IssuerVersion: 1, Digest: digest, Window: window, State: protocol.State{Status: protocol.Active, Revision: 1}},
		},
		ValidFrom:  window.NotBefore,
		ValidUntil: window.Expires,
	}

	records, err := snapshotRecords(view)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "c0.db")
	baseline, err := openCentralized(t.Context(), path, records)
	if err != nil {
		t.Fatal(err)
	}
	defer baseline.db.Close()
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	var journal string
	err = baseline.db.WithTx(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(), "PRAGMA journal_mode").Scan(&journal)
	})
	if err != nil || journal != "wal" {
		t.Fatalf("baseline journal = %q, %v, want wal", journal, err)
	}

	result, err := baseline.Verify(t.Context(), grant.ID, now)
	if err != nil {
		t.Fatalf("baseline Verify: %v", err)
	}
	if result.CacheHit || result.ObservedBlock != 0 || !reflect.DeepEqual(result.Snapshot, view) {
		t.Fatalf("baseline result = %+v, want snapshot %+v", result, view)
	}
	if _, err := baseline.Verify(t.Context(), "missing-grant", now); protocol.CodeOf(err) != protocol.PathInvalid {
		t.Fatalf("missing grant = %v, want %s", err, protocol.PathInvalid)
	}
}

func TestExperimentRunsUseIndependentOutputDirectories(t *testing.T) {
	root := t.TempDir()
	first, err := newRunDirectory(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeSummary(first, summary{Instance: "first"}); err != nil {
		t.Fatal(err)
	}
	second, err := newRunDirectory(root)
	if err != nil || second == first {
		t.Fatalf("second output dir: %q %v", second, err)
	}
	if err := saveCSV(second, "comparison.csv", [][]string{{"partial"}}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(first, "summary.json"))
	var record summary
	if err != nil || json.Unmarshal(raw, &record) != nil || record.Instance != "first" {
		t.Fatal("partial output changed the previous summary")
	}
}

func TestQuorumPauseRejectsApplicationErrors(t *testing.T) {
	for _, err := range []error{nil, protocol.Reject(protocol.InvalidSchema, "task"), context.DeadlineExceeded} {
		if got := verifyPause(err, 42, 42); got == nil {
			t.Fatalf("accepted non-ordering result: %v", err)
		}
	}
}
