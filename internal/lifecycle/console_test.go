package lifecycle

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"grad/internal/demoagent"
	"grad/internal/framework"
	"grad/internal/procurement"
	"grad/internal/protocol"
	"grad/internal/web"
)

// Only the assignment lookup needs a wallet and ledger for a catalog-only run.
type consoleBuyer struct {
	framework.WalletStore
	procurement.Ledger
	id protocol.Identity
}

func (b consoleBuyer) Material(_ context.Context, key string) (json.RawMessage, error) {
	switch key {
	case "actor/B1":
		return json.Marshal(map[string]any{"identity": b.id})
	case "path/B1/task":
		return json.RawMessage(`{"leaf":"G2","grants":["signed"]}`), nil
	}
	return nil, protocol.Reject(protocol.PathInvalid, key)
}

func (b consoleBuyer) Snapshot(context.Context, string, int64) (protocol.VerifiedChainSnapshot, error) {
	limit := int64(100000)
	leaf := protocol.Grant{Digest: protocol.DigestBytes([]byte("signed"))}
	leaf.ID, leaf.Subject = "G2", b.id.DID
	leaf.Rights.Constraints = map[string]protocol.Constraint{"business.amount": {Max: &limit}}
	return protocol.VerifiedChainSnapshot{Task: protocol.Task{ID: "task"}, Grants: []protocol.Grant{leaf},
		Identities: map[string]protocol.Identity{b.id.DID: b.id}}, nil
}

func TestBuyerRuntimeFollowsItsDomainAndAllocation(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started := make(chan struct{}, 2)
	interrupted := make(chan struct{}, 2)
	resume := make(chan struct{})
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw, _ := io.ReadAll(req.Body)
		if bytes.Contains(raw, []byte(`"tool_call_id":"catalog"`)) {
			io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"done"}}]}`)
			return
		}
		started <- struct{}{}
		select {
		case <-req.Context().Done():
			interrupted <- struct{}{}
		case <-resume:
			io.WriteString(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"type":"function","id":"catalog","function":{"name":"list_catalog","arguments":"{}"}}]}}]}`)
		case <-ctx.Done():
		}
	}))
	t.Cleanup(model.Close)
	t.Setenv("PATH", m.Root)
	t.Setenv("LLM_BASE_URL", model.URL+"/v1")
	t.Setenv("LLM_MODEL", "test")
	t.Setenv("LLM_API_KEY", "private-test-key")
	reserve := func(m Manager, name string, ephemeral bool) Instance {
		t.Helper()
		i, err := m.reserve(t.Context(), name, ephemeral)
		if err != nil {
			t.Fatal(err)
		}
		return i
	}
	admin := protocol.GenerateNonce()
	// Each domain gets its own scene even when sharing a host process. The
	// console must reach B through its loopback port, including after B exits.
	start := func(m Manager, i Instance, domain string) (http.Handler, func()) {
		t.Helper()
		scene := &procurement.Scene{Ports: i.Ports()}
		scene.Local.Domain, scene.Local.Capabilities = domain, procurement.DomainCapabilities(domain)
		if domain == "B" {
			view, _ := scene.WalletView(ctx, "B1")
			buyer := consoleBuyer{id: protocol.Identity{ApplicationKey: protocol.ApplicationKey{DID: view.DID}, Role: view.Role}}
			scene.Local.Wallet, scene.Ledger = buyer, buyer
		}
		app := &App{domain: domain, manager: m, Instance: i, Scene: scene}
		listeners, err := app.listenHTTP(tokens{"ADMIN": admin}, slog.New(slog.DiscardHandler), web.NewHub())
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- serveHTTP(ctx, listeners) }()
		stop := sync.OnceFunc(func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
		t.Cleanup(stop)
		return listeners[len(listeners)-1].server.Handler, stop
	}
	get := func(h http.Handler, path, allocation, token string, want int) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("X-Grad-Allocation", allocation)
		out := httptest.NewRecorder()
		h.ServeHTTP(out, req)
		if out.Code != want || strings.Contains(out.Body.String(), "private-test-key") {
			t.Fatalf("%s returned %d or exposed private configuration", path, out.Code)
		}
		return out.Body.String()
	}
	const control, public = "/internal/demo/agent", "/api/demo/agent"
	temp := reserve(m, "temporary", true)
	temporary, _ := start(m, temp, "B")
	get(temporary, control, temp.AllocationID(), admin, 404)
	first := reserve(m, "demo", false)
	b, stop := start(m, first, "B")
	a, _ := start(m, first, "A")
	for _, h := range []http.Handler{a, b, temporary} {
		get(h, "/mcp", first.AllocationID(), admin, 404)
		get(h, "/internal/demo/mcp/alloc/run", first.AllocationID(), admin, 404)
	}
	console, _ := start(m, first, "C")
	second := Manager{Root: t.TempDir()}
	other := reserve(second, "demo", false)
	peer, _ := start(second, other, "B")
	get(b, control, first.AllocationID(), "", 403)
	get(b, control, other.AllocationID(), admin, 403)
	state := get(b, control, first.AllocationID(), admin, 200)
	independent := get(peer, control, other.AllocationID(), admin, 200)
	if !strings.Contains(state, `"available":true`) || !strings.Contains(state, `"nextRunId"`) || state == independent || get(console, public, "", "", 200) != state {
		t.Fatal("console did not use its own B allocation")
	}
	// Hold both requests at the model, then shut down only the first B listener.
	launch := func(i Instance) *demoagent.Client {
		t.Helper()
		client := demoagent.NewClient("http://127.0.0.1:"+strconv.Itoa(i.Ports()["B"]), admin, i.AllocationID())
		state, err := client.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Start(ctx, demoagent.Request{RunID: state.NextRunID, TaskID: "task", Goal: "browse"}); err != nil {
			t.Fatal(err)
		}
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("model request did not start")
		}
		return client
	}
	launch(first)
	remaining := launch(other)
	stop()
	get(b, control, first.AllocationID(), admin, 503)
	get(console, public, "", "", 503)
	select {
	case <-interrupted:
	case <-ctx.Done():
		t.Fatal("stopped buyer kept its model request open")
	}
	if state, err := remaining.Status(ctx); err != nil || state.Run == nil || state.Run.Status != "running" {
		t.Fatalf("unrelated buyer interrupted: %+v %v", state.Run, err)
	}
	close(resume)
	for {
		state, err := remaining.Status(ctx)
		if err != nil || state.Run == nil {
			t.Fatalf("remaining buyer unavailable: %v", err)
		}
		if run := state.Run; run.Status != "running" {
			if run.Status != "completed" || len(run.Steps) != 1 || run.Steps[0].Tool != "list_catalog" || run.Steps[0].Code != "ALLOW" {
				t.Fatalf("remaining buyer did not complete the tool call: %+v", run)
			}
			break
		}
		time.Sleep(time.Millisecond)
	}
}

