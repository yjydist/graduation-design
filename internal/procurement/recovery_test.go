package procurement_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"grad/internal/framework"
	"grad/internal/procurement"
	"grad/internal/protocol"
)

// Interrupt a single delivery route without changing the ledger or other wallet calls.
func interruptRoute(t *testing.T, client *http.Client, path string) func() {
	prior := client.Transport
	client.Transport = testRoundTripper(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == path {
			return nil, errors.New("wallet offline")
		}
		return prior.RoundTrip(req)
	})
	restore := func() { client.Transport = prior }
	t.Cleanup(restore)
	return restore
}

// A competing attempt committed the same signed grant. This caller saw an
// MVCC conflict, then lost contact with the peer while checking the outcome.
type replacementRace struct {
	procurement.Ledger
	committed string
}

func (l *replacementRace) Submit(ctx context.Context, caller protocol.Management, method string, input any) ([]byte, error) {
	raw, err := l.Ledger.Submit(ctx, caller, method, input)
	if err == nil && method == "ReplaceGrant" {
		l.committed = input.(protocol.ReplaceGrantInput).Replacement.Claims.ID
		return nil, protocol.Reject(protocol.StateConflict, "")
	}
	return raw, err
}

func (l *replacementRace) Read(ctx context.Context, key string) ([]byte, error) {
	if key == "grant/"+l.committed {
		return nil, errors.New("peer unavailable")
	}
	return l.Ledger.Read(ctx, key)
}

