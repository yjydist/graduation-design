//go:build db

package node

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"grad/framework/testkit"
	"grad/procurement/domain"
	"grad/procurement/seed"
	"grad/procurement/storage/postgres"
	"grad/protocol/registry"
)

func TestRunProgressKeepsConfirmedFactsAcrossPeerFailureAndReassignment(t *testing.T) {
	ctx := t.Context()
	db := testkit.OpenTestPool(t)
	require.NoError(t, postgres.ApplySchema(ctx, db))
	store := postgres.NewWorkflowStore(db, "fixture")
	const owner = "buyer"
	draft, err := store.SaveDraft(ctx, owner, domain.Draft{DraftID: "draft", ExpiresAt: time.Now().Add(time.Hour).Unix()})
	require.NoError(t, err)
	run, err := store.Confirm(ctx, owner, draft.DraftID, draft.Version, func(d domain.Draft) (domain.Run, error) {
		return domain.Run{RunID: "original", TaskID: "task", DraftID: d.DraftID, Task: d, Stage: "EXECUTE",
			Status: "WAITING_AGENT", GrantStatus: registry.Active, GrantRevision: 1}, nil
	})
	require.NoError(t, err)
	delegation := domain.Dispatch{Run: run, Actor: "A1", GrantID: "g1", Phase: "DELEGATE"}
	require.NoError(t, store.Enqueue(ctx, delegation))
	lease, found, err := store.ClaimDispatch(ctx, "A1", "token", time.Minute)
	require.NoError(t, err)
	require.True(t, found)
	require.NoError(t, store.CompleteDispatch(ctx, lease))

	var offline atomic.Bool
	var replaced atomic.Bool
	var settled atomic.Bool
	var calls atomic.Int32
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if offline.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path != "/internal/dispatches/original/progress" {
			t.Errorf("unexpected progress endpoint: %s", r.URL.Path)
		}
		states := []dispatchRetryState{{
			Target:   domain.DispatchRetryTarget{RunID: run.RunID, TaskID: run.TaskID, Actor: "B1", GrantID: "original-g2", Phase: "EXECUTE", Round: 1},
			Progress: &domain.RunProgress{RunID: run.RunID, Actor: "B1", Phase: domain.PhaseQuoted},
		}}
		if replaced.Load() {
			states[0].Retired = true
			states[0].Progress.ActorRole = "B1"
			states[0].Progress.Phase = domain.PhaseReconciling
			states[0].Progress.CaseID = "original-case"
			if settled.Load() {
				states[0].Progress.Phase = domain.PhaseFinalizing
			}
			states = append(states, dispatchRetryState{
				Target: domain.DispatchRetryTarget{RunID: run.RunID, TaskID: run.TaskID, Actor: "B2", GrantID: "replacement-g2", Phase: "EXECUTE", Round: 1},
				Progress: &domain.RunProgress{RunID: run.RunID, Actor: "B2", ActorRole: "B2", Phase: domain.PhaseNeedsAttention,
					CanRetry: true, LastFailure: domain.DispatchModelEndedEarly},
			})
		}
		_ = json.NewEncoder(w).Encode(states)
	}))
	defer peer.Close()
	rt := runtime{workflow: store, fixtures: &seed.Fixtures{Identities: map[string]registry.Identity{
		"B1": {ID: "B1"}, "B2": {ID: "B2"},
	}}, clients: map[string]*http.Client{"B": peer.Client()},
		cfg: seed.Config{Peers: map[string]seed.PeerBinding{"B": {URL: peer.URL}}}}

	quoted, err := rt.RunProgress(ctx, run)
	require.NoError(t, err)
	require.Equal(t, domain.PhaseQuoted, quoted.Phase)
	require.Equal(t, "WAITING_AGENT", quoted.BusinessStatus)
	offline.Store(true)
	cached, err := rt.RunProgress(ctx, run)
	require.NoError(t, err)
	require.Equal(t, domain.PhaseQuoted, cached.Phase)
	require.True(t, cached.PeerUnavailable)
	require.False(t, cached.CanRetry)

	approval := domain.Reassignment{RunID: run.RunID, TaskID: run.TaskID, Actor: "A1", ParentGrantID: "g1",
		Recipient: "B2", Old: registry.Mutation{ID: "original-g2"}}
	require.NoError(t, store.ApproveReassignment(ctx, owner, "replace", run, approval))
	offline.Store(false)
	replacing, err := rt.RunProgress(ctx, run)
	require.NoError(t, err)
	require.Equal(t, "REASSIGN", replacing.DispatchPhase)
	require.NotEqual(t, "B1", replacing.Actor)
	require.NotEqual(t, domain.PhaseQuoted, replacing.Phase)

	require.NoError(t, store.RecordReassignmentDelivery(ctx, run.RunID, "replacement-g2"))
	replaced.Store(true)
	current, err := rt.RunProgress(ctx, run)
	require.NoError(t, err)
	require.Equal(t, domain.PhaseNeedsAttention, current.Phase)
	require.Equal(t, "B2", current.Actor)
	require.False(t, current.CanRetry)
	require.Empty(t, current.CaseID)
	require.Equal(t, &domain.PreviousReconciliation{Actor: "B1", ActorRole: "B1", CaseID: "original-case", Pending: true}, current.PreviousReconciliation)

	offline.Store(true)
	cached, err = rt.RunProgress(ctx, run)
	require.NoError(t, err)
	require.True(t, cached.PeerUnavailable)
	require.Equal(t, current.Phase, cached.Phase)
	require.Equal(t, current.Actor, cached.Actor)
	require.Equal(t, current.PreviousReconciliation, cached.PreviousReconciliation)

	offline.Store(false)
	settled.Store(true)
	current, err = rt.RunProgress(ctx, run)
	require.NoError(t, err)
	require.True(t, current.CanRetry)
	require.Equal(t, &domain.PreviousReconciliation{Actor: "B1", ActorRole: "B1", CaseID: "original-case"}, current.PreviousReconciliation)

	lastCalls := calls.Load()
	run.Status = "DECIDED"
	run.Steps = append(run.Steps, domain.RunStep{Status: "DECIDED", OrderID: "order", DecisionID: "decision"})
	final, err := rt.RunProgress(ctx, run)
	require.NoError(t, err)
	require.Equal(t, domain.PhaseFinal, final.Phase)
	require.Equal(t, "order", final.OrderID)
	require.Equal(t, "decision", final.DecisionID)
	require.Equal(t, current.PreviousReconciliation, final.PreviousReconciliation)
	require.Equal(t, lastCalls, calls.Load())
}

