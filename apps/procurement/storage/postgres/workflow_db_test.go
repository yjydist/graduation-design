//go:build db

package postgres_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"grad/framework/gateway"
	frameworkdb "grad/framework/storage/postgres"
	"grad/framework/testkit"
	"grad/procurement/auth"
	"grad/procurement/domain"
	"grad/procurement/storage/postgres"
	"grad/protocol"
	"grad/protocol/registry"
)

func TestFormConfirmationAndDispatchLease(t *testing.T) {
	ctx := t.Context()
	database := testkit.OpenTestPool(t)
	require.NoError(t, postgres.ApplySchema(ctx, database))
	deployment := protocol.DigestBytes([]byte(t.Name()))
	store := postgres.NewWorkflowStore(database, deployment)
	const actor = "did:web:example.test:a1"
	now := time.Now()
	workflow := domain.Workflow{Repository: store, Deployment: deployment, Domain: "A", Delegate: actor, Now: func() time.Time { return now }}
	owner := auth.Principal{SubjectID: "did:web:example.test:owner", DomainID: "A", Role: auth.RoleBuyer}
	draft, err := workflow.SaveDraft(ctx, owner, domain.Draft{
		ProductID: domain.ProductP1, Quantity: 1, Mode: registry.ModeResourcePreauth, MaxAmountMinor: 100000,
		ExpiresAt: now.Add(time.Hour).Unix(), DelegateDID: actor, Description: "P1",
	})
	require.NoError(t, err)
	require.EqualValues(t, 1, draft.Version)
	run, err := workflow.Confirm(ctx, owner, draft.DraftID, draft.Version)
	require.NoError(t, err)
	pending := draft
	pending.DraftID, pending.Version = "", 0
	pending, err = workflow.SaveDraft(ctx, owner, pending)
	require.NoError(t, err)
	now = time.Unix(draft.ExpiresAt, 0)
	retry, err := workflow.Confirm(ctx, owner, draft.DraftID, draft.Version)
	require.NoError(t, err)
	require.Equal(t, run, retry)
	_, err = workflow.Confirm(ctx, owner, draft.DraftID, draft.Version+1)
	require.True(t, registry.HasCode(err, "DRAFT_VERSION_CONFLICT"))
	other := owner
	other.SubjectID = "did:web:example.test:other"
	_, err = workflow.Confirm(ctx, other, draft.DraftID, draft.Version)
	require.True(t, registry.HasCode(err, "NOT_FOUND"))
	_, err = workflow.Confirm(ctx, owner, pending.DraftID, pending.Version)
	require.True(t, registry.HasCode(err, protocol.ErrCodeInvalidSchema))
	now = time.Unix(run.ConfirmedAt, 0)
	_, err = workflow.SaveDraft(ctx, owner, draft)
	require.True(t, registry.HasCode(err, "DRAFT_VERSION_CONFLICT"))

	claim, found, err := store.ClaimRun(ctx, "REGISTER_TASK", time.Minute)
	require.NoError(t, err)
	require.True(t, found)
	next := claim.Run
	next.Stage = "EXECUTE"
	require.NoError(t, store.FinishRun(ctx, claim, next))

	require.NoError(t, store.Enqueue(ctx, domain.Dispatch{Run: run, Actor: actor, GrantID: "g1", Phase: "DELEGATE"}))
	work, found, err := store.ClaimDispatch(ctx, actor, "issuer-a", time.Minute)
	require.NoError(t, err)
	require.True(t, found)
	_, found, err = store.ClaimDispatch(ctx, actor, "issuer-b", time.Minute)
	require.NoError(t, err)
	require.False(t, found)
	require.NoError(t, store.FailDispatch(ctx, work, domain.DispatchReleased))
	_, found, err = store.ClaimDispatch(ctx, actor, "issuer-a", time.Minute)
	require.NoError(t, err)
	require.False(t, found)
	_, err = database.Exec(ctx, `UPDATE dispatches SET available_at=clock_timestamp() WHERE deployment_id=$1 AND run_id=$2`, deployment, run.RunID)
	require.NoError(t, err)
	again, found, err := store.ClaimDispatch(ctx, actor, "issuer-a", time.Minute)
	require.NoError(t, err)
	require.True(t, found)
	require.NotEqual(t, work.LeaseID, again.LeaseID)
	err = store.CompleteDispatch(ctx, work)
	require.True(t, registry.HasCode(err, protocol.ErrCodeStateChanged), "%v", err)
	require.NoError(t, store.CompleteDispatch(ctx, again))
}

