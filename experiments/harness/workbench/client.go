// Package workbench calls the secured public browser workflow in an isolated deployment.
package workbench

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"grad/experiments/harness"
	"grad/procurement/api"
	"grad/procurement/auth"
	"grad/procurement/domain"
	"grad/protocol"
	"grad/protocol/registry"
)

type Setup struct {
	Origin        string `json:"origin"`
	CAFile        string `json:"caFile"`
	LoginFile     string `json:"loginFile"`
	DeploymentID  string `json:"deploymentId"`
	BackendSHA256 string `json:"backendSha256"`
}

type Client struct {
	origin                      string
	csrf                        string
	http                        *http.Client
	deploymentID, backendSHA256 string
}

// Open uses an explicit local HTTPS origin and trusted deployment CA. Session
// credentials and CSRF are retained only in this client.
func Open(ctx context.Context, manifest string) (*Client, error) {
	if manifest == "" {
		return nil, workbenchFailure("workbench-setup", "--workbench is required", nil)
	}
	var cfg Setup
	if err := readJSON(manifest, &cfg); err != nil {
		return nil, workbenchFailure("workbench-setup", "could not read the workbench setup JSON", err)
	}
	origin, err := url.Parse(cfg.Origin)
	if err != nil || origin.Scheme != "https" || origin.Host == "" || origin.User != nil ||
		origin.RawQuery != "" || origin.Fragment != "" || (origin.Path != "" && origin.Path != "/") {
		return nil, workbenchFailure("workbench-setup", "setup requires a local HTTPS origin", err)
	}
	host := origin.Hostname()
	localName := host == "localhost" || strings.HasSuffix(host, ".localhost")
	if !localName && !net.ParseIP(host).IsLoopback() {
		return nil, workbenchFailure("workbench-setup", "workbench must be on the local host", nil)
	}
	if cfg.CAFile == "" || cfg.LoginFile == "" {
		return nil, workbenchFailure("workbench-setup", "setup requires caFile and loginFile", nil)
	}
	if !(registry.Bound{DeploymentID: cfg.DeploymentID}).Valid() || !protocol.IsHexDigest(cfg.BackendSHA256, false) {
		return nil, workbenchFailure("workbench-setup", "setup requires a valid deploymentId and backendSha256", nil)
	}
	resolve := func(path string) string {
		if filepath.IsAbs(path) {
			return path
		}
		return filepath.Join(filepath.Dir(manifest), path)
	}
	raw, err := os.ReadFile(resolve(cfg.CAFile))
	pool := x509.NewCertPool()
	if err != nil || !pool.AppendCertsFromPEM(raw) {
		return nil, workbenchFailure("workbench-setup", "could not load the workbench CA certificate", err)
	}
	var login struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := readJSON(resolve(cfg.LoginFile), &login); err != nil || login.Username == "" || login.Password == "" {
		return nil, workbenchFailure("workbench-setup", "login file is missing or invalid", err)
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}
	if localName {
		dialer := net.Dialer{Timeout: 10 * time.Second}
		transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			_, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
		}
	}
	c := &Client{
		origin:       origin.Scheme + "://" + origin.Host,
		deploymentID: cfg.DeploymentID, backendSHA256: cfg.BackendSHA256,
		http: &http.Client{Jar: jar, Transport: transport, Timeout: 10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
	view, err := call[auth.SessionView](ctx, c, "POST", "/api/session/login", login, "")
	if err != nil {
		c.Close()
		return nil, requestFailure("workbench-login", err)
	}
	if view.DomainID != "A" || view.Role != auth.RoleBuyer || view.CSRFToken == "" {
		c.Close()
		return nil, workbenchFailure("workbench-login", "login did not return a Domain A buyer session", nil)
	}
	c.csrf = view.CSRFToken
	return c, nil
}

func (c *Client) Close() { c.http.CloseIdleConnections() }

// PinnedIdentity returns the backend build and deployment prescribed by setup.
func (c *Client) PinnedIdentity() api.BuildIdentity {
	return api.BuildIdentity{DeploymentID: c.deploymentID, Backends: map[string]string{
		"A": c.backendSHA256, "B": c.backendSHA256, "C": c.backendSHA256,
	}}
}

// VerifyIdentity measures the three running backends through the authenticated
// workbench. A well-formed mismatch is returned for the run's evidence.
func (c *Client) VerifyIdentity(ctx context.Context) (api.BuildIdentity, error) {
	view, err := call[api.BuildIdentity](ctx, c, "GET", "/api/build-identity", nil, "")
	if err != nil {
		return api.BuildIdentity{}, requestFailure("workbench-identity", err)
	}
	if !(registry.Bound{DeploymentID: view.DeploymentID}).Valid() || len(view.Backends) != 3 {
		return api.BuildIdentity{}, workbenchFailure("workbench-identity", "invalid deployment identity or backend set", nil)
	}
	for _, domain := range []string{"A", "B", "C"} {
		if !protocol.IsHexDigest(view.Backends[domain], false) {
			return api.BuildIdentity{}, workbenchFailure("workbench-identity", "missing or invalid backend SHA-256", nil)
		}
	}
	if view.DeploymentID != c.deploymentID {
		return view, workbenchFailure("workbench-identity", "running deployment differs from the pinned deploymentId", nil)
	}
	for _, domain := range []string{"A", "B", "C"} {
		if view.Backends[domain] != c.backendSHA256 {
			return view, workbenchFailure("workbench-identity", "backend SHA-256 differs from the pinned build in domain "+domain, nil)
		}
	}
	return view, nil
}

func workbenchFailure(stage, reason string, err error) error {
	if err == nil {
		return harness.RunFailure(stage, reason, errors.New("workbench validation failed"))
	}
	return harness.RunFailure(stage, reason, err)
}

type responseStatus int

func (s responseStatus) Error() string { return fmt.Sprintf("workbench returned HTTP %d", s) }

func requestFailure(stage string, err error) error {
	var status responseStatus
	var tlsError *tls.CertificateVerificationError
	var transportError *url.Error
	reason := "could not read or decode the workbench response"
	switch {
	case errors.As(err, &status):
		reason = status.Error()
	case errors.Is(err, context.Canceled):
		reason = "workbench request cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		reason = "workbench request timed out"
	case errors.Is(err, syscall.ECONNREFUSED):
		reason = "workbench connection refused"
	case errors.As(err, &tlsError):
		reason = "workbench TLS certificate verification failed"
	case errors.As(err, &transportError):
		reason = "workbench HTTPS connection failed"
	}
	return workbenchFailure(stage, reason, err)
}

type Form struct {
	ProductID      string `json:"productId"`
	Quantity       int64  `json:"quantity"`
	Mode           string `json:"mode"`
	MaxAmountMinor int64  `json:"maxAmountMinor"`
	ExpiresAt      int64  `json:"expiresAt"`
	Description    string `json:"description"`
}

func (c *Client) Submit(ctx context.Context, form Form) (domain.Run, error) {
	draft, err := call[domain.Draft](ctx, c, "POST", "/api/drafts", form, "")
	if err != nil {
		return domain.Run{}, err
	}
	return call[domain.Run](ctx, c, "POST", "/api/drafts/"+url.PathEscape(draft.DraftID)+"/confirm", struct {
		Version int64 `json:"version"`
	}{draft.Version}, "")
}

type Tool struct {
	Name       string `json:"toolName"`
	Error      bool   `json:"isError"`
	DomainID   string `json:"domainId"`
	SubjectDID string `json:"subjectDid"`
	Output     struct {
		Code string `json:"code"`
	} `json:"output"`
}

type Run struct {
	domain.Run
	Traces []Tool `json:"traces"`
}

func (c *Client) Run(ctx context.Context, id string) (Run, error) {
	return call[Run](ctx, c, "GET", "/api/runs/"+url.PathEscape(id), nil, "")
}

func (c *Client) Wait(ctx context.Context, id string, matches func(Run) bool) (Run, error) {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		run, err := c.Run(ctx, id)
		if err != nil || matches(run) {
			return run, err
		}
		if run.Status == "FAILED" || run.Status == "EXPIRED" {
			return run, fmt.Errorf("workflow ended with status %s", run.Status)
		}
		select {
		case <-ctx.Done():
			return run, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (c *Client) Control(ctx context.Context, id, action, key string) (domain.Run, error) {
	switch action {
	case "suspend", "resume", "revoke":
	default:
		return domain.Run{}, fmt.Errorf("unsupported run control")
	}
	return call[domain.Run](ctx, c, "POST", "/api/runs/"+url.PathEscape(id)+"/"+action, nil, key)
}

type Decision struct {
	DecisionID string `json:"decisionId"`
	Action     string `json:"action"`
	Outcome    string `json:"outcome"`
	Code       string `json:"code"`
}

type Evidence struct {
	Purchase  domain.PurchaseEvidence `json:"purchase"`
	Decisions []Decision              `json:"decisions"`
}

func (c *Client) Evidence(ctx context.Context, id string) (Evidence, error) {
	return call[Evidence](ctx, c, "GET", "/api/runs/"+url.PathEscape(id)+"/evidence", nil, "")
}

func readJSON(path string, value any) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, protocol.MaxJSONBytes+1))
	if err != nil {
		return err
	}
	return protocol.DecodeStrictJSON(raw, value)
}

func call[T any](ctx context.Context, c *Client, method, path string, input any, idempotency string) (T, error) {
	var output T
	var raw []byte
	if input != nil {
		var err error
		raw, err = json.Marshal(input)
		if err != nil {
			return output, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.origin+path, bytes.NewReader(raw))
	if err != nil {
		return output, err
	}
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.csrf != "" {
		req.Header.Set("X-CSRF-Token", c.csrf)
	}
	if idempotency != "" {
		req.Header.Set("Idempotency-Key", idempotency)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return output, fmt.Errorf("workbench request failed: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return output, responseStatus(res.StatusCode)
	}
	raw, err = io.ReadAll(io.LimitReader(res.Body, protocol.MaxJSONBytes+1))
	if err != nil || len(raw) > protocol.MaxJSONBytes {
		return output, errors.New("workbench response exceeded the record limit or could not be read")
	}
	if err := json.Unmarshal(raw, &output); err != nil {
		return output, fmt.Errorf("decode workbench response: %w", err)
	}
	return output, nil
}
