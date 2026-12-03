package mcp_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"grad/procurement/auth"
	"grad/procurement/domain"
	procuremcp "grad/procurement/mcp"
	"grad/protocol/registry"
)

const (
	actorToken = "mcp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	actorDID   = "did:web:b.example:agent"
)

func TestScopesIdentityStrictArgumentsAndAudit(t *testing.T) {
	authority := &tokenAuthority{}
	authority.taskAccess.Store(true)
	var invocations atomic.Int32
	backend := toolBackend(func(_ context.Context, identity auth.MCPIdentity, cmd domain.ToolCommand) (domain.ToolReply, error) {
		invocations.Add(1)
		if identity.SubjectDID != actorDID || cmd.Name != domain.InspectWalletTool {
			t.Error("tool received the wrong trusted caller or name")
		}
		args := cmd.Arguments.(domain.InspectWalletArgs)
		if args.TaskID != "task-10" || args.LeaseID != "lease-10" {
			return domain.ToolReply{}, registry.Reject(registry.ErrCodeTaskScopeMismatch)
		}
		return domain.ToolReply{
			TaskID: "task-10", RunID: "run-10",
			Output: map[string]any{"visible": "ready", "private_key": "key-material",
				"nested": []any{map[string]any{"salt": "disclosure-salt", "message": "token: " + actorToken}}},
		}, nil
	})
	audit := &traceStore{}
	handler, err := procuremcp.NewServer(authority, backend, audit, nil)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	client := sdk.NewClient(&sdk.Implementation{Name: "external-client"}, nil)
	session, err := client.Connect(t.Context(), &sdk.StreamableClientTransport{
		Endpoint:   server.URL,
		HTTPClient: &http.Client{Transport: bearerTransport{}},
	}, &sdk.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	list, err := session.ListTools(t.Context(), &sdk.ListToolsParams{})
	if err != nil || len(list.Tools) != 2 {
		t.Fatalf("unexpected initial visible tool list: %v", err)
	}
	if !slices.ContainsFunc(list.Tools, func(tool *sdk.Tool) bool { return tool.Name == "inspect_wallet" }) {
		t.Fatal("token lost its entitled tool")
	}

	for _, scenario := range []struct {
		name string
		tool string
		args map[string]any
		code string
	}{
		{"spoofed actor", "inspect_wallet", map[string]any{"actor": "did:web:c.example:admin", "taskId": "task-10", "leaseId": "lease-10"}, registry.ErrCodeInvalidSchema},
		{"hidden tool", "delegate_grant", nil, "MCP_SCOPE_FORBIDDEN"},
		{"foreign task", "inspect_wallet", map[string]any{"taskId": "different-task", "leaseId": "lease-10"}, registry.ErrCodeTaskScopeMismatch},
		{"bound task", "inspect_wallet", map[string]any{"taskId": "task-10", "leaseId": "lease-10"}, "OK"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			reply, err := session.CallTool(t.Context(), &sdk.CallToolParams{Name: scenario.tool, Arguments: scenario.args})
			if err != nil {
				t.Fatal(err)
			}
			rendered, err := json.Marshal(reply)
			if err != nil {
				t.Fatal(err)
			}
			if scenario.code == "OK" {
				if reply.IsError || !strings.Contains(string(rendered), "ready") {
					t.Fatal("valid call failed")
				}
			} else if !reply.IsError || !strings.Contains(string(rendered), scenario.code) {
				t.Fatalf("unexpected rejection for %s", scenario.name)
			}
			for _, secret := range []string{actorToken, "key-material", "disclosure-salt"} {
				if strings.Contains(string(rendered), secret) {
					t.Fatal("MCP response leaked a credential")
				}
			}
		})
	}
	if invocations.Load() != 2 {
		t.Fatalf("spoofed or hidden tool called business backend; invocations=%d", invocations.Load())
	}

	authority.taskAccess.Store(false)
	list, err = session.ListTools(t.Context(), &sdk.ListToolsParams{})
	if err != nil || len(list.Tools) != 1 || list.Tools[0].Name != "list_tasks" {
		t.Fatalf("prior session retained removed scope: %v", err)
	}
	authority.revoked.Store(true)
	if _, err := session.ListTools(t.Context(), &sdk.ListToolsParams{}); err == nil {
		t.Fatal("previous MCP session survived token revocation")
	}

	audit.mu.Lock()
	defer audit.mu.Unlock()
	want := []domain.ToolTraceOutcome{
		{Code: registry.ErrCodeInvalidSchema},
		{Code: "MCP_SCOPE_FORBIDDEN"},
		{Code: registry.ErrCodeTaskScopeMismatch},
		{Code: "OK", TaskID: "task-10", RunID: "run-10"},
	}
	if !slices.Equal(audit.outcomes, want) {
		t.Fatalf("unexpected sanitized audit trail: %+v", audit.outcomes)
	}
}

