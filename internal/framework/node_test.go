package framework_test

import (
	"context"
	"net/http/httptest"
	"testing"

	"grad/internal/framework"
	"grad/internal/procurement"
	"grad/internal/protocol"
	"grad/internal/store"
)

type grantRegistry struct {
	procurement.Ledger
	grant protocol.Grant
}

func (r grantRegistry) Read(_ context.Context, key string) ([]byte, error) {
	if key != "grant/"+r.grant.ID {
		return nil, protocol.Reject(protocol.PathInvalid, key)
	}
	return protocol.MarshalCanonical(r.grant)
}

// Delivery changes only the recipient's database. A failed anchor check cannot overwrite it.
func TestNodeHTTPDeliveryIsolation(t *testing.T) {
	ctx := t.Context()
	input := protocol.GrantInput{Claims: protocol.GrantClaims{ID: "grant-1"}, Token: "committed-token"}
	ledger := grantRegistry{grant: protocol.Grant{GrantClaims: input.Claims, Digest: protocol.DigestBytes([]byte(input.Token))}}
	peers := procurement.DomainHTTP{Base: map[string]string{}, Token: protocol.GenerateNonce(), Client: procurement.LocalHTTPClient()}
	wallets := map[string]*store.DB{}
	for _, id := range []string{"A", "B"} {
		db, err := store.OpenWallet(":memory:")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		wallets[id] = db
		scene := &procurement.Scene{Local: framework.Node{Domain: id, Capabilities: procurement.DomainCapabilities(id), Wallet: db, Registry: ledger}, Ledger: ledger, Peers: &peers}
		srv := httptest.NewServer(procurement.HTTPDomain(id, scene, nil, peers.Token, nil))
		t.Cleanup(srv.Close)
		peers.Base[id] = srv.URL
		resp, err := srv.Client().Get(srv.URL + "/health")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 503 {
			t.Fatalf("uninitialized node %s returned %d", id, resp.StatusCode)
		}
	}
	if err := peers.DeliverGrant(ctx, "B", input); err != nil {
		t.Fatal(err)
	}
	input.Token = "different-token"
	if err := peers.DeliverGrant(ctx, "B", input); protocol.CodeOf(err) != protocol.PathInvalid {
		t.Fatal(err)
	}
	if _, err := wallets["A"].Material(ctx, "grant/grant-1"); protocol.CodeOf(err) != protocol.PathInvalid {
		t.Fatal(err)
	}
	raw, err := wallets["B"].Material(ctx, "grant/grant-1")
	if err != nil {
		t.Fatal(err)
	}
	var received protocol.GrantInput
	if err := protocol.Decode(raw, &received); err != nil || received.Token != "committed-token" {
		t.Fatalf("received %q: %v", received.Token, err)
	}
}
