package procurement

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"

	"grad/internal/framework"
	"grad/internal/protocol"
)

func TestDistributionRetryLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, tc := range []struct {
			object string
			cancel bool
			calls  int
		}{
			{"grant/id", false, 5},
			{"grant/id", true, 1},
			{"id", false, 1}, // A mismatched grant digest names the ID, not the missing key.
		} {
			ctx, cancel := context.WithCancel(t.Context())
			calls := 0
			want := protocol.Reject(protocol.PathInvalid, tc.object)
			err := distribute(ctx, "grant/id", func(string) error {
				calls++
				if tc.cancel {
					cancel()
				}
				return want
			})
			cancel()
			if tc.cancel {
				want = context.Canceled
			}
			if err != want || calls != tc.calls {
				t.Fatalf("%+v: %d attempts, %v", tc, calls, err)
			}
		}
	})
}

type eventLogFunc func(context.Context) []framework.EventNotice

func (f eventLogFunc) Events(ctx context.Context) ([]framework.EventNotice, error) {
	return f(ctx), nil
}

func TestHTTPEventsRequiresGatewayAdmin(t *testing.T) {
	admin := protocol.GenerateNonce()
	want := framework.EventNotice{TxID: "tx", Block: 42, Kind: "grant", ID: "G1", Status: protocol.Revoked, ObservedUnixNs: 123456}
	calls := 0
	gateway := &Gateway{Gateway: framework.Gateway{EventLog: eventLogFunc(func(context.Context) []framework.EventNotice {
		calls++
		return []framework.EventNotice{want}
	})}}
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
			before := calls
			request := httptest.NewRequest(http.MethodGet, "/events", nil)
			if tc.token != "" {
				request.Header.Set("Authorization", "Bearer "+tc.token)
			}
			response := httptest.NewRecorder()
			HTTPDomain(tc.domain, nil, tc.gateway, admin).ServeHTTP(response, request)
			if response.Code != tc.status {
				t.Fatalf("HTTP %d, want %d: %s", response.Code, tc.status, response.Body)
			}
			wantCalls := 0
			if tc.name == "admin" {
				wantCalls = 1
			}
			if calls-before != wantCalls {
				t.Fatalf("event log calls: got %d, want %d", calls-before, wantCalls)
			}
			switch tc.name {
			case "missing", "invalid":
				var rejection protocol.Error
				if err := protocol.Decode(response.Body.Bytes(), &rejection); err != nil || rejection.Code != protocol.Unauthorized {
					t.Fatalf("rejection = %s, %v", response.Body, err)
				}
			case "admin":
				var notices []framework.EventNotice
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
}

type challengeStore struct{ framework.Store }

func (challengeStore) PutChallenge(context.Context, protocol.Challenge) error { return nil }

func TestChallengeQuotaRequiresActorCredential(t *testing.T) {
	admin := protocol.GenerateNonce()
	server := httptest.NewServer(HTTPDomain("C", nil, &Gateway{Gateway: framework.Gateway{Store: challengeStore{}, Audience: "C"}}, admin))
	defer server.Close()
	client := HTTPAccess{Base: server.URL, Client: server.Client()}
	request := protocol.ChallengeRequest{Actor: "B1", TaskID: "task", Audience: "C", RequestHash: protocol.DigestBytes([]byte("quote"))}
	for _, token := range []string{"", admin, ChallengeTokens(admin)("B2")} {
		client.ChallengeToken = func(string) string { return token }
		if _, err := client.Challenge(t.Context(), request); protocol.CodeOf(err) != protocol.Unauthorized {
			t.Fatalf("unscoped challenge accepted: %v", err)
		}
	}
	client.ChallengeToken = ChallengeTokens(admin)
	if challenge, err := client.Challenge(t.Context(), request); err != nil || challenge.Actor != "B1" {
		t.Fatalf("valid challenge: %+v, %v", challenge, err)
	}
}

type actorAudit struct{ GatewayStore }

func (actorAudit) Decisions(_ context.Context, actor string) ([]framework.Decision, error) {
	return []framework.Decision{{Actor: actor}}, nil
}

func TestReadOnlyAuditToken(t *testing.T) {
	audit := protocol.GenerateNonce()
	server := httptest.NewServer(HTTPDomain("C", &Scene{AuditReadToken: audit}, &Gateway{Gateway: framework.Gateway{Store: actorAudit{}}}, protocol.GenerateNonce()))
	defer server.Close()
	client := HTTPAccess{Base: server.URL, Client: server.Client()}
	rows, err := client.Decisions(t.Context(), "did:web:b.local:buyer", audit)
	if err != nil || len(rows) != 1 || rows[0].Actor != "did:web:b.local:buyer" {
		t.Fatalf("audit %v %v", rows, err)
	}
	if err := client.SetRisk(t.Context(), "task", framework.Normal, audit); protocol.CodeOf(err) != protocol.Unauthorized {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/decisions", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+audit)
	if err := client.exchange(request, &rows); protocol.CodeOf(err) != protocol.Unauthorized {
		t.Fatal(err)
	}
}

func TestDIDEndpointStatus(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
	}{
		{401, protocol.Unauthorized}, {403, protocol.Unauthorized}, {503, protocol.StateUnavailable},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(tc.status) }))
			defer server.Close()
			port := server.Listener.Addr().(*net.TCPAddr).Port
			resolver := LocalDIDs{Ports: map[string]int{"team": port}, Client: server.Client()}
			record := protocol.ApplicationKey{DID: fmt.Sprintf("did:web:127.0.0.1%%3A%d", port)}
			if _, err := protocol.ResolveKey(t.Context(), resolver, record, protocol.Authentication); protocol.CodeOf(err) != tc.code {
				t.Fatalf("HTTP %d: %v", tc.status, err)
			}
		})
	}
}
