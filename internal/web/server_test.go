package web

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"grad/internal/accesshttp"
	"grad/internal/demoagent"
	"grad/internal/framework"
	"grad/internal/procurement"
	"grad/internal/protocol"
)

const exampleBuyer = "did:web:127.0.0.1%3A18302:subjects:B1"

// The browser tests consume these same HTTP responses, including empty sections.
func checkBrowserResponse(t *testing.T, name string, response []byte) {
	t.Helper()
	raw, err := os.ReadFile("testdata/console.json")
	if err != nil {
		t.Fatal(err)
	}
	var examples map[string]json.RawMessage
	if err := json.Unmarshal(raw, &examples); err != nil {
		t.Fatal(err)
	}
	want, err := protocol.CanonicalJSON(examples[name])
	if err != nil {
		t.Fatal(err)
	}
	got, err := protocol.CanonicalJSON(response)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("%s differs from the browser fixture: %s (%v)", name, response, err)
	}
}

type demoConsole struct {
	Console
	healthy   bool
	calls     []any
	err       error
	execution procurement.Execution
	tasks     []procurement.TaskOverview
	detail    procurement.TaskSummary
}

func (s *demoConsole) Observe(context.Context, string) (procurement.Observation, error) {
	view := procurement.Observation{
		Tasks:  append([]procurement.TaskOverview{}, s.tasks...),
		Actors: []procurement.ActorSummary{{Name: "B1", Domain: "B", Role: "buyer", Status: protocol.Active, DID: exampleBuyer, KeyVersion: 2}},
		Decisions: []framework.Decision{{ID: "D0", Actor: exampleBuyer, TaskID: "T0", Action: procurement.OrderCreate, CreatedAt: 90,
			Code: protocol.PolicyDenied, Reason: procurement.AmountLimitExceeded, FailedObject: "Q1", BlockNumber: 42, CacheHit: true, RequestHash: "request-digest", ChainHash: "chain-digest",
			VerifiedDisclosures: []string{"domain", "role"}, StateMillis: 0.2, CryptoMillis: 1.5, TransactionMillis: 0.4}},
		DecisionsBefore: "42",
		Issues:          []procurement.ObservationIssue{{Section: "domain", ID: "A", Code: protocol.StateUnavailable}},
	}
	if s.healthy {
		view.Issues = []procurement.ObservationIssue{}
	}
	return view, s.err
}

func (s *demoConsole) ObserveTask(_ context.Context, id string) (procurement.TaskSummary, error) {
	task := s.detail
	task.ID = id
	return task, s.err
}

func (s *demoConsole) GrantStatus(_ context.Context, id, status string) error {
	s.calls = []any{id, status}
	return s.err
}

func (s *demoConsole) CreatePath(_ context.Context, task, mode string, limit int64, depth int, target string) (string, error) {
	s.calls = []any{task, mode, limit, depth, target}
	return "grant-created", s.err
}

func (s *demoConsole) SetTaskRisk(_ context.Context, task, risk string) error {
	s.calls = []any{task, risk}
	return s.err
}

func (s *demoConsole) SetDomainStatus(_ context.Context, domain, status string) error {
	s.calls = []any{domain, status}
	return s.err
}

func (s *demoConsole) Rotate(_ context.Context, actor string) error {
	s.calls = []any{actor}
	return s.err
}

func (s *demoConsole) ReissueIdentity(_ context.Context, actor string) error {
	s.calls = []any{actor}
	return s.err
}

func (s *demoConsole) Quote(_ context.Context, actor, task, product string, quantity int64) (procurement.Execution, error) {
	s.calls = []any{actor, task, product, quantity}
	return s.execution, s.err
}

func (s *demoConsole) Order(_ context.Context, actor, task, quote string) (procurement.Execution, error) {
	s.calls = []any{actor, task, quote}
	return s.execution, s.err
}

type testEvents struct{}