func TestRunCoordinatorRotatesUnresolvedWorkAndSkipsCompletedRuns(t *testing.T) {
	ctx := t.Context()
	database := testkit.OpenTestPool(t)
	require.NoError(t, postgres.ApplySchema(ctx, database))
	deployment := protocol.DigestBytes([]byte(t.Name()))
	store := postgres.NewWorkflowStore(database, deployment)
	const owner = "did:web:example.test:owner"
	for _, id := range []string{"a", "b"} {
		draft, err := store.SaveDraft(ctx, owner, domain.Draft{DraftID: "draft-" + id})
		require.NoError(t, err)
		_, err = store.Confirm(ctx, owner, draft.DraftID, draft.Version, func(draft domain.Draft) (domain.Run, error) {
			return domain.Run{
				RunID: "run-" + id, TaskID: "task-" + id, DraftID: draft.DraftID,
				Stage: "EXECUTE", Status: "WAITING_AGENT", GrantRevision: 1,
			}, nil
		})
		require.NoError(t, err)
	}
	claim, found, err := store.ClaimRun(ctx, "EXECUTE", time.Minute)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "run-a", claim.Run.RunID)
	require.NoError(t, store.FinishRun(ctx, claim, claim.Run))

	claim, found, err = store.ClaimRun(ctx, "EXECUTE", time.Minute)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "run-b", claim.Run.RunID)
	decided := claim.Run
	decided.Status = "DECIDED"
	require.NoError(t, store.FinishRun(ctx, claim, decided))

	claim, found, err = store.ClaimRun(ctx, "EXECUTE", time.Minute)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "run-a", claim.Run.RunID)
	suspend := postgres.GrantControl{Method: "SuspendGrant", Mutation: registry.Mutation{ExpectedRevision: 1, ExpectedDigest: "digest-1"}}
	_, err = store.ReserveGrantControl(ctx, owner, "run-a", "suspend", suspend)
	require.NoError(t, err)
	paused, err := store.SettleGrantControl(ctx, owner, "run-a", "suspend", "tx-suspend")
	require.NoError(t, err)
	require.Equal(t, "WAITING_AGENT", paused.Status)
	require.Equal(t, registry.Suspended, paused.GrantStatus)
	require.NoError(t, store.FinishRun(ctx, claim, claim.Run))

	claim, found, err = store.ClaimRun(ctx, "EXECUTE", time.Minute)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "run-a", claim.Run.RunID)
	require.Equal(t, paused, claim.Run)
	decided = claim.Run
	decided.Status = "DECIDED"
	require.NoError(t, store.FinishRun(ctx, claim, decided))

	revoke := postgres.GrantControl{Method: "RevokeGrant", Mutation: registry.Mutation{ExpectedRevision: 2, ExpectedDigest: "digest-2"}}
	_, err = store.ReserveGrantControl(ctx, owner, "run-a", "revoke", revoke)
	require.NoError(t, err)
	revoked, err := store.SettleGrantControl(ctx, owner, "run-a", "revoke", "tx-revoke")
	require.NoError(t, err)
	require.Equal(t, "DECIDED", revoked.Status)
	require.Equal(t, registry.Revoked, revoked.GrantStatus)

	original, err := store.ReserveGrantControl(ctx, owner, "run-a", "suspend", revoke)
	require.NoError(t, err)
	require.Equal(t, suspend.Method, original.Method)
	require.Equal(t, suspend.Mutation, original.Mutation)
	require.Equal(t, paused, *original.Run)
	replay, err := store.SettleGrantControl(ctx, owner, "run-a", "suspend", "tx-suspend")
	require.NoError(t, err)
	require.Equal(t, paused, replay)
	current, err := store.Run(ctx, owner, "run-a")
	require.NoError(t, err)
	require.Equal(t, revoked, current)

	_, found, err = store.ClaimRun(ctx, "EXECUTE", time.Minute)
	require.NoError(t, err)
	require.False(t, found)
}

