package bootstrap

import (
	"context"
	"fmt"
	"time"

	"grad/platform/core/dao"
	"grad/platform/core/ledger/fabric"
	"grad/platform/seed"
	"grad/protocol/registry"
)

// Ledger is the lifecycle facade for a configured Fabric registry instance.
type Ledger struct {
	instance *fabric.Instance
}

// OpenLedger validates the instance directory and binds the registry topology.
func OpenLedger(dir string) (*Ledger, error) {
	instance, err := seed.OpenInstance(dir)
	if err != nil {
		return nil, err
	}
	return &Ledger{instance: instance}, nil
}

// Deploy installs and initializes the registry chaincode for the configured instance.
func (l *Ledger) Deploy(ctx context.Context, retryInit bool) (*fabric.Deployment, error) {
	return seed.DeployInstance(ctx, l.instance, retryInit)
}

// Seed loads the deployment and PostgreSQL pool, validates the
// Domain C read peer, and generates fixtures, anchor on Fabric,
// and sync delivery outboxes.
func (l *Ledger) Seed(ctx context.Context) (*seed.SeedReport, error) {
	inst := l.instance
	dep, err := inst.LoadDeployment()
	if err != nil {
		return nil, err
	}
	db, err := inst.Database(ctx)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	p, err := inst.ReadPeer()
	if err != nil {
		return nil, err
	}
	defer p.Close()
	if err := dep.ValidatePeer(ctx, p); err != nil {
		return nil, err
	}
	return seed.Seed(ctx, inst, db, dep)
}

// InvokeOperation submits or idempotently resumes a durable original-txID
// Fabric registry operation from raw JSON input against inst.
func (l *Ledger) InvokeOperation(
	ctx context.Context,
	key, role, method string,
	raw []byte,
) (*fabric.Operation, error) {
	inst := l.instance
	dep, err := inst.LoadDeployment()
	if err != nil {
		return nil, err
	}
	db, err := inst.Database(ctx)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	if err := dao.Up(ctx, db); err != nil {
		return nil, err
	}
	return fabric.NewJournal(inst, db, dep.DeploymentID).SubmitOrResume(ctx, dep, key, role, method, raw)
}

// InspectOperation queries or recovers an existing durable original-txID
// Fabric registry operation by key against inst.
func (l *Ledger) InspectOperation(ctx context.Context, key string) (*fabric.Operation, error) {
	inst := l.instance
	dep, err := inst.LoadDeployment()
	if err != nil {
		return nil, err
	}
	db, err := inst.Database(ctx)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	if err := dao.Up(ctx, db); err != nil {
		return nil, err
	}
	return fabric.NewJournal(inst, db, dep.DeploymentID).QueryOrRecover(ctx, dep, key)
}

// CheckRegistryAccess starts an online Fabric view with the requested probe cadence,
// waits for a fresh original probe, and returns the assembled grant snapshot from the peer.
func (l *Ledger) CheckRegistryAccess(
	ctx context.Context,
	grantID, probeRole string,
	probeInterval, probeLifetime time.Duration,
) (*fabric.RawSnapshot, error) {
	inst := l.instance
	if probeRole == "" {
		probeRole = "probe1"
	}
	if probeInterval <= 0 {
		probeInterval = registry.ProbeInterval
	}
	if probeLifetime <= 0 {
		probeLifetime = registry.ProbeLifetime
	}
	if (probeRole != "probe1" && probeRole != "probe2") || probeInterval < 100*time.Millisecond || probeLifetime < probeInterval {
		return nil, fmt.Errorf("invalid probe configuration (role=%q interval=%s lifetime=%s)", probeRole, probeInterval, probeLifetime)
	}
	d, err := inst.LoadDeployment()
	if err != nil {
		return nil, err
	}
	if grantID == "" {
		f, err := seed.LoadFixtures(inst)
		if err != nil {
			return nil, err
		}
		grantID = f.G1.ID
	}
	db, err := inst.Database(ctx)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	if err := dao.Up(ctx, db); err != nil {
		return nil, err
	}
	rt := &fabric.Online{
		View:      fabric.View{DB: db, Deployment: d},
		Instance:  inst,
		Role:      probeRole,
		Interval:  probeInterval,
		TimeLimit: probeLifetime,
	}
	stop, err := rt.Start(ctx)
	if err != nil {
		return nil, err
	}
	defer stop()

	return rt.WaitOnline(ctx, grantID)
}

// InspectHistory reconstructs an immutable historical Fabric view snapshot for grantID at blockNo.
func (l *Ledger) InspectHistory(ctx context.Context, grantID string, blockNo int64) (*fabric.RawSnapshot, error) {
	inst := l.instance
	if blockNo < 0 {
		return nil, fmt.Errorf("inspect requires a non-negative block number")
	}
	d, err := inst.LoadDeployment()
	if err != nil {
		return nil, err
	}
	if grantID == "" {
		f, err := seed.LoadFixtures(inst)
		if err != nil {
			return nil, err
		}
		grantID = f.G1.ID
	}
	db, err := inst.Database(ctx)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	if err := dao.Up(ctx, db); err != nil {
		return nil, err
	}
	v := fabric.View{DB: db, Deployment: d}
	n := uint64(blockNo)
	return v.RawSnapshot(ctx, grantID, &n, nil, nil)
}