func TestReplacementConflictWithUnknownCommit(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapWithRoster(t, &now, procurement.TwoBuyers)
	a, c := net.nodes["A"], net.nodes["C"]
	replace := func() (string, error) {
		return c.Replace(ctx, "A1", procurement.ResourceTask, "B1", "B2", 100000, "move")
	}
	race := &replacementRace{Ledger: net.ledger}
	a.Ledger = race
	id, err := replace()
	var pending *protocol.Error
	if id != "" || !errors.As(err, &pending) || pending.Code != protocol.StateUnavailable || pending.Object != "move" {
		t.Fatalf("unconfirmed replacement: %q %v", id, err)
	}
	a.Ledger = net.ledger
	if id, err := replace(); err != nil || id == "" || id != race.committed {
		t.Fatalf("retry: %q %v", id, err)
	}
	if quote, err := c.Quote(ctx, "B2", procurement.ResourceTask, "P1", 1); err != nil || quote.GrantID != race.committed {
		t.Fatalf("delivery: %q %v", quote.GrantID, err)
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

func TestMaterialDeliveryWaitsForCommittedAnchors(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	b, c := net.nodes["B"], net.nodes["C"]
	peer := laggingPeer{net.ledger, map[string]bool{
		"task/delayed": true, "grant/delayed-G0": true, "certification/delayed-A": true,
	}}
	b.Ledger, b.Local.Registry = peer, peer
	if _, err := c.CreatePath(ctx, "delayed", protocol.ResourcePreauth, 100000, 3, "B1"); err != nil {
		t.Fatal(err)
	}
	window := protocol.Window{NotBefore: now.Unix() - 1, Expires: now.Unix() + 3600}
	if err := net.nodes["T"].Certify(ctx, "A", "delayed-A", window, []string{"domain", "role"}); err != nil {
		t.Fatal(err)
	}
	if len(peer.hidden) != 0 {
		t.Fatalf("untested anchors: %v", peer.hidden)
	}
	if _, err := c.Quote(ctx, "B1", "delayed", "P1", 1); err != nil {
		t.Fatal(err)
	}
}

func TestBootstrapResumesWithExpiredCredentialOnLiveTask(t *testing.T) {
	for _, base := range []string{procurement.ResourceTask, procurement.AuthorityTask} {
		for _, hop := range []string{"G0", "G1", "G2", "complete"} {
			t.Run(base+"/"+hop, func(t *testing.T) {
				ctx := t.Context()
				now := time.Unix(10000, 0)
				net := bootstrapNetwork(t, &now)
				root := net.nodes["T"]
				if err := root.Local.Wallet.PutMaterial(ctx, "bootstrap/complete", []byte("false")); err != nil {
					t.Fatal(err)
				}
				nextID := func(id string) string {
					t.Helper()
					var task protocol.Task
					if err := protocol.Decode(net.ledger.state["task/"+id], &task); err != nil {
						t.Fatal(err)
					}
					return fmt.Sprintf("%s-renew-%d", base, task.Expires)
				}
				// The new task outlives its credentials by five hours.
				now = now.Add(23 * time.Hour)
				net.ledger.now = now
				prior := nextID(base)
				last := prior + "-" + hop
				route := "/materials/grants/" + last
				if hop == "complete" {
					last, route = prior+"-G2", "/bootstrap/complete"
				}
				restore := interruptRoute(t, root.Peers.Client, route)
				if err := root.BootstrapNodes(ctx); protocol.CodeOf(err) != protocol.StateUnavailable {
					t.Fatalf("expected interruption: %v", err)
				}
				restore()
				now = now.Add(2 * time.Hour)
				net.ledger.now = now
				if err := root.BootstrapNodes(ctx); err != nil {
					t.Fatal(err)
				}
				if ready, err := root.Bootstrapped(ctx); !ready || err != nil {
					t.Fatalf("bootstrap after renewal: %v", err)
				}
				if _, err := net.ledger.Snapshot(ctx, last, now.Unix()); protocol.CodeOf(err) != protocol.GrantExpired {
					t.Fatalf("prior path %s: %v", last, err)
				}
				if _, err := net.nodes["C"].Quote(ctx, "B1", nextID(prior), "P1", 1); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestBootstrapRejectsBrokenParentOnLiveTask(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	root := net.nodes["T"]
	if err := root.Local.Wallet.PutMaterial(ctx, "bootstrap/complete", []byte("false")); err != nil {
		t.Fatal(err)
	}
	// G2 is present. A missing G1 is a broken chain, not an unsigned suffix.
	parent := "grant/" + procurement.ResourceTask + "-G1"
	delete(net.ledger.state, parent)
	var missing *protocol.Error
	err := root.BootstrapNodes(ctx)
	if !errors.As(err, &missing) || missing.Code != protocol.PathInvalid || missing.Object != parent {
		t.Fatalf("invalid parent was not reported: %v", err)
	}
	if ready, err := root.Bootstrapped(ctx); err != nil || net.ledger.state[parent] != nil || ready {
		t.Fatal("bootstrap replaced an unverified parent or marked the broken chain ready")
	}
}

func TestRetryBindsOriginalAuthorization(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapWithRoster(t, &now, procurement.TwoBuyers)
	a, c, root := net.nodes["A"], net.nodes["C"], net.nodes["T"]
	window := protocol.Window{NotBefore: now.Unix() - 1, Expires: now.Unix() + 3600}
	claims := []string{"domain", "role", "department"}
	root.Ledger = interruptedIssuance{Ledger: net.ledger, method: "CertifyDomain"}
	if err := root.Certify(ctx, "B", "pending", window, claims); err == nil {
		t.Fatal("expected certification interruption")
	}
	root.Ledger = net.ledger
	if err := root.Certify(ctx, "B", "pending", window, claims[:2]); protocol.CodeOf(err) != protocol.StateConflict || net.ledger.state["certification/pending"] != nil {
		t.Fatalf("changed certification: %v", err)
	}
	now = now.Add(2 * time.Hour)
	net.ledger.now = now
	window.Expires = now.Unix() + 3600
	if err := root.Certify(ctx, "B", "pending", window, claims[:2]); protocol.CodeOf(err) != protocol.StateConflict {
		t.Fatalf("changed scope on expired draft: %v", err)
	}
	if err := root.Certify(ctx, "B", "pending", window, claims); err != nil {
		t.Fatal(err)
	}
	a.Ledger = interruptedIssuance{Ledger: net.ledger, method: "RegisterTask"}
	if _, err := c.CreatePath(ctx, "reserved", protocol.ResourcePreauth, 100000, 3, "B1"); err == nil {
		t.Fatal("expected registration interruption")
	}
	a.Ledger = net.ledger
	if _, err := c.CreatePath(ctx, "reserved", protocol.ResourcePreauth, 70000, 1, "B2"); protocol.CodeOf(err) != protocol.StateConflict {
		t.Fatalf("changed principal: %v", err)
	}
	if _, err := c.CreatePath(ctx, "reserved", protocol.ResourcePreauth, 100000, 3, "B1"); err != nil {
		t.Fatal(err)
	}
	restore := interruptRoute(t, c.Peers.Client, "/scene/credential/B2")
	delegate := func(limit int64) error {
		_, err := c.Delegate(ctx, "A1", "reserved", "B2", limit, "operation")
		return err
	}
	if err := delegate(70000); err == nil {
		t.Fatal("expected credential lookup interruption")
	}
	restore()
	if err := delegate(100000); protocol.CodeOf(err) != protocol.StateConflict {
		t.Fatalf("changed limit: %v", err)
	}
	if err := delegate(70000); err != nil {
		t.Fatal(err)
	}
}

// Both principal domains compete for the same ID before either one can register it.
func TestConcurrentTaskReservation(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	start := make(chan struct{})
	attempts := make(chan error, 2)
	for _, depth := range []int{1, 3} {
		go func() {
			<-start
			_, err := net.nodes["C"].CreatePath(ctx, "competing", protocol.ResourcePreauth, 100000, depth, "B1")
			attempts <- err
		}()
	}
	close(start)
	codes := map[string]int{}
	for range 2 {
		codes[protocol.CodeOf(<-attempts)]++
	}
	if codes["ALLOW"] != 1 || codes[protocol.StateConflict] != 1 {
		t.Fatalf("competing requests: %v", codes)
	}
}

func TestReassignmentAfterRecipientRevocation(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapWithRoster(t, &now, procurement.TwoBuyers)
	c := net.nodes["C"]
	net.ledger.eventErr = errors.New("event unavailable")
	replace := func() (string, error) {
		return c.Replace(ctx, "A1", procurement.ResourceTask, "B1", "B2", 100000, "move")
	}
	if _, err := replace(); protocol.CodeOf(err) != protocol.StateUnavailable {
		t.Fatalf("failed commit: %v", err)
	}
	net.ledger.eventErr = nil
	if _, err := c.Quote(ctx, "B1", procurement.ResourceTask, "P1", 1); err != nil {
		t.Fatalf("failed replacement revoked original: %v", err)
	}
	restore := interruptRoute(t, c.Peers.Client, "/materials/path")
	id, err := replace()
	if id == "" || protocol.CodeOf(err) != protocol.DeliveryPending {
		t.Fatalf("interrupted: %q %v", id, err)
	}
	restore()
	var grant protocol.Grant
	if err := protocol.Decode(net.ledger.state["grant/"+id], &grant); err != nil {
		t.Fatal(err)
	}
	if _, err := net.ledger.Submit(ctx, net.nodes["B"].Managers["IB"], "RevokeCredential", protocol.Mutation{ID: grant.SubjectCredential, ExpectedRevision: 1}); err != nil {
		t.Fatal(err)
	}
	if again, err := replace(); again != id || protocol.CodeOf(err) != protocol.StateConflict {
		t.Fatalf("revoked: %q %v", again, err)
	}
}

func TestDirectProofDuringUnrelatedCertification(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	c := net.nodes["C"]
	if _, err := c.CreatePath(ctx, "direct", protocol.ResourcePreauth, 100000, 1, "B1"); err != nil {
		t.Fatal(err)
	}
	restore := interruptRoute(t, c.Peers.Client, "/materials/identity")
	err := net.nodes["T"].Certify(ctx, "A", "pending-A", protocol.Window{NotBefore: now.Unix() - 1, Expires: now.Unix() + 3600}, []string{"domain", "role"})
	if err == nil {
		t.Fatal("expected publication interruption")
	}
	restore()
	proof, err := c.Evidence(ctx, "B1", protocol.AccessRequest{TaskID: "direct", Action: procurement.QuoteRead, Attributes: protocol.Attributes{"productId": "P1", "quantity": 1}}, nil)
	if err != nil || len(proof.Certifications) != 2 {
		t.Fatalf("direct certifications: %d %v", len(proof.Certifications), err)
	}
	if _, err := net.gateway.Execute(ctx, proof); err != nil {
		t.Fatal(err)
	}
}

func TestBoundedTaskViews(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	c := net.nodes["C"]
	constraints := map[string]protocol.Constraint{"request.note": {In: []string{strings.Repeat("x", 20000)}}}
	for i := range 14 {
		if _, err := c.CreateConstrainedPath(ctx, fmt.Sprintf("big-%d", i), protocol.ResourcePreauth, 100000, 2, "B1", constraints); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := net.ledger.Submit(ctx, net.nodes["A"].Managers["IA"], "CancelTask", protocol.Mutation{ID: "big-1", ExpectedRevision: 1}); err != nil {
		t.Fatal(err)
	}
	operator := &procurement.Scene{Peers: c.Peers}
	overview, err := operator.Observe(ctx, "")
	if err != nil || len(overview.Tasks) != 16 {
		t.Fatalf("overview returned %d tasks: %v", len(overview.Tasks), err)
	}
	if !slices.ContainsFunc(overview.Tasks, func(task procurement.TaskOverview) bool {
		return task.ID == "big-1" && task.Status == protocol.Cancelled
	}) {
		t.Fatal("task list did not refresh the cancelled task")
	}
	details, err := operator.ObserveTask(ctx, "big-1")
	if err != nil || len(details.Rights.Constraints["request.note"].In) != 1 {
		t.Fatalf("missing task detail: %v", err)
	}
	if details.Status != protocol.Cancelled || len(details.Grants) != 2 {
		t.Fatalf("expected cancelled task and both grants, got %s and %d grants", details.Status, len(details.Grants))
	}
	for _, grant := range details.Grants {
		if grant.Status != protocol.Active {
			t.Fatalf("cancellation changed grant %s to %s", grant.ID, grant.Status)
		}
	}
	first, err := operator.TaskIndex(ctx, "")
	if err != nil || first.Before == "" {
		t.Fatalf("missing task index cursor for large records: %v", err)
	}
	older, err := operator.TaskIndex(ctx, first.Before)
	if err != nil || older.Before != "" || len(first.Tasks)+len(older.Tasks) != len(overview.Tasks) {
		t.Fatalf("incomplete task index: %d + %d tasks, %v", len(first.Tasks), len(older.Tasks), err)
	}
	if !slices.ContainsFunc(older.Tasks, func(task procurement.TaskIndexEntry) bool {
		return task.ID == "big-1" && task.Status == protocol.Cancelled
	}) {
		t.Fatal("older task index page did not refresh the cancelled task")
	}
	n := net.nodes["B"].Local
	seen := map[string]bool{}
	for after := ""; ; {
		page, err := n.CurrentTasks(ctx, after)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(page)
		if err != nil || len(raw) > protocol.MaxJSONBytes || len(page.Tasks) == 0 {
			t.Fatalf("invalid task page: %d bytes, %v", len(raw), err)
		}
		for _, task := range page.Tasks {
			if task.ID == "big-1" && task.Status != protocol.Cancelled {
				t.Fatal("wallet returned stale task state")
			}
			if seen[task.ID] || task.ID == "newer" {
				t.Fatalf("unexpected task %s", task.ID)
			}
			seen[task.ID] = true
		}
		if after == "" {
			if page.Next == "" {
				t.Fatal("missing byte limit cursor")
			}
			if _, err := c.CreatePath(ctx, "newer", protocol.ResourcePreauth, 100000, 2, "B1"); err != nil {
				t.Fatal(err)
			}
		}
		if page.Next == "" {
			break
		}
		after = page.Next
	}
	if len(seen) != 16 {
		t.Fatalf("found %d tasks", len(seen))
	}
	if _, err := n.CurrentTasks(ctx, "-1"); protocol.CodeOf(err) != protocol.InvalidSchema {
		t.Fatalf("invalid cursor: %v", err)
	}
}

func TestRejectRestoredStaleKey(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	b := net.nodes["B"]
	backup, err := b.Local.Wallet.Material(ctx, "actor/B1")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Rotate(ctx, "B1"); err != nil {
		t.Fatal(err)
	}
	if err := b.ReissueIdentity(ctx, "B1"); err != nil {
		t.Fatal(err)
	}
	if err := b.Local.Wallet.PutMaterial(ctx, "actor/B1", backup); err != nil {
		t.Fatal(err)
	}
	if _, _, err := b.Prepare(ctx); protocol.CodeOf(err) != protocol.StateConflict {
		t.Fatalf("accepted stale key: %v", err)
	}
}

func TestRevokedAssociationIsNotRestored(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapNetwork(t, &now)
	a := net.nodes["A"]
	id := "link-A1-1-B1-1"
	if _, err := net.ledger.Submit(ctx, a.Managers["IA"], "RevokeIdentityLink", protocol.Mutation{ID: id, ExpectedRevision: 2}); err != nil {
		t.Fatal(err)
	}
	window := protocol.Window{NotBefore: now.Unix(), Expires: now.Unix() + 3600}
	if err := a.Associate(ctx, "A1", "B1", window); protocol.CodeOf(err) != protocol.StateConflict {
		t.Fatalf("revoked link: %v", err)
	}
}

func TestInterruptedReplacementAfterKeyRotation(t *testing.T) {
	for _, actor := range []string{"A1", "B2"} {
		t.Run(actor, func(t *testing.T) {
			ctx := t.Context()
			now := time.Unix(10000, 0)
			net := bootstrapWithRoster(t, &now, procurement.TwoBuyers)
			a, operator := net.nodes["A"], net.nodes["C"]
			replace := func(operation string) (string, error) {
				return operator.Replace(ctx, "A1", procurement.ResourceTask, "B1", "B2", 100000, operation)
			}
			var pending any
			a.Ledger = interruptedIssuance{Ledger: net.ledger, method: "ReplaceGrant", pending: &pending}
			if _, err := replace("move"); protocol.CodeOf(err) != protocol.StateUnavailable {
				t.Fatalf("interruption: %v", err)
			}
			a.Ledger = net.ledger
			draft := pending.(protocol.ReplaceGrantInput).Replacement
			if err := operator.Rotate(ctx, actor); err != nil {
				t.Fatal(err)
			}
			if err := operator.ReissueIdentity(ctx, actor); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				id, err := replace("move")
				var conflict *protocol.Error
				if id != "" || !errors.As(err, &conflict) || conflict.Code != protocol.StateConflict || conflict.Object != "move" {
					t.Fatalf("stale signature: %q %v", id, err)
				}
				if net.ledger.state["grant/"+draft.Claims.ID] != nil {
					t.Fatal("stale replacement was registered")
				}
			}
			// Only a recipient rotation leaves the issuer's original path usable.
			if actor == "B2" {
				if id, err := replace("fresh"); id == "" || id == draft.Claims.ID || err != nil {
					t.Fatalf("new operation: %q %v", id, err)
				}
			}
		})
	}
}

func TestRejectedReplacementWithoutRotation(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapWithRoster(t, &now, procurement.TwoBuyers)
	a := net.nodes["A"]
	replace := func() error {
		_, err := a.Replace(ctx, "A1", procurement.ResourceTask, "B1", "B2", 100000, "move")
		return err
	}
	var pending any
	a.Ledger = interruptedIssuance{Ledger: net.ledger, method: "ReplaceGrant", pending: &pending}
	if err := replace(); protocol.CodeOf(err) != protocol.StateUnavailable {
		t.Fatal(err)
	}
	a.Ledger = net.ledger
	draft := pending.(protocol.ReplaceGrantInput).Replacement
	key, err := protocol.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	draft.Token, err = protocol.SignGrant(key, "unrelated", draft.Claims)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := protocol.MarshalCanonical(draft)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Local.Wallet.PutMaterial(ctx, "issued/"+draft.Claims.ID, raw); err != nil {
		t.Fatal(err)
	}
	if err := replace(); protocol.CodeOf(err) != protocol.Unauthorized {
		t.Fatalf("bad signature misclassified as key rotation: %v", err)
	}
}

type grantReadCounter struct {
	framework.WalletStore
	reads int
}

func (w *grantReadCounter) Material(ctx context.Context, key string) (json.RawMessage, error) {
	if strings.HasPrefix(key, "grant/") {
		w.reads++
	}
	return w.WalletStore.Material(ctx, key)
}

func TestDelegateReadsOnlyMatchingParent(t *testing.T) {
	ctx := t.Context()
	now := time.Unix(10000, 0)
	net := bootstrapWithRoster(t, &now, procurement.TwoBuyers)
	a := net.nodes["A"]
	count := &grantReadCounter{WalletStore: a.Local.Wallet}
	a.Local.Wallet = count
	for i := range 9 {
		count.reads = 0
		if _, err := a.Delegate(ctx, "A1", procurement.ResourceTask, "B2", 100000, fmt.Sprint(i)); err != nil || count.reads != 1 {
			t.Fatalf("issuance %d read %d parent materials: %v", i, count.reads, err)
		}
	}
	if err := a.GrantStatus(ctx, procurement.ResourceTask+"-G0", protocol.Suspended); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Delegate(ctx, "A1", procurement.ResourceTask, "B2", 100000, "paused"); protocol.CodeOf(err) != protocol.PathInvalid {
		t.Fatalf("suspended parent: %v", err)
	}
}
