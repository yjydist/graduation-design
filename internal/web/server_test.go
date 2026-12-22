package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"grad/internal/demoagent"
	"grad/internal/framework"
	"grad/internal/procurement"
	"grad/internal/protocol"
)

const exampleBuyer = "did:web:127.0.0.1%3A18302:subjects:B1"

type demoConsole struct {
	calls  []any
	err    error
	detail procurement.TaskSummary
}

func (s *demoConsole) DemoState(context.Context) (procurement.DemoState, error) {
	return procurement.DemoState{
		Actors: []procurement.ActorSummary{{Name: "B1", DID: exampleBuyer}},
	}, s.err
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

type testEvents []procurement.EventNotice

func (e testEvents) Events(context.Context) ([]procurement.EventNotice, error) { return e, nil }

func testHandler(console Console) http.Handler {
	return Handler(console, InstanceView{Name: "demo", Channel: "grad", Ports: map[string]int{"B": 18302}}, nil, "test-operator", nil)
}

func consoleRequest(method, path, body string) *http.Request {
	request := httptest.NewRequest(method, "http://127.0.0.1:18304"+path, strings.NewReader(body))
	if method == http.MethodPost {
		request.Header.Set("Authorization", "Bearer test-operator")
	}
	return request
}

func TestConsoleKeepsEvidenceOnTheSelectedTask(t *testing.T) {
	events := testEvents{
		{Kind: "grant", ID: "G1", Block: 11, Status: protocol.Revoked},
		{Kind: "grant", ID: "G10"},
		{Kind: "task", ID: "G1"},
		{Kind: "identity", ID: "T1"},
		{Kind: "grant", ID: "T1"},
		{Kind: "task", ID: "T1", Block: 7},
	}
	c := &demoConsole{detail: procurement.TaskSummary{
		Grants: []protocol.Grant{{GrantClaims: protocol.GrantClaims{ID: "G1", TaskID: "T1"}}},
		Evidence: []procurement.Execution{{
			Decision: framework.Decision{ID: "D1", TaskID: "T1", Allow: true, Code: "ALLOW", Action: procurement.OrderCreate, BlockNumber: 10, RequestHash: "digest", VerifiedDisclosures: []string{"role"}},
			Order:    &procurement.Order{ID: "O1", TaskID: "T1", Total: 80000, RequestHash: "digest"},
		}},
	}}
	page := Handler(c, InstanceView{Name: "demo"}, events, "operator", nil)
	w := httptest.NewRecorder()
	page.ServeHTTP(w, consoleRequest("GET", "/api/tasks/T1", ""))
	var view taskView
	if w.Code != 200 || protocol.Decode(w.Body.Bytes(), &view) != nil || view.ID != "T1" ||
		!reflect.DeepEqual(view.Events, []procurement.EventNotice{events[0], events[5]}) ||
		!reflect.DeepEqual(view.Evidence, c.detail.Evidence) {
		t.Fatalf("unexpected task evidence: %d %s", w.Code, w.Body)
	}
}

func TestStateSharesProcurementCatalog(t *testing.T) {
	w := httptest.NewRecorder()
	testHandler(&demoConsole{}).ServeHTTP(w, consoleRequest("GET", "/api/state", ""))
	var view struct {
		Instance InstanceView               `json:"instance"`
		Actors   []procurement.ActorSummary `json:"actors"`
		Catalog  []procurement.CatalogItem  `json:"catalog"`
	}
	if w.Code != 200 || w.Header().Get("X-Grad-Instance") != "demo" || protocol.Decode(w.Body.Bytes(), &view) != nil ||
		view.Instance.Name != "demo" || len(view.Actors) != 1 || view.Actors[0].DID != exampleBuyer ||
		!reflect.DeepEqual(view.Catalog, procurement.CatalogItems()) {
		t.Fatalf("unexpected public state: %d %s", w.Code, w.Body)
	}
}

func TestConsoleRejectsRemovedRoutes(t *testing.T) {
	c := &demoConsole{}
	page := testHandler(c)
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{"GET", "/api/tasks?taskId=T1", 405},
		{"GET", "/api/history/decisions", 404},
		{"GET", "/api/history/orders", 404},
		{"GET", "/api/stream", 404},
		{"POST", "/internal/activity", 404},
		{"POST", "/api/demo/quote", 404},
		{"POST", "/api/demo/order", 404},
		{"POST", "/api/tasks/t/replace", 404},
		{"POST", "/api/domains/A/status", 404},
		{"POST", "/api/actors/B1/rotate", 404},
	} {
		r := consoleRequest(tc.method, tc.path, "{}")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		page.ServeHTTP(w, r)
		if w.Code != tc.want || c.calls != nil {
			t.Errorf("%s %s: %d %v", tc.method, tc.path, w.Code, c.calls)
		}
	}
}

