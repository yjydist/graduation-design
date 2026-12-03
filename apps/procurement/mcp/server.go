// Package mcp exposes procurement operations over authorized streamable HTTP.
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"grad/framework/transport/httpx"
	"grad/framework/transport/redact"
	"grad/procurement/auth"
	"grad/procurement/domain"
	"grad/protocol/registry"
)

type TokenAuthorizer interface {
	Authenticate(context.Context, string) (auth.MCPIdentity, []string, error)
}

// Backend executes the same business operations as the browser, with the
// caller resolved from the bearer token and bound to the current task lease.
type Backend interface {
	InvokeTool(context.Context, auth.MCPIdentity, domain.ToolCommand) (domain.ToolReply, error)
}

// TraceStore persists a start record before effects and finalizes it after the
// tool returns. An interrupted call remains visible as STARTED.
type TraceStore interface {
	StartToolTrace(context.Context, auth.MCPIdentity, string) (int64, error)
	FinishToolTrace(context.Context, int64, domain.ToolTraceOutcome) error
}

type toolServer struct {
	backend Backend
	traces  TraceStore
	logger  *slog.Logger
}

type authorizedRequest struct {
	identity auth.MCPIdentity
	scopes   []string
	bearer   string
}

type authorizedRequestKey struct{}

var (
	canonicalCode = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	keySeparators = strings.NewReplacer("_", "", "-", "")
)

// NewServer returns the /mcp handler. Every HTTP request reauthenticates the
// bearer and obtains a fresh server tool set. No MCP session can retain a
// revoked scope or be resumed by a different bearer.
func NewServer(tokens TokenAuthorizer, backend Backend, traces TraceStore, logger *slog.Logger) (http.Handler, error) {
	if tokens == nil || backend == nil || traces == nil {
		return nil, errors.New("MCP server requires token authorization, business tools and a trace store")
	}
	if logger == nil {
		logger = slog.Default()
	}
	s := toolServer{backend: backend, traces: traces, logger: logger}
	handler := sdk.NewStreamableHTTPHandler(func(r *http.Request) *sdk.Server {
		bound := r.Context().Value(authorizedRequestKey{}).(authorizedRequest)
		return s.forRequest(bound)
	}, &sdk.StreamableHTTPOptions{
		Stateless: true, JSONResponse: true, MaxRequestBodyBytes: 256 << 10,
	})
	protected := http.NewCrossOriginProtection().Handler(handler)

	return httpx.WithRequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		scheme, bearer, ok := strings.Cut(r.Header.Get("Authorization"), " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || bearer == "" || len(r.Header.Values("Authorization")) != 1 {
			writeBearerError(w, r)
			return
		}
		identity, scopes, err := tokens.Authenticate(r.Context(), bearer)
		if err != nil {
			switch {
			case errors.Is(err, auth.ErrBearerRequired), errors.Is(err, auth.ErrSessionRequired):
				writeBearerError(w, r)
			case errors.Is(err, auth.ErrScopeForbidden):
				httpx.WriteError(w, http.StatusForbidden, httpx.RequestID(r), "MCP_SCOPE_FORBIDDEN", nil, "MCP token is outside its authorized scope")
			default:
				status := httpx.MapError(err).StatusCode
				if status == http.StatusForbidden || status == http.StatusUnauthorized {
					writeBearerError(w, r)
				} else {
					httpx.WriteError(w, http.StatusServiceUnavailable, httpx.RequestID(r), registry.ErrCodeStateUnavailable, nil, "MCP authorization is unavailable")
				}
			}
			return
		}
		bound := authorizedRequest{identity: identity, scopes: scopes, bearer: bearer}
		protected.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), authorizedRequestKey{}, bound)))
	})), nil
}

func writeBearerError(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	httpx.WriteError(w, http.StatusUnauthorized, httpx.RequestID(r), "MCP_BEARER_REQUIRED", nil, "a valid MCP bearer token is required")
}

