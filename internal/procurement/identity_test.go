package procurement_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"grad/internal/framework"
	"grad/internal/procurement"
	"grad/internal/protocol"
)

func TestSessionRejectsWalletReuse(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	b := net.nodes["B"]
	before, err := b.DIDDocument(ctx, "B", "/subjects/B1/did.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.Prepare(ctx); protocol.CodeOf(err) != protocol.StateConflict {
		t.Fatalf("reopened an existing wallet: %v", err)
	}
	if err := net.client.Bootstrap(ctx); protocol.CodeOf(err) != protocol.StateConflict {
		t.Fatalf("reinitialized an existing registry: %v", err)
	}
	for _, name := range []string{"T", "IB", "B2"} {
		if err := net.client.Rotate(ctx, name); protocol.CodeOf(err) != protocol.InvalidSchema {
			t.Fatalf("accepted rotation for %s: %v", name, err)
		}
	}
	net.ledger.eventErr = errors.New("commit failed")
	if err := net.client.Rotate(ctx, "B1"); err == nil {
		t.Fatal("failed transaction reported as successful")
	}
	after, err := b.DIDDocument(ctx, "B", "/subjects/B1/did.json")
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("failed rotation changed the active key: %v", err)
	}
}

func TestHolderRotationRequiresExplicitIssuance(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	net.addResourceTask(t)
	client := net.client
	request := protocol.AccessRequest{TaskID: resourceTask, Action: procurement.QuoteRead, Attributes: protocol.Attributes{"productId": "P1", "quantity": 1}}
	proof, err := client.Evidence(ctx, "B1", request, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Rotate(ctx, "B1"); err != nil {
		t.Fatal(err)
	}
	if _, err := net.gateway.Execute(ctx, proof); protocol.CodeOf(err) != protocol.KeyVersionStale {
		t.Fatalf("old proof after key rotation: %v", err)
	}
	if _, err := client.CreatePath(ctx, "before-issue", protocol.ResourcePreauth, 100000, 1, "B1"); protocol.CodeOf(err) != protocol.PathInvalid {
		t.Fatalf("missing credential after rotation: %v", err)
	}
	window := protocol.Window{NotBefore: now.Unix() - 1, Expires: now.Add(time.Hour).Unix()}
	if err := client.IssueIdentity(ctx, "B1", window); err != nil {
		t.Fatal(err)
	}
	if _, err := client.CreatePath(ctx, "after-issue", protocol.ResourcePreauth, 100000, 1, "B1"); err != nil {
		t.Fatal(err)
	}
	if quote, err := client.Quote(ctx, "B1", "after-issue", "P1", 1); err != nil || quote.Quote == nil {
		t.Fatalf("new key failed: %v", err)
	}
	now = now.Add(2 * time.Hour)
	net.ledger.now = now
	if _, err := client.CreatePath(ctx, "after-expiry", protocol.ResourcePreauth, 100000, 1, "B1"); protocol.CodeOf(err) != protocol.GrantExpired {
		t.Fatalf("expired credential silently renewed: %v", err)
	}
}

func TestNarrowCertificationAndSuspensionApplyToExistingGrant(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	net.addResourceTask(t)
	client := net.client
	window := protocol.Window{NotBefore: now.Unix() - 1, Expires: now.Add(time.Hour).Unix()}
	if err := client.Certify(ctx, "B", "narrow-b", window, []string{"domain", "role"}); err != nil {
		t.Fatal(err)
	}
	request := protocol.AccessRequest{TaskID: resourceTask, Action: procurement.QuoteRead, Attributes: protocol.Attributes{"productId": "P1", "quantity": 1}}
	proof, err := client.Evidence(ctx, "B1", request, []string{"domain", "role", "department"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := net.gateway.Execute(ctx, proof); protocol.CodeOf(err) != protocol.IssuerScopeInvalid {
		t.Fatalf("over-disclosure under reduced scope: %v", err)
	}
	for _, step := range []struct{ status, want string }{{"", "ALLOW"}, {protocol.Suspended, protocol.DomainInactive}, {protocol.Active, "ALLOW"}} {
		if step.status != "" {
			if err := client.SetDomainStatus(ctx, "B", step.status); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := client.Quote(ctx, "B1", resourceTask, "P1", 1); protocol.CodeOf(err) != step.want {
			t.Fatalf("domain status %q, want %s: %v", step.status, step.want, err)
		}
	}
}

type rejectPresentation struct {
	framework.WalletStore
	key string
	err error
}

func (w rejectPresentation) PutMaterial(ctx context.Context, key string, raw json.RawMessage) error {
	if key == w.key {
		return w.err
	}
	return w.WalletStore.PutMaterial(ctx, key, raw)
}

func TestIncompleteDeliveryDoesNotActivateOrReplay(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	client := net.client
	view, err := client.WalletView(ctx, "B1")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Rotate(ctx, "B1"); err != nil {
		t.Fatal(err)
	}
	id := view.DID + "-2"
	failure := errors.New("recipient unavailable")
	c := net.nodes["C"]
	c.Local.Wallet = rejectPresentation{c.Local.Wallet, "presentation/" + id, failure}
	window := protocol.Window{NotBefore: now.Unix() - 1, Expires: now.Add(time.Hour).Unix()}
	if err := client.IssueIdentity(ctx, "B1", window); !errors.Is(err, failure) {
		t.Fatalf("delivery failure hidden: %v", err)
	}
	if _, err := protocol.ReadRecord[protocol.Credential](net.ledger.GetState, "credential/"+id); err != nil {
		t.Fatal("lost the committed registration", err)
	}
	if _, err := net.nodes["B"].Local.Wallet.Material(ctx, "credential/"+id); protocol.CodeOf(err) != protocol.PathInvalid {
		t.Fatal("activated incomplete delivery", err)
	}
	if err := client.IssueIdentity(ctx, "B1", window); protocol.CodeOf(err) != protocol.StateConflict {
		t.Fatalf("reused an existing credential ID: %v", err)
	}
}