func TestCatalogHandlersUseTrustedQuote(t *testing.T) {
	ctx := t.Context()
	database := testkit.OpenTestPool(t)
	require.NoError(t, postgres.ApplySchema(ctx, database))
	store := postgres.NewActionStore(database, protocol.DigestBytes([]byte(t.Name())))
	require.NoError(t, store.SeedCatalog(ctx))
	actions := domain.Actions(store)
	for _, product := range domain.Catalog() {
		terms := domain.Terms{SupplierID: domain.SupplierID, ProductID: product.ID, Quantity: 1, Currency: domain.Currency}
		raw, err := json.Marshal(terms)
		require.NoError(t, err)
		now := time.Now().Unix()
		request := protocol.AccessRequest{Actor: "actor", TaskID: product.ID, IdempotencyKey: "key", Payload: raw}
		var quote domain.Quote
		err = frameworkdb.RunInTx(ctx, database, func(tx frameworkdb.Tx) error {
			ctx := frameworkdb.TransactionContext(ctx, tx)
			prepared, err := actions[0].Handler.Prepare(ctx, gateway.ActionRequest{Request: request, TaskDeadline: now + 600})
			if err != nil {
				return err
			}
			result, err := prepared.Execute(ctx, gateway.ActionExecution{DecisionID: "q/" + product.ID, DecisionAt: now})
			if err != nil {
				return err
			}
			return json.Unmarshal(result.Payload, &quote)
		})
		require.NoError(t, err)
		require.Equal(t, product.UnitPriceMinor, quote.TotalAmountMinor)
		require.Equal(t, now+300, quote.ValidUntil)
		raw, err = json.Marshal(domain.OrderInput{Terms: terms, QuoteID: quote.QuoteID, AmountMinor: quote.TotalAmountMinor - 1})
		require.NoError(t, err)
		request.Payload = raw
		err = frameworkdb.RunInTx(ctx, database, func(tx frameworkdb.Tx) error {
			_, err := actions[1].Handler.Prepare(frameworkdb.TransactionContext(ctx, tx), gateway.ActionRequest{Request: request, TaskDeadline: now + 600})
			return err
		})
		require.True(t, registry.HasCode(err, domain.CodeAmount), "%v", err)
		orders, err := store.Orders(ctx, request.TaskID)
		require.NoError(t, err)
		require.Empty(t, orders)
	}
}

type dispatchOperations struct {
	domain.Operations
	completed map[string]bool
}

func (dispatchOperations) Check(_ context.Context, claim domain.Dispatch, active bool) error {
	if !active {
		return nil
	}
	switch claim.RunID {
	case "expired":
		return domain.ErrDispatchRetired
	case "suspended":
		return domain.ErrDispatchDeferred
	default:
		return nil
	}
}

func (ops dispatchOperations) Completed(_ context.Context, claim domain.Dispatch) (bool, error) {
	return ops.completed[claim.RunID], nil
}

