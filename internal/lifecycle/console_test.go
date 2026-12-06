package lifecycle

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"grad/internal/service"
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

	app := &App{Instance: instance, Cluster: &service.Cluster{}}
	listeners, err := app.listenHTTP(nil, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		for _, listener := range listeners {
			listener.Close()
		}
	}()
	if len(listeners) != 4 {
		t.Fatalf("ephemeral service bound %d ports", len(listeners))
	}
}

func TestPersistentConsoleBridgesActivityAndClosesBeforeShutdown(t *testing.T) {
	manager := Manager{Root: t.TempDir()}
	instance, err := manager.reserve("verify-console", false)
	if err != nil {
		t.Fatal(err)
	}
	app := &App{Instance: instance, Cluster: &service.Cluster{}}
	hub := web.NewHub()
	defer hub.Close()
	var logs bytes.Buffer
	logger := slog.New(consoleLogHandler{Handler: slog.NewTextHandler(&logs, nil), hub: hub})
	listeners, err := app.listenHTTP(nil, logger, hub)
	if err != nil {
		t.Fatal(err)
	}
	if len(listeners) != 5 {
		t.Fatalf("persistent service bound %d ports", len(listeners))
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- serveHTTP(ctx, listeners, hub) }()

	if !manager.ready(ctx, instance) {
		t.Fatal("persistent instance is not ready")
	}
	client := &http.Client{Timeout: 3 * time.Second}
	base := "http://127.0.0.1:" + strconv.Itoa(instance.ConsolePort())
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
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server shutdown is blocked by active SSE")
	}
	if remaining, err := io.ReadAll(reader); err != nil || strings.TrimSpace(string(remaining)) != "" {
		t.Fatalf("stream did not close cleanly: %v", err)
	}
}
