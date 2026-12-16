package procurement_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"grad/internal/framework"
	"grad/internal/procurement"
	"grad/internal/protocol"
)

type unavailableMaterial struct {
	framework.WalletStore
	key string
}

func (w unavailableMaterial) PutMaterial(ctx context.Context, key string, raw json.RawMessage) error {
	if w.key == key {
		return errors.New("wallet offline")
	}
	return w.WalletStore.PutMaterial(ctx, key, raw)
}

func (w unavailableMaterial) Material(ctx context.Context, key string) (json.RawMessage, error) {
	if w.key == key {
		return nil, errors.New("wallet offline")
	}
	return w.WalletStore.Material(ctx, key)
}

func TestBootstrapMarkerFailureIsNotFirstUse(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	root := bootstrapNetwork(t, &now).nodes["T"]
	const key = "bootstrap/complete"
	wallet := root.Local.Wallet
	root.Local.Wallet = unavailableMaterial{wallet, key}
	if _, err := root.Bootstrapped(ctx); err == nil || root.Ready(ctx) {
		t.Fatal("failed marker read treated as first use or ready")
	}
	root.Local.Wallet = wallet
	if ready, err := root.Bootstrapped(ctx); !ready || err != nil {
		t.Fatalf("marker lost: %v", err)
	}
	for _, broken := range []string{"tru", "null"} {
		if err := wallet.PutMaterial(ctx, key, []byte(broken)); err != nil {
			t.Fatal(err)
		}
		if _, err := root.Bootstrapped(ctx); protocol.CodeOf(err) != protocol.InvalidSchema {
			t.Fatalf("malformed marker %q: %v", broken, err)
		}
	}
}

func checkIssuerProgress(t *testing.T, a *procurement.Scene, want string) {
	t.Helper()
	resp, err := a.Peers.Client.Get(a.Peers.Base["A"] + "/health")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body map[string]string
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&body) != nil || body["reissueRequired"] != want {
		t.Fatalf("health %d, %+v, expected %q", resp.StatusCode, body, want)
	}
}

func TestCredentialPublicationRecovery(t *testing.T) {
	for _, tc := range []struct{ rotate, actor, suffix string }{
		{"A1", "A1", "-2"},
		{"A1", "IA", "-2"},
		{"IA", "IA", "-1-issuer-2"},
	} {
		for _, receiver := range []string{"A", "B", "C"} {
			t.Run(tc.rotate+"/"+tc.actor+"/"+receiver, func(t *testing.T) {
				actor := tc.actor
				ctx := t.Context()
				now := time.Unix(10000, 0)
				net := bootstrapNetwork(t, &now)
				a, recipient, c, root := net.nodes["A"], net.nodes[receiver], net.nodes["C"], net.nodes["T"]
				if err := a.ReissueIdentity(ctx, "IA"); err != nil {
					t.Fatal(err)
				}
				if err := a.Rotate(ctx, tc.rotate); err != nil {
					t.Fatal(err)
				}
				holder, err := a.WalletView(ctx, "A1")
				if err != nil {
					t.Fatal(err)
				}
				id := holder.DID + tc.suffix
				wallet := recipient.Local.Wallet
				recipient.Local.Wallet = unavailableMaterial{wallet, "presentation/" + id}
				err = a.ReissueIdentity(ctx, actor)
				recipient.Local.Wallet = wallet
				anchor := net.ledger.state["credential/"+id]
				if err == nil || len(anchor) == 0 {
					t.Fatalf("expected interruption after registration: %v", err)
				}
				if actor == "IA" {
					checkIssuerProgress(t, a, "IA")
				} else if a.Ready(ctx) {
					t.Fatal("registered but undelivered credential reported ready")
				}
				create := func() error {
					_, err := c.CreatePath(ctx, "delivery", protocol.ResourcePreauth, 100000, 3, "B1")
					return err
				}
				if err := create(); err == nil || net.ledger.state["grant/delivery-G0"] != nil {
					t.Fatalf("grant used undelivered credential: %v", err)
				}
				if err := root.RefreshCredentials(ctx); err != nil {
					t.Fatal(err)
				}
				if err := create(); err != nil {
					t.Fatal(err)
				}
				if _, err := c.Quote(ctx, "B1", "delivery", "P1", 1); err != nil {
					t.Fatal(err)
				}
				if actor == "IA" {
					checkIssuerProgress(t, a, "IA")
					if err := a.ReissueIdentity(ctx, actor); err != nil {
						t.Fatal(err)
					}
				}
				checkIssuerProgress(t, a, "")
				if !bytes.Equal(anchor, net.ledger.state["credential/"+id]) {
					t.Fatal("replaced committed credential")
				}
			})
		}
	}
}

