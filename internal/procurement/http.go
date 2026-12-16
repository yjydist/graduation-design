package procurement

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	jsonv2 "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"grad/internal/accesshttp"
	"grad/internal/framework"
	"grad/internal/protocol"
)

// HTTPDomain exposes loopback DID documents, scoped business endpoints and
// challenge-based C access. The admin token is confined to local operations.
func HTTPDomain(domain string, c *Scene, g *Gateway, admin string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		health := map[string]string{"domain": domain}
		if c != nil && c.Peers != nil {
			issuer, err := c.readiness(r.Context())
			if err != nil {
				accesshttp.WriteError(w, protocol.Reject(protocol.StateUnavailable, domain))
				return
			}
			if issuer != "" {
				health["reissueRequired"] = issuer
			}
		}
		accesshttp.WriteJSON(w, http.StatusOK, health)
	})
	did := func(w http.ResponseWriter, r *http.Request) {
		raw, err := c.DIDDocument(r.Context(), domain, r.URL.Path)
		if err != nil {
			accesshttp.WriteError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/did+json")
		w.Write(raw)
	}
	mux.HandleFunc("GET /.well-known/did.json", did)
	mux.HandleFunc("GET /subjects/{actor}/did.json", did)
	protected := func(handler http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if admin == "" || !constantTokenEqual(r.Header.Get("Authorization"), "Bearer "+admin) {
				accesshttp.WriteError(w, protocol.Reject(protocol.Unauthorized, ""))
				return
			}
			handler(w, r)
		}
	}
	if c != nil && c.Peers != nil {
		c.controlRoutes(mux, domain, protected)
	}
	if c != nil && c.Local.IssuerDelegator {
		mux.HandleFunc("PUT /materials/grants/{grant}", protected(func(w http.ResponseWriter, r *http.Request) {
			var input protocol.GrantInput
			if err := accesshttp.ReadJSON(w, r, &input); err != nil {
				accesshttp.WriteError(w, err)
				return
			}
			if input.Claims.ID != r.PathValue("grant") {
				accesshttp.WriteError(w, protocol.Reject(protocol.InvalidSchema, ""))
				return
			}
			if err := c.Local.ReceiveGrant(r.Context(), input); err != nil {
				accesshttp.WriteError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}))
	}

	gatewayEnabled := domain == "C"
	if c != nil && c.Local.Domain != "" {
		gatewayEnabled = c.Local.AccessGateway
	}
	if !gatewayEnabled || g == nil {
		return mux
	}
	tokenFor := ChallengeTokens(admin)
	accesshttp.Register(mux, g, func(r *http.Request, actor string) bool {
		return tokenFor != nil && constantTokenEqual(r.Header.Get("Authorization"), "Bearer "+tokenFor(actor))
	})
	mux.HandleFunc("GET /risk/{task}", protected(func(w http.ResponseWriter, r *http.Request) {
		risk, err := g.Store.Risk(r.Context(), r.PathValue("task"))
		if err != nil {
			accesshttp.WriteError(w, err)
			return
		}
		accesshttp.WriteJSON(w, http.StatusOK, map[string]string{"risk": risk})
	}))
	mux.HandleFunc("PUT /risk/{task}", protected(func(w http.ResponseWriter, r *http.Request) {
		var request riskUpdate
		if err := accesshttp.ReadJSON(w, r, &request); err != nil {
			accesshttp.WriteError(w, err)
			return
		}
		task := r.PathValue("task")
		if err := c.SetTaskRisk(r.Context(), task, request.Risk); err != nil {
			accesshttp.WriteError(w, err)
			return
		}
		if g.Logger != nil {
			g.Logger.InfoContext(r.Context(), "[C-GATEWAY]", "action", "task.risk", "task", task, "risk", request.Risk)
		}
		accesshttp.WriteJSON(w, http.StatusOK, request)
	}))
	mux.HandleFunc("GET /decisions", func(w http.ResponseWriter, r *http.Request) {
		actor := r.URL.Query().Get("actor")
		token := r.Header.Get("Authorization")
		adminAccess := admin != "" && constantTokenEqual(token, "Bearer "+admin)
		auditAccess := c != nil && c.AuditReadToken != "" && protocol.ValidRecordID(actor) && constantTokenEqual(token, "Bearer "+c.AuditReadToken)
		if !adminAccess && !auditAccess {
			accesshttp.WriteError(w, protocol.Reject(protocol.Unauthorized, ""))
			return
		}
		rows, err := g.Store.Decisions(r.Context(), actor)
		if err != nil {
			accesshttp.WriteError(w, err)
			return
		}
		accesshttp.WriteJSON(w, http.StatusOK, rows)
	})
	if c != nil && c.GatewayStore != nil {
		mux.HandleFunc("GET /orders", protected(readResult(func(r *http.Request) ([]Order, error) { return c.GatewayStore.Orders(r.Context(), "") })))
	}
	mux.HandleFunc("GET /events", protected(func(w http.ResponseWriter, r *http.Request) {
		var notices []framework.EventNotice
		if g.EventLog != nil {
			var err error
			notices, err = g.EventLog.Events(r.Context())
			if err != nil {
				accesshttp.WriteError(w, err)
				return
			}
		}
		if notices == nil {
			notices = []framework.EventNotice{}
		}
		accesshttp.WriteLimitedJSON(w, http.StatusOK, notices, readBudget(r))
	}))
	return mux
}

