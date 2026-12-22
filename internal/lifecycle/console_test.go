package lifecycle

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"grad/internal/demoagent"
	"grad/internal/procurement"
	"grad/internal/protocol"
)

func consoleInstance(t *testing.T, demo bool) Instance {
	t.Helper()
	port, err := freeRange(t.Context(), 18200, instanceHTTPPorts)
	if err != nil {
		t.Fatal(err)
	}
	return Instance{Demo: demo, Roster: procurement.SingleBuyer, HTTPBase: port, Allocation: protocol.GenerateNonce()}
}

func waitForShutdown(ctx context.Context) error { <-ctx.Done(); return nil }

func testRunner(t *testing.T) *demoagent.Runner {
	t.Helper()
	t.Setenv("LLM_BASE_URL", "http://127.0.0.1:1/v1")
	t.Setenv("LLM_MODEL", "test-model")
	t.Setenv("LLM_API_KEY", "never-share")
	cfg, err := demoagent.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := demoagent.New(cfg, nil, nil)
	t.Cleanup(r.Close)
	return r
}

func TestAgentOnlyAvailableThroughConsole(t *testing.T) {
	i := consoleInstance(t, true)
	app := &App{Instance: i, node: i.newDomain("B"), admin: protocol.GenerateNonce()}
	listeners, err := app.listenHTTP([]*App{app}, testRunner(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range listeners {
		defer l.Close()
	}
	for _, route := range []string{"/internal/demo/agent", "/internal/demo/runs", "/api/demo/agent"} {
		w := httptest.NewRecorder()
		listeners[0].server.Handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, route, nil))
		if w.Code != 404 {
			t.Fatalf("buyer exposes %s: %d", route, w.Code)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/demo/agent", nil)
	w := httptest.NewRecorder()
	listeners[1].server.Handler.ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "test-model") || strings.Contains(w.Body.String(), "never-share") {
		t.Fatalf("bad model projection, status %d", w.Code)
	}
}

func TestExperimentLeavesConsolePortUnbound(t *testing.T) {
	instance := consoleInstance(t, false)
	address := "127.0.0.1:" + strconv.Itoa(instance.ConsolePort())
	reserved, err := net.Listen("tcp4", address)
	if err != nil {
		t.Fatal(err)
	}
	defer reserved.Close()

	app := &App{Instance: instance, node: instance.newDomain("C")}
	listeners, err := app.listenHTTP([]*App{app}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		for _, listener := range listeners {
			listener.Close()
		}
	}()
	if len(listeners) != 1 || app.ConsoleURL() != "" {
		t.Fatalf("experiment bound %d ports", len(listeners))
	}
}

func TestConsoleClosesPreconnections(t *testing.T) {
	instance := consoleInstance(t, true)
	app := &App{Instance: instance, node: instance.newDomain("C")}
	app.admin = protocol.GenerateNonce()
	listeners, err := app.listenHTTP([]*App{app}, testRunner(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(listeners) != 2 {
		t.Fatalf("demo bound %d ports", len(listeners))
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- serveHTTP(ctx, listeners, waitForShutdown) }()

	client := &http.Client{Timeout: 3 * time.Second}
	base := "http://127.0.0.1:" + strconv.Itoa(instance.ConsolePort())
	// Browsers can preconnect without sending an HTTP header.
	preconnected, err := net.Dial("tcp", listeners[0].Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer preconnected.Close()
	for _, path := range []string{"/api/stream", "/api/history/orders", "/internal/activity"} {
		res, err := client.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusNotFound {
			t.Fatalf("retired route %s: %d", path, res.StatusCode)
		}
	}
	cancel()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("HTTP listeners did not drain")
	}
}
