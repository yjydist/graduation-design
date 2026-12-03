//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestAssistantDrainsModelRequestOnSIGTERM(t *testing.T) {
	const childConfig = "GRAD_TEST_ASSISTANT_SIGNAL_CONFIG"
	const childAddress = "GRAD_TEST_ASSISTANT_SIGNAL_ADDR"
	if config := os.Getenv(childConfig); config != "" {
		os.Args = []string{"grad-agent", "serve", "--config", config, "--listen", os.Getenv(childAddress)}
		main()
		return
	}

	mcpServer := mcp.NewServer(&mcp.Implementation{Name: "signal-fixture"}, nil)
	endpoint := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return mcpServer
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true}))
	defer endpoint.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	modelStarted := make(chan struct{}, 1)
	modelCanceled := make(chan struct{}, 1)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		modelStarted <- struct{}{}
		select {
		case <-r.Context().Done():
			modelCanceled <- struct{}{}
		case <-ctx.Done():
		}
	}))
	defer model.Close()

	listen, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listen.Addr().String()
	_ = listen.Close()
	configPath := filepath.Join(t.TempDir(), "agent.yaml")
	config := fmt.Sprintf(`llm:
  default:
    provider: openai
    base_url: %s
    model: signal-fixture
    api_key_env: GRAD_TEST_ASSISTANT_MODEL_KEY
    timeout: 30s
mcp:
  signal:
    url: %s
assistant:
  mcp_endpoints: [signal]
`, model.URL, endpoint.URL)
	if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAssistantDrainsModelRequestOnSIGTERM$")
	child.Env = append(os.Environ(), childConfig+"="+configPath, childAddress+"="+address, "GRAD_TEST_ASSISTANT_MODEL_KEY=signal-fixture-key")
	var diagnostics bytes.Buffer
	child.Stderr = &diagnostics
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if child.ProcessState == nil {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	}()
	client := &http.Client{Timeout: 8 * time.Second}
	defer client.CloseIdleConnections()
	baseURL := "http://" + address
	ready, stopWaiting := context.WithTimeout(ctx, 3*time.Second)
	defer stopWaiting()
	for {
		req, err := http.NewRequestWithContext(ready, http.MethodGet, baseURL+"/health/ready", nil)
		if err != nil {
			t.Fatal(err)
		}
		if resp, err := client.Do(req); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		select {
		case <-ready.Done():
			t.Fatal("assistant did not become ready")
		case <-time.After(20 * time.Millisecond):
		}
	}
	input, _ := json.Marshal(map[string]string{"mcpUrl": endpoint.URL, "message": "wait for model"})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/chat", bytes.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer signal-fixture-token")
	response := make(chan error, 1)
	go func() {
		resp, err := client.Do(req)
		if err != nil {
			response <- err
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err == nil && (resp.StatusCode != http.StatusBadGateway || !strings.Contains(string(body), "assistant model request failed")) {
			err = fmt.Errorf("unexpected response during drain: HTTP %d, %s", resp.StatusCode, body)
		}
		response <- err
	}()
	select {
	case <-modelStarted:
	case err := <-response:
		t.Fatalf("assistant ended the request before reaching the model: %v", err)
	case <-ctx.Done():
		t.Fatal("assistant did not reach the model")
	}
	if err := child.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-modelCanceled:
	case <-ctx.Done():
		t.Fatal("assistant left the model request running")
	}
	select {
	case err := <-response:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("assistant did not drain the in-flight HTTP request")
	}
	if err := child.Wait(); err != nil {
		t.Fatalf("assistant exit: %v\n%s", err, diagnostics.String())
	}
}
