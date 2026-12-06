package service

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"grad/internal/protocol"
)

// HTTPDomain exposes loopback DID documents, scoped business endpoints and
// challenge-based C access. The admin token is confined to local operations.
func HTTPDomain(domain string, c *Cluster, g *Gateway, admin string, mcp http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"domain": domain})
	})
	did := func(w http.ResponseWriter, r *http.Request) {
		raw, err := c.DIDDocument(r.Context(), domain, r.URL.Path)
		if err != nil {
			writeError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/did+json")
		w.Write(raw)
	}
	mux.HandleFunc("GET /.well-known/did.json", did)
	mux.HandleFunc("GET /subjects/{actor}/did.json", did)
	if mcp != nil {
		mux.Handle("/mcp", mcp)
	}
	protected := func(handler http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if admin == "" || !constantTokenEqual(r.Header.Get("Authorization"), "Bearer "+admin) {
				writeError(w, protocol.Reject(protocol.Unauthorized, ""))
				return
			}
			handler(w, r)
		}
	}
	if domain != "T" {
		mux.HandleFunc("PUT /materials/grants/{grant}", protected(func(w http.ResponseWriter, r *http.Request) {
			var input protocol.GrantInput
			if err := readJSON(w, r, &input); err != nil {
				writeError(w, err)
				return
			}
			if input.Claims.ID != r.PathValue("grant") {
				writeError(w, protocol.Reject(protocol.InvalidSchema, ""))
				return
			}
			if err := c.ReceiveGrant(r.Context(), domain, input); err != nil {
				writeError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}))
	}

	if domain != "C" || g == nil {
		return mux
	}
	mux.HandleFunc("POST /auth/challenges", func(w http.ResponseWriter, r *http.Request) {
		var request protocol.ChallengeRequest
		if err := readJSON(w, r, &request); err != nil {
			writeError(w, err)
			return
		}
		challenge, err := g.Challenge(r.Context(), request)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, challenge)
	})
	mux.HandleFunc("POST /access/execute", func(w http.ResponseWriter, r *http.Request) {
		var evidence protocol.AccessEvidence
		if err := readJSON(w, r, &evidence); err != nil {
			writeError(w, err)
			return
		}
		execution, err := g.Execute(r.Context(), evidence)
		if err != nil && execution.Decision.ID == "" {
			writeError(w, err)
			return
		}
		writeJSON(w, httpCode(err), execution)
	})
	mux.HandleFunc("GET /risk/{task}", protected(func(w http.ResponseWriter, r *http.Request) {
		risk, err := g.Store.Risk(r.Context(), r.PathValue("task"))
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"risk": risk})
	}))
	mux.HandleFunc("PUT /risk/{task}", protected(func(w http.ResponseWriter, r *http.Request) {
		var request riskUpdate
		if err := readJSON(w, r, &request); err != nil {
			writeError(w, err)
			return
		}
		task := r.PathValue("task")
		if err := g.Store.SetRisk(r.Context(), task, request.Risk); err != nil {
			writeError(w, err)
			return
		}
		if g.Logger != nil {
			g.Logger.InfoContext(r.Context(), "[C-GATEWAY]", "action", "task.risk", "task", task, "risk", request.Risk)
		}
		writeJSON(w, http.StatusOK, request)
	}))
	mux.HandleFunc("GET /decisions", protected(func(w http.ResponseWriter, r *http.Request) {
		rows, err := g.Store.Decisions(r.Context(), "")
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, rows)
	}))
	mux.HandleFunc("GET /orders", protected(func(w http.ResponseWriter, r *http.Request) {
		rows, err := g.Store.Orders(r.Context(), "")
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, rows)
	}))
	mux.HandleFunc("GET /events", protected(func(w http.ResponseWriter, r *http.Request) {
		var notices []EventNotice
		if g.EventLog != nil {
			notices = g.EventLog.Events(r.Context())
		}
		if notices == nil {
			notices = []EventNotice{}
		}
		writeJSON(w, http.StatusOK, notices)
	}))
	return mux
}