func TestEphemeralServiceLeavesConsolePortUnbound(t *testing.T) {
	manager := Manager{Root: t.TempDir()}
	instance, err := manager.reserve(t.Context(), "verify-ephemeral", true)
	if err != nil {
		t.Fatal(err)
	}
	address := "127.0.0.1:" + strconv.Itoa(instance.ConsolePort())
	reserved, err := net.Listen("tcp4", address)
	if err != nil {
		t.Fatal(err)
	}
	defer reserved.Close()

	app := &App{domain: "C", Instance: instance, Scene: &procurement.Scene{}}
	listeners, err := app.listenHTTP(nil, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		for _, listener := range listeners {
			listener.Close()
		}
	}()
	if len(listeners) != 1 {
		t.Fatalf("ephemeral service bound %d ports", len(listeners))
	}
}

func TestConsoleQuoteUsesIsolatedGateway(t *testing.T) {
	instance, err := (Manager{Root: t.TempDir()}).reserve(t.Context(), "demo", false)
	if err != nil {
		t.Fatal(err)
	}
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/auth/challenges" {
			t.Errorf("unexpected gateway request %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, `{"code":"UNAUTHORIZED","failedObject":"gateway-test"}`)
	}))
	t.Cleanup(gateway.Close)
	wallet := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/materials/path/B1/T1" {
			t.Errorf("unexpected wallet request %s %s", r.Method, r.URL.Path)
		}
		io.WriteString(w, `{"leaf":"T1-G2","grants":["signed"]}`)
	}))
	t.Cleanup(wallet.Close)
	app := &App{domain: "C", Instance: instance, Scene: &procurement.Scene{
		Peers:  &procurement.DomainHTTP{Base: map[string]string{"B": wallet.URL}, Client: wallet.Client()},
		Access: procurement.HTTPAccess{Base: gateway.URL, Client: gateway.Client()},
	}}
	hub := web.NewHub()
	t.Cleanup(hub.Close)
	admin := protocol.GenerateNonce()
	listeners, err := app.listenHTTP(tokens{"ADMIN": admin}, slog.New(slog.DiscardHandler), hub)
	if err != nil {
		t.Fatal(err)
	}
	for _, listener := range listeners {
		t.Cleanup(func() { listener.Close() })
	}
	req := httptest.NewRequest("POST", "http://127.0.0.1/api/demo/quote", strings.NewReader(`{"taskId":"T1","productId":"P1"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+consoleToken(admin))
	reply := httptest.NewRecorder()
	listeners[len(listeners)-1].server.Handler.ServeHTTP(reply, req)
	if reply.Code != http.StatusForbidden || !strings.Contains(reply.Body.String(), `"failedObject":"gateway-test"`) {
		t.Fatalf("console did not reach configured gateway: %d %s", reply.Code, reply.Body)
	}
}

func TestPersistentConsoleBridgesActivityAndClosesBeforeShutdown(t *testing.T) {
	manager := Manager{Root: t.TempDir()}
	instance, err := manager.reserve(t.Context(), "demo", false)
	if err != nil {
		t.Fatal(err)
	}
	app := &App{domain: "C", Instance: instance, Scene: &procurement.Scene{}}
	hub := web.NewHub()
	defer hub.Close()
	var logs bytes.Buffer
	logger := slog.New(consoleLogHandler{Handler: slog.NewTextHandler(&logs, nil), publish: hub.Publish})
	admin := protocol.GenerateNonce()
	listeners, err := app.listenHTTP(tokens{"ADMIN": admin}, logger, hub)
	if err != nil {
		t.Fatal(err)
	}
	if len(listeners) != 2 {
		t.Fatalf("persistent service bound %d ports", len(listeners))
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- serveHTTP(ctx, listeners) }()

	if !portHealth(ctx, instance, instance.Ports()["C"], true) || !portHealth(ctx, instance, instance.ConsolePort(), true) {
		t.Fatal("C domain or console is not ready")
	}
	client := &http.Client{Timeout: 3 * time.Second}
	base := "http://127.0.0.1:" + strconv.Itoa(instance.ConsolePort())
	// Browsers can preconnect without sending an HTTP header.
	preconnected, err := net.Dial("tcp", listeners[0].Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer preconnected.Close()
	stream, err := client.Get(base + "/api/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	if stream.StatusCode != http.StatusOK || stream.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("failed to open stream: %d %v", stream.StatusCode, stream.Header)
	}
	reader := bufio.NewReader(stream.Body)
	if ready, err := reader.ReadString('\n'); err != nil || ready != ": connected\n" {
		t.Fatalf("stream readiness: %q %v", ready, err)
	}
	logger.With("instance", "demo").Info("[C-GATEWAY]", "authorization", "local-secret", "action", "quote.read", "task", "T1", "code", "ALLOW")
	logger.Info("[FABRIC-EV]", "kind", "grant", "id", "G1", "status", "REVOKED")
	buyer := slog.New(consoleLogHandler{Handler: slog.NewTextHandler(io.Discard, nil), publish: remoteActivity(base, admin)})
	buyer.Info("[B-AGENT]", "action", "local-secret")
	buyer.Info("[B-AGENT]", "action", "step", "task", "T1", "actor", "B1", "id", "run1", "message", "local-secret")
	for _, want := range []string{`"source":"C-GATEWAY"`, `"source":"FABRIC-EV"`, `"source":"B-AGENT","action":"step"`} {
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			if !strings.Contains(line, want) || strings.Contains(line, "local-secret") {
				t.Fatalf("unexpected activity: %s", line)
			}
			break
		}
	}
	if !strings.Contains(logs.String(), "[C-GATEWAY]") {
		t.Fatal("bridge did not forward original record")
	}

	cancel()
	if remaining, err := io.ReadAll(reader); err != nil || strings.TrimSpace(string(remaining)) != "" {
		t.Fatalf("SSE stream did not close cleanly: %v", err)
	}
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SSE closed but HTTP listeners did not drain")
	}
}
