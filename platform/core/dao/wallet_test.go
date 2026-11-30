package dao_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"grad/platform/core/dao"
	"grad/platform/internal/walletmodel"
	"grad/protocol"
	"grad/protocol/registry"
)

func assertActionRepositoryParity(t *testing.T, repo walletmodel.ActionRepository, depID string, now time.Time) {
	t.Helper()
	ctx := context.Background()

	// 1. Missing lookups return walletmodel.ErrNotFound (never pgx.ErrNoRows).
	_, err := repo.GetClientActionByKey(ctx, "did:web:b.local:b1", "task-missing", protocol.ActionOrderCreate, "idem-missing")
	require.ErrorIs(t, err, walletmodel.ErrNotFound)

	_, err = repo.GetBoundQuote(ctx, depID, "did:web:b.local:b1", "task-missing", "qkey-missing")
	require.ErrorIs(t, err, walletmodel.ErrNotFound)

	err = repo.VerifyDispatchAllowed(ctx, "urn:grad:action:missing", 1)
	require.ErrorIs(t, err, walletmodel.ErrNotFound)

	_, err = repo.RecordClientActionChallenge(ctx, "urn:grad:action:missing", 1, "chal-1", "{}")
	require.ErrorIs(t, err, walletmodel.ErrNotFound)

	_, err = repo.StopClientActionSend(ctx, "did:web:b.local:b1", "task-missing", protocol.ActionOrderCreate, "idem-missing", "case-x", "")
	require.ErrorIs(t, err, walletmodel.ErrNotFound)

	err = repo.UpdateClientAction(ctx, "urn:grad:action:missing", walletmodel.ActionUpdate{Status: walletmodel.ActionStatusFailed, FailureCode: registry.ErrCodePolicyDenied})
	require.ErrorIs(t, err, walletmodel.ErrNotFound)

	// 2. Structured key isolation: keys containing '|' must never collide.
	reqHashA := registry.Digest([]byte("order-pipe-a"))
	reqHashB := registry.Digest([]byte("order-pipe-b"))
	actA, err := repo.BeginClientAction(ctx, "did:web:b.local:a|b", "c", protocol.ActionOrderCreate, "k1", reqHashA, `{"k":"a"}`)
	require.NoError(t, err)
	actB, err := repo.BeginClientAction(ctx, "did:web:b.local:a", "b|c", protocol.ActionOrderCreate, "k1", reqHashB, `{"k":"b"}`)
	require.NoError(t, err)
	assert.NotEqual(t, actA.ActionID, actB.ActionID)

	// 3. BeginClientAction idempotency & conflict detection.
	reqHash := registry.Digest([]byte("order-request-1"))
	act, err := repo.BeginClientAction(ctx, "did:web:b.local:b1", "task-1", protocol.ActionOrderCreate, "idem-1", reqHash, `{"ok":true}`)
	require.NoError(t, err)
	assert.Equal(t, walletmodel.ActionStatusOutcomeUnknown, act.Status)
	assert.Equal(t, int64(1), act.SendRevision)
	assert.Empty(t, act.ChallengeIDs)

	actReplay, err := repo.BeginClientAction(ctx, "did:web:b.local:b1", "task-1", protocol.ActionOrderCreate, "idem-1", reqHash, `{"ok":true}`)
	require.NoError(t, err)
	assert.Equal(t, act.ActionID, actReplay.ActionID)

	_, err = repo.BeginClientAction(ctx, "did:web:b.local:b1", "task-1", protocol.ActionOrderCreate, "idem-1", registry.Digest([]byte("other")), `{}`)
	require.Error(t, err)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeIdempotencyConflict))

	// 4. Challenge recording preserves original request_json and deduplicates challengeIds.
	chRec, err := repo.RecordClientActionChallenge(ctx, act.ActionID, 1, "chal-1", `{"override":true}`)
	require.NoError(t, err)
	assert.Equal(t, "chal-1", chRec.ChallengeID)
	assert.Equal(t, []string{"chal-1"}, chRec.ChallengeIDs)
	assert.Equal(t, `{"ok":true}`, chRec.RequestJSON)

	chRec2, err := repo.RecordClientActionChallenge(ctx, act.ActionID, 1, "chal-1", "")
	require.NoError(t, err)
	assert.Equal(t, []string{"chal-1"}, chRec2.ChallengeIDs)

	chRec3, err := repo.RecordClientActionChallenge(ctx, act.ActionID, 1, "chal-2", "")
	require.NoError(t, err)
	assert.Equal(t, []string{"chal-1", "chal-2"}, chRec3.ChallengeIDs)

	// Active revision passes VerifyDispatchAllowed; stale revision fails.
	require.NoError(t, repo.VerifyDispatchAllowed(ctx, act.ActionID, 1))
	err = repo.VerifyDispatchAllowed(ctx, act.ActionID, 99)
	require.Error(t, err)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeStateChanged))

	// 5. StopClientActionSend increments sendRevision once, rejects conflicting caseID, and blocks stale dispatch.
	stopped, err := repo.StopClientActionSend(ctx, "did:web:b.local:b1", "task-1", protocol.ActionOrderCreate, "idem-1", "case-1", "")
	require.NoError(t, err)
	assert.Equal(t, int64(2), stopped.SendRevision)
	assert.Equal(t, "case-1", stopped.CaseID)

	// Repeat stop with same caseID is idempotent and does not increment sendRevision again.
	stoppedAgain, err := repo.StopClientActionSend(ctx, "did:web:b.local:b1", "task-1", protocol.ActionOrderCreate, "idem-1", "case-1", "")
	require.NoError(t, err)
	assert.Equal(t, int64(2), stoppedAgain.SendRevision)

	// Conflicting caseID returns IDEMPOTENCY_CONFLICT.
	_, err = repo.StopClientActionSend(ctx, "did:web:b.local:b1", "task-1", protocol.ActionOrderCreate, "idem-1", "case-other", "")
	require.Error(t, err)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeIdempotencyConflict))

	// Stale revision is blocked by both VerifyDispatchAllowed and RecordClientActionChallenge.
	err = repo.VerifyDispatchAllowed(ctx, act.ActionID, 1)
	require.Error(t, err)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeStateChanged))

	_, err = repo.RecordClientActionChallenge(ctx, act.ActionID, 1, "chal-stale", "")
	require.Error(t, err)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeStateChanged))

	// 6. ApplyOrderOutcomeReceipt: rollback on decide error, atomic mutation, idempotent replay, conflict.
	orderID := "ord-123"
	decID := "dec-123"
	rec := protocol.OrderOutcomeReceipt{
		CaseID:             "case-1",
		CheckNo:            1,
		SendRevision:       2,
		DeploymentID:       depID,
		Actor:              "did:web:b.local:b1",
		TaskID:             "task-1",
		RequestHash:        reqHash,
		Outcome:            "CREATED",
		OrderID:            &orderID,
		CreationDecisionID: &decID,
		HistoricalStatus:   "MATCHED",
		AuditAt:            now.Unix(),
	}

	// Failing decide callback must not persist the receipt or mutate the action.
	_, err = repo.ApplyOrderOutcomeReceipt(ctx, rec, func(*walletmodel.ClientAction) (walletmodel.ReceiptMutation, error) {
		return walletmodel.ReceiptMutation{}, registry.NewError(protocol.ErrCodeBindingMismatch, "simulated domain reject")
	})
	require.Error(t, err)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeBindingMismatch))

	// Subsequent valid apply succeeds (proving prior failed attempt was rolled back).
	app, err := repo.ApplyOrderOutcomeReceipt(ctx, rec, func(matched *walletmodel.ClientAction) (walletmodel.ReceiptMutation, error) {
		require.NotNil(t, matched)
		assert.Equal(t, act.ActionID, matched.ActionID)
		return walletmodel.ReceiptMutation{
			ResponseStatus: "RECONCILED",
			UpdateAction:   true,
			NewStatus:      walletmodel.ActionStatusReconciled,
			NewOutcome:     "CREATED",
			OrderID:        orderID,
			DecisionID:     decID,
			CaseID:         "case-1",
		}, nil
	})
	require.NoError(t, err)
	assert.Equal(t, "RECONCILED", app.Status)
	assert.Equal(t, walletmodel.ActionStatusReconciled, app.ClientActionStatus)

	// Identical receipt replay returns IDEMPOTENT_REPLAY without calling decide.
	replayApp, err := repo.ApplyOrderOutcomeReceipt(ctx, rec, func(*walletmodel.ClientAction) (walletmodel.ReceiptMutation, error) {
		return walletmodel.ReceiptMutation{}, errors.New("decide must not be called on idempotent replay")
	})
	require.NoError(t, err)
	assert.Equal(t, "IDEMPOTENT_REPLAY", replayApp.Status)
	assert.Equal(t, walletmodel.ActionStatusReconciled, replayApp.ClientActionStatus)

	// Conflicting receipt for same (caseId, sendRevision, checkNo) returns IDEMPOTENCY_CONFLICT.
	otherOrder := "ord-999"
	conflictRec := rec
	conflictRec.OrderID = &otherOrder
	_, err = repo.ApplyOrderOutcomeReceipt(ctx, conflictRec, func(*walletmodel.ClientAction) (walletmodel.ReceiptMutation, error) {
		return walletmodel.ReceiptMutation{}, nil
	})
	require.Error(t, err)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeIdempotencyConflict))

	// Monotonic UpdateClientAction must never downgrade RECONCILED back to FAILED.
	require.NoError(t, repo.UpdateClientAction(ctx, act.ActionID, walletmodel.ActionUpdate{Status: walletmodel.ActionStatusFailed, FailureCode: registry.ErrCodePolicyDenied}))
	afterUpdate, err := repo.GetClientActionByKey(ctx, "did:web:b.local:b1", "task-1", protocol.ActionOrderCreate, "idem-1")
	require.NoError(t, err)
	assert.Equal(t, walletmodel.ActionStatusReconciled, afterUpdate.Status)
	assert.Equal(t, orderID, afterUpdate.OrderID)

	// 7. BoundQuote parity: save, identical replay, conflicting terms, lookup.
	bq := walletmodel.BoundQuote{
		DeploymentID:     depID,
		Actor:            "did:web:b.local:b1",
		TaskID:           "task-1",
		QuoteKey:         "qkey-1",
		QuoteID:          "urn:grad:quote:1",
		Currency:         "CNY",
		TotalAmountMinor: 80000,
	}
	matched, err := repo.SaveBoundQuote(ctx, bq)
	require.NoError(t, err)
	assert.True(t, matched)

	// Exact replay matches.
	matched, err = repo.SaveBoundQuote(ctx, bq)
	require.NoError(t, err)
	assert.True(t, matched)

	// Conflicting amount returns matched=false and preserves original quote terms.
	conflictBQ := bq
	conflictBQ.TotalAmountMinor = 99999
	matched, err = repo.SaveBoundQuote(ctx, conflictBQ)
	require.NoError(t, err)
	assert.False(t, matched)

	loadedBQ, err := repo.GetBoundQuote(ctx, depID, "did:web:b.local:b1", "task-1", "qkey-1")
	require.NoError(t, err)
	assert.Equal(t, bq, loadedBQ)

	// Invalid bound quote is rejected on both backends.
	_, err = repo.SaveBoundQuote(ctx, walletmodel.BoundQuote{DeploymentID: depID})
	require.Error(t, err)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeInvalidSchema))

	// 8. ListClientActions filters and sorts deterministically.
	listed, err := repo.ListClientActions(ctx, "did:web:b.local:b1", "task-1")
	require.NoError(t, err)
	require.Len(t, listed, 1)
	assert.Equal(t, act.ActionID, listed[0].ActionID)
}

func TestMemoryActionRepositoryParity(t *testing.T) {
	t.Parallel()
	depID := registry.Digest([]byte("dao-mem-dep"))
	now := time.Unix(1770000000, 0).UTC()
	repo := dao.NewMemoryActionRepository(depID, func() time.Time { return now })
	assertActionRepositoryParity(t, repo, depID, now)
}
