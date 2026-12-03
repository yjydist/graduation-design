// Package mcpclient connects the Agent to a standard MCP server.
package mcpclient

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"grad/agent/internal/redact"
)

// Options selects an HTTP endpoint or a local command. Timeout bounds each
// handshake or call. The tool notification stream lasts until the client closes.
type Options struct {
	URL         string
	Command     string
	Args        []string
	BearerToken string `json:"-"`
	CACertFile  string
	Timeout     time.Duration
}

// Validate checks the connection settings without executing anything.
func (o Options) Validate() error {
	if (o.URL == "") == (o.Command == "") {
		return errors.New("MCP requires exactly one of url or command")
	}
	if o.Timeout < 0 {
		return errors.New("MCP timeout must be positive")
	}
	if o.Command != "" {
		if o.BearerToken != "" || o.CACertFile != "" {
			return errors.New("MCP token and CA certificate require HTTP transport")
		}
		return nil
	}

	endpoint, err := url.Parse(o.URL)
	if err != nil || endpoint.Hostname() == "" || (endpoint.Scheme != "http" && endpoint.Scheme != "https") ||
		endpoint.User != nil || endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Fragment != "" {
		return errors.New("MCP url must be an HTTP(S) endpoint without credentials, query, or fragment")
	}
	if len(o.Args) != 0 {
		return errors.New("MCP command arguments require stdio transport")
	}
	if o.CACertFile != "" && endpoint.Scheme != "https" {
		return errors.New("MCP CA certificate requires HTTPS")
	}
	if strings.ContainsAny(o.BearerToken, " \r\n\t") {
		return errors.New("MCP token cannot contain whitespace")
	}
	return nil
}

// Tool is a model-independent view of an MCP tool, with its input schema.
type Tool struct {
	Name        string
	Description string
	InputSchema map[string]any
}

type Client struct {
	session     *mcp.ClientSession
	httpClient  *http.Client
	toolChanges <-chan struct{}
	timeout     time.Duration
	bearerToken string
}

// Connect opens a scoped session. The caller owns the session and must Close
// it after use, even if the context used to establish it has expired.
func Connect(ctx context.Context, opts Options) (*Client, error) {
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	if opts.Timeout == 0 {
		opts.Timeout = 15 * time.Second
	}

	var transport mcp.Transport
	var httpClient *http.Client
	if opts.URL != "" {
		client, err := streamHTTPClient(opts)
		if err != nil {
			return nil, err
		}
		httpClient = client
		transport = &mcp.StreamableClientTransport{Endpoint: opts.URL, HTTPClient: httpClient}
	} else {
		// The command lifetime belongs to the MCP session, not the handshake deadline.
		cmd := exec.Command(opts.Command, opts.Args...)
		transport = &mcp.CommandTransport{Command: cmd, TerminateDuration: time.Second}
	}

	toolChanges := make(chan struct{}, 1)
	client := mcp.NewClient(&mcp.Implementation{Name: "grad-agent"}, &mcp.ClientOptions{
		Capabilities: &mcp.ClientCapabilities{},
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {
			select {
			case toolChanges <- struct{}{}:
			default:
			}
		},
	})
	handshake, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()
	// Negotiate the session protocol that supports standalone SSE over GET.
	session, err := client.Connect(handshake, transport, &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
	if err != nil {
		if httpClient != nil {
			httpClient.CloseIdleConnections()
		}
		return nil, safeError("connect MCP session", err, opts.BearerToken)
	}
	return &Client{session: session, httpClient: httpClient, toolChanges: toolChanges, timeout: opts.Timeout, bearerToken: opts.BearerToken}, nil
}

// ToolChanges emits a coalesced signal when the server changes its tool list.
// Select on a context alongside the channel. The channel is never closed.
func (c *Client) ToolChanges() <-chan struct{} { return c.toolChanges }

// Tools fetches every page of the currently visible tool list.
func (c *Client) Tools(ctx context.Context) ([]Tool, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	tools := []Tool{}
	for tool, err := range c.session.Tools(ctx, &mcp.ListToolsParams{}) {
		if err != nil {
			return nil, safeError("list MCP tools", err, c.bearerToken)
		}
		if redact.Text(tool.Name, c.bearerToken) != tool.Name {
			continue
		}
		raw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			return nil, safeError("encode MCP tool schema", err, c.bearerToken)
		}
		var schema map[string]any
		if err := json.Unmarshal(raw, &schema); err != nil {
			return nil, safeError("decode MCP tool schema", err, c.bearerToken)
		}
		tools = append(tools, Tool{
			Name:        tool.Name,
			Description: redact.Text(tool.Description, c.bearerToken),
			InputSchema: redact.Map(schema, c.bearerToken),
		})
	}
	return tools, nil
}

