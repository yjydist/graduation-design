package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"grad/internal/protocol"
	"grad/internal/service"
)

type demoConsole struct {
	Console
	calls []any
	err   error
}

func (s *demoConsole) Observe(context.Context) (service.Observation, error) {
	return service.Observation{
		Actors:    []service.ActorSummary{{Name: "B1", DID: "did:web:127.0.0.1%3A18302:subjects:B1", KeyVersion: 2}},
		Decisions: []service.Decision{{ID: "D1", Code: "ALLOW", StateMillis: 0.2}},
		Issues:    []service.ObservationIssue{{Section: "domain", ID: "A", Code: protocol.StateUnavailable}},
	}, s.err
}

func (s *demoConsole) GrantStatus(_ context.Context, id, status string) error {
	s.calls = []any{id, status}
	return s.err
}

func (s *demoConsole) Replace(_ context.Context, actor, task, oldActor, target string, limit int64) (string, error) {
	s.calls = []any{actor, task, oldActor, target, limit}
	return "grant-replaced", s.err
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

type testEvents struct{}

func (testEvents) Events(context.Context) []service.EventNotice {
	return []service.EventNotice{{TxID: "tx123", Block: 8}}
}

func testHandler(console Console, hub *Hub) http.Handler {
	return Handler(console, InstanceView{
		Name: "demo", Channel: "grad", Ports: map[string]int{"B": 18302}, MCPConfig: "/demo/mcp.json",
		Endpoints: map[string]string{"B1": "http://127.0.0.1:18302/mcp"},
	}, testEvents{}, hub)
}

func consoleRequest(method, path, body string) *http.Request {
	return httptest.NewRequest(method, "http://127.0.0.1:18304"+path, strings.NewReader(body))
}

func TestConsoleReturnsDegradedSnapshotWithRecentEvents(t *testing.T) {
	hub := NewHub()
	defer hub.Close()
	hub.Publish(Activity{Source: "FABRIC-EV", Action: "grant"})
	w := httptest.NewRecorder()
	testHandler(&demoConsole{}, hub).ServeHTTP(w, consoleRequest("GET", "/api/state", ""))
	if w.Code != http.StatusOK || w.Header().Get("X-Grad-Instance") != "demo" {
		t.Fatalf("GET /api/state: %d %v", w.Code, w.Header())
	}
	for _, expected := range []string{`"mcpConfig":"/demo/mcp.json"`, `"keyVersion":2`, `"stateMillis":0.2`,
		`"code":"STATE_UNAVAILABLE"`, `"txId":"tx123"`, `"source":"FABRIC-EV"`} {
		if !strings.Contains(w.Body.String(), expected) {
			t.Errorf("snapshot missing %s", expected)
		}
	}
	for _, forbidden := range []string{"privateKey", "tokens.env", "Authorization", "salt"} {
		if strings.Contains(w.Body.String(), forbidden) {
			t.Errorf("snapshot has private field %q", forbidden)
		}
	}
}

func TestConsoleManagementRoutes(t *testing.T) {
	cases := []struct {
		path, body, action, grant string
		expected                  []any
	}{
		{"/api/grants/G1/status", `{"status":"REVOKED"}`, "grant.status", "", []any{"G1", protocol.Revoked}},
		{"/api/tasks/T1/replace", `{"oldActor":"B1","target":"B2","maxCents":200}`, "task.replace", "grant-replaced", []any{"A1", "T1", "B1", "B2", int64(200)}},
		{"/api/tasks", `{"id":"T1","mode":"RESOURCE_PREAUTH","maxCents":200,"depth":3,"target":"B1"}`, "task.create", "grant-created", []any{"T1", protocol.ResourcePreauth, int64(200), 3, "B1"}},
		{"/api/tasks/T1/risk", `{"risk":"BLOCKED"}`, "task.risk", "", []any{"T1", service.Blocked}},
		{"/api/domains/A/status", `{"status":"SUSPENDED"}`, "domain.status", "", []any{"A", protocol.Suspended}},
		{"/api/actors/B1/rotate", `{}`, "actor.rotate", "", []any{"B1"}},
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
