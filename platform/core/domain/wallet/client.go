package wallet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"grad/platform/internal/httpx"
	"grad/platform/internal/localhttp"
	"grad/protocol"
)

const (
	defaultGatewayBaseURL = "https://c.local"
	defaultHTTPTimeout    = 30 * time.Second
)

// GatewayError captures a structured non-2xx error envelope returned by gateway endpoints.
type GatewayError struct {
	StatusCode int
	httpx.ErrorEnvelope
}

// Error implements the error interface.
func (e *GatewayError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return fmt.Sprintf("gateway HTTP %d %s: %s", e.StatusCode, e.Code, e.Message)
	}
	return fmt.Sprintf("gateway HTTP %d %s", e.StatusCode, e.Code)
}

// ParseGatewayError decodes a gateway ErrorEnvelope or synthesizes a fallback HTTP_ERROR.
func ParseGatewayError(status int, raw []byte) *GatewayError {
	var env httpx.ErrorEnvelope
	if err := json.Unmarshal(raw, &env); err != nil || env.Code == "" {
		return &GatewayError{
			StatusCode: status,
			ErrorEnvelope: httpx.ErrorEnvelope{
				Code:    "HTTP_ERROR",
				Message: strings.TrimSpace(string(raw)),
			},
		}
	}
	return &GatewayError{
		StatusCode:    status,
		ErrorEnvelope: env,
	}
}

// GatewayClientConfig configures a pure HTTP/in-process GatewayClient without importing gateway internals.
type GatewayClientConfig struct {
	BaseURL        string
	ReceiptBaseURL string
	HTTPClient     *http.Client
	HTTPHandler    http.Handler
	RecoveryClient *http.Client
	AuditClient    *http.Client
	ReceiptClient  *http.Client
}

// GatewayClient invokes gateway REST and role-bound recovery/audit endpoints over HTTP or an in-process http.Handler.
type GatewayClient struct {
	baseURL        string
	receiptBaseURL string
	httpClient     *http.Client
	httpHandler    http.Handler
	recoveryClient *http.Client
	auditClient    *http.Client
	receiptClient  *http.Client
}

// NewGatewayClient constructs a GatewayClient from cfg.
func NewGatewayClient(cfg GatewayClientConfig) *GatewayClient {
	client := cfg.HTTPClient
	if client == nil && cfg.HTTPHandler == nil {
		client = &http.Client{Timeout: defaultHTTPTimeout}
	}
	return &GatewayClient{
		baseURL:        strings.TrimRight(cfg.BaseURL, "/"),
		receiptBaseURL: strings.TrimRight(cfg.ReceiptBaseURL, "/"),
		httpClient:     client,
		httpHandler:    cfg.HTTPHandler,
		recoveryClient: cfg.RecoveryClient,
		auditClient:    cfg.AuditClient,
		receiptClient:  cfg.ReceiptClient,
	}
}

// HasReceiptClient reports whether an explicit role-bound HTTP client is configured for receipt delivery.
func (c *GatewayClient) HasReceiptClient() bool {
	return c != nil && c.receiptClient != nil
}

// CreateChallenge calls POST /v1/auth/challenges.
func (c *GatewayClient) CreateChallenge(ctx context.Context, req protocol.ChallengeRequest) (*protocol.ChallengeResponse, int, *GatewayError, error) {
	status, raw, err := c.doPublicJSON(ctx, http.MethodPost, "/v1/auth/challenges", req)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("request challenge: %w", err)
	}
	if status != http.StatusCreated {
		return nil, status, ParseGatewayError(status, raw), nil
	}
	var resp protocol.ChallengeResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, status, nil, fmt.Errorf("decode challenge response: %w", err)
	}
	return &resp, status, nil, nil
}

// ExecuteAccess calls POST /v1/access/execute with a signed AccessEvidencePackage.
func (c *GatewayClient) ExecuteAccess(ctx context.Context, pkg protocol.AccessEvidencePackage) (*protocol.ExecuteResponse, int, *GatewayError, error) {
	status, raw, err := c.doPublicJSON(ctx, http.MethodPost, "/v1/access/execute", pkg)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("call /v1/access/execute: %w", err)
	}
	if status != http.StatusOK {
		return nil, status, ParseGatewayError(status, raw), nil
	}
	var resp protocol.ExecuteResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, status, nil, fmt.Errorf("decode execute response: %w", err)
	}
	return &resp, status, nil, nil
}

