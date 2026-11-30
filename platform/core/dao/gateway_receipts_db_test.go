//go:build db

package dao_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"grad/platform/core/dao"
	"grad/platform/internal/gatewaymodel"
	"grad/platform/internal/testutil"
	"grad/protocol"
)

func TestGatewayReceiptLeaseTakeover(t *testing.T) {
	pool := testutil.OpenMigratedPool(t)
	ctx := t.Context()
	store := dao.NewGatewayReceipts(pool)
	key := gatewaymodel.ReceiptKey{DeploymentID: "deployment", CaseID: "case", SendRevision: 2, CheckNo: 5}
	receipt := protocol.OrderOutcomeReceipt{
		DeploymentID: key.DeploymentID, CaseID: key.CaseID, SendRevision: key.SendRevision,
		CheckNo: key.CheckNo, RequestHash: "request", Outcome: "UNKNOWN",
	}
	_, err := pool.Exec(ctx, `INSERT INTO order_outcome_outbox
		(deployment_id, case_id, send_revision, check_no, receipt_json) VALUES ($1,$2,$3,$4,$5)`,
		key.DeploymentID, key.CaseID, key.SendRevision, key.CheckNo, receipt)
	require.NoError(t, err)

	first, err := store.ClaimReceipt(ctx, key, time.Minute)
	require.NoError(t, err)
	require.NotEmpty(t, first.Token)
	require.Equal(t, receipt, first.Receipt)
	blocked, err := store.ClaimReceipt(ctx, key, time.Minute)
	require.NoError(t, err)
	require.Empty(t, blocked.Token)
	require.False(t, blocked.Delivered)

	_, err = pool.Exec(ctx, `UPDATE order_outcome_delivery_leases SET expires_at=clock_timestamp()
		WHERE deployment_id=$1 AND case_id=$2 AND send_revision=$3 AND check_no=$4`,
		key.DeploymentID, key.CaseID, key.SendRevision, key.CheckNo)
	require.NoError(t, err)
	finished, err := store.FinishReceipt(ctx, key, first.Token, true, "")
	require.NoError(t, err)
	require.False(t, finished)

	second, err := store.ClaimReceipt(ctx, key, time.Minute)
	require.NoError(t, err)
	require.NotEmpty(t, second.Token)
	require.NotEqual(t, first.Token, second.Token)
	require.Equal(t, receipt, second.Receipt)
	finished, err = store.FinishReceipt(ctx, key, first.Token, true, "")
	require.NoError(t, err)
	require.False(t, finished)
	finished, err = store.FinishReceipt(ctx, key, second.Token, true, "")
	require.NoError(t, err)
	require.True(t, finished)

	confirmed, err := store.ClaimReceipt(ctx, key, time.Minute)
	require.NoError(t, err)
	require.True(t, confirmed.Delivered)
	require.Empty(t, confirmed.Token)
	var attempts, leases int
	require.NoError(t, pool.QueryRow(ctx, `SELECT attempts FROM order_outcome_outbox`).Scan(&attempts))
	require.Equal(t, 2, attempts)
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM order_outcome_delivery_leases`).Scan(&leases))
	require.Zero(t, leases)
}
