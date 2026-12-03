package registryhttp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"grad/framework/identity"
	"grad/framework/transport/httpx"
	"grad/framework/transport/mtls"
	"grad/protocol/registry"
)

type stubOperations struct {
	hasBackend bool
	acceptFn   func(context.Context, string, registry.Management, string, json.RawMessage, bool) (*identity.OperationView, error)
	opFn       func(context.Context, registry.Management, string) (*identity.OperationView, error)
}

func (s *stubOperations) HasBackend() bool { return s.hasBackend }

func (s *stubOperations) Accept(ctx context.Context, key string, caller registry.Management, method string, input json.RawMessage, precheck bool) (*identity.OperationView, error) {
	return s.acceptFn(ctx, key, caller, method, input, precheck)
}

func (s *stubOperations) Operation(ctx context.Context, caller registry.Management, id string) (*identity.OperationView, error) {
	return s.opFn(ctx, caller, id)
}

func TestHandlerAuthMethodGuardsAndResponses(t *testing.T) {
	approved := registry.Management{MSPID: "AMsp", CertificateSHA256: strings.Repeat("a", 64)}
	resolve := func(id mtls.Identity) (registry.Management, bool) {
		if id.Role == "ADMIN" {
			return approved, true
		}
		return registry.Management{}, false
	}

	var gotKey, gotMethod string
	var gotPrecheck bool
	ops := &stubOperations{
		hasBackend: true,
		acceptFn: func(_ context.Context, key string, caller registry.Management, method string, _ json.RawMessage, precheck bool) (*identity.OperationView, error) {
			require.Equal(t, approved, caller)
			gotKey, gotMethod, gotPrecheck = key, method, precheck
			switch method {
			case "BootstrapDomain":
				return nil, registry.Reject(registry.ErrCodeTrustManagementForbidden)
			case "RotateIdentity":
				return nil, registry.Reject(registry.ErrCodeStateChanged)
			default:
				return &identity.OperationView{OperationID: "op-1", Status: "PENDING"}, nil
			}
		},
		opFn: func(_ context.Context, caller registry.Management, id string) (*identity.OperationView, error) {
			require.Equal(t, approved, caller)
			if id == "op-1" {
				return &identity.OperationView{OperationID: "op-1", Status: "CONFIRMED"}, nil
			}
			return nil, registry.NewError("NOT_FOUND", "operation not found")
		},
	}
	handler := Handler(ops, resolve)

	// 1. Unauthenticated or unapproved caller is rejected before reading body.
	for _, tc := range []struct {
		name string
		ctx  func(*http.Request) *http.Request
	}{
		{"missing identity", func(r *http.Request) *http.Request { return r }},
		{"unapproved role", func(r *http.Request) *http.Request {
			return r.WithContext(mtls.WithIdentity(r.Context(), mtls.Identity{Role: "USER"}))
		}},
	} {
		req := tc.ctx(httptest.NewRequest(http.MethodPost, "/registry/management/SuspendGrant", strings.NewReader("{")))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		require.Equal(t, http.StatusForbidden, rec.Code, tc.name)
		var env httpx.ErrorEnvelope
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env))
		require.Equal(t, registry.ErrCodeIdentityManagementForbidden, env.Code, tc.name)
	}

	asAdmin := func(method, path, body, key string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req = req.WithContext(mtls.WithIdentity(req.Context(), mtls.Identity{Role: "ADMIN"}))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// 2. Disallowed methods are blocked before Accept.
	rec := asAdmin(http.MethodPost, "/registry/management/RegisterIdentity", `{}`, "k1")
	require.Equal(t, http.StatusForbidden, rec.Code)
	for _, forbidden := range []string{"Read", "Initialize", "Probe"} {
		rec = asAdmin(http.MethodPost, "/registry/management/"+forbidden, `{}`, "k1")
		require.Equal(t, http.StatusBadRequest, rec.Code, forbidden)
	}

	// 3. Accepted mutation returns 202 and forwards key + precheck.
	rec = asAdmin(http.MethodPost, "/registry/management/SuspendGrant", `{"id":"g1"}`, "k-accept")
	require.Equal(t, http.StatusAccepted, rec.Code)
	require.Equal(t, "k-accept", gotKey)
	require.Equal(t, "SuspendGrant", gotMethod)
	require.True(t, gotPrecheck)

	// 4. Domain error mapping for trust forbidden & stale version.
	rec = asAdmin(http.MethodPost, "/registry/management/BootstrapDomain", `{"domainId":"D"}`, "k-trust")
	require.Equal(t, http.StatusForbidden, rec.Code)
	rec = asAdmin(http.MethodPost, "/registry/management/RotateIdentity", `{"id":"u"}`, "k-stale")
	require.Equal(t, http.StatusConflict, rec.Code)

	// 5. GET /registry/operations/{id} returns 200 or 404 JSON envelope.
	rec = asAdmin(http.MethodGet, "/registry/operations/op-1", "", "")
	require.Equal(t, http.StatusOK, rec.Code)
	var view identity.OperationView
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &view))
	require.Equal(t, "CONFIRMED", view.Status)

	rec = asAdmin(http.MethodGet, "/registry/operations/missing", "", "")
	require.Equal(t, http.StatusNotFound, rec.Code)

	// 6. Unavailable backend returns 503.
	ops.hasBackend = false
	rec = asAdmin(http.MethodPost, "/registry/management/SuspendGrant", `{"id":"g1"}`, "k-down")
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)

	// 7. Unknown route / method return JSON ErrorEnvelope.
	rec = asAdmin(http.MethodDelete, "/registry/operations/op-1", "", "")
	require.Equal(t, http.StatusMethodNotAllowed, rec.Code)
	var env httpx.ErrorEnvelope
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &env))
	require.Equal(t, "METHOD_NOT_ALLOWED", env.Code)
}
