//go:build db

package postgres_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"grad/framework/testkit"
	"grad/procurement/auth"
	"grad/procurement/domain"
	"grad/procurement/storage/postgres"
	"grad/protocol"
	"grad/protocol/registry"
)

func TestDispatchRetryBudgetSurvivesRestartAndAllowsOtherWork(t *testing.T) {
	ctx := t.Context()
	db := testkit.OpenTestPool(t)
	require.NoError(t, postgres.ApplySchema(ctx, db))
	deployment := protocol.DigestBytes([]byte(t.Name()))
	store := postgres.NewWorkflowStore(db, deployment)
	const actor, token = "A1", "token-1"
	for _, id := range []string{"first", "other"} {
		require.NoError(t, store.Enqueue(ctx, domain.Dispatch{
			Run:     domain.Run{RunID: id, TaskID: "task/" + id, Task: domain.Draft{ExpiresAt: time.Now().Add(time.Hour).Unix()}},
			GrantID: "grant/" + id, Actor: actor, Phase: "DELEGATE",
		}))
	}

	makeDue := func() {
		t.Helper()
		_, err := db.Exec(ctx, `UPDATE dispatches SET available_at=clock_timestamp()
			WHERE deployment_id=$1 AND run_id='first'`, deployment)
		require.NoError(t, err)
	}
	firstAttempts := func() domain.DispatchAttempts {
		t.Helper()
		rows, err := store.Dispatches(ctx, actor)
		require.NoError(t, err)
		for _, row := range rows {
			if row.RunID == "first" {
				return row.Attempts
			}
		}
		t.Fatal("original dispatch disappeared")
		return domain.DispatchAttempts{}
	}
	expectBackoff := func(start time.Time, delay time.Duration, count int, reason domain.DispatchFailure) {
		t.Helper()
		attempts := firstAttempts()
		require.Equal(t, count, attempts.Failures)
		require.EqualValues(t, 1, attempts.Round)
		require.Equal(t, reason, attempts.LastFailure)
		require.NotNil(t, attempts.AvailableAt)
		require.False(t, attempts.AvailableAt.Before(start.Add(delay)))
	}
	claim, found, err := store.ClaimDispatch(ctx, actor, token, time.Minute)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "first", claim.RunID)
	replayed, found, err := store.ClaimDispatch(ctx, actor, token, time.Minute)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, claim.LeaseID, replayed.LeaseID)
	var start time.Time
	require.NoError(t, db.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&start))
	require.NoError(t, store.FailDispatch(ctx, claim, domain.DispatchReleased))
	require.True(t, registry.HasCode(store.FailDispatch(ctx, claim, domain.DispatchReleased), protocol.ErrCodeStateChanged))
	expectBackoff(start, 5*time.Second, 1, domain.DispatchReleased)

	store = postgres.NewWorkflowStore(db, deployment)
	another, found, err := store.ClaimDispatch(ctx, actor, token, time.Minute)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "other", another.RunID)
	require.NoError(t, store.CompleteDispatch(ctx, another))
	_, found, err = store.ClaimDispatch(ctx, actor, token, time.Minute)
	require.NoError(t, err)
	require.False(t, found)

	makeDue()
	second, found, err := store.ClaimDispatch(ctx, actor, token, time.Minute)
	require.NoError(t, err)
	require.True(t, found)
	require.NotEqual(t, claim.LeaseID, second.LeaseID)
	_, err = db.Exec(ctx, `UPDATE dispatches SET leased_until=clock_timestamp()
		WHERE deployment_id=$1 AND run_id='first'`, deployment)
	require.NoError(t, err)
	require.NoError(t, db.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&start))
	require.NoError(t, store.ReapExpiredDispatches(ctx))
	require.NoError(t, store.ReapExpiredDispatches(ctx))
	require.True(t, registry.HasCode(store.FailDispatch(ctx, second, domain.DispatchReleased), protocol.ErrCodeStateChanged))
	expectBackoff(start, 15*time.Second, 2, domain.DispatchLeaseExpired)
	_, found, err = store.ClaimDispatch(ctx, actor, token, time.Minute)
	require.NoError(t, err)
	require.False(t, found)

	makeDue()
	last, found, err := store.ClaimDispatch(ctx, actor, token, time.Minute)
	require.NoError(t, err)
	require.True(t, found)
	require.NoError(t, store.FailDispatch(ctx, last, domain.DispatchReleased))
	require.True(t, firstAttempts().Exhausted())
	require.Nil(t, firstAttempts().AvailableAt)
	store = postgres.NewWorkflowStore(db, deployment)
	_, found, err = store.ClaimDispatch(ctx, actor, token, time.Minute)
	require.NoError(t, err)
	require.False(t, found)
}