// Only these fixed-size, read-only projections can span multiple protocol
// objects. 1 MiB covers 256 events or 200 orders even with two 256-byte
// identifiers escaped sixfold per row, and the combined degraded overview.
func readBudget(r *http.Request) int {
	if r.Method == http.MethodGet {
		switch r.URL.Path {
		case "/events", "/orders", "/scene/observation":
			return 1 << 20
		}
	}
	return protocol.MaxJSONBytes
}

func readResult[T any](read func(*http.Request) (T, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		value, err := read(r)
		if err != nil {
			accesshttp.WriteError(w, err)
			return
		}
		accesshttp.WriteLimitedJSON(w, http.StatusOK, value, readBudget(r))
	}
}

func constantTokenEqual(left, right string) bool {
	return subtle.ConstantTimeCompare([]byte(left), []byte(right)) == 1
}

type riskUpdate struct {
	Risk string `json:"risk"`
}

// ChallengeTokens scopes the trusted domain's quota credential to one actor.
// The holder still proves possession separately during execution.
func ChallengeTokens(admin string) func(string) string {
	if admin == "" {
		return nil
	}
	key := sha256.Sum256([]byte("grad-challenge\x00" + admin))
	return func(actor string) string {
		mac := hmac.New(sha256.New, key[:])
		mac.Write([]byte(actor))
		return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	}
}

type HTTPAccess struct {
	ChallengeToken func(string) string
	Base           string
	Client         *http.Client
}

func (h HTTPAccess) Challenge(ctx context.Context, request protocol.ChallengeRequest) (protocol.Challenge, error) {
	var response protocol.Challenge
	var token string
	if h.ChallengeToken != nil {
		token = h.ChallengeToken(request.Actor)
	}
	err := h.call(ctx, "/auth/challenges", token, request, &response)
	return response, err
}

func (h HTTPAccess) Execute(ctx context.Context, evidence protocol.AccessEvidence) (Execution, error) {
	var response Execution
	err := h.call(ctx, "/access/execute", "", evidence, &response)
	if err == nil && !response.Decision.Allow {
		err = &protocol.Error{Code: response.Decision.Code, Object: response.Decision.FailedObject, Reason: response.Decision.Reason}
	}
	return response, err
}