func TestInactiveHoldersDoNotBlockRenewal(t *testing.T) {
	for _, state := range []string{protocol.Suspended, protocol.Revoked, "credential"} {
		t.Run(state, func(t *testing.T) {
			ctx := t.Context()
			now := time.Unix(10000, 0)
			net := bootstrapNetwork(t, &now)
			a, c, root := net.nodes["A"], net.nodes["C"], net.nodes["T"]
			holder, err := a.WalletView(ctx, "A0")
			if err != nil {
				t.Fatal(err)
			}
			status := func(value string, revision uint64) error {
				_, err := net.ledger.Submit(ctx, a.Managers["IA"], "SetIdentityStatus", protocol.StatusInput{Mutation: protocol.Mutation{ID: holder.DID, ExpectedRevision: revision}, Status: value})
				return err
			}
			if state == "credential" {
				_, err = net.ledger.Submit(ctx, a.Managers["IA"], "RevokeCredential", protocol.Mutation{ID: holder.DID + "-1", ExpectedRevision: 1})
			} else {
				err = status(state, 1)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := a.ReissueIdentity(ctx, "IA"); err != nil {
				t.Fatal(err)
			}
			now = now.Add(25 * time.Hour)
			net.ledger.now = now
			if err := root.RefreshCredentials(ctx); err != nil || !a.Ready(ctx) {
				t.Fatalf("maintenance: %v", err)
			}
			if _, err := c.CreatePath(ctx, "other", protocol.ResourcePreauth, 100000, 3, "B1"); err != nil {
				t.Fatal(err)
			}
			if state == protocol.Suspended {
				if err := status(protocol.Active, 2); err != nil {
					t.Fatal(err)
				}
				if a.Ready(ctx) {
					t.Fatal("resumed holder skipped")
				}
				if err := root.RefreshCredentials(ctx); err != nil || !a.Ready(ctx) {
					t.Fatalf("resumed maintenance: %v", err)
				}
			}
		})
	}
}

// Complete a later publication just before the earlier attempt writes its pointer.
type delayedPointer struct {
	framework.WalletStore
	intercept func()
}

func (w *delayedPointer) ReplaceMaterial(ctx context.Context, id string, prior, next json.RawMessage) error {
	if w.intercept != nil && (strings.HasPrefix(id, "current-credential/") || strings.HasPrefix(id, "reissued/") && string(next) == `""`) {
		run := w.intercept
		w.intercept = nil
		run()
	}
	return w.WalletStore.ReplaceMaterial(ctx, id, prior, next)
}

func TestLateCredentialPointerCannotUndoRenewal(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	b := net.nodes["B"]
	if err := b.Rotate(ctx, "B1"); err != nil {
		t.Fatal(err)
	}
	issue := func() error {
		return b.IssueIdentity(ctx, "B1", protocol.Window{NotBefore: now.Unix(), Expires: now.Unix() + 3})
	}
	if err := issue(); err != nil {
		t.Fatal(err)
	}
	advance := func() { now = now.Add(4 * time.Second); net.ledger.now = now }
	advance()
	delayed := &delayedPointer{WalletStore: b.Local.Wallet}
	b.Local.Wallet = delayed
	delayed.intercept = func() {
		advance()
		if err := b.ReissueIdentity(ctx, "B1"); err != nil {
			t.Fatal(err)
		}
	}
	if err := issue(); protocol.CodeOf(err) != protocol.StateConflict || delayed.intercept != nil || !b.Ready(ctx) {
		t.Fatalf("late publication: %v", err)
	}
	if _, err := b.CreatePath(ctx, "renewed", protocol.ResourcePreauth, 100000, 1, "B1"); err != nil {
		t.Fatal(err)
	}
}

func TestLateIssuerCompletionCannotClearNewBatch(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	a := net.nodes["A"]
	delayed := &delayedPointer{WalletStore: a.Local.Wallet}
	a.Local.Wallet = delayed
	delayed.intercept = func() {
		if err := a.Rotate(ctx, "A1"); err != nil {
			t.Fatal(err)
		}
		a.Ledger = interruptedIssuance{Ledger: net.ledger, method: "RegisterCredential"}
		if err := a.ReissueIdentity(ctx, "IA"); protocol.CodeOf(err) != protocol.StateUnavailable {
			t.Fatalf("expected newer interruption: %v", err)
		}
		a.Ledger = net.ledger
	}
	if err := a.ReissueIdentity(ctx, "IA"); protocol.CodeOf(err) != protocol.StateConflict || delayed.intercept != nil {
		t.Fatalf("late acknowledgement: %v", err)
	}
	checkIssuerProgress(t, a, "IA")
	if err := a.ReissueIdentity(ctx, "IA"); err != nil {
		t.Fatal(err)
	}
	checkIssuerProgress(t, a, "")
}

func TestNewTaskStraddlesCredentialExpiry(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	c := net.nodes["C"]
	now = now.Add(24 * time.Hour)
	net.ledger.now = now
	create := func() error {
		_, err := c.CreatePath(ctx, "renew", protocol.ResourcePreauth, 100000, 3, "B1")
		return err
	}
	if err := create(); protocol.CodeOf(err) != protocol.GrantExpired {
		t.Fatalf("expiry at boundary: %v", err)
	}
	if _, err := c.Local.Wallet.Material(ctx, "issued/renew-G0"); protocol.CodeOf(err) != protocol.PathInvalid {
		t.Fatal("saved a draft bound to expired material")
	}
	if err := net.nodes["T"].RefreshCredentials(ctx); err != nil {
		t.Fatal(err)
	}
	if err := create(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Quote(ctx, "B1", "renew", "P1", 1); err != nil {
		t.Fatal(err)
	}
}

type unavailableGrant struct {
	procurement.Ledger
	key string
}

func (l unavailableGrant) Read(ctx context.Context, key string) ([]byte, error) {
	if l.key == key {
		return nil, protocol.Reject(protocol.StateUnavailable, key)
	}
	return l.Ledger.Read(ctx, key)
}

func TestRenewUncommittedGrantOnlyAfterConfirmingAbsence(t *testing.T) {
	for _, method := range []string{"RegisterGrant", "ReplaceGrant"} {
		t.Run(method, func(t *testing.T) {
			ctx := t.Context()
			now := time.Unix(10000, 0)
			net := bootstrapWithRoster(t, &now, procurement.TwoBuyers)
			a, b := net.nodes["A"], net.nodes["B"]
			if err := b.Rotate(ctx, "B2"); err != nil {
				t.Fatal(err)
			}
			if err := b.IssueIdentity(ctx, "B2", protocol.Window{NotBefore: now.Unix(), Expires: now.Unix() + 3}); err != nil {
				t.Fatal(err)
			}
			issue := func() (string, error) {
				if method == "RegisterGrant" {
					return a.Delegate(ctx, "A1", procurement.ResourceTask, "B2", 100000, "retry")
				}
				return a.Replace(ctx, "A1", procurement.ResourceTask, "B1", "B2", 100000, "retry")
			}
			var draft any
			a.Ledger = interruptedIssuance{Ledger: net.ledger, method: method, pending: &draft}
			if _, err := issue(); protocol.CodeOf(err) != protocol.StateUnavailable {
				t.Fatalf("interruption: %v", err)
			}
			a.Ledger = net.ledger
			if r, ok := draft.(protocol.ReplaceGrantInput); ok {
				draft = r.Replacement
			}
			before := draft.(protocol.GrantInput)
			id := before.Claims.ID
			now = now.Add(4 * time.Second)
			net.ledger.now = now
			if err := net.nodes["T"].RefreshCredentials(ctx); err != nil {
				t.Fatal(err)
			}
			a.Ledger = unavailableGrant{net.ledger, "grant/" + id}
			if _, err := issue(); protocol.CodeOf(err) != protocol.StateUnavailable {
				t.Fatalf("uncertain commit: %v", err)
			}
			checkDraft := func(key string) {
				t.Helper()
				raw, err := a.Local.Wallet.Material(ctx, key)
				var got protocol.GrantInput
				if err != nil || protocol.Decode(raw, &got) != nil || before.Token != got.Token {
					t.Fatalf("missing original draft at %q: %v", key, err)
				}
			}
			checkDraft("issued/" + id)
			a.Ledger = net.ledger
			if got, err := issue(); got != id || err != nil {
				t.Fatalf("retry: %s %v", got, err)
			}
			checkDraft("issued/" + id + "/draft/" + protocol.DigestBytes([]byte(before.Token)))
			if _, _, err := b.BuyerAssignment(ctx, "B2", procurement.ResourceTask); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestReplacementTerminalStatesOverrideSuspension(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapWithRoster(t, &now, procurement.TwoBuyers)
	a := net.nodes["A"]
	replace := func() (string, error) {
		return a.Replace(ctx, "A1", procurement.ResourceTask, "B1", "B2", 100000, "retry")
	}
	restore := interruptRoute(t, a.Peers.Client, "/materials/path")
	id, err := replace()
	restore()
	if id == "" || protocol.CodeOf(err) != protocol.DeliveryPending {
		t.Fatalf("interruption: %q %v", id, err)
	}
	check := func(at int64, code, reason string) {
		t.Helper()
		now = time.Unix(at, 0)
		net.ledger.now = now
		got, err := replace()
		var refusal *protocol.Error
		if got != id || !errors.As(err, &refusal) || refusal.Code != code || refusal.Reason != reason || refusal.Object != id {
			t.Fatalf("at %d: %q %v", at, got, err)
		}
	}
	var grant protocol.Grant
	if err := protocol.Decode(net.ledger.state["grant/"+id], &grant); err != nil {
		t.Fatal(err)
	}
	check(grant.NotBefore-1, protocol.DeliveryPending, protocol.GrantExpired)
	now = time.Unix(grant.NotBefore, 0)
	net.ledger.now = now
	if err := a.GrantStatus(ctx, id, protocol.Suspended); err != nil {
		t.Fatal(err)
	}
	check(grant.Expires-1, protocol.DeliveryPending, protocol.AncestorInactive)
	check(grant.Expires, protocol.StateConflict, protocol.GrantExpired)
	if _, err := net.ledger.Submit(ctx, a.Managers["IA"], "CancelTask", protocol.Mutation{ID: procurement.ResourceTask, ExpectedRevision: 1}); err != nil {
		t.Fatal(err)
	}
	check(grant.Expires, protocol.StateConflict, protocol.TaskCancelled)
}

// Rotate after the renewal scan, immediately before the signer reads the
// selected key. No concurrent access to the test ledger is needed.
type rotateBeforeSigning struct {
	framework.WalletStore
	key    string
	rotate func() error
}

func (w *rotateBeforeSigning) Material(ctx context.Context, key string) (json.RawMessage, error) {
	if key == w.key && w.rotate != nil {
		rotate := w.rotate
		w.rotate = nil
		if err := rotate(); err != nil {
			return nil, err
		}
	}
	return w.WalletStore.Material(ctx, key)
}

func TestRenewalDoesNotAdoptRotatedKeys(t *testing.T) {
	for _, actor := range []string{"IA", "A1"} {
		t.Run(actor, func(t *testing.T) {
			ctx := t.Context()
			now := time.Unix(10000, 0)
			net := bootstrapNetwork(t, &now)
			a, root := net.nodes["A"], net.nodes["T"]
			view, err := a.WalletView(ctx, "A1")
			if err != nil {
				t.Fatal(err)
			}
			signer, key := a, "actor/A1"
			if actor == "IA" {
				signer, key = root, "actor/T"
			}
			hook := &rotateBeforeSigning{signer.Local.Wallet, key, func() error { return a.Rotate(ctx, actor) }}
			signer.Local.Wallet = hook
			now = now.Add(25 * time.Hour)
			net.ledger.now = now
			err = root.RefreshCredentials(ctx)
			if hook.rotate != nil {
				t.Fatal("rotation not exercised")
			}
			if actor == "IA" {
				var domain protocol.Domain
				if err := protocol.Decode(net.ledger.state["domain/A"], &domain); err != nil {
					t.Fatal(err)
				}
				if domain.Certification != "domain-A" {
					t.Fatalf("renewal certified a different key: %s", domain.Certification)
				}
				checkIssuerProgress(t, a, actor)
			} else if net.ledger.state["credential/"+view.DID+"-2"] != nil {
				t.Fatal("renewal issued the initial credential for a newly rotated holder")
			}
			if protocol.CodeOf(err) != protocol.StateConflict {
				t.Fatalf("key change: %v", err)
			}
			if err := a.ReissueIdentity(ctx, actor); err != nil {
				t.Fatal(err)
			}
			if !a.Ready(ctx) {
				t.Fatal("explicit reissue did not finish")
			}
		})
	}
}

func TestSuspensionCannotExtendPinnedCredential(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapWithRoster(t, &now, procurement.TwoBuyers)
	a, b := net.nodes["A"], net.nodes["B"]
	if err := b.Rotate(ctx, "B2"); err != nil {
		t.Fatal(err)
	}
	if err := b.IssueIdentity(ctx, "B2", protocol.Window{NotBefore: now.Unix(), Expires: now.Unix() + 3}); err != nil {
		t.Fatal(err)
	}
	replace := func() (string, error) {
		return a.Replace(ctx, "A1", procurement.ResourceTask, "B1", "B2", 100000, "short-binding")
	}
	restore := interruptRoute(t, a.Peers.Client, "/materials/path")
	id, err := replace()
	restore()
	if id == "" || protocol.CodeOf(err) != protocol.DeliveryPending {
		t.Fatal(id, err)
	}
	if err := a.GrantStatus(ctx, id, protocol.Suspended); err != nil {
		t.Fatal(err)
	}
	now = now.Add(3 * time.Second)
	net.ledger.now = now
	if err := net.nodes["T"].RefreshCredentials(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := replace()
	var refusal *protocol.Error
	if got != id || !errors.As(err, &refusal) || refusal.Code != protocol.StateConflict || refusal.Reason != protocol.GrantExpired {
		t.Fatalf("expired binding hidden by suspension: %q %v", got, err)
	}
}

type simultaneousCredentialReads struct {
	procurement.Ledger
	waiting atomic.Int32
	want    int32
	release chan struct{}
}

func (l *simultaneousCredentialReads) Read(ctx context.Context, key string) ([]byte, error) {
	if strings.HasPrefix(key, "credential/") {
		if l.waiting.Add(1) == l.want {
			close(l.release)
		}
		select {
		case <-l.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return l.Ledger.Read(ctx, key)
}

func TestReadinessChecksEachRosterInParallel(t *testing.T) {
	for _, roster := range []procurement.Roster{procurement.SingleBuyer, procurement.TwoBuyers} {
		now := time.Unix(10000, 0)
		b := bootstrapWithRoster(t, &now, roster).nodes["B"]
		reads := &simultaneousCredentialReads{Ledger: b.Ledger, want: int32(roster) + 1, release: make(chan struct{})}
		b.Ledger = reads
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		ready := b.Ready(ctx)
		cancel()
		if !ready || reads.waiting.Load() != reads.want {
			t.Fatalf("%d buyers, concurrent credential reads %d, ready %v", roster, reads.waiting.Load(), ready)
		}
	}
}

func TestCorruptReissueProgressIsNotCompletion(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	a := net.nodes["A"]
	view, err := a.WalletView(ctx, "IA")
	if err != nil {
		t.Fatal(err)
	}
	var issuer protocol.Identity
	if err := protocol.Decode(net.ledger.state["identity/"+view.DID], &issuer); err != nil {
		t.Fatal(err)
	}
	key := "reissued/" + issuer.KeyID
	for _, raw := range []string{"null", "true", `"bad-batch"`} {
		if err := a.Local.Wallet.PutMaterial(ctx, key, []byte(raw)); err != nil {
			t.Fatal(err)
		}
		if a.Ready(ctx) {
			t.Errorf("invalid reissue progress %s counted as ready", raw)
		}
		if err := a.ReissueIdentity(ctx, "IA"); protocol.CodeOf(err) != protocol.InvalidSchema {
			t.Errorf("unexpected reissue result for %s: %v", raw, err)
		}
		got, err := a.Local.Wallet.Material(ctx, key)
		if err != nil || string(got) != raw {
			t.Errorf("replaced invalid progress %s: %s, %v", raw, got, err)
		}
	}
}
