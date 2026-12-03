package gatewayhttp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"grad/framework/transport/httpx"
	"grad/framework/transport/mtls"
	"grad/protocol"
	"grad/protocol/registry"
)

func TestPrivilegedRoutesAuthorizeBeforeDecoding(t *testing.T) {
	mux := http.NewServeMux()
	Mount(mux, nil, Options{})
	MountReceipts(mux, nil, func(id mtls.Identity) bool { return id.Role == "RESOURCE" })
	for _, path := range []string{
		"/contexts/task", "/internal/reconciliation-cases", "/audit/reconciliations", "/internal/reconciliation-receipts",
	} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{"))
		req.Header.Set("Content-Type", "application/json")
		if path == "/internal/reconciliation-receipts" {
			req = req.WithContext(mtls.WithIdentity(req.Context(), mtls.Identity{Role: "EXECUTOR"}))
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		require.Equal(t, http.StatusForbidden, rec.Code, "%s", path)
		var envelope httpx.ErrorEnvelope
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &envelope))
		require.Equal(t, protocol.ErrCodeAuditForbidden, envelope.Code, "%s", path)
	}
}

func TestActionErrorStatusCanReportSanitizedServiceFailure(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/access/execute", nil)
	rec := httptest.NewRecorder()
	write(rec, req, http.StatusOK, nil, registry.NewError("ACTION_BACKEND_UNAVAILABLE", "internal settlement diagnostic"), Options{
		ActionErrorStatus: func(code string) int {
			require.Equal(t, "ACTION_BACKEND_UNAVAILABLE", code)
			return http.StatusServiceUnavailable
		},
	})
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	require.NotContains(t, rec.Body.String(), "internal settlement diagnostic")
	require.Contains(t, rec.Body.String(), "ACTION_BACKEND_UNAVAILABLE")
}