func TestDispatchQueueSkipsInactiveWorkAndRejectsStaleCompletion(t *testing.T) {
	ctx := t.Context()
	db := testkit.OpenTestPool(t)
	require.NoError(t, postgres.ApplySchema(ctx, db))
	deployment := protocol.DigestBytes([]byte(t.Name()))
	store := postgres.NewWorkflowStore(db, deployment)
	const actor = "actor"
	operations := dispatchOperations{completed: map[string]bool{}}
	workflow := domain.Workflow{Repository: store, Operations: operations, Domain: "B", Deployment: deployment}
	identity := auth.MCPIdentity{Kind: auth.TokenActor, DomainID: "B", DeploymentID: deployment, SubjectDID: actor, TokenID: "actor-token"}
	for _, id := range []string{"suspended", "expired", "active"} {
		require.NoError(t, store.Enqueue(ctx, domain.Dispatch{Run: domain.Run{RunID: id, TaskID: "task-" + id},
			Phase: "EXECUTE", Actor: actor, GrantID: "grant-" + id}))
	}
	claim := func() domain.TaskAssignment {
		t.Helper()
		reply, err := workflow.InvokeTool(ctx, identity, domain.ToolCommand{Name: domain.ClaimTaskTool})
		require.NoError(t, err)
		return reply.Output.(domain.TaskAssignment)
	}
	finish := func(assignment domain.TaskAssignment, outcome domain.TaskOutcome) error {
		t.Helper()
		_, err := workflow.InvokeTool(ctx, identity, domain.ToolCommand{Name: domain.FinishTaskTool, Arguments: domain.FinishTaskArgs{
			RunID: assignment.RunID, TaskID: assignment.TaskID, LeaseID: assignment.LeaseID, Outcome: outcome,
		}})
		return err
	}
	retired := claim()
	require.Equal(t, "expired", retired.RunID)
	require.Contains(t, retired.Instructions, "reconcile_order")
	require.NoError(t, finish(retired, domain.TaskFailed))
	active := claim()
	require.Equal(t, "active", active.RunID)
	_, err := db.Exec(ctx, `UPDATE dispatches SET leased_until=clock_timestamp()-interval '1 second'
        WHERE deployment_id=$1 AND run_id=$2`, deployment, active.RunID)
	require.NoError(t, err)
	require.Empty(t, claim())
	makeDue := func(assignment domain.TaskAssignment) {
		t.Helper()
		_, err := db.Exec(ctx, `UPDATE dispatches SET available_at=clock_timestamp() WHERE deployment_id=$1 AND run_id=$2`, deployment, assignment.RunID)
		require.NoError(t, err)
	}
	// Each retry must become due before it can obtain a fresh lease.
	makeDue(retired)
	retiredAgain := claim()
	require.Equal(t, retired.RunID, retiredAgain.RunID)
	require.Contains(t, retiredAgain.Instructions, "reconcile_order")
	_, err = workflow.InvokeTool(ctx, identity, domain.ToolCommand{Name: domain.ReconcileOrderTool,
		Arguments: domain.ReconcileOrderArgs{ActorLease: domain.ActorLease{LeaseID: active.LeaseID}}})
	require.Equal(t, protocol.ErrCodePolicyDenied, registry.CodeOf(err))
	require.NoError(t, finish(retiredAgain, domain.TaskFailed))
	makeDue(active)
	reclaimed := claim()
	require.Equal(t, active.RunID, reclaimed.RunID)
	require.NotEqual(t, active.LeaseID, reclaimed.LeaseID)
	require.True(t, registry.HasCode(finish(active, domain.TaskFailed), protocol.ErrCodePolicyDenied))
	for _, lease := range []string{"", active.LeaseID} {
		reply, err := workflow.InvokeTool(ctx, identity, domain.ToolCommand{Name: domain.RequestQuoteTool,
			Arguments: domain.RequestQuoteArgs{ActorLease: domain.ActorLease{LeaseID: lease}}})
		require.Equal(t, protocol.ErrCodePolicyDenied, registry.CodeOf(err))
		require.Empty(t, reply.RunID)
	}
	require.Equal(t, reclaimed, claim())
	operations.completed[reclaimed.RunID] = true
	require.NoError(t, finish(reclaimed, domain.TaskCompleted))
}

