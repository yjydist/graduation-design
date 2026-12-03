// Package ledger defines backend-agnostic state-source contracts and the shared
// fixed-height / fixed-revision dependency closure assembler.
package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"grad/protocol"
	"grad/protocol/registry"
)

const (
	// SourceFabric identifies a Hyperledger Fabric backed PostgreSQL state view.
	SourceFabric = "fabric"
	// SourceCentralized identifies a primary-database centralized registry state source.
	SourceCentralized = "centralized"
)

var (
	// ErrStale indicates that no unexpired original liveness probe has been applied to the view.
	ErrStale = errors.New("no applied original probe within its deadline")
	// ErrUnavailable indicates that the state view has not been continuously replayed or is missing dependencies.
	ErrUnavailable = errors.New("view requires trusted continuous replay")
	// ErrHistoryUnavailable indicates that the requested historical block height is unavailable or has gaps.
	ErrHistoryUnavailable = errors.New("historical block range unavailable")
	// ErrDeploymentMismatch indicates that the peer or persisted state disagrees with the pinned deployment manifest.
	ErrDeploymentMismatch = errors.New("DEPLOYMENT_MISMATCH")
	// ErrRecordNotFound indicates that a queried registry record does not exist at the current snapshot height/revision.
	ErrRecordNotFound = errors.New("registry record not found")
)

// ProbeLease records the original liveness probe metadata and monotonic clock deadline
// associated with a consistent Fabric state snapshot.
type ProbeLease struct {
	TxID           string    `json:"txId,omitempty"`
	ProbeBlock     uint64    `json:"probeBlockNumber,omitempty"`
	SentAt         time.Time `json:"sentAt,omitempty"`
	Deadline       time.Time `json:"deadline,omitempty"`
	SentMonoNs     int64     `json:"sentMonoNs,omitempty"`
	DeadlineMonoNs int64     `json:"deadlineMonoNs,omitempty"`
	CheckedMonoNs  int64     `json:"checkedMonoNs,omitempty"`
}

// FabricCheckpoint captures the committed Fabric block coordinate and optional
// original liveness probe lease for a Fabric-backed StateSnapshot.
// Historical snapshots leave Probe nil.
type FabricCheckpoint struct {
	BlockNumber int64       `json:"blockNumber"`
	BlockHash   string      `json:"blockHash"`
	Probe       *ProbeLease `json:"probe,omitempty"`
}

// CentralSnapshotMeta captures the primary-database revision and read timestamp
// of a centralized registry StateSnapshot.
type CentralSnapshotMeta struct {
	Revision    int64     `json:"revision"`
	StateReadAt time.Time `json:"stateReadAt"`
}

// FreshnessCheck is the discriminated result returned by StateSource.CheckFresh.
// Exactly one backend-specific field is populated according to StateSource.
type FreshnessCheck struct {
	StateSource string               `json:"stateSource"`
	FabricProbe *ProbeLease          `json:"fabricProbe,omitempty"`
	Centralized *CentralSnapshotMeta `json:"centralized,omitempty"`
}

// StateSnapshot holds a fixed-height (Fabric) or fixed-revision (Centralized) consistent
// registry snapshot with all records read from the same committed state.
// Exactly one of Fabric or Centralized is populated according to StateSource.
type StateSnapshot struct {
	DeploymentID string                 `json:"deploymentId"`
	StateSource  string                 `json:"stateSource"`
	Fabric       *FabricCheckpoint      `json:"fabric,omitempty"`
	Centralized  *CentralSnapshotMeta   `json:"centralized,omitempty"`
	Snapshot     *protocol.SnapshotView `json:"snapshot,omitempty"`
}

// StateSource provides consistent snapshot reads, lock-then-recheck checkpoint verification
// inside the transaction attached to ctx, and backend-appropriate freshness checks without exposing
// concrete database drivers or Fabric-specific probe types on non-Fabric backends.
type StateSource interface {
	AssembleSnapshot(ctx context.Context, leafGrantID string, now time.Time) (*StateSnapshot, error)
	LockCheckpoint(ctx context.Context, original *StateSnapshot) (bool, error)
	CheckFresh(ctx context.Context, original *StateSnapshot) (FreshnessCheck, error)
}

// HistoricalStateSource reconstructs historical snapshots at a specific committed block
// height and locates deactivation blocks for post-hoc audit (h < r).
type HistoricalStateSource interface {
	AssembleHistoricalSnapshot(ctx context.Context, leafGrantID string, blockNo int64, now time.Time) (*StateSnapshot, error)
	FindInactiveBlock(ctx context.Context, kind, id string, afterBlock int64) (blockNo int64, txID string, found bool, err error)
}

// OperationUpdate persists the latest observation of the original ledger
// transaction. It may be called repeatedly with the same observation.
type OperationUpdate func(stage, status, txID string, commit *CommitEvidence, failure *string, delivered bool) error

// RegistryWriter submits admitted operations under their original idempotency
// keys and retrieves current record revisions for admission checks.
type RegistryWriter interface {
	CurrentRevision(ctx context.Context, kind, id string) (revision uint64, found bool, err error)
	SubmitAsync(ctx context.Context, key, operationID string, caller registry.Management, method string, input json.RawMessage, onUpdate OperationUpdate)
}