func TestConsoleManagementRoutes(t *testing.T) {
	cases := []struct {
		path, body, action, grant string
		expected                  []any
	}{
		{"/api/grants/G1/status", `{"status":"REVOKED"}`, "grant.status", "", []any{"G1", protocol.Revoked}},
		{"/api/tasks", `{"id":"T1","mode":"RESOURCE_PREAUTH","maxCents":200}`, "task.create", "grant-created", []any{"T1", protocol.ResourcePreauth, int64(200), 3, "B1"}},
		{"/api/tasks/T1/risk", `{"risk":"BLOCKED"}`, "task.risk", "", []any{"T1", procurement.Blocked}},
	}
	for _, tc := range cases {
		t.Run(tc.action, func(t *testing.T) {
			console := &demoConsole{}
			r := consoleRequest("POST", tc.path, tc.body)
			r.Header.Set("Content-Type", "application/json; charset=utf-8")
			r.Header.Set("Origin", "http://"+r.Host)
			r.Header.Set("Sec-Fetch-Site", "same-origin")
			w := httptest.NewRecorder()
			testHandler(console).ServeHTTP(w, r)
			var reply mutationReply
			if w.Code != http.StatusOK || protocol.Decode(w.Body.Bytes(), &reply) != nil ||
				reply != (mutationReply{Code: "ALLOW", GrantID: tc.grant}) || !reflect.DeepEqual(console.calls, tc.expected) {
				t.Fatalf("mutation rejected or sent wrong arguments: %d %s %v", w.Code, w.Body, console.calls)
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
			console := &demoConsole{}
			r := consoleRequest("POST", "/api/tasks", fmt.Sprintf(`{"id":"t","mode":"RESOURCE_PREAUTH","maxCents":%d}`, tc.cents))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			testHandler(console).ServeHTTP(w, r)
			if tc.valid {
				if w.Code != 200 || len(console.calls) == 0 {
					t.Fatalf("valid limit rejected: %d %s", w.Code, w.Body)
				}
			} else if w.Code != 400 || !strings.Contains(w.Body.String(), protocol.InvalidSchema) ||
				len(console.calls) != 0 {
				t.Fatalf("unsafe mutation: %d %s calls=%v", w.Code, w.Body, console.calls)
			}
		})
	}
}

func TestConsoleRejectsBuyerAndPathOverrides(t *testing.T) {
	console := &demoConsole{}
	page := testHandler(console)
	for _, body := range []string{
		`{"id":".","mode":"RESOURCE_PREAUTH","maxCents":100000}`,
		`{"id":"..","mode":"RESOURCE_PREAUTH","maxCents":100000}`,
		`{"id":"t","mode":"RESOURCE_PREAUTH","maxCents":100000,"target":"B1"}`,
		`{"id":"t","mode":"RESOURCE_PREAUTH","maxCents":100000,"depth":3}`,
	} {
		r := consoleRequest("POST", "/api/tasks", body)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		page.ServeHTTP(w, r)
		if w.Code != 400 || !strings.Contains(w.Body.String(), protocol.InvalidSchema) || len(console.calls) != 0 {
			t.Fatalf("invalid task %s: %d %s calls=%v", body, w.Code, w.Body, console.calls)
		}
	}
}

func TestConsoleRejectsUnsafeAmountsAndUnrelatedEvidence(t *testing.T) {
	unsafe := int64(9007199254740992)
	rights := protocol.Rights{Constraints: map[string]protocol.Constraint{"business.amount": {Max: &unsafe}}}
	for _, detail := range []procurement.TaskSummary{
		{Task: protocol.Task{Rights: rights}},
		{Grants: []protocol.Grant{{GrantClaims: protocol.GrantClaims{TaskID: "T1", Rights: rights}}}},
		{Evidence: []procurement.Execution{{Decision: framework.Decision{TaskID: "T1"}, Order: &procurement.Order{TaskID: "T1", Total: unsafe}}}},
		{Grants: []protocol.Grant{{GrantClaims: protocol.GrantClaims{TaskID: "T2"}}}},
		{Evidence: []procurement.Execution{{Decision: framework.Decision{TaskID: "T1"}, Order: &procurement.Order{TaskID: "T2", Total: 80000}}}},
		{Evidence: []procurement.Execution{{Decision: framework.Decision{TaskID: "T2"}}}},
	} {
		w := httptest.NewRecorder()
		testHandler(&demoConsole{detail: detail}).ServeHTTP(w, consoleRequest("GET", "/api/tasks/T1", ""))
		if w.Code != 400 || !strings.Contains(w.Body.String(), protocol.InvalidSchema) || strings.Contains(w.Body.String(), "T2") {
			t.Fatalf("unsafe details: %d %s", w.Code, w.Body)
		}
	}
}

func TestConsoleWritesRejectCrossSiteBeforeDispatch(t *testing.T) {
	for _, path := range []string{"/api/tasks", "/api/tasks/T1/risk", "/api/grants/G1/status"} {
		console := &demoConsole{}
		w := httptest.NewRecorder()
		r := consoleRequest("POST", path, "{}")
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		testHandler(console).ServeHTTP(w, r)
		var rejection protocol.Error
		if w.Code != http.StatusForbidden || protocol.Decode(w.Body.Bytes(), &rejection) != nil || rejection.Code != protocol.Unauthorized ||
			console.calls != nil {
			t.Fatalf("POST %s: %d %s, calls %v", path, w.Code, w.Body, console.calls)
		}
	}
}

func TestConsoleRejectsAmbiguousWriteHeaders(t *testing.T) {
	console := &demoConsole{}
	handler := testHandler(console)
	for header, status := range map[string]int{"Authorization": 403, "Origin": 403, "Sec-Fetch-Site": 403, "Content-Type": 400} {
		r := consoleRequest("POST", "/api/tasks/T1/risk", `{"risk":"NORMAL"}`)
		r.Header.Set("Origin", "http://"+r.Host)
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Header.Set("Content-Type", "application/json")
		r.Header.Add(header, "another-value")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status || console.calls != nil {
			t.Errorf("duplicate %s: %d, calls %v", header, w.Code, console.calls)
		}
	}
}

func TestConsoleRejectsInvalidWrites(t *testing.T) {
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
			r := consoleRequest("POST", "/api/tasks/task/risk", tc.body)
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
			testHandler(console).ServeHTTP(w, r)
			var rejection protocol.Error
			if w.Code != tc.status || protocol.Decode(w.Body.Bytes(), &rejection) != nil || rejection.Code != tc.code ||
				(tc.backend == nil && console.calls != nil) {
				t.Fatalf("unexpected rejection: %d %s, calls %v", w.Code, w.Body, console.calls)
			}
			if tc.name == "conflict" && rejection.Object != "B1" || strings.Contains(w.Body.String(), "sensitive") {
				t.Fatalf("unexpected error detail: %s", w.Body)
			}
		})
	}
}

