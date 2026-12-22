package procurement_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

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
func TestNodeDeliveryIsolation(t *testing.T) {
	ctx := t.Context()
	input := protocol.GrantInput{Claims: protocol.GrantClaims{ID: "grant-1"}, Token: "committed-token"}
	ledger := grantRegistry{grant: protocol.Grant{GrantClaims: input.Claims, Digest: protocol.DigestBytes([]byte(input.Token))}}
	nodes := map[string]*framework.Node{}
	wallets := map[string]*store.DB{}
	for _, id := range []string{"A", "B"} {
		db, err := store.OpenWallet(":memory:")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		wallets[id] = db
		nodes[id] = &framework.Node{Domain: id, Wallet: db, Registry: ledger}
	}
	if err := nodes["B"].ReceiveGrant(ctx, input); err != nil {
		t.Fatal(err)
	}
	input.Token = "different-token"
	if err := nodes["B"].ReceiveGrant(ctx, input); protocol.CodeOf(err) != protocol.PathInvalid {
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

type grantStatusLedger struct {
	procurement.Ledger
	reads, writes int
	beforeRevoke  bool
}

func (l *grantStatusLedger) Read(ctx context.Context, key string) ([]byte, error) {
	if strings.HasPrefix(key, "grant/") {
		l.reads++
	}
	return l.Ledger.Read(ctx, key)
}

func (l *grantStatusLedger) Submit(ctx context.Context, caller protocol.Management, method string, input any) ([]byte, error) {
	l.writes++
	// A competing transaction commits between the issuer's read and its revocation.
	if l.beforeRevoke && method == "RevokeGrant" {
		if _, err := l.Ledger.Submit(ctx, caller, "SuspendGrant", input); err != nil {
			return nil, err
		}
	}
	return l.Ledger.Submit(ctx, caller, method, input)
}

func TestGrantStatusChecksIssuerOnceAndPreservesNewerRevision(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	net.addResourceTask(t)
	c, a := net.nodes["C"], net.nodes["A"]
	router := &grantStatusLedger{Ledger: net.ledger}
	issuer := &grantStatusLedger{Ledger: net.ledger}
	c.Ledger, a.Ledger = router, issuer
	const id = resourceTask + "-G1"
	if err := net.client.GrantStatus(ctx, id, protocol.Suspended); err != nil {
		t.Fatal(err)
	}
	if router.reads != 1 || router.writes != 0 || issuer.reads != 1 || issuer.writes != 1 {
		t.Fatalf("remote issuer: C=%+v A=%+v", router, issuer)
	}
	if err := net.client.GrantStatus(ctx, id, protocol.Active); err != nil {
		t.Fatal(err)
	}
	issuer.beforeRevoke = true
	if err := net.client.GrantStatus(ctx, id, protocol.Revoked); protocol.CodeOf(err) != protocol.StateConflict {
		t.Fatalf("stale revision: %v", err)
	}
	grant, err := protocol.ReadRecord[protocol.Grant](net.ledger.GetState, "grant/"+id)
	if err != nil || grant.Status != protocol.Suspended || grant.Revision != 4 || issuer.reads != 3 || issuer.writes != 3 {
		t.Fatalf("competing update lost: %+v, %v, issuer=%+v", grant, err, issuer)
	}

	if err := net.client.GrantStatus(ctx, resourceTask+"-G0", protocol.Revoked); err != nil {
		t.Fatal(err)
	}
	if router.reads != 4 || router.writes != 1 || issuer.reads != 3 {
		t.Fatalf("root issuer: C=%+v A=%+v", router, issuer)
	}
}

type laggingPeer struct {
	procurement.Ledger
	hidden map[string]bool
}

func (p laggingPeer) Read(ctx context.Context, key string) ([]byte, error) {
	raw, err := p.Ledger.Read(ctx, key)
	if err == nil && p.hidden[key] {
		delete(p.hidden, key)
		return nil, protocol.Reject(protocol.PathInvalid, key)
	}
	return raw, err
}

func TestDeliveryWaitsOnlyForCommittedAnchors(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	c := net.nodes["C"]
	peer := laggingPeer{net.ledger, map[string]bool{"task/delayed": true, "grant/delayed-G0": true}}
	c.Ledger, c.Local.Registry = peer, peer
	if _, err := net.client.CreatePath(ctx, "delayed", protocol.ResourcePreauth, 100000, 3, "B1"); err != nil || len(peer.hidden) != 0 {
		t.Fatalf("missing anchors %v: %v", peer.hidden, err)
	}
	if _, err := net.client.Quote(ctx, "B1", "delayed", "P1", 1); err != nil {
		t.Fatal(err)
	}
}

type lostGrantReply struct {
	procurement.Ledger
	failure     error
	submissions int
}

func (l *lostGrantReply) Submit(ctx context.Context, caller protocol.Management, method string, input any) ([]byte, error) {
	l.submissions++
	if _, err := l.Ledger.Submit(ctx, caller, method, input); err != nil {
		return nil, err
	}
	return nil, l.failure
}

func TestUnknownSubmissionIsNotReplayedOrDelivered(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	lost := &lostGrantReply{Ledger: net.ledger, failure: errors.New("missing commit reply")}
	net.nodes["C"].Ledger = lost
	id, err := net.client.CreatePath(ctx, resourceTask, protocol.ResourcePreauth, 100000, 3, "B1")
	if !errors.Is(err, lost.failure) || id != "" || lost.submissions != 1 {
		t.Fatalf("reply %q after %d submissions: %v", id, lost.submissions, err)
	}
	key := "grant/" + resourceTask + "-G0"
	if _, err := net.ledger.Read(ctx, key); err != nil {
		t.Fatal(err)
	}
	if _, err := net.nodes["B"].Local.Wallet.Material(ctx, key); protocol.CodeOf(err) != protocol.PathInvalid {
		t.Fatalf("unconfirmed grant delivered: %v", err)
	}
}

func TestPathDepthAndTaskConflicts(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	c := net.client
	if _, err := c.CreatePath(ctx, "invalid", protocol.DomainAuthority, 100000, 1, "B1"); protocol.CodeOf(err) != protocol.InvalidSchema {
		t.Fatalf("one-hop authority: %v", err)
	}
	for _, depth := range []int{1, 2, 3, 4, 8} {
		task := fmt.Sprintf("depth-%d", depth)
		id, err := c.CreatePath(ctx, task, protocol.ResourcePreauth, 100000, depth, "B1")
		if err != nil {
			t.Fatal(err)
		}
		for _, repeat := range []int{depth, 1} {
			if _, err := c.CreatePath(ctx, task, protocol.ResourcePreauth, 100000, repeat, "B1"); protocol.CodeOf(err) != protocol.StateConflict {
				t.Fatalf("reused %s: %v", task, err)
			}
		}
		proof, err := c.Evidence(ctx, "B1", protocol.AccessRequest{TaskID: task, Action: procurement.QuoteRead, Attributes: protocol.Attributes{"productId": "P1", "quantity": 1}}, nil)
		if err != nil || proof.LeafID != id || len(proof.Grants) != depth {
			t.Fatalf("depth %d: %d grants, %v", depth, len(proof.Grants), err)
		}
		if depth == 1 && (proof.Task.PrincipalDomain != "B" || !strings.HasSuffix(proof.Task.Delegate, ":subjects:B1")) {
			t.Fatalf("wrong direct path: %+v", proof.Task)
		}
		if _, err := c.Access.Execute(ctx, proof); err != nil {
			t.Fatalf("depth %d: %v", depth, err)
		}
	}
}

func TestDelegationRequiresRoleAndNarrowerRights(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapWithRoster(t, &now, procurement.TwoBuyers)
	net.addResourceTask(t)
	c := net.client
	miswired := procurement.NewClient(map[string]*procurement.Domain{"C": net.nodes["C"], "A": net.nodes["B"]}, c.Access)
	if _, err := miswired.Delegate(ctx, "B1", resourceTask, "B2", 80000, "wrong-node"); protocol.CodeOf(err) != protocol.StateConflict {
		t.Fatalf("missing A must not count as A refusing the caller: %v", err)
	}
	if id, err := c.Delegate(ctx, "B1", resourceTask, "B2", 80000, "wrong-role"); id != "" || protocol.CodeOf(err) != protocol.Unauthorized {
		t.Fatalf("unauthorized issuance: %s, %v", id, err)
	}
	if id, err := c.Delegate(ctx, "A1", resourceTask, "B2", 110000, "over-limit"); id != "" || protocol.CodeOf(err) != protocol.DelegationExpansion {
		t.Fatalf("expanded issuance: %s, %v", id, err)
	}
	if grants, err := c.GrantTree(ctx, resourceTask); err != nil || len(grants) != 3 {
		t.Fatalf("refusal changed grants: %d, %v", len(grants), err)
	}
	if _, err := c.Delegate(ctx, "A1", resourceTask, "B2", 80000, "allowed"); err != nil {
		t.Fatal(err)
	}
	if _, limit, err := net.nodes["B"].BuyerAssignment(ctx, "B2", resourceTask); err != nil || limit != 80000 {
		t.Fatalf("limit %d: %v", limit, err)
	}
	delete(net.ledger.state, "grant/"+resourceTask+"-G0")
	if _, err := c.GrantTree(ctx, resourceTask); err == nil {
		t.Fatal("a missing committed grant was omitted")
	}
}

func TestRiskShortensReplacementWithoutExtendingItOnRecovery(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapWithRoster(t, &now, procurement.TwoBuyers)
	net.addResourceTask(t)
	c := net.client
	if err := c.SetTaskRisk(ctx, resourceTask, procurement.Elevated); err != nil {
		t.Fatal(err)
	}
	short, err := c.Replace(ctx, "A1", resourceTask, "B1", "B2", 90000, "risk")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SetTaskRisk(ctx, resourceTask, procurement.Normal); err != nil {
		t.Fatal(err)
	}
	deadline := now.Add(procurement.RestrictedGrantLifetime)
	now = deadline.Add(-time.Second)
	if out, err := c.Quote(ctx, "B2", resourceTask, "P1", 1); err != nil || out.GrantID != short {
		t.Fatalf("short grant before deadline: %v", err)
	}
	if _, err := c.Replace(ctx, "A1", resourceTask, "B2", "B1", 100000, "expanded"); protocol.CodeOf(err) != protocol.DelegationExpansion {
		t.Fatalf("reassignment restored original amount: %v", err)
	}
	now = deadline
	out, err := c.Quote(ctx, "B2", resourceTask, "P1", 1)
	if protocol.CodeOf(err) != protocol.GrantExpired || out.FailedObject != short || !out.HasDecision() || out.Quote != nil {
		t.Fatalf("expected gateway expiry at the exact second: %+v, %v", out, err)
	}
	if _, err := c.ActiveGrant(ctx, resourceTask+"-G0", now.Unix()); err != nil {
		t.Fatalf("parent must still be valid: %v", err)
	}
}

func TestAtomicReplacementAndOldBuyerRefusal(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapWithRoster(t, &now, procurement.TwoBuyers)
	net.addResourceTask(t)
	c := net.client
	net.ledger.eventErr = errors.New("event unavailable")
	if id, err := c.Replace(ctx, "A1", resourceTask, "B1", "B2", 90000, "failed"); id != "" || protocol.CodeOf(err) != protocol.StateUnavailable {
		t.Fatalf("failed commit: %s, %v", id, err)
	}
	net.ledger.eventErr = nil
	if _, err := c.Quote(ctx, "B1", resourceTask, "P1", 1); err != nil {
		t.Fatalf("failed replacement revoked original: %v", err)
	}
	if _, err := c.Quote(ctx, "B2", resourceTask, "P1", 1); protocol.CodeOf(err) != protocol.PathInvalid {
		t.Fatalf("buyer got uncommitted path: %v", err)
	}
	id, err := c.Replace(ctx, "A1", resourceTask, "B1", "B2", 90000, "move")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Quote(ctx, "B1", resourceTask, "P1", 1); protocol.CodeOf(err) != protocol.AncestorInactive {
		t.Fatalf("old buyer: %v", err)
	}
	if quote, err := c.Quote(ctx, "B2", resourceTask, "P1", 1); err != nil || quote.GrantID != id {
		t.Fatalf("new buyer got %s: %v", quote.GrantID, err)
	}
}

// The recipient observes a valid grant delivery but an inconsistent snapshot.
type mismatchedSnapshot struct{ procurement.Ledger }

func (l mismatchedSnapshot) Snapshot(ctx context.Context, leaf string, at int64) (protocol.VerifiedChainSnapshot, error) {
	view, err := l.Ledger.Snapshot(ctx, leaf, at)
	if err == nil {
		view.Grants[0].Digest = protocol.DigestBytes([]byte("different-token"))
	}
	return view, err
}

func TestRejectedWalletDeliveryLeavesNoPartialPath(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	net.nodes["B"].Ledger = mismatchedSnapshot{net.ledger}
	id, err := net.client.CreatePath(ctx, resourceTask, protocol.ResourcePreauth, 100000, 3, "B1")
	if id == "" || protocol.CodeOf(err) != protocol.PathInvalid {
		t.Fatalf("unexpected delivery result: %s, %v", id, err)
	}
	if _, err := net.ledger.Read(ctx, "grant/"+id); err != nil {
		t.Fatalf("missing committed grant %s: %v", id, err)
	}
	if _, err := net.nodes["B"].Local.Wallet.Material(ctx, "path/B1/"+resourceTask); protocol.CodeOf(err) != protocol.PathInvalid {
		t.Fatalf("incomplete path installed: %v", err)
	}
	if _, err := net.client.CreatePath(ctx, resourceTask, protocol.ResourcePreauth, 100000, 3, "B1"); protocol.CodeOf(err) != protocol.StateConflict {
		t.Fatalf("unexpected resume: %v", err)
	}
}
