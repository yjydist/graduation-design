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
	"reflect"
	"strings"
	"sync/atomic"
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

func TestEventObserverWaitEvent(t *testing.T) {
	token := protocol.GenerateNonce()
	since := time.Unix(1000, 500)
	want := service.EventNotice{
		TxID:           "tx-match",
		Block:          19,
		Kind:           "grant",
		ID:             "task-G1",
		Status:         protocol.Revoked,
		ObservedUnixNs: since.UnixNano() + 100,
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
			json.NewEncoder(w).Encode([]service.EventNotice{
				{TxID: "tx-stale", Block: 17, Kind: "grant", ID: "task-G1", Status: protocol.Revoked, ObservedUnixNs: since.UnixNano()},
				{TxID: "tx-other", Block: 18, Kind: "task", ID: "task-G1", Status: protocol.Revoked, ObservedUnixNs: since.UnixNano() + 50},
			})
		case 2:
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			json.NewEncoder(w).Encode([]service.EventNotice{want})
		}
	}))
	defer server.Close()

	observer := eventObserver{url: server.URL + "/events", token: token, client: server.Client()}
	got, err := observer.waitEvent(t.Context(), "task-G1", protocol.Revoked, since)
	if err != nil || got != want {
		t.Fatalf("waitEvent = %+v, %v, want %+v", got, err, want)
	}
	if calls.Load() < 3 {
		t.Fatalf("expected retries across stale and transient responses, got %d calls", calls.Load())
	}

	unauthorized := eventObserver{url: server.URL + "/events", token: protocol.GenerateNonce(), client: server.Client()}
	if _, err := unauthorized.fetch(t.Context()); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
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
		Resources: []string{service.Catalog},
		Actions:   []string{protocol.QuoteRead},
		Audiences: []string{"C"},
	}
	task := protocol.Task{
		ID:              "c0-task",
		Mode:            protocol.DomainAuthority,
		PrincipalDomain: "A",
		Delegate:        actorA1,
		ResourceDomain:  "C",
		ResourceOwner:   actorC0,
		AuthorityScope:  service.PurchaseScope,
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
			"A": {ID: "A", DID: issuerA, Certification: "cert-A", Authorities: map[string]string{service.PurchaseScope: actorA0}, State: protocol.State{Status: protocol.Active, Revision: 1}},
			"C": {ID: "C", DID: issuerC, Certification: "cert-C", Authorities: map[string]string{service.PurchaseScope: actorC0}, State: protocol.State{Status: protocol.Active, Revision: 1}},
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
	baseline, err := openCentralized(t.Context(), records)
	if err != nil {
		t.Fatal(err)
	}
	defer baseline.db.Close()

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