func TestRunProgressDoesNotReportRetirementAsHandoff(t *testing.T) {
	ctx := t.Context()
	db := testkit.OpenTestPool(t)
	require.NoError(t, postgres.ApplySchema(ctx, db))
	store := postgres.NewWorkflowStore(db, "fixture")
	run := domain.Run{RunID: "revoked", TaskID: "task", Stage: "EXECUTE", Status: "WAITING_AGENT",
		GrantStatus: registry.Revoked, Task: domain.Draft{ExpiresAt: time.Now().Add(time.Hour).Unix()}}
	require.NoError(t, store.Enqueue(ctx, domain.Dispatch{Run: run, Actor: "A1", GrantID: "g1", Phase: "DELEGATE"}))
	lease, found, err := store.ClaimDispatch(ctx, "A1", "token", time.Minute)
	require.NoError(t, err)
	require.True(t, found)
	require.NoError(t, store.RetireDispatch(ctx, lease))
	require.NoError(t, store.CompleteDispatch(ctx, lease))
	items, err := store.RunDispatches(ctx, run.RunID)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, "COMPLETED", items[0].Status)
	require.Equal(t, domain.PhaseAuthorizationInactive, dispatchProgress(items[0], "A1", time.Now()).Phase)

	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[]`))
	}))
	defer peer.Close()
	rt := runtime{workflow: store, fixtures: &seed.Fixtures{Identities: map[string]registry.Identity{"B1": {ID: "B1"}}},
		clients: map[string]*http.Client{"B": peer.Client()}, cfg: seed.Config{Peers: map[string]seed.PeerBinding{"B": {URL: peer.URL}}}}
	progress, err := rt.RunProgress(ctx, run)
	require.NoError(t, err)
	require.Equal(t, domain.PhaseAuthorizationInactive, progress.Phase)
	require.False(t, progress.CanRetry)
}
