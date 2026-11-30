// Package fabricregistry binds the registry domain's read ports to Fabric.
package fabricregistry

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"grad/platform/core/ledger"
	"grad/platform/core/ledger/fabric"
	"grad/protocol"
	preg "grad/protocol/registry"
)

// GrantLedger supplies fixed-height state and original transaction evidence.
type GrantLedger struct {
	db         *pgxpool.Pool
	deployment *fabric.Deployment
	view       fabric.View
	state      *fabric.StateProvider
}

func NewGrantLedger(db *pgxpool.Pool, deployment *fabric.Deployment) *GrantLedger {
	return &GrantLedger{
		db: db, deployment: deployment,
		view:  fabric.View{DB: db, Deployment: deployment},
		state: fabric.NewStateProvider(db, deployment, nil),
	}
}

func (g *GrantLedger) ReadRecords(ctx context.Context, keys []string) (*ledger.RegistryReadback, error) {
	return fabric.ReadAppliedRegistry(ctx, g.db, g.deployment, keys)
}

func (g *GrantLedger) GrantSnapshot(ctx context.Context, grantID string, now time.Time) (*protocol.SnapshotView, error) {
	head, err := g.view.Head(ctx, g.db, false)
	if err != nil {
		return nil, err
	}
	if head == nil || head.Number == 0 {
		return nil, preg.NewError(preg.ErrCodeMaterialNotSynced, "registry checkpoint has not reached grant registration")
	}
	state, err := g.state.AssembleHistoricalSnapshot(ctx, grantID, int64(head.Number), now)
	if err != nil {
		return nil, err
	}
	return state.Snapshot, nil
}

func (g *GrantLedger) AppliedVersionValue(ctx context.Context, key, txID string, blockNo int64, blockHash string, txIndex int) ([]byte, bool, error) {
	return g.view.AppliedVersionValue(ctx, key, txID, blockNo, blockHash, txIndex)
}

func (g *GrantLedger) FirstVersionCommit(ctx context.Context, key string, maxBlock uint64) (string, int64, bool, error) {
	return g.view.FirstVersionCommit(ctx, key, maxBlock)
}
