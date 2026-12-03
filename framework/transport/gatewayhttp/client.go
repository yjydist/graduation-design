package gatewayhttp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"grad/framework/transport/httpx"
	"grad/framework/wallet"
	"grad/protocol"
)

var safeCode = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

// Client sends actor, recovery, and audit calls with separately configured
// transports. It never follows redirects to a different origin.
type Client struct {
	origin                  url.URL
	access, recovery, audit *http.Client
}

func NewClient(origin string, access, recovery, audit *http.Client) (*Client, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("gateway client requires an HTTPS origin")
	}
	noRedirect := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	prepare := func(c *http.Client) *http.Client {
		if c == nil {
			return nil
		}
		copy := *c
		copy.CheckRedirect = noRedirect
		if copy.Timeout <= 0 {
			copy.Timeout = 15 * time.Second
		}
		return &copy
	}
	return &Client{origin: *u, access: prepare(access), recovery: prepare(recovery), audit: prepare(audit)}, nil
}

func (c *Client) CreateChallenge(ctx context.Context, input protocol.ChallengeRequest) (*protocol.ChallengeResponse, error) {
	return post[protocol.ChallengeResponse](ctx, c, c.access, "/auth/challenges", input)
}
func (c *Client) Execute(ctx context.Context, input protocol.AccessEvidencePackage) (*protocol.ExecuteResponse, error) {
	return post[protocol.ExecuteResponse](ctx, c, c.access, "/access/execute", input)
}
func (c *Client) RegisterReconciliationCase(ctx context.Context, input protocol.ReconciliationCaseRequest) (*protocol.ReconciliationCaseResponse, error) {
	return post[protocol.ReconciliationCaseResponse](ctx, c, c.recovery, "/internal/reconciliation-cases", input)
}
func (c *Client) AuditReconciliation(ctx context.Context, input protocol.AuditReconciliationRequest) (*protocol.AuditReconciliationResponse, error) {
	return post[protocol.AuditReconciliationResponse](ctx, c, c.audit, "/audit/reconciliations", input)
}
func (c *Client) SendReceipt(ctx context.Context, input protocol.ReconciliationReceipt) (protocol.ReconciliationReceipt, error) {
	response, err := post[protocol.ReconciliationReceiptResponse](ctx, c, c.recovery, "/internal/reconciliation-receipts", input)
	if err != nil {
		return protocol.ReconciliationReceipt{}, err
	}
	if response.Status != "RECORDED" {
		return protocol.ReconciliationReceipt{}, errors.New("receipt not acknowledged")
	}
	return response.Receipt, nil
}

func post[Response any](ctx context.Context, c *Client, channel *http.Client, path string, input any) (*Response, error) {
	if channel == nil {
		return nil, errors.New("gateway role channel unavailable")
	}
	body, err := protocol.MarshalJCS(input)
	if err != nil {
		return nil, err
	}
	target := c.origin
	target.Path = path
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("unable to build gateway request")
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := channel.Do(request)
	if err != nil {
		return nil, errors.New("gateway transport failed")
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, protocol.MaxJSONBytes+1))
	if err != nil || len(raw) > protocol.MaxJSONBytes {
		return nil, errors.New("gateway response is unreadable")
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		var coded httpx.ErrorEnvelope
		if protocol.DecodeStrictJSON(raw, &coded) != nil || !safeCode.MatchString(coded.Code) {
			return nil, fmt.Errorf("gateway response status %d", response.StatusCode)
		}
		var decisionID string
		if coded.DecisionID != nil {
			decisionID = *coded.DecisionID
		}
		rejected := response.StatusCode >= 400 && response.StatusCode < 500
		// Execute only returns a decision ID for a committed denial.
		if path == "/access/execute" && response.StatusCode >= 500 && response.StatusCode < 600 && strings.TrimSpace(decisionID) != "" {
			rejected = true
		}
		return nil, &wallet.GatewayFailure{Code: coded.Code, DecisionID: decisionID, Rejected: rejected}
	}
	var result Response
	if err := protocol.DecodeStrictJSON(raw, &result); err != nil {
		return nil, errors.New("gateway response violated its wire contract")
	}
	return &result, nil
}

var _ wallet.GatewayPort = (*Client)(nil)