func readJSON(w http.ResponseWriter, r *http.Request, target any) error {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, protocol.MaxJSONBytes))
	if err != nil {
		return protocol.Reject(protocol.InvalidSchema, "")
	}
	return protocol.Decode(raw, target)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, err error) {
	public := &protocol.Error{Code: protocol.CodeOf(err)}
	var rejection *protocol.Error
	if errors.As(err, &rejection) {
		public.Object = rejection.Object
	}
	writeJSON(w, httpCode(err), public)
}

func httpCode(err error) int {
	switch protocol.CodeOf(err) {
	case "ALLOW":
		return http.StatusOK
	case protocol.InvalidSchema:
		return http.StatusBadRequest
	case protocol.Unauthorized:
		return http.StatusForbidden
	case protocol.StateConflict, protocol.IdempotencyConflict, protocol.ChallengeReplay:
		return http.StatusConflict
	case protocol.StateUnavailable:
		return http.StatusServiceUnavailable
	default:
		return http.StatusUnprocessableEntity
	}
}

func constantTokenEqual(left, right string) bool {
	return subtle.ConstantTimeCompare([]byte(left), []byte(right)) == 1
}

type riskUpdate struct {
	Risk string `json:"risk"`
}

type HTTPAccess struct {
	Base   string
	Client *http.Client
}

func (h HTTPAccess) Challenge(ctx context.Context, request protocol.ChallengeRequest) (protocol.Challenge, error) {
	var response protocol.Challenge
	err := h.call(ctx, "/auth/challenges", request, &response)
	return response, err
}

func (h HTTPAccess) Execute(ctx context.Context, evidence protocol.AccessEvidence) (Execution, error) {
	var response Execution
	err := h.call(ctx, "/access/execute", evidence, &response)
	if err == nil && !response.Decision.Allow {
		err = protocol.Reject(response.Decision.Code, response.Decision.FailedObject)
	}
	return response, err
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

func (h HTTPAccess) call(ctx context.Context, path string, value, out any) error {
	request, err := newJSONRequest(ctx, http.MethodPost, h.Base+path, value)
	if err != nil {
		return err
	}
	return h.exchange(request, out)
}

func newJSONRequest(ctx context.Context, method, endpoint string, value any) (*http.Request, error) {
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
	raw, err := io.ReadAll(io.LimitReader(resp.Body, protocol.MaxJSONBytes+1))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if out == nil {
			return nil
		}
		return protocol.Decode(raw, out)
	}
	var rejection protocol.Error
	if err := protocol.Decode(raw, &rejection); err == nil && rejection.Code != "" {
		return &rejection
	}
	if execution, ok := out.(*Execution); ok {
		if err := protocol.Decode(raw, execution); err == nil && execution.Decision.Code != "" {
			return protocol.Reject(execution.Decision.Code, execution.Decision.FailedObject)
		}
	}
	return protocol.Reject(protocol.StateUnavailable, "")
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

type HTTPGrantDelivery struct {
	Base   map[string]string
	Token  string
	Client *http.Client
}

func (h HTTPGrantDelivery) DeliverGrant(ctx context.Context, domain string, grant protocol.GrantInput) error {
	endpoint := h.Base[domain]
	if endpoint == "" {
		return protocol.Reject(protocol.InvalidSchema, domain)
	}
	request, err := newJSONRequest(ctx, http.MethodPut, endpoint+"/materials/grants/"+url.PathEscape(grant.Claims.ID), grant)
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+h.Token)
	response, err := h.Client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNoContent {
		return nil
	}
	var rejection protocol.Error
	raw, err := io.ReadAll(io.LimitReader(response.Body, protocol.MaxJSONBytes+1))
	if err == nil && protocol.Decode(raw, &rejection) == nil && rejection.Code != "" {
		return &rejection
	}
	return protocol.Reject(protocol.StateUnavailable, domain)
}