func TestDispatchRetryMigrationRetainsLegacyCompletedAndClaimedRows(t *testing.T) {
	ctx := t.Context()
	db := testkit.OpenTestPool(t)
	require.NoError(t, postgres.ApplySchema(ctx, db))
	store := postgres.NewWorkflowStore(db, "existing")
	for _, id := range []string{"completed", "claimed"} {
		require.NoError(t, store.Enqueue(ctx, domain.Dispatch{Run: domain.Run{RunID: id, TaskID: id},
			GrantID: id, Actor: id, Phase: "DELEGATE"}))
	}
	completed, found, err := store.ClaimDispatch(ctx, "completed", "old-token", time.Minute)
	require.NoError(t, err)
	require.True(t, found)
	require.NoError(t, store.CompleteDispatch(ctx, completed))
	claimed, found, err := store.ClaimDispatch(ctx, "claimed", "old-token", time.Minute)
	require.NoError(t, err)
	require.True(t, found)

	_, err = db.Exec(ctx, `ALTER TABLE dispatches DROP COLUMN retry_round, DROP COLUMN failed_attempts, DROP COLUMN last_failure`)
	require.NoError(t, err)
	require.NoError(t, postgres.ApplySchema(ctx, db))

	rows, err := store.Dispatches(ctx, "completed")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "COMPLETED", rows[0].Status)
	require.EqualValues(t, 1, rows[0].Attempts.Round)
	again, err := store.DispatchByClaim(ctx, "claimed", "old-token")
	require.NoError(t, err)
	require.Equal(t, claimed.LeaseID, again.LeaseID)
	require.Zero(t, again.Attempts.Failures)
	require.NoError(t, store.FailDispatch(ctx, again, domain.DispatchReleased))
}

func TestFinishTaskRejectsReadOnlyWorkAndReusesCompletedActions(t *testing.T) {
	ctx := t.Context()
	db := testkit.OpenTestPool(t)
	require.NoError(t, postgres.ApplySchema(ctx, db))
	deployment := protocol.DigestBytes([]byte(t.Name()))
	store := postgres.NewWorkflowStore(db, deployment)
	completed := map[string]bool{}
	workflow := domain.Workflow{Repository: store, Operations: dispatchOperations{completed: completed}, Domain: "A", Deployment: deployment}
	identity := auth.MCPIdentity{Kind: auth.TokenActor, DomainID: "A", DeploymentID: deployment, SubjectDID: "A1", TokenID: "actor-token"}
	for _, item := range []struct{ runID, phase string }{{"early", "DELEGATE"}, {"handed-off", "DELEGATE"}, {"ordered", "EXECUTE"}} {
		require.NoError(t, store.Enqueue(ctx, domain.Dispatch{Run: domain.Run{RunID: item.runID, TaskID: item.runID},
			Phase: item.phase, Actor: identity.SubjectDID, GrantID: item.runID}))
	}
	claim := func() domain.TaskAssignment {
		t.Helper()
		reply, err := workflow.InvokeTool(ctx, identity, domain.ToolCommand{Name: domain.ClaimTaskTool})
		require.NoError(t, err)
		return reply.Output.(domain.TaskAssignment)
	}
	finish := func(item domain.TaskAssignment, outcome domain.TaskOutcome, failure domain.DispatchFailure) error {
		t.Helper()
		_, err := workflow.InvokeTool(ctx, identity, domain.ToolCommand{Name: domain.FinishTaskTool, Arguments: domain.FinishTaskArgs{
			RunID: item.RunID, TaskID: item.TaskID, LeaseID: item.LeaseID, Outcome: outcome, FailureCategory: failure,
		}})
		return err
	}
	early := claim()
	require.Equal(t, "early", early.RunID)
	require.True(t, registry.HasCode(finish(early, domain.TaskCompleted, ""), protocol.ErrCodeStateChanged))
	require.True(t, registry.HasCode(finish(early, domain.TaskFailed, "PRIVATE_PROMPT"), protocol.ErrCodeInvalidSchema))
	require.NoError(t, finish(early, domain.TaskFailed, domain.DispatchModelEndedEarly))

	for _, want := range []string{"handed-off", "ordered"} {
		item := claim()
		require.Equal(t, want, item.RunID)
		completed[want] = true
		// The committed action survives a lost response and lease expiration.
		_, err := db.Exec(ctx, `UPDATE dispatches SET leased_until=clock_timestamp() WHERE deployment_id=$1 AND run_id=$2`, deployment, want)
		require.NoError(t, err)
		require.NoError(t, store.ReapExpiredDispatches(ctx))
		_, err = db.Exec(ctx, `UPDATE dispatches SET available_at=clock_timestamp() WHERE deployment_id=$1 AND run_id=$2`, deployment, want)
		require.NoError(t, err)
	}
	require.Empty(t, claim())
	for range 2 {
		_, err := db.Exec(ctx, `UPDATE dispatches SET available_at=clock_timestamp() WHERE deployment_id=$1 AND run_id='early'`, deployment)
		require.NoError(t, err)
		item := claim()
		require.Equal(t, early.RunID, item.RunID)
		require.True(t, registry.HasCode(finish(item, domain.TaskCompleted, ""), protocol.ErrCodeStateChanged))
		require.NoError(t, finish(item, domain.TaskFailed, domain.DispatchModelEndedEarly))
	}
	require.Empty(t, claim())
	rows, err := store.Dispatches(ctx, identity.SubjectDID)
	require.NoError(t, err)
	for _, row := range rows {
		if row.RunID == early.RunID {
			require.True(t, row.Attempts.Exhausted())
			require.Equal(t, domain.DispatchModelEndedEarly, row.Attempts.LastFailure)
		} else {
			require.Equal(t, "COMPLETED", row.Status)
		}
	}
}

