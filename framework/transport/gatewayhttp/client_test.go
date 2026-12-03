package gatewayhttp

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"grad/framework/transport/httpx"
	"grad/framework/wallet"
	"grad/protocol"
)

func TestExecuteKeepsUnconfirmedServerFailureAmbiguous(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteError(w, http.StatusServiceUnavailable, "request", protocol.ErrCodeStateUnavailable, nil, "unavailable")
	}))
	defer server.Close()
	client, err := NewClient(server.URL, server.Client(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Execute(t.Context(), protocol.AccessEvidencePackage{})
	var failure *wallet.GatewayFailure
	if !errors.As(err, &failure) || failure.Rejected || failure.DecisionID != "" {
		t.Fatalf("unconfirmed server failure treated as final: %v", err)
	}
}