// RegisterOrderOutcomeCase calls POST /v1/internal/order-outcome-cases over the B_RECOVERY channel.
func (c *GatewayClient) RegisterOrderOutcomeCase(ctx context.Context, req protocol.OrderOutcomeCaseRequest) (*protocol.OrderOutcomeCaseResponse, int, *GatewayError, error) {
	status, raw, err := c.doServiceJSON(ctx, c.recoveryClient, c.serviceBaseURL(), "/v1/internal/order-outcome-cases", req)
	if err != nil {
		return nil, 0, nil, err
	}
	if status != http.StatusAccepted {
		return nil, status, ParseGatewayError(status, raw), nil
	}
	var resp protocol.OrderOutcomeCaseResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, status, nil, fmt.Errorf("decode order-outcome-case response: %w", err)
	}
	return &resp, status, nil, nil
}

// AuditOrderOutcome calls POST /v1/audit/order-outcomes over the C_AUDITOR channel.
func (c *GatewayClient) AuditOrderOutcome(ctx context.Context, req protocol.AuditOrderOutcomeRequest) (*protocol.AuditOrderOutcomeResponse, int, *GatewayError, error) {
	status, raw, err := c.doServiceJSON(ctx, c.auditClient, c.serviceBaseURL(), "/v1/audit/order-outcomes", req)
	if err != nil {
		return nil, 0, nil, err
	}
	if status != http.StatusOK {
		return nil, status, ParseGatewayError(status, raw), nil
	}
	var resp protocol.AuditOrderOutcomeResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, status, nil, fmt.Errorf("decode audit order-outcome response: %w", err)
	}
	return &resp, status, nil, nil
}

// DeliverOrderOutcomeReceipt calls POST /v1/internal/order-outcome-receipts over the C_AUDIT_SERVICE channel.
func (c *GatewayClient) DeliverOrderOutcomeReceipt(ctx context.Context, receipt protocol.OrderOutcomeReceipt) (*protocol.OrderOutcomeReceiptResponse, int, *GatewayError, error) {
	base := c.receiptBaseURL
	if base == "" {
		base = c.serviceBaseURL()
	}
	status, raw, err := c.doServiceJSON(ctx, c.receiptClient, base, "/v1/internal/order-outcome-receipts", receipt)
	if err != nil {
		return nil, 0, nil, err
	}
	if status != http.StatusOK {
		return nil, status, ParseGatewayError(status, raw), nil
	}
	var resp protocol.OrderOutcomeReceiptResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, status, nil, fmt.Errorf("decode order-outcome-receipt response: %w", err)
	}
	return &resp, status, nil, nil
}

func (c *GatewayClient) serviceBaseURL() string {
	if c.baseURL != "" {
		return c.baseURL
	}
	return defaultGatewayBaseURL
}

func (c *GatewayClient) doPublicJSON(ctx context.Context, method, path string, payload any) (int, []byte, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, err
	}
	if c.httpHandler != nil {
		req, err := http.NewRequestWithContext(ctx, method, defaultGatewayBaseURL+path, bytes.NewReader(bodyBytes))
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(httpx.HeaderRequestID, httpx.NewRequestID())
		resp, err := (localhttp.Transport{Handler: c.httpHandler}).RoundTrip(req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			return 0, nil, err
		}
		return resp.StatusCode, raw, nil
	}
	if c.baseURL == "" {
		return 0, nil, errors.New("gateway BaseURL or HTTPHandler is required")
	}
	if c.httpClient == nil {
		return 0, nil, errors.New("gateway HTTPClient is not configured")
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bytes.NewReader(bodyBytes))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(httpx.HeaderRequestID, httpx.NewRequestID())
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, raw, nil
}

// doServiceJSON uses a host-provisioned role-bound HTTP channel; callers cannot choose its identity.
func (c *GatewayClient) doServiceJSON(ctx context.Context, client *http.Client, baseURL, path string, payload any) (int, []byte, error) {
	if client == nil {
		return 0, nil, errors.New("authenticated service client is not configured")
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+path, bytes.NewReader(bodyBytes))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(httpx.HeaderRequestID, httpx.NewRequestID())
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, raw, nil
}