func (s toolServer) forRequest(bound authorizedRequest) *sdk.Server {
	server := sdk.NewServer(&sdk.Implementation{Name: "procurement"}, &sdk.ServerOptions{
		SetCacheable: func(_ context.Context, _ sdk.Request, cache *sdk.Cacheable) {
			cache.TTLMs, cache.CacheScope = 0, "private"
		},
	})
	visible := make(map[string]struct{}, len(bound.scopes))
	for _, binding := range toolBindings {
		if slices.Contains(bound.scopes, binding.tool.Name) {
			visible[binding.tool.Name] = struct{}{}
			server.AddTool(&binding.tool, func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
				return s.invoke(ctx, bound, binding, req.Params.Arguments), nil
			})
		}
	}

	// Capture authenticated calls that SDK discovery intentionally hides.
	server.AddReceivingMiddleware(func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, request sdk.Request) (sdk.Result, error) {
			if method != "tools/call" {
				return next(ctx, method, request)
			}
			req, ok := request.(*sdk.CallToolRequest)
			if ok && req.Params != nil {
				if _, permitted := visible[req.Params.Name]; permitted {
					return next(ctx, method, request)
				}
			}

			traceID, err := s.traces.StartToolTrace(ctx, bound.identity, "unavailable")
			if err != nil {
				return toolRejection(registry.ErrCodeStateUnavailable), nil
			}
			s.finishTrace(ctx, traceID, domain.ToolTraceOutcome{Code: "MCP_SCOPE_FORBIDDEN"})
			return toolRejection("MCP_SCOPE_FORBIDDEN"), nil
		}
	})
	return server
}

func (s toolServer) invoke(ctx context.Context, bound authorizedRequest, binding toolBinding, raw json.RawMessage) *sdk.CallToolResult {
	traceID, err := s.traces.StartToolTrace(ctx, bound.identity, binding.tool.Name)
	if err != nil {
		return toolRejection(registry.ErrCodeStateUnavailable)
	}
	trace := domain.ToolTraceOutcome{Code: "OK"}
	defer func() { s.finishTrace(ctx, traceID, trace) }()

	command, err := binding.decode(raw)
	if err != nil {
		trace.Code = registry.ErrCodeInvalidSchema
		return toolRejection(trace.Code)
	}
	reply, err := s.backend.InvokeTool(ctx, bound.identity, command)
	trace.TaskID, trace.RunID = evidenceID(reply.TaskID), evidenceID(reply.RunID)
	if err != nil {
		trace.Code = registry.CodeOf(err)
		if !canonicalCode.MatchString(trace.Code) || strings.Contains(trace.Code, bound.bearer) {
			trace.Code = registry.ErrCodeStateUnavailable
		}
		return toolRejection(trace.Code)
	}

	raw, err = safeOutput(reply.Output, bound.bearer)
	if err != nil {
		trace.Code = registry.ErrCodeStateUnavailable
		return toolRejection(trace.Code)
	}
	result := &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: string(raw)}}}
	if raw[0] == '{' {
		// MCP 2025-11-25 requires object-shaped structured content.
		result.StructuredContent = raw
	}
	return result
}

func (s toolServer) finishTrace(ctx context.Context, id int64, outcome domain.ToolTraceOutcome) {
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if err := s.traces.FinishToolTrace(finish, id, outcome); err != nil {
		// The durable STARTED row still identifies the call. Avoid replacing
		// a successful response with a retryable failure after effects.
		s.logger.Warn("could not finalize MCP tool trace", "traceId", id)
	}
}

func toolRejection(code string) *sdk.CallToolResult {
	raw, _ := json.Marshal(map[string]string{"code": code, "message": "procurement operation declined"})
	return &sdk.CallToolResult{
		StructuredContent: json.RawMessage(raw), Content: []sdk.Content{&sdk.TextContent{Text: string(raw)}}, IsError: true,
	}
}

func evidenceID(value string) string {
	if len(value) <= 256 && !strings.ContainsAny(value, "\r\n\t") &&
		auth.RedactMCPBearers(value) == value && redact.Text(value, "[REDACTED]") == value {
		return value
	}
	return ""
}

func safeOutput(out any, bearer string) (json.RawMessage, error) {
	if out == nil {
		return json.RawMessage(`{}`), nil
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	return json.Marshal(redactValue(value, bearer))
}

func redactValue(value any, bearer string) any {
	switch field := value.(type) {
	case string:
		return auth.RedactMCPBearers(redact.Text(field, "[REDACTED]", bearer))
	case []any:
		for i, item := range field {
			field[i] = redactValue(item, bearer)
		}
		return field
	case map[string]any:
		clean := make(map[string]any, len(field))
		for key, item := range field {
			switch strings.ToLower(keySeparators.Replace(key)) {
			case "privatekey", "apikey", "bearertoken", "authorization", "password", "salt", "disclosuresalt", "sdjwt", "disclosure", "disclosures":
				continue
			}
			if redactValue(key, bearer) == key {
				clean[key] = redactValue(item, bearer)
			}
		}
		return clean
	default:
		return value
	}
}