func TestConfirmedDispatchRetryAdvancesOnlyOneRound(t *testing.T) {
	ctx := t.Context()
	db := testkit.OpenTestPool(t)
	require.NoError(t, postgres.ApplySchema(ctx, db))
	const deployment = "retry-approval"
	store := postgres.NewWorkflowStore(db, deployment)
	work := domain.Dispatch{Run: domain.Run{RunID: "run", TaskID: "task", Task: domain.Draft{
		ExpiresAt: time.Now().Add(time.Hour).Unix(),
	}}, GrantID: "grant", Actor: "A1", Phase: "DELEGATE"}
	require.NoError(t, store.Enqueue(ctx, work))
	_, err := db.Exec(ctx, `UPDATE dispatches SET failed_attempts=3, available_at='infinity' WHERE deployment_id=$1`, deployment)
	require.NoError(t, err)
	rows, err := store.RunDispatches(ctx, work.RunID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	target := rows[0].RetryTarget()

	const key = "proposal/original"
	require.NoError(t, store.RestartDispatch(ctx, target, key))
	restarted := postgres.NewWorkflowStore(db, deployment)
	require.NoError(t, restarted.RestartDispatch(ctx, target, key))
	require.True(t, registry.HasCode(restarted.RestartDispatch(ctx, target, "proposal/duplicate"), protocol.ErrCodeStateChanged))
	changed := target
	changed.Actor = "B2"
	require.True(t, registry.HasCode(restarted.RestartDispatch(ctx, changed, key), protocol.ErrCodeIdempotencyConflict))
	lease, found, err := restarted.ClaimDispatch(ctx, work.Actor, "token", time.Minute)
	require.NoError(t, err)
	require.True(t, found)
	require.EqualValues(t, 2, lease.Attempts.Round)
	require.Equal(t, target.GrantID, lease.GrantID)
	require.Equal(t, target.RunID, lease.RunID)
	require.Equal(t, target.TaskID, lease.TaskID)
	require.NoError(t, restarted.CompleteDispatch(ctx, lease))
	require.NoError(t, restarted.RestartDispatch(ctx, target, key))
	_, found, err = restarted.ClaimDispatch(ctx, work.Actor, "token", time.Minute)
	require.NoError(t, err)
	require.False(t, found)
}
