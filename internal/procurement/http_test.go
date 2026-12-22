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

func TestNoManagementEndpoints(t *testing.T) {
	admin := protocol.GenerateNonce()
	h := HTTPDomain("C", &Domain{GatewayStore: &Commerce{}}, &Gateway{}, admin)
	for _, route := range []string{"/events", "/orders", "/decisions", "/risk/task", "/materials/grants/grant", "/scene/tasks", "/bootstrap/live"} {
		for _, method := range []string{"GET", "POST", "PUT"} {
			req := httptest.NewRequest(method, route, nil)
			req.Header.Set("Authorization", "Bearer "+admin)
			response := httptest.NewRecorder()
			h.ServeHTTP(response, req)
			if response.Code != 404 && response.Code != 405 {
				t.Fatalf("%s %s: %d", method, route, response.Code)
			}
		}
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
