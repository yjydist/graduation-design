//go:build db

package dao_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"grad/platform/core/dao"
	"grad/platform/internal/testutil"
	m "grad/platform/internal/workbenchmodel"
	preg "grad/protocol/registry"
)

func TestWorkbenchLeasesFencePriorWorkers(t *testing.T) {
	ctx := t.Context()
	pool := testutil.OpenMigratedPool(t)
	const dep, domain, owner = "workbench-lease", "A", "buyer"
	run := m.Run{RunID: "run", TaskID: "task", Status: m.RunPending, Task: m.Draft{ExpiresAt: time.Now().Add(time.Hour).Unix()}}
	_, err := pool.Exec(ctx, `INSERT INTO workbench_runs(deployment_id,domain_id,owner_id,run_id,task_id,status,body)
		VALUES($1,$2,$3,$4,$5,$6,$7)`, dep, domain, owner, run.RunID, run.TaskID, run.Status, run)
	require.NoError(t, err)

	runs := dao.NewProcurementStore(pool, dep, domain)
	_, old, err := runs.ClaimRun(ctx, owner, run.RunID, true, time.Minute)
	require.NoError(t, err)
	require.NotEmpty(t, old)
	_, busy, err := runs.ClaimRun(ctx, owner, run.RunID, false, time.Minute)
	require.NoError(t, err)
	require.Empty(t, busy)
	_, err = pool.Exec(ctx, `UPDATE workbench_runs SET lease_until=clock_timestamp() WHERE deployment_id=$1`, dep)
	require.NoError(t, err)
	_, latest, err := runs.ClaimRun(ctx, owner, run.RunID, true, time.Minute)
	require.NoError(t, err)
	require.NotEmpty(t, latest)
	require.True(t, preg.HasCode(runs.SaveRun(ctx, owner, old, run), preg.ErrCodeStateChanged))
	require.NoError(t, runs.ReleaseRun(ctx, owner, run.RunID, old))
	require.NoError(t, runs.SaveRun(ctx, owner, latest, run))

	dispatch := dao.NewDispatchStore(pool, dep)
	first := m.DispatchStatusView{Status: m.RunPending, Receipt: "digest"}
	inserted, err := dispatch.AddDispatch(ctx, run, first)
	require.NoError(t, err)
	require.True(t, inserted)
	claim, err := dispatch.ClaimDispatch(ctx, run.RunID, true, time.Minute)
	require.NoError(t, err)
	require.NotEmpty(t, claim.Token)
	blocked, err := dispatch.ClaimDispatch(ctx, run.RunID, false, time.Minute)
	require.NoError(t, err)
	require.Empty(t, blocked.Token)
	_, err = pool.Exec(ctx, `UPDATE workbench_dispatch SET lease_until=clock_timestamp() WHERE deployment_id=$1`, dep)
	require.NoError(t, err)
	takeover, err := dispatch.ClaimDispatch(ctx, run.RunID, true, time.Minute)
	require.NoError(t, err)
	require.NotEmpty(t, takeover.Token)
	require.True(t, preg.HasCode(dispatch.SaveDispatch(ctx, run.RunID, claim.Token, first), preg.ErrCodeStateChanged))
	require.NoError(t, dispatch.ReleaseDispatch(ctx, run.RunID, claim.Token))
	require.NoError(t, dispatch.SaveDispatch(ctx, run.RunID, takeover.Token, m.DispatchStatusView{Status: m.RunDecided, Receipt: first.Receipt}))
}
