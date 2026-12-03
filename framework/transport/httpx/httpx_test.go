package httpx_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"grad/framework/transport/httpx"
	"grad/protocol"
	"grad/protocol/registry"
)

func TestWriteErrorPreservesNullAndNonNullDecisionID(t *testing.T) {
	t.Run("nil decisionId emits explicit null", func(t *testing.T) {
		rec := httptest.NewRecorder()
		httpx.WriteError(rec, http.StatusForbidden, "urn:grad:req:1", "ACCESS_DENIED", nil, "forbidden")

		require.Equal(t, http.StatusForbidden, rec.Code)
		assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
		assert.Equal(t, "urn:grad:req:1", rec.Header().Get(httpx.HeaderRequestID))

		var raw map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &raw))
		decisionVal, exists := raw["decisionId"]
		require.True(t, exists, "decisionId key must be present when nil")
		assert.Equal(t, "null", string(decisionVal))
		assert.Equal(t, `"urn:grad:req:1"`, string(raw["requestId"]))
		assert.Equal(t, `"ACCESS_DENIED"`, string(raw["code"]))
		assert.Equal(t, `"forbidden"`, string(raw["message"]))
	})

	t.Run("non-nil decisionId emits string value", func(t *testing.T) {
		rec := httptest.NewRecorder()
		decID := "urn:grad:decision:abc"
		httpx.WriteError(rec, http.StatusForbidden, "urn:grad:req:2", "REVOKED", &decID, "grant revoked")

		require.Equal(t, http.StatusForbidden, rec.Code)
		var env httpx.ErrorEnvelope
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env))
		assert.Equal(t, "urn:grad:req:2", env.RequestID)
		assert.Equal(t, "REVOKED", env.Code)
		require.NotNil(t, env.DecisionID)
		assert.Equal(t, decID, *env.DecisionID)
		assert.Equal(t, "grant revoked", env.Message)
	})
}

func TestWriteJSON(t *testing.T) {
	rec := httptest.NewRecorder()
	httpx.WriteJSON(rec, http.StatusCreated, map[string]string{"status": "ok"})

	require.Equal(t, http.StatusCreated, rec.Code)
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	assert.JSONEq(t, `{"status":"ok"}`, rec.Body.String())
}