// Call sends a single tool invocation and returns redacted structured or
// text output along with the server's application error flag.
func (c *Client) Call(ctx context.Context, name string, args map[string]any) (outputJSON string, isError bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	// A typed nil map in the SDK's interface encodes as null. MCP
	// tools still require an argument object when they take no parameters.
	if args == nil {
		args = map[string]any{}
	}
	reply, err := c.session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return "", false, safeError("invoke MCP tool", err, c.bearerToken)
	}
	if reply.StructuredContent != nil {
		raw, err := json.Marshal(reply.StructuredContent)
		if err != nil {
			return "", false, safeError("encode MCP tool output", err, c.bearerToken)
		}
		return redact.JSONText(string(raw), c.bearerToken), reply.IsError, nil
	}

	// The model uses textual or structured results. Do not forward opaque
	// blobs or protocol metadata as prompt content.
	var fragments []string
	for _, part := range reply.Content {
		if value, ok := part.(*mcp.TextContent); ok {
			fragments = append(fragments, value.Text)
		}
	}
	switch len(fragments) {
	case 0:
		return "{}", reply.IsError, nil
	case 1:
		return redact.JSONText(fragments[0], c.bearerToken), reply.IsError, nil
	default:
		for i, fragment := range fragments {
			fragments[i] = redact.JSONText(fragment, c.bearerToken)
		}
		raw, _ := json.Marshal(fragments)
		return string(raw), reply.IsError, nil
	}
}

// Close cancels notifications and releases the HTTP session or stdio command.
func (c *Client) Close() error {
	if c.httpClient != nil {
		defer c.httpClient.CloseIdleConnections()
	}
	return safeError("close MCP session", c.session.Close(), c.bearerToken)
}

func streamHTTPClient(opts Options) (*http.Client, error) {
	// Bound response-header waits without applying a fixed lifetime to SSE bodies.
	transport := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: opts.Timeout, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:   true,
		TLSHandshakeTimeout: opts.Timeout,
		IdleConnTimeout:     time.Minute,
	}
	transport.ResponseHeaderTimeout = opts.Timeout
	if opts.CACertFile != "" {
		pem, err := os.ReadFile(opts.CACertFile)
		if err != nil {
			return nil, fmt.Errorf("read MCP CA certificate: %w", err)
		}
		roots, err := x509.SystemCertPool()
		if err != nil {
			return nil, fmt.Errorf("load system roots for MCP: %w", err)
		}
		if !roots.AppendCertsFromPEM(pem) {
			return nil, errors.New("MCP CA file contains no PEM certificates")
		}
		transport.TLSClientConfig = &tls.Config{RootCAs: roots}
	}

	return &http.Client{
		Transport: authenticatedTransport{transport, opts.BearerToken},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

type authenticatedTransport struct {
	transport *http.Transport
	token     string
}

func (t authenticatedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.token != "" {
		req = req.Clone(req.Context())
		req.Header.Set("Authorization", "Bearer "+t.token)
	}
	return t.transport.RoundTrip(req)
}

func (t authenticatedTransport) CloseIdleConnections() { t.transport.CloseIdleConnections() }

func safeError(operation string, err error, token string) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%s: %w", operation, context.DeadlineExceeded)
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("%s: %w", operation, context.Canceled)
	default:
		return errors.New(operation + ": " + redact.Text(err.Error(), token))
	}
}
