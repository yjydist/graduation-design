package gatewayclient

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"grad/platform/core/domain/wallet"
	"grad/platform/internal/httpx"
	"grad/protocol"
	"grad/protocol/registry"
)

func TestExecuteReportsDefinitiveRejectionSeparatelyFromUnknownOutcome(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		code     string
		rejected bool
	}{
		{name: "policy denied", status: http.StatusForbidden, code: registry.ErrCodePolicyDenied, rejected: true},
		{name: "service unavailable", status: http.StatusServiceUnavailable, code: registry.ErrCodeStateUnavailable},
		{name: "uncoded proxy failure", status: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/access/execute" || r.Header.Get(httpx.HeaderRequestID) == "" {
					t.Error("missing execute route or request identifier")
				}
				w.WriteHeader(tc.status)
				if tc.code != "" {
					_ = json.NewEncoder(w).Encode(httpx.ErrorEnvelope{Code: tc.code})
				}
			}))
			defer srv.Close()
			client := New(Config{BaseURL: srv.URL, HTTPClient: srv.Client()})
			_, err := client.ExecuteAccess(t.Context(), protocol.AccessEvidencePackage{})
			if err == nil || registry.CodeOf(err) != tc.code {
				t.Fatalf("execute returned %v", err)
			}
			var failure *wallet.GatewayFailure
			if rejected := errors.As(err, &failure) && failure.Rejected; rejected != tc.rejected {
				t.Fatalf("unexpected definitive rejection %v for %v", rejected, err)
			}
		})
	}
}