func (testEvents) Events(context.Context) ([]framework.EventNotice, error) {
	return []framework.EventNotice{{TxID: "tx123", Block: 8, Kind: "grant", ID: "G1", Status: protocol.Active, ObservedUnixNs: 100000000000}}, nil
}

func testHandler(console Console, hub *Hub) http.Handler {
	return Handler(console, InstanceView{
		Name: "demo", Channel: "grad", Ports: map[string]int{"B": 18302},
	}, testEvents{}, hub, "test-operator", nil)
}

func consoleRequest(method, path, body string) *http.Request {
	request := httptest.NewRequest(method, "http://127.0.0.1:18304"+path, strings.NewReader(body))
	if method == http.MethodPost {
		request.Header.Set("Authorization", "Bearer test-operator")
	}
	return request
}

func TestEventReadFailureKeepsObservation(t *testing.T) {
	w := httptest.NewRecorder()
	Handler(&demoConsole{}, InstanceView{Name: "demo"}, &procurement.DomainHTTP{}, NewHub(), "operator", nil).ServeHTTP(w, consoleRequest("GET", "/api/state", ""))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"section":"events"`) || !strings.Contains(w.Body.String(), `"decisionId":"D0"`) {
		t.Fatalf("event outage: %s", w.Body.String())
	}
}

func TestConsoleReturnsDegradedSnapshotWithRecentEvents(t *testing.T) {
	hub := NewHub()
	defer hub.Close()
	hub.Publish(Activity{Source: "FABRIC-EV", Action: "grant", Time: time.Unix(100, 0).UTC()})
	w := httptest.NewRecorder()
	testHandler(&demoConsole{}, hub).ServeHTTP(w, consoleRequest("GET", "/api/state", ""))
	if w.Code != http.StatusOK || w.Header().Get("X-Grad-Instance") != "demo" {
		t.Fatalf("GET /api/state: %d %v", w.Code, w.Header())
	}
	checkBrowserResponse(t, "degraded", w.Body.Bytes())
	for _, expected := range []string{`"name":"B1"`, `"keyVersion":2`, `"stateMillis":0.2`,
		`"code":"STATE_UNAVAILABLE"`, `"txId":"tx123"`, `"source":"FABRIC-EV"`,
		`"verifiedDisclosures":["domain","role"]`, `"decisionsBefore":"42"`,
		`"code":"POLICY_DENIED"`, `"reason":"AMOUNT_LIMIT_EXCEEDED"`, `"failedObject":"Q1"`,
		`"blockNumber":42`, `"cacheHit":true`, `"requestHash":"request-digest"`, `"chainHash":"chain-digest"`,
		`"cryptoMillis":1.5`, `"transactionMillis":0.4`} {
		if !strings.Contains(w.Body.String(), expected) {
			t.Errorf("snapshot missing %s", expected)
		}
	}
	for _, forbidden := range []string{"privateKey", "tokens.env", "Authorization", "salt", "mcpConfig", "endpoints", "B2"} {
		if strings.Contains(w.Body.String(), forbidden) {
			t.Errorf("snapshot has private field %q", forbidden)
		}
	}
}

func TestConsoleTaskSnapshot(t *testing.T) {
	hub := NewHub()
	defer hub.Close()
	w := httptest.NewRecorder()
	testHandler(&demoConsole{healthy: true, tasks: []procurement.TaskOverview{{
		ID: "T1", Mode: protocol.ResourcePreauth, Risk: framework.Normal,
		State: protocol.State{Status: protocol.Active, Revision: 1}, MaxCents: new(int64(100000)),
	}}}, hub).ServeHTTP(w, consoleRequest("GET", "/api/state", ""))
	if w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	checkBrowserResponse(t, "state", w.Body.Bytes())
}

func (s *demoConsole) AuditHistory(_ context.Context, section, before string) (procurement.AuditPage, error) {
	s.calls = []any{section, before}
	return procurement.AuditPage{Decisions: []framework.Decision{{ID: "older", Code: protocol.PolicyDenied}}, Before: "2"}, nil
}

func TestConsoleReadsOlderAudit(t *testing.T) {
	hub := NewHub()
	defer hub.Close()
	console := &demoConsole{}
	w := httptest.NewRecorder()
	testHandler(console, hub).ServeHTTP(w, consoleRequest("GET", "/api/history/decisions?before=42", ""))
	checkBrowserResponse(t, "history", w.Body.Bytes())
	var page procurement.AuditPage
	if w.Code != 200 || protocol.Decode(w.Body.Bytes(), &page) != nil || page.Before != "2" ||
		len(page.Decisions) != 1 || page.Decisions[0].ID != "older" || !reflect.DeepEqual(console.calls, []any{"decisions", "42"}) {
		t.Fatalf("unexpected history page: %d %s", w.Code, w.Body)
	}
}

func TestConsoleManagementRoutes(t *testing.T) {
	cases := []struct {
		path, body, action, grant string
		expected                  []any
	}{
		{"/api/grants/G1/status", `{"status":"REVOKED"}`, "grant.status", "", []any{"G1", protocol.Revoked}},
		{"/api/tasks", `{"id":"T1","mode":"RESOURCE_PREAUTH","maxCents":200}`, "task.create", "grant-created", []any{"T1", protocol.ResourcePreauth, int64(200), 3, "B1"}},
		{"/api/tasks/T1/risk", `{"risk":"BLOCKED"}`, "task.risk", "", []any{"T1", framework.Blocked}},
		{"/api/domains/A/status", `{"status":"SUSPENDED"}`, "domain.status", "", []any{"A", protocol.Suspended}},
		{"/api/actors/B1/rotate", `{}`, "actor.rotate", "", []any{"B1"}},
		{"/api/actors/B1/reissue", `{}`, "actor.reissue", "", []any{"B1"}},
	}
	for _, tc := range cases {
		t.Run(tc.action, func(t *testing.T) {
			hub := NewHub()
			defer hub.Close()
			console := &demoConsole{}
			r := consoleRequest("POST", tc.path, tc.body)
			r.Header.Set("Content-Type", "application/json; charset=utf-8")
			r.Header.Set("Origin", "http://"+r.Host)
			r.Header.Set("Sec-Fetch-Site", "same-origin")
			w := httptest.NewRecorder()
			testHandler(console, hub).ServeHTTP(w, r)
			var reply mutationReply
			if w.Code != http.StatusOK || protocol.Decode(w.Body.Bytes(), &reply) != nil ||
				reply != (mutationReply{Code: "ALLOW", GrantID: tc.grant}) || !reflect.DeepEqual(console.calls, tc.expected) {
				t.Fatalf("mutation rejected or sent wrong arguments: %d %s %v", w.Code, w.Body, console.calls)
			}
			if events := hub.snapshot(); len(events) != 1 || events[0].Action != tc.action {
				t.Fatalf("unexpected notification: %v", events)
			}
		})
	}
}

func TestConsoleLimitCheckedBeforeMutation(t *testing.T) {
	for _, tc := range []struct {
		cents int64
		valid bool
	}{{-1, false}, {0, false}, {1, true}, {9007199254740991, true}, {9007199254740992, false}} {
		t.Run(fmt.Sprintf("amount/%d", tc.cents), func(t *testing.T) {
			hub := NewHub()
			defer hub.Close()
			console := &demoConsole{}
			r := consoleRequest("POST", "/api/tasks", fmt.Sprintf(`{"id":"t","mode":"RESOURCE_PREAUTH","maxCents":%d}`, tc.cents))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			testHandler(console, hub).ServeHTTP(w, r)
			if tc.valid {
				if w.Code != 200 || len(console.calls) == 0 || len(hub.snapshot()) != 1 {
					t.Fatalf("valid limit rejected: %d %s", w.Code, w.Body)
				}
			} else if w.Code != 400 || !strings.Contains(w.Body.String(), protocol.InvalidSchema) ||
				len(console.calls) != 0 || len(hub.snapshot()) != 0 {
				t.Fatalf("unsafe mutation: %d %s calls=%v", w.Code, w.Body, console.calls)
			}
		})
	}
}

func TestConsoleRejectsBuyerAndPathOverrides(t *testing.T) {
	hub := NewHub()
	defer hub.Close()
	console := &demoConsole{}
	page := testHandler(console, hub)
	for _, tc := range []struct {
		path, body string
		status     int
	}{
		{"/api/tasks", `{"id":"t","mode":"RESOURCE_PREAUTH","maxCents":100000,"target":"B1"}`, 400},
		{"/api/tasks", `{"id":"t","mode":"RESOURCE_PREAUTH","maxCents":100000,"depth":3}`, 400},
		{"/api/demo/quote", `{"taskId":"t","productId":"P1","actor":"B1"}`, 400},
		{"/api/demo/quote", `{"taskId":"t","productId":"P1","quantity":1}`, 400},
		{"/api/demo/order", `{"taskId":"t","quoteId":"q","actor":"B2"}`, 400},
		{"/api/tasks/t/replace", `{}`, 404},
	} {
		r := consoleRequest("POST", tc.path, tc.body)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		page.ServeHTTP(w, r)
		if w.Code != tc.status || (tc.status == 400 && !strings.Contains(w.Body.String(), protocol.InvalidSchema)) ||
			len(console.calls) != 0 || len(hub.snapshot()) != 0 {
			t.Fatalf("%s %s: %d %s calls=%v", tc.path, tc.body, w.Code, w.Body, console.calls)
		}
	}
}

func TestConsoleIsolatesUnsafeStoredLimits(t *testing.T) {
	hub := NewHub()
	defer hub.Close()
	safe, unsafe := int64(9007199254740991), int64(9007199254740992)
	console := &demoConsole{tasks: []procurement.TaskOverview{
		{ID: "old", Mode: protocol.ResourcePreauth, MaxCents: &unsafe},
		{ID: "new", Mode: protocol.ResourcePreauth, MaxCents: &safe},
	}}
	handler := testHandler(console, hub)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, consoleRequest("GET", "/api/state", ""))
	var view stateView
	issue := procurement.ObservationIssue{Section: "maxCents", ID: "old", Code: protocol.InvalidSchema}
	if w.Code != 200 || protocol.Decode(w.Body.Bytes(), &view) != nil || len(view.Tasks) != 2 ||
		view.Tasks[0].ID != "old" || view.Tasks[0].MaxCents != nil || view.Tasks[1].MaxCents == nil || *view.Tasks[1].MaxCents != safe ||
		len(view.Issues) != 2 || view.Issues[1] != issue || console.tasks[0].MaxCents != &unsafe {
		t.Fatalf("bad task projection: %d %s", w.Code, w.Body)
	}
	rights := protocol.Rights{Constraints: map[string]protocol.Constraint{"business.amount": {Max: &unsafe}}}
	for _, detail := range []procurement.TaskSummary{
		{Task: protocol.Task{Rights: rights}},
		{Grants: []protocol.Grant{{GrantClaims: protocol.GrantClaims{Rights: rights}}}},
	} {
		console.detail = detail
		for _, path := range []string{"/api/tasks/old", "/api/tasks?taskId=old"} {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, consoleRequest("GET", path, ""))
			if w.Code != 400 || !strings.Contains(w.Body.String(), protocol.InvalidSchema) {
				t.Fatalf("unsafe details at %s: %d %s", path, w.Code, w.Body)
			}
		}
	}
}

func TestConsoleDemoRoutesKeepReceiptsAndAuditedRefusals(t *testing.T) {
	quoteBody := `{"taskId":"T1","productId":"P1"}`
	orderBody := `{"taskId":"T1","quoteId":"Q1"}`
	approved := func(id, action string, amount int64) framework.Decision {
		return framework.Decision{ID: id, Allow: true, Code: "ALLOW", Actor: exampleBuyer, TaskID: "T1",
			Action: action, StateRead: new(true), CreatedAt: 100, RequestHash: protocol.DigestBytes([]byte(id)),
			Business: protocol.Attributes{"total": json.Number("80000"), "amount": json.Number(fmt.Sprint(amount)), "product": "P1", "quantity": json.Number("1")}}
	}
	cases := []struct {
		name, path, body string
		calls            []any
		execution        procurement.Execution
		err              error
		status           int
	}{
		{"quote", "/api/demo/quote", quoteBody, []any{"B1", "T1", "P1", int64(1)},
			procurement.Execution{Decision: approved("D1", procurement.QuoteRead, 0),
				Quote: &procurement.Quote{ID: "Q1", Expires: 130, Total: 80000, Actor: exampleBuyer, TaskID: "T1", Product: "P1", Quantity: 1}}, nil, 200},
		{"order", "/api/demo/order", orderBody, []any{"B1", "T1", "Q1"},
			procurement.Execution{Decision: approved("D2", procurement.OrderCreate, 80000),
				Order: &procurement.Order{ID: "O2", QuoteID: "Q1", Total: 80000, Actor: exampleBuyer, TaskID: "T1",
					CreatedAt: 100, RequestHash: protocol.DigestBytes([]byte("D2"))}}, nil, 200},
		{"stale quote", "/api/demo/quote", quoteBody, []any{"B1", "T1", "P1", int64(1)},
			procurement.Execution{Decision: framework.Decision{ID: "D3", Code: protocol.KeyVersionStale, FailedObject: "B1"}}, protocol.Reject(protocol.KeyVersionStale, "B1"), 422},
		{"over-limit order", "/api/demo/order", orderBody, []any{"B1", "T1", "Q1"},
			procurement.Execution{Decision: framework.Decision{ID: "D4", Code: protocol.PolicyDenied, Reason: procurement.AmountLimitExceeded, RequestHash: "digest"}}, protocol.Deny(procurement.AmountLimitExceeded, "Q1"), 422},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hub := NewHub()
			defer hub.Close()
			console := &demoConsole{execution: tc.execution, err: tc.err}
			r := consoleRequest("POST", tc.path, tc.body)
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			testHandler(console, hub).ServeHTTP(w, r)
			if tc.status == http.StatusOK {
				checkBrowserResponse(t, tc.name, w.Body.Bytes())
			}
			var got procurement.Execution
			if w.Code != tc.status || protocol.Decode(w.Body.Bytes(), &got) != nil || !reflect.DeepEqual(got, tc.execution) ||
				!reflect.DeepEqual(console.calls, tc.calls) || len(hub.snapshot()) != 1 {
				t.Fatalf("POST %s: %d %s, calls %v", tc.path, w.Code, w.Body, console.calls)
			}
		})
	}
}

func TestNewConsoleWritesRejectCrossSiteBeforeDispatch(t *testing.T) {
	for _, path := range []string{"/api/demo/quote", "/api/demo/order", "/api/actors/B1/reissue"} {
		hub := NewHub()
		t.Cleanup(hub.Close)
		console := &demoConsole{}
		w := httptest.NewRecorder()
		r := consoleRequest("POST", path, "{}")
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		testHandler(console, hub).ServeHTTP(w, r)
		var rejection protocol.Error
		if w.Code != http.StatusForbidden || protocol.Decode(w.Body.Bytes(), &rejection) != nil || rejection.Code != protocol.Unauthorized ||
			console.calls != nil || len(hub.snapshot()) != 0 {
			t.Fatalf("POST %s: %d %s, calls %v", path, w.Code, w.Body, console.calls)
		}
	}
}

func TestConsoleRejectsInvalidWritesWithoutPublishing(t *testing.T) {
	cases := []struct {
		name, header, value, body string
		backend                   error
		status                    int
		code                      string
	}{
		{"cross-origin", "Origin", "http://127.0.0.1:1", "{}", nil, 403, protocol.Unauthorized},
		{"same-site", "Sec-Fetch-Site", "same-site", "{}", nil, 403, protocol.Unauthorized},
		{"wrong host", "Host", "example.com", "{}", nil, 403, protocol.Unauthorized},
		{"opaque origin", "Origin", "null", "{}", nil, 403, protocol.Unauthorized},
		{"missing operator", "Authorization", "", "{}", nil, 403, protocol.Unauthorized},
		{"wrong operator", "Authorization", "Bearer different-instance", "{}", nil, 403, protocol.Unauthorized},
		{"non-JSON", "Content-Type", "text/plain", "{}", nil, 400, protocol.InvalidSchema},
		{"null body", "", "", "null", nil, 400, protocol.InvalidSchema},
		{"unknown field", "", "", `{"token":"fake"}`, nil, 400, protocol.InvalidSchema},
		{"conflict", "", "", "{}", protocol.Reject(protocol.StateConflict, "B1"), 409, protocol.StateConflict},
		{"missing path", "", "", "{}", protocol.Reject(protocol.PathInvalid, "B1"), 422, protocol.PathInvalid},
		{"unavailable", "", "", "{}", errors.New("driver contains a sensitive detail"), 503, protocol.StateUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hub := NewHub()
			defer hub.Close()
			r := consoleRequest("POST", "/api/actors/B1/rotate", tc.body)
			r.Header.Set("Content-Type", "application/json")
			switch tc.header {
			case "Host":
				r.Host = tc.value
			case "":
			default:
				r.Header.Set(tc.header, tc.value)
			}
			console := &demoConsole{err: tc.backend}
			w := httptest.NewRecorder()
			testHandler(console, hub).ServeHTTP(w, r)
			var rejection protocol.Error
			if w.Code != tc.status || protocol.Decode(w.Body.Bytes(), &rejection) != nil || rejection.Code != tc.code ||
				(tc.backend == nil && console.calls != nil) || len(hub.snapshot()) != 0 {
				t.Fatalf("unexpected rejection: %d %s, calls %v", w.Code, w.Body, console.calls)
			}
			if tc.name == "conflict" && rejection.Object != "B1" || strings.Contains(w.Body.String(), "sensitive") {
				t.Fatalf("unexpected error detail: %s", w.Body)
			}
		})
	}
}

func TestConsoleServesOnlyEmbeddedPageAndAssets(t *testing.T) {
	hub := NewHub()
	defer hub.Close()
	handler := testHandler(&demoConsole{}, hub)
	for _, asset := range []struct{ path, mime, content string }{
		{"/", "text/html", `<script src="/static/app.js" defer>`},
		{"/static/app.css", "text/css", ".workbench"},
		{"/static/ibm-plex-sans.woff2", "font/woff2", "wOF2"},
		{"/static/ibm-plex-sans-LICENSE.txt", "text/plain", "SIL OPEN FONT LICENSE"},
		{"/static/app.js", "text/javascript", `new EventSource("/api/stream")`},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, consoleRequest("GET", asset.path, ""))
		if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), asset.mime) ||
			w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Cache-Control") != "no-store" ||
			!strings.Contains(w.Header().Get("Content-Security-Policy"), "default-src 'self'") ||
			!strings.Contains(w.Body.String(), asset.content) {
			t.Errorf("invalid embedded resource %s: %d %v", asset.path, w.Code, w.Header())
		}
	}
	for _, path := range []string{"/static", "/static/index.html", "/tokens.env", "/mcp.json", "/missing"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, consoleRequest("GET", path, ""))
		if w.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, w.Code)
		}
	}
}

func TestAgentControlUsesProtectedBuyerService(t *testing.T) {
	const token = "test-operator"
	runID := base64.RawURLEncoding.EncodeToString(make([]byte, protocol.NonceBytes))
	start := `{"runId":"` + runID + `","taskId":"test","goal":"private-goal"}`
	route := "/api/demo/runs"
	cancel := route + "/" + runID + "/cancel"
	seen := make(chan string, 8)
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.URL.Path
		if r.Header.Get("Authorization") != "Bearer private-admin" || r.Header.Get("X-Grad-Allocation") != "allocation" {
			t.Error("missing buyer authentication")
		}
		w.Header().Set("X-Grad-Allocation", "allocation")
		if r.URL.Path == "/internal/demo/runs" {
			var in demoagent.Request
			if err := accesshttp.ReadJSON(w, r, &in); err != nil || in.RunID != runID || in.Goal != "private-goal" || in.TaskID != "test" {
				t.Error("incorrect parameters")
			}
		}
		state := demoagent.State{NextRunID: runID, Capability: demoagent.Capability{Available: true, Model: "example"}}
		if r.Method == "POST" {
			state.NextRunID = base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{1}, protocol.NonceBytes))
			state.Run = &demoagent.Run{RunID: runID, Actor: "B1", TaskID: "test", Status: "running", Steps: []demoagent.Step{}}
			if strings.HasSuffix(r.URL.Path, "/cancel") {
				state.Run.Status = "cancelled"
			}
		}
		accesshttp.WriteJSON(w, 200, state)
	}))
	defer service.Close()
	hub := NewHub()
	defer hub.Close()
	page := Handler(&demoConsole{}, InstanceView{Name: "test"}, nil, hub, token, demoagent.NewClient(service.URL, "private-admin", "allocation"))
	send := func(method, path, body, header, value string, want int) {
		t.Helper()
		req := consoleRequest(method, path, body)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("Origin", "http://"+req.Host)
		if header != "" {
			req.Header.Set(header, value)
		}
		w := httptest.NewRecorder()
		page.ServeHTTP(w, req)
		if w.Code != want || strings.Contains(w.Body.String(), "private") || strings.Contains(w.Body.String(), token) {
			t.Fatalf("unexpected response to %s: %d", path, w.Code)
		}
		if want == 200 {
			checkBrowserResponse(t, map[string]string{"/api/demo/agent": "agent", route: "start", cancel: "cancel"}[path], w.Body.Bytes())
			if got := <-seen; got != strings.Replace(path, "/api/", "/internal/", 1) || !strings.Contains(w.Body.String(), runID) {
				t.Fatalf("invalid forwarding: %s", got)
			}
		} else if len(seen) != 0 {
			t.Fatal("request should not have reached B")
		}
	}
	send("GET", "/api/demo/agent", "", "", "", 200)
	send("POST", route, strings.Replace(start, "{", `{"actor":"B1",`, 1), "", "", 400)
	for _, op := range []struct{ path, body string }{{route, start}, {cancel, "{}"}} {
		send("POST", op.path, op.body, "Authorization", "", 403)
		send("POST", op.path, op.body, "Authorization", "Bearer private-admin", 403)
		send("POST", op.path, op.body, "Origin", "http://localhost:9", 403)
		send("POST", op.path, op.body, "Sec-Fetch-Site", "cross-site", 403)
		send("POST", op.path, op.body, "Content-Type", "text/plain", 400)
		send("POST", op.path, `{"apiKey":"private"}`, "", "", 400)
		send("POST", op.path, op.body, "", "", 200)
	}
	service.Close()
	send("GET", "/api/demo/agent", "", "", "", 503)
	send("POST", route, start, "", "", 503)
	send("POST", cancel, "{}", "", "", 503)
	w := httptest.NewRecorder()
	page.ServeHTTP(w, consoleRequest("GET", "/api/state", ""))
	if w.Code != 200 {
		t.Fatal("B outage blocked the snapshot")
	}
}