func TestConsoleServesOnlyEmbeddedPageAndAssets(t *testing.T) {
	handler := testHandler(&demoConsole{})
	for _, asset := range []struct{ path, mime, content string }{
		{"/", "text/html", "/static/app.js"},
		{"/static/app.css", "text/css", "@font-face"},
		{"/static/ibm-plex-sans.woff2", "font/woff2", "wOF2"},
		{"/static/ibm-plex-sans-LICENSE.txt", "text/plain", "SIL OPEN FONT LICENSE"},
		{"/static/app.js", "text/javascript", "/api/state"},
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

type testAgent struct {
	state     demoagent.State
	err       error
	calls     int
	started   demoagent.Request
	cancelled string
}

func (a *testAgent) Status(context.Context) (demoagent.State, error) {
	a.calls++
	return a.state, a.err
}

func (a *testAgent) Start(ctx context.Context, in demoagent.Request) (demoagent.State, error) {
	a.started = in
	return a.Status(ctx)
}

func (a *testAgent) Cancel(ctx context.Context, id string) (demoagent.State, error) {
	a.cancelled = id
	return a.Status(ctx)
}

func TestAgentControlUsesOnlyInjectedRunner(t *testing.T) {
	const token = "test-operator"
	runID := protocol.GenerateNonce()
	agent := &testAgent{state: demoagent.State{NextRunID: runID, Capability: demoagent.Capability{Available: true, Model: "example"}}}
	page := Handler(&demoConsole{}, InstanceView{Name: "test"}, nil, token, agent)
	start := `{"runId":"` + runID + `","taskId":"test","goal":"private-goal"}`
	const route = "/api/demo/runs"
	cancel := route + "/" + runID + "/cancel"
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
		before := agent.calls
		page.ServeHTTP(w, req)
		if w.Code != want || strings.Contains(w.Body.String(), "private") || strings.Contains(w.Body.String(), token) {
			t.Fatalf("unexpected response to %s: %d", path, w.Code)
		}
		if want == 200 {
			var got demoagent.State
			if protocol.Decode(w.Body.Bytes(), &got) != nil || !reflect.DeepEqual(got, agent.state) {
				t.Fatalf("unexpected state for %s: %+v", path, got)
			}
		}
		// Invalid requests must stop before the runner. Accepted calls include its errors.
		calls := 1
		if want == 400 || want == 403 {
			calls = 0
		}
		if agent.calls-before != calls {
			t.Fatalf("%s: got %d calls, want %d", path, agent.calls-before, calls)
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
	}
	agent.state.NextRunID = protocol.GenerateNonce()
	agent.state.Run = &demoagent.Run{RunID: runID, Actor: "B1", TaskID: "test", Status: "running", Steps: []demoagent.Step{}}
	send("POST", route, start, "", "", 200)
	if agent.started != (demoagent.Request{RunID: runID, TaskID: "test", Goal: "private-goal"}) {
		t.Fatal("wrong start parameters")
	}
	agent.state.Run.Status = "cancelled"
	send("POST", cancel, "{}", "", "", 200)
	if agent.cancelled != runID {
		t.Fatal("cancel selected the wrong run")
	}
	agent.err = protocol.Reject(protocol.StateConflict, runID)
	send("POST", route, start, "", "", 409)
	agent.err = errors.New("private configuration detail")
	send("GET", "/api/demo/agent", "", "", "", 503)
	send("POST", route, start, "", "", 503)
	send("POST", cancel, "{}", "", "", 503)
	w := httptest.NewRecorder()
	page.ServeHTTP(w, consoleRequest("GET", "/api/state", ""))
	if w.Code != 200 {
		t.Fatal("runner failure blocked the snapshot")
	}
}
