package lifecycle

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"grad/internal/procurement"
	"grad/internal/protocol"
	"grad/internal/web"
)

func TestEphemeralServiceLeavesConsolePortUnbound(t *testing.T) {
	manager := Manager{Root: t.TempDir()}
	instance, err := manager.reserve("verify-ephemeral", true)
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
	instance, err := (Manager{Root: t.TempDir()}).reserve("verify-access", false)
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
	req := httptest.NewRequest("POST", "http://127.0.0.1/api/demo/quote", strings.NewReader(`{"actor":"B1","taskId":"T1","productId":"P1","quantity":1}`))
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
	instance, err := manager.reserve("verify-console", false)
	if err != nil {
		t.Fatal(err)
	}
	app := &App{domain: "C", Instance: instance, Scene: &procurement.Scene{}}
	hub := web.NewHub()
	defer hub.Close()
	var logs bytes.Buffer
	logger := slog.New(consoleLogHandler{Handler: slog.NewTextHandler(&logs, nil), publish: hub.Publish})
	listeners, err := app.listenHTTP(nil, logger, hub)
	if err != nil {
		t.Fatal(err)
	}
	if len(listeners) != 2 {
		t.Fatalf("persistent service bound %d ports", len(listeners))
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- serveHTTP(ctx, listeners, hub) }()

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
	logger.Info("[B-MCP]", "tool", "request_quote", "actor", "B1", "authorization", "local-secret")
	logger.Info("[C-GATEWAY]", "action", "quote.read", "task", "T1", "code", "ALLOW")
	logger.Info("[FABRIC-EV]", "kind", "grant", "id", "G1", "status", "REVOKED")
	logger.With("role", "delegate").Info("[A-MCP]", "tool", "list_tasks", "code", "ALLOW")
	for _, want := range []string{`"source":"B-MCP"`, `"source":"C-GATEWAY"`, `"source":"FABRIC-EV"`, `"source":"A-MCP"`} {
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
	if !strings.Contains(logs.String(), "[B-MCP]") {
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