func TestListResultsUseTextForObjectOnlyClients(t *testing.T) {
	for _, tasks := range [][]string{{"task-10"}, {}} {
		backend := toolBackend(func(_ context.Context, _ auth.MCPIdentity, cmd domain.ToolCommand) (domain.ToolReply, error) {
			if cmd.Name != domain.ListTasksTool {
				t.Fatalf("unexpected tool %q", cmd.Name)
			}
			return domain.ToolReply{Output: tasks}, nil
		})
		handler, err := procuremcp.NewServer(&tokenAuthority{}, backend, &traceStore{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		server := httptest.NewServer(handler)
		defer server.Close()
		client := sdk.NewClient(&sdk.Implementation{Name: "object-only-client"}, nil)
		session, err := client.Connect(t.Context(), &sdk.StreamableClientTransport{Endpoint: server.URL,
			HTTPClient: &http.Client{Transport: bearerTransport{}}}, &sdk.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		reply, err := session.CallTool(t.Context(), &sdk.CallToolParams{Name: "list_tasks"})
		if err != nil {
			t.Fatal(err)
		}
		if reply.IsError || reply.StructuredContent != nil || len(reply.Content) != 1 {
			t.Fatalf("unexpected list result: %+v", reply)
		}
		content, ok := reply.Content[0].(*sdk.TextContent)
		var got []string
		if !ok || json.Unmarshal([]byte(content.Text), &got) != nil || !slices.Equal(got, tasks) {
			t.Fatalf("unexpected text fallback: %+v", reply.Content)
		}
	}
}

type tokenAuthority struct {
	taskAccess atomic.Bool
	revoked    atomic.Bool
}

func (a *tokenAuthority) Authenticate(_ context.Context, bearer string) (auth.MCPIdentity, []string, error) {
	if bearer != actorToken || a.revoked.Load() {
		return auth.MCPIdentity{}, nil, auth.ErrBearerRequired
	}
	scopes := []string{"list_tasks"}
	if a.taskAccess.Load() {
		scopes = append(scopes, "inspect_wallet")
	}
	return auth.MCPIdentity{DeploymentID: "deploy", DomainID: "B", SubjectDID: actorDID, Kind: auth.TokenActor}, scopes, nil
}

type toolBackend func(context.Context, auth.MCPIdentity, domain.ToolCommand) (domain.ToolReply, error)

func (f toolBackend) InvokeTool(ctx context.Context, actor auth.MCPIdentity, cmd domain.ToolCommand) (domain.ToolReply, error) {
	return f(ctx, actor, cmd)
}

type traceStore struct {
	mu       sync.Mutex
	starts   []string
	outcomes []domain.ToolTraceOutcome
}

func (s *traceStore) StartToolTrace(_ context.Context, actor auth.MCPIdentity, tool string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.starts = append(s.starts, tool)
	return int64(len(s.starts)), nil
}

func (s *traceStore) FinishToolTrace(_ context.Context, _ int64, out domain.ToolTraceOutcome) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.outcomes = append(s.outcomes, out)
	return nil
}

type bearerTransport struct{}

func (bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	req := r.Clone(r.Context())
	req.Header.Set("Authorization", "Bearer "+actorToken)
	return http.DefaultTransport.RoundTrip(req)
}
