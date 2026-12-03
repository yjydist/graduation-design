package mcpclient_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"grad/agent/mcpclient"
)

func TestStreamableHTTPToolCallsAndSSENotifications(t *testing.T) {
	const token = "secret-mcp-token"
	server := newEchoServer(token)
	stream := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	getStarted := make(chan struct{}, 1)
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodGet {
			select {
			case getStarted <- struct{}{}:
			default:
			}
		}
		stream.ServeHTTP(w, r)
	}))
	defer web.Close()

	opts := mcpclient.Options{URL: web.URL}
	if unauthorized, err := mcpclient.Connect(t.Context(), opts); err == nil {
		unauthorized.Close()
		t.Fatal("unauthenticated MCP connection succeeded")
	}
	opts.BearerToken = token
	client, err := mcpclient.Connect(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	assertEcho(t, client, "[REDACTED_API_KEY]")

	select {
	case <-getStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("MCP session did not request the standalone SSE stream")
	}
	server.AddTool(&mcp.Tool{Name: "extra", InputSchema: objectSchema}, echoTool("extra"))
	select {
	case <-client.ToolChanges():
	case <-time.After(5 * time.Second):
		t.Fatal("tool list notification was not delivered over SSE")
	}
}

func TestStdioToolCall(t *testing.T) {
	client, err := mcpclient.Connect(t.Context(), mcpclient.Options{
		Command: os.Args[0],
		Args:    []string{"-test.run", "^TestStdioServer$", "--", "stdio-server"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	assertEcho(t, client, "stdio-value")
}

func TestStdioServer(t *testing.T) {
	if os.Args[len(os.Args)-1] != "stdio-server" {
		return
	}
	if err := newEchoServer("stdio-value").Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

var objectSchema = map[string]any{"type": "object", "properties": map[string]any{}}

func newEchoServer(value string) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "example-server"}, nil)
	server.AddTool(&mcp.Tool{Name: "echo", InputSchema: objectSchema}, echoTool(value))
	return server
}

func echoTool(value string) mcp.ToolHandler {
	return func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if string(req.Params.Arguments) != "{}" {
			return &mcp.CallToolResult{IsError: true}, nil
		}
		return &mcp.CallToolResult{StructuredContent: map[string]any{"value": value}}, nil
	}
}

func assertEcho(t *testing.T, client *mcpclient.Client, want string) {
	t.Helper()
	tools, err := client.Tools(t.Context())
	if err != nil || len(tools) != 1 || tools[0].Name != "echo" || tools[0].InputSchema["type"] != "object" {
		t.Fatalf("unexpected tool list: %v, %v", tools, err)
	}
	out, isError, err := client.Call(t.Context(), "echo", nil)
	if err != nil || isError {
		t.Fatalf("unexpected tool result: %v, %v", isError, err)
	}
	var value map[string]string
	if err := json.Unmarshal([]byte(out), &value); err != nil || value["value"] != want {
		t.Fatal("tool output did not match the expected redacted value")
	}
}
