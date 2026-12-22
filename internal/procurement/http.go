package procurement

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"grad/internal/accesshttp"
	"grad/internal/protocol"
)

// Only DID documents and the challenge-based access protocol cross HTTP.
func HTTPDomain(domain string, c *Domain, g *Gateway, admin string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		health := map[string]string{"domain": domain}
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
	if domain != "C" || g == nil {
		return mux
	}
	tokenFor := ChallengeTokens(admin)
	accesshttp.Register(mux, g, func(r *http.Request, actor string) bool {
		return tokenFor != nil && constantTokenEqual(r.Header.Get("Authorization"), "Bearer "+tokenFor(actor))
	})
	return mux
}

func constantTokenEqual(left, right string) bool {
	return subtle.ConstantTimeCompare([]byte(left), []byte(right)) == 1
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

func (h HTTPAccess) call(ctx context.Context, path, token string, value, out any) error {
	wire, err := protocol.MarshalCanonical(value)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, h.Base+path, bytes.NewReader(wire))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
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
		return protocol.Decode(raw, out)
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
