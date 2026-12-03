//go:build db

package postgres_test

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	frameworkdb "grad/framework/storage/postgres"
	"grad/framework/testkit"
	"grad/procurement/domain"
	"grad/procurement/storage/postgres"
	"grad/protocol"
	"grad/protocol/registry"
)

func TestApprovedReplacementPreservesLeaseAndRetiresOnlyOriginalDispatch(t *testing.T) {
	ctx := t.Context()
	database := testkit.OpenTestPool(t)
	require.NoError(t, postgres.ApplySchema(ctx, database))
	deployment := protocol.DigestBytes([]byte(t.Name()))
	a := postgres.NewWorkflowStore(database, deployment)
	b := postgres.NewWorkflowStore(database, deployment+"b")
	const owner, delegate, oldActor, nextActor = "owner", "a1", "b1", "b2"

	draft, err := a.SaveDraft(ctx, owner, domain.Draft{DraftID: "draft"})
	require.NoError(t, err)
	run, err := a.Confirm(ctx, owner, draft.DraftID, draft.Version, func(draft domain.Draft) (domain.Run, error) {
		return domain.Run{
			RunID: "run", TaskID: "task", DraftID: draft.DraftID, Stage: "EXECUTE", Status: "WAITING_AGENT",
			GrantStatus: registry.Active, GrantRevision: 4,
		}, nil
	})
	require.NoError(t, err)
	approval := domain.Reassignment{
		RunID: run.RunID, TaskID: run.TaskID, ParentGrantID: "g1", Actor: delegate, Recipient: nextActor,
		Old: registry.Mutation{ID: "old", ExpectedRevision: 2}, MaxAmountMinor: 500,
	}
	require.NoError(t, a.Enqueue(ctx, domain.Dispatch{Run: run, Actor: delegate, GrantID: "g1", Phase: "DELEGATE"}))
	original, found, err := a.ClaimDispatch(ctx, delegate, "a-token", time.Minute)
	require.NoError(t, err)
	require.True(t, found)
	require.True(t, registry.HasCode(a.ApproveReassignment(ctx, owner, "approval", run, approval), protocol.ErrCodeStateChanged))
	require.NoError(t, a.FinishDispatch(ctx, original, true))
	coordinator, found, err := a.ClaimRun(ctx, "EXECUTE", time.Minute)
	require.NoError(t, err)
	require.True(t, found)
	require.True(t, registry.HasCode(a.ApproveReassignment(ctx, owner, "approval", run, approval), protocol.ErrCodeStateChanged))
	require.NoError(t, a.FinishRun(ctx, coordinator, run))

	require.NoError(t, a.ApproveReassignment(ctx, owner, "approval", run, approval))
	retry := approval
	retry.Old.ExpectedRevision++
	require.NoError(t, a.ApproveReassignment(ctx, owner, "approval", run, retry))
	require.True(t, registry.HasCode(a.ApproveReassignment(ctx, owner, "different-key", run, retry), protocol.ErrCodeIdempotencyConflict))
	approved, found, err := a.Reassignment(ctx, run.RunID)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, approval, approved.Reassignment)
	replacement, found, err := a.ClaimDispatch(ctx, delegate, "a-token", time.Minute)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "REASSIGN", replacement.Phase)
	require.NotEqual(t, original.LeaseID, replacement.LeaseID)

	old := domain.Dispatch{Run: run, Actor: oldActor, GrantID: "old", Phase: "EXECUTE"}
	require.NoError(t, b.Enqueue(ctx, old))
	lease, found, err := b.ClaimDispatch(ctx, oldActor, "before", time.Minute)
	require.NoError(t, err)
	require.True(t, found)
	require.False(t, lease.ReconcileOnly)
	next := domain.Dispatch{Run: run, Actor: nextActor, GrantID: "successor", Phase: "EXECUTE"}
	require.NoError(t, b.EnqueueReassignment(ctx, old.GrantID, oldActor, next))
	require.NoError(t, b.EnqueueReassignment(ctx, old.GrantID, oldActor, next))
	require.NoError(t, b.Enqueue(ctx, old))
	retired, err := b.DispatchByClaim(ctx, oldActor, "before")
	require.NoError(t, err)
	require.True(t, retired.ReconcileOnly)
	require.Equal(t, lease.LeaseID, retired.LeaseID)
	newLease, found, err := b.ClaimDispatch(ctx, nextActor, "after", time.Minute)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, next.GrantID, newLease.GrantID)
	require.False(t, newLease.ReconcileOnly)
	next.GrantID = "unapproved-b2-grant"
	require.True(t, registry.HasCode(b.EnqueueReassignment(ctx, old.GrantID, oldActor, next), protocol.ErrCodeIdempotencyConflict))
}

func TestOneOrderAdmissionSerializesDifferentActorsForInteractiveTasksOnly(t *testing.T) {
	ctx := t.Context()
	database := testkit.OpenTestPool(t)
	require.NoError(t, postgres.ApplySchema(ctx, database))
	store := postgres.NewActionStore(database, protocol.DigestBytes([]byte(t.Name())))
	ordered, err := store.BindInteractiveTask(ctx, "interactive")
	require.NoError(t, err)
	require.False(t, ordered)
	for task, wantOrders := range map[string]int{"interactive": 1, "baseline": 2} {
		t.Run(task, func(t *testing.T) {
			var actors sync.WaitGroup
			results := make(chan error, 2)
			for _, actor := range []string{"b1", "b2"} {
				actors.Go(func() {
					results <- frameworkdb.RunInTx(ctx, database, func(tx frameworkdb.Tx) error {
						ctx := frameworkdb.TransactionContext(ctx, tx)
						quote := domain.Quote{QuoteID: task + "/" + actor, Actor: actor, TaskID: task}
						if err := store.InsertQuote(ctx, quote, quote.QuoteID); err != nil {
							return err
						}
						if err := store.CheckOrderAdmission(ctx, task); err != nil {
							return err
						}
						order := domain.Order{OrderID: quote.QuoteID, QuoteID: quote.QuoteID, Actor: actor, TaskID: task,
							IdempotencyKey: actor + "-key"}
						return store.InsertOrder(ctx, order, order.OrderID)
					})
				})
			}
			actors.Wait()
			close(results)
			count := 0
			for err := range results {
				if err == nil {
					count++
				} else {
					require.True(t, registry.HasCode(err, protocol.ErrCodeIdempotencyConflict), "%v", err)
				}
			}
			require.Equal(t, wantOrders, count)
			orders, err := store.Orders(ctx, task)
			require.NoError(t, err)
			require.Len(t, orders, wantOrders)
		})
	}
	ordered, err = store.BindInteractiveTask(ctx, "baseline")
	require.NoError(t, err)
	require.True(t, ordered)
	err = frameworkdb.RunInTx(ctx, database, func(tx frameworkdb.Tx) error {
		return store.CheckOrderAdmission(frameworkdb.TransactionContext(ctx, tx), "baseline")
	})
	require.True(t, registry.HasCode(err, protocol.ErrCodeIdempotencyConflict), "%v", err)
}