func TestRequireJSONContentType(t *testing.T) {
	cases := []struct {
		name    string
		header  string
		wantErr bool
	}{
		{name: "exact", header: "application/json", wantErr: false},
		{name: "with charset", header: "application/json; charset=utf-8", wantErr: false},
		{name: "uppercase", header: "APPLICATION/JSON", wantErr: false},
		{name: "missing", header: "", wantErr: true},
		{name: "text plain", header: "text/plain", wantErr: true},
		{name: "malformed", header: "application/json; =bad", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/", nil)
			if tc.header != "" {
				req.Header.Set("Content-Type", tc.header)
			}
			err := httpx.RequireJSONContentType(req)
			if tc.wantErr {
				require.ErrorIs(t, err, httpx.ErrUnsupportedMediaType)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestDecodeJSONStrictAndBounded(t *testing.T) {
	type payload struct {
		Actor string `json:"actor"`
		Count int    `json:"count"`
	}

	t.Run("valid payload", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"actor":"did:web:a","count":2}`))
		req.Header.Set("Content-Type", "application/json")
		var dst payload
		require.NoError(t, httpx.DecodeJSON(req, 1024, &dst))
		assert.Equal(t, payload{Actor: "did:web:a", Count: 2}, dst)
	})

	t.Run("rejects wrong content type", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"actor":"a"}`))
		req.Header.Set("Content-Type", "text/plain")
		var dst payload
		require.ErrorIs(t, httpx.DecodeJSON(req, 1024, &dst), httpx.ErrUnsupportedMediaType)
	})

	t.Run("rejects payload exceeding maxBytes by ContentLength", func(t *testing.T) {
		body := bytes.Repeat([]byte("a"), 64)
		req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		var dst payload
		require.ErrorIs(t, httpx.DecodeJSON(req, 32, &dst), httpx.ErrPayloadTooLarge)
	})

	t.Run("rejects payload exceeding maxBytes with unknown ContentLength", func(t *testing.T) {
		body := `{"actor":"` + strings.Repeat("x", 64) + `","count":1}`
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		req.ContentLength = -1
		req.Header.Set("Content-Type", "application/json")
		var dst payload
		require.ErrorIs(t, httpx.DecodeJSON(req, 32, &dst), httpx.ErrPayloadTooLarge)
	})

	t.Run("rejects unknown field", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"actor":"a","extra":true}`))
		req.Header.Set("Content-Type", "application/json")
		var dst payload
		require.ErrorIs(t, httpx.DecodeJSON(req, 1024, &dst), httpx.ErrInvalidJSON)
	})

	t.Run("rejects duplicate key", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"actor":"a","actor":"b"}`))
		req.Header.Set("Content-Type", "application/json")
		var dst payload
		require.ErrorIs(t, httpx.DecodeJSON(req, 1024, &dst), httpx.ErrInvalidJSON)
	})

	t.Run("rejects trailing data", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"actor":"a"}{"actor":"b"}`))
		req.Header.Set("Content-Type", "application/json")
		var dst payload
		require.ErrorIs(t, httpx.DecodeJSON(req, 1024, &dst), httpx.ErrInvalidJSON)
	})

	t.Run("rejects empty body", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("   "))
		req.Header.Set("Content-Type", "application/json")
		var dst payload
		require.ErrorIs(t, httpx.DecodeJSON(req, 1024, &dst), httpx.ErrInvalidJSON)
	})
}

func TestRequestIDAndMiddleware(t *testing.T) {
	t.Run("uses caller header when present", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set(httpx.HeaderRequestID, "urn:grad:req:custom-123")
		assert.Equal(t, "urn:grad:req:custom-123", httpx.RequestID(req))
	})

	t.Run("generates stable id through middleware", func(t *testing.T) {
		var seenFirst, seenSecond string
		h := httpx.WithRequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seenFirst = httpx.RequestID(r)
			seenSecond = httpx.RequestIDFromContext(r.Context())
			w.WriteHeader(http.StatusNoContent)
		}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

		assert.True(t, strings.HasPrefix(seenFirst, "urn:grad:req:"))
		assert.Equal(t, seenFirst, seenSecond)
		assert.Equal(t, seenFirst, rec.Header().Get(httpx.HeaderRequestID))
	})
}

type rejectedDecision struct{ error }

func (e rejectedDecision) Unwrap() error               { return e.error }
func (e rejectedDecision) RejectionDecisionID() string { return "urn:grad:decision:1" }

func TestMapError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		code string
		want int
	}{
		{registry.ErrCodeInvalidDisclosure, http.StatusBadRequest},
		{registry.ErrCodeSignatureInvalid, http.StatusUnauthorized},
		{registry.ErrCodeChallengeUnknown, http.StatusUnauthorized},
		{registry.ErrCodeChallengeExpired, http.StatusUnauthorized},
		{registry.ErrCodeChallengeMismatch, http.StatusUnauthorized},
		{registry.ErrCodeDIDDocumentMismatch, http.StatusUnauthorized},
		{registry.ErrCodeBindingMismatch, http.StatusForbidden},
		{registry.ErrCodeRecoveryProofInvalid, http.StatusForbidden},
		{registry.ErrCodeOperationUnknown, http.StatusNotFound},
		{registry.ErrCodeChallengeReplay, http.StatusConflict},
		{registry.ErrCodeLinkProposalMismatch, http.StatusConflict},
		{registry.ErrCodePayloadTooLarge, http.StatusRequestEntityTooLarge},
		{registry.ErrCodeUnsupportedMediaType, http.StatusUnsupportedMediaType},
		{registry.ErrCodeStateUnavailable, http.StatusServiceUnavailable},
	} {
		t.Run(tc.code, func(t *testing.T) {
			err := fmt.Errorf("operation: %w", registry.NewError(tc.code, "detail"))
			mapped := httpx.MapError(err)
			assert.Equal(t, tc.want, mapped.StatusCode)
			assert.Equal(t, tc.code, mapped.Code)
		})
	}
	mapped := httpx.MapError(errors.New("connection details"))
	assert.Equal(t, http.StatusInternalServerError, mapped.StatusCode)
	assert.Equal(t, "INTERNAL_ERROR", mapped.Code)
	assert.NotContains(t, mapped.Message, "connection details")

	err := rejectedDecision{registry.NewError(registry.ErrCodePolicyDenied, "policy denied")}
	assert.Equal(t, "urn:grad:decision:1", *httpx.MapError(err).DecisionID)
}

func TestDecodeStrictJSONErrorMapping(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, contentType, body string
		status                  int
		code                    string
	}{
		{"wrong type", "text/plain", `{}`, 415, registry.ErrCodeUnsupportedMediaType},
		{"oversized", "application/json", strings.Repeat(" ", protocol.MaxJSONBytes+1), 413, registry.ErrCodePayloadTooLarge},
		{"missing field", "application/json", `{}`, 400, registry.ErrCodeInvalidSchema},
		{"duplicate field", "application/json", `{"name":"a","name":"b"}`, 400, registry.ErrCodeInvalidSchema},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
			r.ContentLength = -1
			r.Header.Set("Content-Type", tc.contentType)
			var payload struct {
				Name string `json:"name"`
			}
			err := httpx.DecodeStrictJSON(r, &payload)
			require.Error(t, err)
			rec := httptest.NewRecorder()
			httpx.WriteDomainError(rec, r, err)
			assert.Equal(t, tc.status, rec.Code)
			var envelope httpx.ErrorEnvelope
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &envelope))
			assert.Equal(t, tc.code, envelope.Code)
			assert.Equal(t, envelope.RequestID, rec.Header().Get(httpx.HeaderRequestID))
		})
	}
}

func TestJSONRoutes(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /items/{id}", func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteJSON(w, http.StatusOK, r.PathValue("id"))
	})
	h := httpx.JSONRoutes(mux)
	for _, tc := range []struct {
		method, path, body string
		status             int
	}{
		{http.MethodGet, "/unknown", `{"requestId":"local","code":"NOT_FOUND","decisionId":null,"message":"Not Found"}`, 404},
		{http.MethodPost, "/items/1", `{"requestId":"local","code":"METHOD_NOT_ALLOWED","decisionId":null,"message":"Method Not Allowed"}`, 405},
		{http.MethodGet, "/items/1", `"1"`, 200},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set(httpx.HeaderRequestID, "local")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		assert.Equal(t, tc.status, rec.Code)
		assert.JSONEq(t, tc.body, rec.Body.String())
		assert.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
		assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
		if tc.status == http.StatusMethodNotAllowed {
			assert.Equal(t, "GET, HEAD", rec.Header().Get("Allow"))
		}
	}
}

func TestRequireIdempotencyKey(t *testing.T) {
	for _, tc := range []struct {
		values []string
		want   string
	}{
		{[]string{"request_1"}, "request_1"},
		{[]string{strings.Repeat("x", 64)}, strings.Repeat("x", 64)},
		{nil, ""},
		{[]string{"a", "b"}, ""},
		{[]string{"a,b"}, ""},
		{[]string{strings.Repeat("x", 65)}, ""},
	} {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.Header["Idempotency-Key"] = tc.values
		key, err := httpx.RequireIdempotencyKey(r)
		assert.Equal(t, tc.want, key)
		if tc.want == "" {
			assert.Equal(t, registry.ErrCodeInvalidSchema, registry.CodeOf(err))
		} else {
			assert.NoError(t, err)
		}
	}
}