func TestRunPaginationAndIndependentDecisionOwnership(t *testing.T) {
	ctx := t.Context()
	db := testkit.OpenTestPool(t)
	require.NoError(t, postgres.ApplySchema(ctx, db))
	deployment := protocol.DigestBytes([]byte(t.Name()))
	store := postgres.NewWorkflowStore(db, deployment)
	const owner = "owner"
	_, err := db.Exec(ctx, `INSERT INTO drafts (deployment_id,owner,draft_id,version,terms)
        SELECT $1,$2,'draft-'||i,1,'{}' FROM generate_series(1,101) i`, deployment, owner)
	require.NoError(t, err)
	_, err = db.Exec(ctx, `INSERT INTO runs (deployment_id,owner,run_id,draft_id,task_id,stage,details)
        SELECT $1,$2,'run-'||lpad(i::text,3,'0'),'draft-'||i,'task-'||i,'EXECUTE',
            jsonb_build_object('runId','run-'||lpad(i::text,3,'0'),'confirmedAt',CASE WHEN i=50 THEN 2 ELSE 1 END)
            FROM generate_series(1,101) i`, deployment, owner)
	require.NoError(t, err)
	first, err := store.Runs(ctx, owner, domain.RunFilter{})
	require.NoError(t, err)
	require.Len(t, first.Runs, 100)
	require.Equal(t, "run-050", first.Runs[0].RunID)
	require.Equal(t, "run-101", first.Runs[1].RunID)
	require.Equal(t, "run-002", first.Runs[99].RunID)
	require.NotNil(t, first.Next)
	last, err := store.Runs(ctx, owner, domain.RunFilter{Before: first.Next})
	require.NoError(t, err)
	require.Len(t, last.Runs, 1)
	require.Equal(t, "run-001", last.Runs[0].RunID)
	require.Nil(t, last.Next)
	match, err := store.Runs(ctx, owner, domain.RunFilter{Search: "RuN-001"})
	require.NoError(t, err)
	require.Equal(t, last.Runs, match.Runs)
	other, err := store.Runs(ctx, "other", domain.RunFilter{Search: "run-001"})
	require.NoError(t, err)
	require.Empty(t, other.Runs)
	owned, err := store.OwnsTask(ctx, owner, "task-101")
	require.NoError(t, err)
	require.True(t, owned)
	owned, err = store.OwnsTask(ctx, "other", "task-101")
	require.NoError(t, err)
	require.False(t, owned)
}

func TestDelegationPublicationAndRunStageCommitTogether(t *testing.T) {
	ctx := t.Context()
	db := testkit.OpenTestPool(t)
	require.NoError(t, postgres.ApplySchema(ctx, db))
	store := postgres.NewWorkflowStore(db, registry.Digest([]byte(t.Name())))
	const owner, actor = "owner", "actor"
	draft, err := store.SaveDraft(ctx, owner, domain.Draft{DraftID: "draft", ExpiresAt: time.Now().Add(time.Minute).Unix()})
	require.NoError(t, err)
	run, err := store.Confirm(ctx, owner, draft.DraftID, draft.Version, func(draft domain.Draft) (domain.Run, error) {
		return domain.Run{
			RunID: "run", DraftID: draft.DraftID, TaskID: "task", Task: draft, Stage: "DELIVER_G1", Status: "PENDING",
		}, nil
	})
	require.NoError(t, err)
	claim, found, err := store.ClaimRun(ctx, run.Stage, time.Minute)
	require.NoError(t, err)
	require.True(t, found)
	next := claim.Run
	next.Stage, next.Status, next.GrantRevision = "EXECUTE", "WAITING_AGENT", 1

	_, err = db.Exec(ctx, "ALTER TABLE dispatches ADD CHECK (actor <> 'blocked')")
	require.NoError(t, err)
	require.Error(t, store.PublishDelegation(ctx, claim, next, "blocked"))
	unchanged, err := store.Run(ctx, owner, run.RunID)
	require.NoError(t, err)
	require.Equal(t, run.Stage, unchanged.Stage)
	_, found, err = store.ClaimDispatch(ctx, actor, "token", time.Minute)
	require.NoError(t, err)
	require.False(t, found)

	require.NoError(t, store.PublishDelegation(ctx, claim, next, actor))
	queued, found, err := store.ClaimDispatch(ctx, actor, "token", time.Minute)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, next.Stage, queued.Stage)
	advanced, err := store.Run(ctx, owner, run.RunID)
	require.NoError(t, err)
	require.Equal(t, next, advanced)
	require.Error(t, store.PublishDelegation(ctx, claim, next, actor))
}
