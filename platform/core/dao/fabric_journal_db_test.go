//go:build db

package dao_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"grad/platform/core/dao"
	"grad/platform/internal/testutil"
)

func TestFabricOperationLeaseFencesReclaimedJournal(t *testing.T) {
	ctx := t.Context()
	pool := testutil.OpenMigratedPool(t)
	const deployment = "fabric-operation-lease"
	const key = "original"
	claim, err := dao.ClaimFabricOperation(ctx, pool, deployment, key, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, claim)
	require.NoError(t, claim.Save(ctx, []byte(`{"txId":"original"}`)))

	require.NoError(t, claim.Renew(ctx, 2*time.Minute))
	redundant, err := dao.ClaimFabricOperation(ctx, pool, deployment, key, time.Minute)
	require.NoError(t, err)
	require.Nil(t, redundant)

	_, err = pool.Exec(ctx, `UPDATE fabric_operation_leases SET expires_at=clock_timestamp()
		WHERE deployment=$1 AND operation_key=$2`, deployment, key)
	require.NoError(t, err)
	reclaimed, err := dao.ClaimFabricOperation(ctx, pool, deployment, key, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, reclaimed)
	require.Error(t, claim.Renew(ctx, time.Minute))
	require.Error(t, claim.Save(ctx, []byte(`{"txId":"stale"}`)))
	require.NoError(t, claim.Release(ctx))

	var txID string
	require.NoError(t, pool.QueryRow(ctx, `SELECT data->>'txId' FROM fabric_operation
		WHERE deployment=$1 AND operation_key=$2`, deployment, key).Scan(&txID))
	require.Equal(t, "original", txID)
	require.NoError(t, reclaimed.Save(ctx, []byte(`{"txId":"original","status":"CONFIRMED"}`)))
	require.NoError(t, reclaimed.Release(ctx))
}