// Decisions reads a single actor's audit from the gateway.
func (h HTTPAccess) Decisions(ctx context.Context, actor, token string) ([]framework.Decision, error) {
	if h.Client == nil || token == "" || !protocol.ValidRecordID(actor) {
		return nil, protocol.Reject(protocol.Unauthorized, actor)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.Base+"/decisions?actor="+url.QueryEscape(actor), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	var rows []framework.Decision
	err = h.exchange(req, &rows)
	return rows, err
}

// SetRisk updates C's local policy state through the instance admin endpoint.
func (h HTTPAccess) SetRisk(ctx context.Context, task, risk, admin string) error {
	request, err := newJSONRequest(ctx, http.MethodPut, h.Base+"/risk/"+url.PathEscape(task), riskUpdate{Risk: risk})
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+admin)
	return h.exchange(request, nil)
}

func (h HTTPAccess) call(ctx context.Context, path, token string, value, out any) error {
	request, err := newJSONRequest(ctx, http.MethodPost, h.Base+path, value)
	if err != nil {
		return err
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	return h.exchange(request, out)
}

func newJSONRequest(ctx context.Context, method, endpoint string, value any) (*http.Request, error) {
	if value == nil {
		return http.NewRequestWithContext(ctx, method, endpoint, nil)
	}
	wire, err := protocol.MarshalCanonical(value)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(wire))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	return request, nil
}

func (h HTTPAccess) exchange(request *http.Request, out any) error {
	resp, err := h.Client.Do(request)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	limit := readBudget(request)
	raw, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if out == nil {
			return nil
		}
		if limit == protocol.MaxJSONBytes {
			return protocol.Decode(raw, out)
		}
		if len(raw) > limit || jsonv2.Unmarshal(raw, out, jsonv2.RejectUnknownMembers(true)) != nil {
			return protocol.Reject(protocol.InvalidSchema, "")
		}
		return nil
	}
	var rejection protocol.Error
	if err := protocol.Decode(raw, &rejection); err == nil && rejection.Code != "" {
		return &rejection
	}
	if execution, ok := out.(*Execution); ok {
		// A 503 can carry a committed ALLOW decision whose receipt could not be verified.
		if err := protocol.Decode(raw, execution); err == nil && !execution.Allow && protocol.IsRejectionCode(execution.Code) {
			return &protocol.Error{Code: execution.Decision.Code, Object: execution.Decision.FailedObject, Reason: execution.Decision.Reason}
		}
	}
	return fmt.Errorf("HTTP %d: %w", resp.StatusCode, protocol.Reject(protocol.StateUnavailable, ""))
}

// LocalDIDs resolves only documents belonging to the provisioned local domains.
type LocalDIDs struct {
	Ports  map[string]int
	Client *http.Client
}

func (r LocalDIDs) ResolveDID(ctx context.Context, did string) ([]byte, error) {
	endpoint, err := protocol.DIDWebURL(did)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(endpoint.Port())
	if err != nil || endpoint.Hostname() != "127.0.0.1" || !strings.HasSuffix(endpoint.Path, "/did.json") {
		return nil, protocol.Reject(protocol.Unauthorized, did)
	}
	allowed := false
	for _, configured := range r.Ports {
		allowed = allowed || configured == port
	}
	if !allowed {
		return nil, protocol.Reject(protocol.Unauthorized, did)
	}
	endpoint.Scheme = "http"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, err
	}
	response, err := r.Client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		return nil, protocol.Reject(protocol.Unauthorized, did)
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("DID endpoint returned %d", response.StatusCode)
	}
	return io.ReadAll(io.LimitReader(response.Body, protocol.MaxJSONBytes+1))
}

func LocalHTTPClient() *http.Client {
	return &http.Client{Timeout: 15 * time.Second,
		Transport:     &http.Transport{MaxIdleConnsPerHost: 8, IdleConnTimeout: 30 * time.Second},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (h *DomainHTTP) DeliverGrant(ctx context.Context, domain string, grant protocol.GrantInput) error {
	return h.exchange(ctx, domain, http.MethodPut, "/materials/grants/"+url.PathEscape(grant.Claims.ID), grant, nil)
}
