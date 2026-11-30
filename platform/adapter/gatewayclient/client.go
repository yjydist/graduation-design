// Package gatewayclient implements the wallet's supplier and receipt ports over HTTP.
package gatewayclient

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

	domgw "grad/platform/core/domain/gateway"
	"grad/platform/core/domain/wallet"
	"grad/platform/internal/httpx"
	"grad/platform/internal/localhttp"
	"grad/protocol"
	"grad/protocol/registry"
)

const (
	defaultBaseURL = "https://c.local"
	receiptPath    = "/v1/internal/order-outcome-receipts"
)

// Config binds the supplier address and the host-provisioned channels for each role.
// Handler, when supplied, serves public traffic in process.
type Config struct {
	BaseURL        string
	HTTPClient     *http.Client
	Handler        http.Handler
	RecoveryClient *http.Client
	AuditClient    *http.Client
}

type Client struct {
	baseURL  string
	public   *http.Client
	recovery *http.Client
	audit    *http.Client
}

func New(cfg Config) *Client {
	base := strings.TrimRight(cfg.BaseURL, "/")
	client := cfg.HTTPClient
	if cfg.Handler != nil {
		client = &http.Client{Transport: localhttp.Transport{Handler: cfg.Handler}}
	}
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	if base == "" && cfg.Handler != nil {
		base = defaultBaseURL
	}
	return &Client{baseURL: base, public: client, recovery: cfg.RecoveryClient, audit: cfg.AuditClient}
}

func (c *Client) CreateChallenge(ctx context.Context, req protocol.ChallengeRequest) (*protocol.ChallengeResponse, error) {
	return postReply[protocol.ChallengeResponse](ctx, c.public, c.endpoint("/v1/auth/challenges", false), http.StatusCreated, req)
}

func (c *Client) ExecuteAccess(ctx context.Context, pkg protocol.AccessEvidencePackage) (*protocol.ExecuteResponse, error) {
	return postReply[protocol.ExecuteResponse](ctx, c.public, c.endpoint("/v1/access/execute", false), http.StatusOK, pkg)
}

func (c *Client) RegisterOrderOutcomeCase(ctx context.Context, req protocol.OrderOutcomeCaseRequest) (*protocol.OrderOutcomeCaseResponse, error) {
	return postReply[protocol.OrderOutcomeCaseResponse](ctx, c.recovery, c.endpoint("/v1/internal/order-outcome-cases", true), http.StatusAccepted, req)
}

func (c *Client) AuditOrderOutcome(ctx context.Context, req protocol.AuditOrderOutcomeRequest) (*protocol.AuditOrderOutcomeResponse, error) {
	return postReply[protocol.AuditOrderOutcomeResponse](ctx, c.audit, c.endpoint("/v1/audit/order-outcomes", true), http.StatusOK, req)
}

func (c *Client) endpoint(path string, roleBound bool) string {
	if c.baseURL != "" {
		return c.baseURL + path
	}
	if roleBound {
		return defaultBaseURL + path
	}
	return ""
}

func postReply[Reply any](ctx context.Context, client *http.Client, endpoint string, expectedStatus int, req any) (*Reply, error) {
	var reply Reply
	if err := post(ctx, client, endpoint, expectedStatus, req, &reply); err != nil {
		return nil, err
	}
	return &reply, nil
}

func post(ctx context.Context, client *http.Client, endpoint string, expectedStatus int, req, reply any) error {
	if client == nil {
		return errors.New("authenticated service client is not configured")
	}
	if strings.TrimSpace(endpoint) == "" {
		return errors.New("gateway endpoint URL is required")
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set(httpx.HeaderRequestID, httpx.NewRequestID())
	resp, err := client.Do(httpReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, domgw.MaxExecuteBodyBytes+1))
	if err != nil {
		return err
	}
	if int64(len(body)) > domgw.MaxExecuteBodyBytes {
		return fmt.Errorf("gateway response exceeds %d bytes", domgw.MaxExecuteBodyBytes)
	}
	if resp.StatusCode != expectedStatus {
		return decodeFailure(resp.StatusCode, body)
	}
	if err := json.Unmarshal(body, reply); err != nil {
		return fmt.Errorf("decode gateway response: %w", err)
	}
	return nil
}

func decodeFailure(status int, raw []byte) error {
	var envelope httpx.ErrorEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Code == "" {
		return fmt.Errorf("gateway HTTP %d without a protocol error", status)
	}
	failure := &wallet.GatewayFailure{
		Problem:  registry.NewError(envelope.Code, fmt.Sprintf("gateway HTTP %d: %s", status, envelope.Message)),
		Rejected: status >= 400 && status < 500 && registry.IsKnownCode(envelope.Code),
	}
	if envelope.DecisionID != nil {
		failure.DecisionID = *envelope.DecisionID
	}
	return failure
}

// SendHTTPReceipt verifies the receiver's acknowledgement before returning it.
func SendHTTPReceipt(ctx context.Context, client *http.Client, targetURL string, receipt protocol.OrderOutcomeReceipt) (*protocol.OrderOutcomeReceiptResponse, error) {
	var ack protocol.OrderOutcomeReceiptResponse
	if err := post(ctx, client, targetURL, http.StatusOK, receipt, &ack); err != nil {
		return nil, err
	}
	if err := domgw.VerifyReceiptEcho(receipt, ack.Receipt); err != nil {
		return nil, err
	}
	return &ack, nil
}

// ReceiptDelivery returns a role-bound sender for the given domain base URL.
func ReceiptDelivery(client *http.Client, baseURL string) func(context.Context, protocol.OrderOutcomeReceipt) (*protocol.OrderOutcomeReceiptResponse, error) {
	target := strings.TrimRight(baseURL, "/") + receiptPath
	if baseURL == "" {
		target = defaultBaseURL + receiptPath
	}
	return func(ctx context.Context, receipt protocol.OrderOutcomeReceipt) (*protocol.OrderOutcomeReceiptResponse, error) {
		return SendHTTPReceipt(ctx, client, target, receipt)
	}
}

func NewHTTPReceiptSender(client *http.Client, targetURL string) domgw.ReceiptSender {
	return func(ctx context.Context, receipt protocol.OrderOutcomeReceipt) error {
		_, err := SendHTTPReceipt(ctx, client, targetURL, receipt)
		return err
	}
}
