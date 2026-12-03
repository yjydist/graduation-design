// Package httpx provides unified REST JSON encoding, strict bounded decoding,
// request ID propagation, and error envelopes shared across platform HTTP services.
package httpx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strings"

	"grad/protocol"
	"grad/protocol/registry"
)

const (
	// HeaderRequestID is the canonical request correlation header.
	HeaderRequestID = "X-Request-Id"
)

var (
	// ErrUnsupportedMediaType indicates a missing or non-JSON Content-Type header.
	ErrUnsupportedMediaType = errors.New("unsupported media type")
	// ErrPayloadTooLarge indicates the request body exceeds the configured byte limit.
	ErrPayloadTooLarge = errors.New("request payload too large")
	// ErrInvalidJSON indicates an empty, malformed, duplicate-key, or unknown-field JSON body.
	ErrInvalidJSON = errors.New("invalid json payload")
)

// ErrorEnvelope is the canonical structured error body returned by platform HTTP endpoints.
// DecisionID intentionally has no omitempty so "decisionId": null is always emitted when absent.
type ErrorEnvelope struct {
	RequestID  string  `json:"requestId"`
	Code       string  `json:"code"`
	DecisionID *string `json:"decisionId"`
	Message    string  `json:"message"`
}

type requestIDKey struct{}

var requestIDPattern = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)

var idempotencyKeyPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// RequireIdempotencyKey returns the single validated management key header.
func RequireIdempotencyKey(r *http.Request) (string, error) {
	keys := r.Header.Values("Idempotency-Key")
	if len(keys) != 1 || !idempotencyKeyPattern.MatchString(keys[0]) {
		return "", registry.NewError(registry.ErrCodeInvalidSchema, "valid Idempotency-Key required")
	}
	return keys[0], nil
}

// NewRequestID generates a fresh urn:grad:req:<uuid> correlation identifier.
func NewRequestID() string {
	return "urn:grad:req:" + protocol.NewUUID()
}

// RequestIDFromContext returns the correlation ID attached by WithRequestID.
func RequestIDFromContext(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

// RequestID returns the request ID from context or the X-Request-Id header,
// generating a new urn:grad:req:<uuid> identifier when neither is present.
func RequestID(r *http.Request) string {
	if r != nil {
		if id := RequestIDFromContext(r.Context()); id != "" {
			return id
		}
		if id := strings.TrimSpace(r.Header.Get(HeaderRequestID)); requestIDPattern.MatchString(id) {
			return id
		}
	}
	return NewRequestID()
}

// WithRequestID ensures every request has a stable X-Request-Id stored in context
// and echoed on the HTTP response header.
func WithRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqID := RequestID(r)
		w.Header().Set(HeaderRequestID, reqID)
		ctx := context.WithValue(r.Context(), requestIDKey{}, reqID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// WithRequestIDFunc wraps an http.HandlerFunc with X-Request-Id propagation.
func WithRequestIDFunc(next http.HandlerFunc) http.HandlerFunc {
	return WithRequestID(next).ServeHTTP
}

// WriteJSON marshals v as JSON and writes it with the given HTTP status code.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		WriteError(w, http.StatusInternalServerError, w.Header().Get(HeaderRequestID), "INTERNAL_ERROR", nil, "failed to encode response")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

// WriteError writes the canonical ErrorEnvelope and sets X-Request-Id when requestID is non-empty.
func WriteError(w http.ResponseWriter, status int, requestID, code string, decisionID *string, message string) {
	if requestID != "" {
		w.Header().Set(HeaderRequestID, requestID)
	}
	WriteJSON(w, status, ErrorEnvelope{
		RequestID:  requestID,
		Code:       code,
		DecisionID: decisionID,
		Message:    message,
	})
}

// RequireJSONContentType verifies that r carries Content-Type application/json.
func RequireJSONContentType(r *http.Request) error {
	if r == nil {
		return fmt.Errorf("%w: request is nil", ErrUnsupportedMediaType)
	}
	ct := strings.TrimSpace(r.Header.Get("Content-Type"))
	if ct == "" {
		return fmt.Errorf("%w: Content-Type application/json is required", ErrUnsupportedMediaType)
	}
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return fmt.Errorf("%w: malformed Content-Type %q", ErrUnsupportedMediaType, ct)
	}
	if !strings.EqualFold(mediaType, "application/json") {
		return fmt.Errorf("%w: unsupported Content-Type %q", ErrUnsupportedMediaType, ct)
	}
	return nil
}

// ReadBoundedBody validates the JSON content type and reads at most maxBytes from r.Body.
// When maxBytes <= 0, no upper size bound is applied.
func ReadBoundedBody(r *http.Request, maxBytes int64) ([]byte, error) {
	if err := RequireJSONContentType(r); err != nil {
		return nil, err
	}
	if r.Body == nil {
		return nil, fmt.Errorf("%w: empty request body", ErrInvalidJSON)
	}
	if maxBytes > 0 && r.ContentLength > maxBytes {
		return nil, fmt.Errorf("%w: exceeds %d bytes", ErrPayloadTooLarge, maxBytes)
	}
	var reader io.Reader = r.Body
	if maxBytes > 0 {
		reader = io.LimitReader(r.Body, maxBytes+1)
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		return nil, fmt.Errorf("%w: read request body: %v", ErrInvalidJSON, err)
	}
	if maxBytes > 0 && int64(len(body)) > maxBytes {
		return nil, fmt.Errorf("%w: exceeds %d bytes", ErrPayloadTooLarge, maxBytes)
	}
	return body, nil
}

// DecodeStrictJSON enforces the platform JSON media type, 256 KiB body limit,
// and strict protocol decoding rules for HTTP request bodies.
func DecodeStrictJSON(r *http.Request, dst any) error {
	return DecodeJSON(r, protocol.MaxJSONBytes, dst)
}

// DecodeJSON strictly decodes a JSON request with an endpoint-specific limit.
func DecodeJSON(r *http.Request, maxBytes int64, dst any) error {
	body, err := ReadBoundedBody(r, maxBytes)
	if err != nil {
		return err
	}
	if err := protocol.DecodeStrictJSON(body, dst); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidJSON, err)
	}
	return nil
}

// DecodeRequest applies the shared JSON request contract and reports failures
// through the same error mapper used by the service's domain calls.
func DecodeRequest(w http.ResponseWriter, r *http.Request, dst any) bool {
	if err := DecodeStrictJSON(r, dst); err != nil {
		WriteDomainError(w, r, err)
		return false
	}
	return true
}

// RequestKey validates the shared operation key contract and reports failures.
func RequestKey(w http.ResponseWriter, r *http.Request) (string, bool) {
	key, err := RequireIdempotencyKey(r)
	if err != nil {
		WriteDomainError(w, r, err)
	}
	return key, err == nil
}
