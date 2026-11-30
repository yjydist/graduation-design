//go:build db

package dao_test

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"grad/platform/core/dao"
	"grad/platform/internal/testutil"
	"grad/platform/internal/walletmodel"
	"grad/protocol"
	"grad/protocol/registry"
)

func TestPostgresActionRepositoryParity(t *testing.T) {
	pool := testutil.OpenMigratedPool(t)
	depID := registry.Digest([]byte("dao-pg-dep"))
	now := time.Unix(1770000000, 0).UTC()
	repo := dao.NewPostgresActionRepository(pool, depID, func() time.Time { return now })
	assertActionRepositoryParity(t, repo, depID, now)
}

func TestPostgresApplyOrderOutcomeReceiptConcurrentSameKey(t *testing.T) {
	pool := testutil.OpenMigratedPool(t)
	ctx := t.Context()
	depID := registry.Digest([]byte("dao-pg-concurrent-receipt"))
	now := time.Unix(1770000000, 0).UTC()
	repo := dao.NewPostgresActionRepository(pool, depID, func() time.Time { return now })

	reqHash := registry.Digest([]byte("concurrent-receipt-req"))
	act, err := repo.BeginClientAction(ctx, "did:web:b.local:b1", "urn:grad:task:conc", protocol.ActionOrderCreate, "idem-conc", reqHash, `{}`)
	require.NoError(t, err)
	stopped, err := repo.StopClientActionSend(ctx, act.Actor, act.TaskID, act.Action, act.IdempotencyKey, "urn:grad:case:conc", `{}`)
	require.NoError(t, err)

	ordID := "urn:grad:order:conc"
	decID := "urn:grad:dec:conc"
	rec := protocol.OrderOutcomeReceipt{
		CaseID:             stopped.CaseID,
		CheckNo:            1,
		SendRevision:       stopped.SendRevision,
		DeploymentID:       depID,
		Actor:              act.Actor,
		TaskID:             act.TaskID,
		RequestHash:        reqHash,
		Outcome:            "CREATED",
		OrderID:            &ordID,
		CreationDecisionID: &decID,
		HistoricalStatus:   "MATCHED",
		AuditAt:            now.Unix(),
	}

	const workers = 6
	start := make(chan struct{})
	statuses := make([]string, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			app, aErr := repo.ApplyOrderOutcomeReceipt(ctx, rec, func(matched *walletmodel.ClientAction) (walletmodel.ReceiptMutation, error) {
				return walletmodel.ReceiptMutation{
					ResponseStatus: "RECONCILED",
					UpdateAction:   true,
					NewStatus:      walletmodel.ActionStatusReconciled,
					NewOutcome:     "CREATED",
					OrderID:        ordID,
					DecisionID:     decID,
					CaseID:         stopped.CaseID,
				}, nil
			})
			statuses[idx] = app.Status
			errs[idx] = aErr
		}(i)
	}
	close(start)
	wg.Wait()

	reconciledCount := 0
	replayCount := 0
	for i := range workers {
		require.NoError(t, errs[i], "worker %d should never fail with 23505/STATE_UNAVAILABLE", i)
		switch statuses[i] {
		case "RECONCILED":
			reconciledCount++
		case "IDEMPOTENT_REPLAY":
			replayCount++
		default:
			t.Fatalf("unexpected receipt status %q from worker %d", statuses[i], i)
		}
	}
	assert.Equal(t, 1, reconciledCount)
	assert.Equal(t, workers-1, replayCount)
}
