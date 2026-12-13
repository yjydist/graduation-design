package mcp

import (
	"context"
	"net/http"

	"grad/internal/procurement"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type bearerTransport struct {
	next  http.RoundTripper
	token string
}

func (t bearerTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	request.Header.Set("Authorization", "Bearer "+t.token)
	return t.next.RoundTrip(request)
}

// Connect opens a standard MCP session for one explicitly scoped token.
func Connect(ctx context.Context, url, token string) (*sdk.ClientSession, error) {
	httpClient := procurement.LocalHTTPClient()
	httpClient.Transport = bearerTransport{next: httpClient.Transport, token: token}
	client := sdk.NewClient(&sdk.Implementation{Name: "grad-client", Version: "1.0"}, nil)
	return client.Connect(ctx, &sdk.StreamableClientTransport{Endpoint: url, HTTPClient: httpClient,
		DisableStandaloneSSE: true, MaxRetries: -1}, nil)
}
