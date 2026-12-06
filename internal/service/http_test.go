package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"grad/internal/protocol"
)

type eventLogFunc func(context.Context) []EventNotice

func (f eventLogFunc) Events(ctx context.Context) []EventNotice { return f(ctx) }

func TestHTTPEventsRequiresGatewayAdmin(t *testing.T) {
	admin := protocol.GenerateNonce()
	want := EventNotice{TxID: "tx", Block: 42, Kind: "grant", ID: "G1", Status: protocol.Revoked, ObservedUnixNs: 123456}
	calls := 0
	gateway := &Gateway{EventLog: eventLogFunc(func(context.Context) []EventNotice {
		calls++
		return []EventNotice{want}
	})}
	for _, tc := range []struct {
		name, domain, token string
		gateway             *Gateway
		status              int
	}{
		{"missing", "C", "", gateway, http.StatusForbidden},
		{"invalid", "C", protocol.GenerateNonce(), gateway, http.StatusForbidden},
		{"admin", "C", admin, gateway, http.StatusOK},
		{"empty", "C", admin, &Gateway{}, http.StatusOK},
		{"other domain", "B", admin, gateway, http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/events", nil)
			if tc.token != "" {
				request.Header.Set("Authorization", "Bearer "+tc.token)
			}
			response := httptest.NewRecorder()
			HTTPDomain(tc.domain, nil, tc.gateway, admin, nil).ServeHTTP(response, request)
			if response.Code != tc.status {
				t.Fatalf("HTTP %d, want %d: %s", response.Code, tc.status, response.Body)
			}
			switch tc.name {
			case "missing", "invalid":
				var rejection protocol.Error
				if err := protocol.Decode(response.Body.Bytes(), &rejection); err != nil || rejection.Code != protocol.Unauthorized {
					t.Fatalf("rejection = %s, %v", response.Body, err)
				}
			case "admin":
				var notices []EventNotice
				if err := protocol.Decode(response.Body.Bytes(), &notices); err != nil || len(notices) != 1 || notices[0] != want {
					t.Fatalf("notices = %s, %v", response.Body, err)
				}
			case "empty":
				if response.Body.String() != "[]\n" {
					t.Fatalf("empty log = %s", response.Body)
				}
			}
		})
	}
	if calls != 1 {
		t.Fatalf("event log called %d times, want 1", calls)
	}
}
