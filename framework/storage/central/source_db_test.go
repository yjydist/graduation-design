//go:build db

package central

import (
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"grad/framework/ledger"
	"grad/framework/storage/postgres"
	"grad/framework/testkit"
	"grad/protocol"
	"grad/protocol/registry"
)

func TestMain(m *testing.M) {
	os.Exit(testkit.RunWithPostgres(m))
}

func TestCentralSourceLifecycleAndLocking(t *testing.T) {
	pool := testkit.OpenMigratedPool(t)
	ctx := t.Context()

	initial := sampleCentralSnapshot()
	src, err := Initialize(ctx, pool, initial)
	require.NoError(t, err)

	// 1. AssembleSnapshot under concurrent Update keeps REPEATABLE READ revision 1.
	updated := false
	src.AfterRead = func() {
		err := src.Update(ctx, 1, func(v *protocol.SnapshotView) error {
			g := v.Grants["g1"]
			g.Status = registry.Revoked
			g.Revision = 2
			v.Grants["g1"] = g
			return nil
		})
		require.NoError(t, err)
		updated = true
	}

	snap1, err := src.AssembleSnapshot(ctx, "g1", time.Now().UTC())
	src.AfterRead = nil
	require.NoError(t, err)
	require.True(t, updated)
	assert.Equal(t, ledger.SourceCentralized, snap1.StateSource)
	assert.Nil(t, snap1.Fabric)
	require.NotNil(t, snap1.Centralized)
	assert.Equal(t, int64(1), snap1.Centralized.Revision)
	assert.Equal(t, registry.Active, snap1.Snapshot.Grants["g1"].Status)

	// 2. Stale expected revision on Update returns STATE_CHANGED.
	err = src.Update(ctx, 1, func(v *protocol.SnapshotView) error { return nil })
	require.Error(t, err)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeStateChanged))

	// 3. LockCheckpoint returns false for stale snap1 and true for fresh snap2 using postgres.Tx.
	require.NoError(t, postgres.RunInTx(ctx, pool, func(tx postgres.Tx) error {
		same, err := src.LockCheckpoint(postgres.TransactionContext(ctx, tx), snap1)
		require.NoError(t, err)
		assert.False(t, same)
		return nil
	}))

	snap2, err := src.AssembleSnapshot(ctx, "g1", time.Now().UTC())
	require.NoError(t, err)
	require.NotNil(t, snap2.Centralized)
	assert.Equal(t, int64(2), snap2.Centralized.Revision)
	assert.Equal(t, registry.Revoked, snap2.Snapshot.Grants["g1"].Status)

	require.NoError(t, postgres.RunInTx(ctx, pool, func(tx postgres.Tx) error {
		same, err := src.LockCheckpoint(postgres.TransactionContext(ctx, tx), snap2)
		require.NoError(t, err)
		assert.True(t, same)
		return nil
	}))

	// 4. Readiness snapshot (empty leafGrantID) succeeds and CheckFresh validates centralized metadata without ProbeLease.
	readySnap, err := src.AssembleSnapshot(ctx, "", time.Now().UTC())
	require.NoError(t, err)
	assert.Contains(t, readySnap.Snapshot.Domains, "A")
	assert.Contains(t, readySnap.Snapshot.Domains, "C")
	fresh, err := src.CheckFresh(ctx, readySnap)
	require.NoError(t, err)
	assert.Equal(t, ledger.SourceCentralized, fresh.StateSource)
	assert.Nil(t, fresh.FabricProbe)
	require.NotNil(t, fresh.Centralized)
	assert.Equal(t, int64(2), fresh.Centralized.Revision)

	err = src.Update(ctx, 2, func(v *protocol.SnapshotView) error {
		delete(v.AuthModeRules, registry.ModeResourcePreauth)
		return nil
	})
	require.ErrorIs(t, err, ledger.ErrDeploymentMismatch)
	unchanged, err := src.AssembleSnapshot(ctx, "g1", time.Now().UTC())
	require.NoError(t, err)
	assert.Equal(t, int64(2), unchanged.Centralized.Revision)
	assert.Contains(t, unchanged.Snapshot.AuthModeRules, registry.ModeResourcePreauth)
}
