package procurement_test

import (
	"strings"
	"testing"
	"time"

	"grad/internal/procurement"
	"grad/internal/protocol"
)

func TestPathEvidenceBudgetBeforeReservation(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(1800000000, 0)
	net := bootstrapNetwork(t, &now)
	peers := net.nodes["C"].Peers
	c := &procurement.Scene{Peers: peers, Ports: net.nodes["C"].Ports, Access: procurement.HTTPAccess{
		Client: peers.Client, Base: peers.Base["C"], ChallengeToken: procurement.ChallengeTokens(peers.Token),
	}}
	create := func(id string, depth int, filler string) error {
		constraints := map[string]protocol.Constraint{"request.productId": {In: []string{"P1", filler}}}
		_, err := c.CreateConstrainedPath(ctx, id, protocol.ResourcePreauth, 100000, depth, "B1", constraints)
		return err
	}

	for _, tc := range []struct {
		id     string
		depth  int
		filler string
	}{
		{"long-path", 8, strings.Repeat("x", 22000)},
		{"escaped", 8, strings.Repeat("\x01", 3700)},
		{"direct", 1, strings.Repeat("x", 115000)},
	} {
		if err := create(tc.id, tc.depth, tc.filler); protocol.CodeOf(err) != protocol.InvalidSchema {
			t.Fatalf("%s: expected oversized path rejection, got %v", tc.id, err)
		}
		if _, err := net.ledger.Read(ctx, "task/"+tc.id); protocol.CodeOf(err) != protocol.PathInvalid {
			t.Fatalf("%s: oversized task reached the ledger: %v", tc.id, err)
		}
		if _, err := net.nodes["A"].Local.Wallet.Material(ctx, "task-request/"+tc.id); protocol.CodeOf(err) != protocol.PathInvalid {
			t.Fatalf("%s: oversized task reserved the ID: %v", tc.id, err)
		}
	}

	// One fewer hop makes the same constraints portable without changing the ID.
	if err := create("long-path", 7, strings.Repeat("x", 22000)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Quote(ctx, "B1", "long-path", "P1", 1); err != nil {
		t.Fatal(err)
	}

	// Exercise both wire requests near the limit with a constraint applicable to both.
	constraints := map[string]protocol.Constraint{"disclosed.role": {In: []string{"buyer", strings.Repeat("x", 20000)}}}
	if _, err := c.CreateConstrainedPath(ctx, "full-path", protocol.DomainAuthority, 100000, 8, "B1", constraints); err != nil {
		t.Fatal(err)
	}
	quote, err := c.Quote(ctx, "B1", "full-path", "P1", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Order(ctx, "B1", "full-path", quote.Quote.ID); err != nil {
		t.Fatal(err)
	}
}
