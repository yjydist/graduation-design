package fabric

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"reflect"
	"strings"
	"sync"
	"time"

	pb "github.com/hyperledger/fabric-protos-go-apiv2/peer"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"grad/framework/ledger"
	"grad/framework/storage/postgres"
	"grad/protocol"
	"grad/protocol/registry"
)

var (
	_ ledger.StateSource           = (*StateProvider)(nil)
	_ ledger.HistoricalStateSource = (*StateProvider)(nil)
)

// RowReader abstracts *pgxpool.Pool, *pgxpool.Conn, and postgres.Tx for single-row queries.
type RowReader interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// View manages continuous full-block replay and fixed-height reads against PostgreSQL fabric_* tables.
type View struct {
	DB         *pgxpool.Pool
	Deployment *Deployment
}

// OpenView ensures the schema is migrated and returns a View bound to db and d.
func OpenView(ctx context.Context, db *pgxpool.Pool, d *Deployment) (*View, error) {
	if err := postgres.Up(ctx, db); err != nil {
		return nil, err
	}
	return &View{DB: db, Deployment: d}, nil
}

// Head returns the highest continuously applied block checkpoint for this deployment.
func (v View) Head(ctx context.Context, q RowReader, lock bool) (*Point, error) {
	stmt := "SELECT block_no, hash FROM fabric_head WHERE deployment=$1"
	if lock {
		stmt += " FOR UPDATE"
	}
	var h Point
	err := q.QueryRow(ctx, stmt, v.Deployment.DeploymentID).Scan(&h.Number, &h.Hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &h, err
}

// Apply atomically persists a validated block, its VALID KV versions, fabric_current state,
// and the advancing fabric_head checkpoint in one PostgreSQL transaction.
func (v View) Apply(ctx context.Context, b *Block, beforeCommit func() error) error {
	_, err := v.apply(ctx, b, beforeCommit)
	return err
}

// apply returns a transition event after a new checkpoint commits. An already
// applied block is verified but produces no new transition.
func (v View) apply(ctx context.Context, b *Block, beforeCommit func() error) (*BlockAppliedEvent, error) {
	if b.Number > math.MaxInt64 {
		return nil, fmt.Errorf("unsupported block number")
	}
	if b.ChannelID != "" && b.ChannelID != v.Deployment.ChannelID {
		return nil, fmt.Errorf("%w: block %d channel %q", ledger.ErrDeploymentMismatch, b.Number, b.ChannelID)
	}
	if b.Number == 0 && (b.Hash != v.Deployment.GenesisHash || b.ConfigDigest != v.Deployment.ConfigDigest) ||
		b.ConfigDigest != "" && b.ConfigDigest != v.Deployment.ConfigDigest {
		return nil, fmt.Errorf("%w: channel configuration at %d", ledger.ErrDeploymentMismatch, b.Number)
	}
	for _, tx := range b.Transactions {
		if tx.DefinitionChange && (tx.ID != v.Deployment.DefinitionTxID || b.Point != v.Deployment.DefinitionBlock) {
			return nil, fmt.Errorf("%w: registry definition at %d", ledger.ErrDeploymentMismatch, b.Number)
		}
	}
	if b.Number == v.Deployment.DefinitionBlock.Number && b.Point != v.Deployment.DefinitionBlock ||
		b.Number == v.Deployment.InitBlock.Number && b.Point != v.Deployment.InitBlock {
		return nil, fmt.Errorf("%w: pinned definition or initialization block", ledger.ErrDeploymentMismatch)
	}
	raw, err := proto.Marshal(b.raw)
	if err != nil {
		return nil, err
	}
	var applied *BlockAppliedEvent
	err = postgres.RunInTx(ctx, v.DB, func(tx postgres.Tx) error {
		// Ensure one row can serialize concurrent consumers even before block zero.
		if _, err := tx.Exec(ctx, "INSERT INTO fabric_head VALUES($1,-1,'') ON CONFLICT DO NOTHING", v.Deployment.DeploymentID); err != nil {
			return err
		}
		var last int64
		var hash string
		if err := tx.QueryRow(ctx, "SELECT block_no, hash FROM fabric_head WHERE deployment=$1 FOR UPDATE", v.Deployment.DeploymentID).Scan(&last, &hash); err != nil {
			return err
		}
		if int64(b.Number) <= last {
			var stored []byte
			if err := tx.QueryRow(ctx, "SELECT data FROM fabric_block WHERE deployment=$1 AND block_no=$2", v.Deployment.DeploymentID, b.Number).Scan(&stored); err != nil {
				return fmt.Errorf("stored block %d missing: %w", b.Number, err)
			}
			if !compareCheckpoint(stored, b) {
				return fmt.Errorf("conflicting already applied block %d", b.Number)
			}
			return nil
		}
		if int64(b.Number) != last+1 || b.Parent != hash {
			return fmt.Errorf("missing or divergent block after %d/%s", last, hash)
		}
		if _, err := tx.Exec(ctx, "INSERT INTO fabric_block VALUES($1,$2,$3,$4,$5)", v.Deployment.DeploymentID, b.Number, b.Hash, b.Parent, raw); err != nil {
			return err
		}
		for _, source := range b.Transactions {
			if source.code != pb.TxValidationCode_VALID {
				continue
			}
			for _, w := range source.writes {
				var value []byte
				if !w.IsDelete {
					value = w.Value
				}
				if _, err := tx.Exec(ctx, "INSERT INTO fabric_version VALUES($1,$2,$3,$4,$5,$6)",
					v.Deployment.DeploymentID, w.Key, b.Number, source.Index, source.ID, value); err != nil {
					return err
				}
				if w.IsDelete {
					_, err = tx.Exec(ctx, "DELETE FROM fabric_current WHERE deployment=$1 AND key=$2", v.Deployment.DeploymentID, w.Key)
				} else {
					_, err = tx.Exec(ctx, `INSERT INTO fabric_current VALUES($1,$2,$3)
					ON CONFLICT(deployment,key) DO UPDATE SET value=EXCLUDED.value`, v.Deployment.DeploymentID, w.Key, w.Value)
				}
				if err != nil {
					return err
				}
			}
		}
		if beforeCommit != nil {
			if err := beforeCommit(); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, "UPDATE fabric_head SET block_no=$2, hash=$3 WHERE deployment=$1", v.Deployment.DeploymentID, b.Number, b.Hash); err != nil {
			return err
		}
		// Stamp the checkpoint transition on the reader's host clock before
		// commit can make the checkpoint visible to a concurrent snapshot.
		applied = &BlockAppliedEvent{BlockNumber: b.Number, BlockHash: b.Hash, AppliedAt: time.Now().UTC()}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return applied, nil
}

// RawSnapshot represents the raw JSON records assembled at a fixed block height or online head.
type RawSnapshot struct {
	DeploymentID string `json:"deploymentId"`
	Mode         string `json:"mode"`
	Point
	GrantID string                     `json:"grantId"`
	Grants  []registry.Grant           `json:"grants"`
	Records map[string]json.RawMessage `json:"records"`
	Probe   *ProbeEvidence             `json:"probe,omitempty"`
}

// fabricSQLReader adapts a PostgreSQL REPEATABLE READ transaction over fabric_current
// or fabric_version to the shared ledger.StateReader interface. Every database or scan
// error is returned immediately without swallowing.
type fabricSQLReader struct {
	ctx             context.Context
	tx              postgres.Tx
	deploymentID    string
	historicalBlock *uint64
}

func (r fabricSQLReader) ReadRecord(key string) ([]byte, error) {
	var raw []byte
	var err error
	if r.historicalBlock != nil {
		err = r.tx.QueryRow(r.ctx, `SELECT value FROM fabric_version WHERE deployment=$1 AND key=$2 AND block_no<=$3
			ORDER BY block_no DESC, tx_index DESC LIMIT 1`, r.deploymentID, key, *r.historicalBlock).Scan(&raw)
	} else {
		err = r.tx.QueryRow(r.ctx, "SELECT value FROM fabric_current WHERE deployment=$1 AND key=$2", r.deploymentID, key).Scan(&raw)
	}
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && len(raw) == 0) {
		return nil, ledger.ErrRecordNotFound
	}
	if err != nil {
		return nil, err
	}
	return raw, nil
}

func (r fabricSQLReader) ListPrefix(prefix string) (map[string][]byte, error) {
	var rows pgx.Rows
	var err error
	if r.historicalBlock != nil {
		rows, err = r.tx.Query(r.ctx, `SELECT DISTINCT ON (key) key, value FROM fabric_version
			WHERE deployment=$1 AND starts_with(key, $2) AND block_no <= $3
			ORDER BY key, block_no DESC, tx_index DESC`, r.deploymentID, prefix, *r.historicalBlock)
	} else {
		rows, err = r.tx.Query(r.ctx, `SELECT key, value FROM fabric_current
			WHERE deployment=$1 AND starts_with(key, $2) ORDER BY key`, r.deploymentID, prefix)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string][]byte)
	for rows.Next() {
		var key string
		var val []byte
		if err := rows.Scan(&key, &val); err != nil {
			return nil, err
		}
		out[key] = val
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func readVerifiedBootstrap(reader ledger.StateReader, expected registry.Bootstrap, expectedDigest string) (registry.Bootstrap, []byte, error) {
	raw, err := reader.ReadRecord(registry.BootstrapKey)
	if errors.Is(err, ledger.ErrRecordNotFound) {
		return registry.Bootstrap{}, nil, registry.NewErrorWithAliases(
			protocol.ErrCodeStateUnavailable,
			"missing dependency bootstrap",
			registry.ErrCodeMissingDependency,
		)
	}
	if err != nil {
		return registry.Bootstrap{}, nil, registry.WrapError(protocol.ErrCodeStateUnavailable, "read view bootstrap", err)
	}
	var boot registry.Bootstrap
	if err := json.Unmarshal(raw, &boot); err != nil {
		return registry.Bootstrap{}, nil, registry.WrapError(protocol.ErrCodeStateUnavailable, "decode view bootstrap", err)
	}
	if !reflect.DeepEqual(boot, expected) || (expectedDigest != "" && registry.Digest(raw) != expectedDigest) {
		return registry.Bootstrap{}, nil, registry.WrapError(protocol.ErrCodeStateUnavailable, "view bootstrap mismatch", ledger.ErrDeploymentMismatch)
	}
	return boot, raw, nil
}

// verifyApprovedModes checks the mode rules used in a reconstructed snapshot
// against the immutable initialization manifest from that same view.
func verifyApprovedModes(actual map[string]registry.AuthModeRule, approved []registry.AuthModeRule, all bool) error {
	expected := make(map[string]registry.AuthModeRule, len(approved))
	for _, rule := range approved {
		expected[rule.ModeID] = rule
	}
	if all && len(actual) != len(expected) {
		return registry.WrapError(protocol.ErrCodeStateUnavailable, "view mode list mismatch", ledger.ErrDeploymentMismatch)
	}
	for id, rule := range actual {
		if !reflect.DeepEqual(rule, expected[id]) {
			return registry.WrapError(protocol.ErrCodeStateUnavailable, fmt.Sprintf("view mode %q mismatch", id), ledger.ErrDeploymentMismatch)
		}
	}
	return nil
}

// RawSnapshot assembles the raw ledger records for grant at the current online head or at historical block height
// using the shared ledger.AssembleDependencyClosure assembler.
func (v View) RawSnapshot(ctx context.Context, grant string, historical *uint64, runtime *Online, afterRoot func() error) (*RawSnapshot, error) {
	var s *RawSnapshot
	var epoch uint64
	err := postgres.RunRepeatableReadTx(ctx, v.DB, func(tx postgres.Tx) error {
		h, err := v.Head(ctx, tx, false)
		if err != nil {
			return registry.WrapError(protocol.ErrCodeStateUnavailable, "query fabric_head", err)
		}
		if h == nil {
			if historical != nil {
				return registry.WrapError(protocol.ErrCodeStateUnavailable, "no replayed blocks", ledger.ErrHistoryUnavailable)
			}
			return registry.WrapError(protocol.ErrCodeStateUnavailable, "fabric_head missing", ledger.ErrUnavailable)
		}
		snap := &RawSnapshot{
			DeploymentID: v.Deployment.DeploymentID,
			Mode:         "online",
			Point:        *h,
			GrantID:      grant,
			Records:      map[string]json.RawMessage{},
		}
		if historical != nil {
			snap.Mode, snap.Number = "historical", *historical
			if err := v.HistoricalPoint(ctx, tx, &snap.Point, *h); err != nil {
				return err
			}
		} else {
			if runtime == nil {
				return registry.WrapError(protocol.ErrCodeStateStale, "online runtime is required for online raw snapshot", ledger.ErrStale)
			}
			lease, generation, err := runtime.lease(ctx, tx, *h)
			if err != nil {
				return err
			}
			snap.Probe, epoch = lease, generation
		}
		reader := fabricSQLReader{
			ctx:             ctx,
			tx:              tx,
			deploymentID:    v.Deployment.DeploymentID,
			historicalBlock: historical,
		}
		boot, bootRaw, err := readVerifiedBootstrap(reader, v.Deployment.Bootstrap, v.Deployment.BootstrapDigest)
		if err != nil {
			return err
		}
		snap.Records[registry.BootstrapKey] = bootRaw

		if grant != "" {
			closure, err := ledger.AssembleDependencyClosure(reader, grant, ledger.ClosureOptions{
				DeploymentID:  v.Deployment.DeploymentID,
				Root:          boot.Root,
				ResourceOwner: boot.ResourceOwner,
				Height:        snap.Number,
				IncludeLinks:  true,
				AfterRoot:     afterRoot,
			})
			if err != nil {
				return err
			}
			if err := verifyApprovedModes(closure.Snapshot.AuthModeRules, boot.AuthModeRules, false); err != nil {
				return err
			}
			snap.Grants = closure.OrderedGrants
			for k, raw := range closure.Records {
				snap.Records[k] = raw
			}
		}
		s = snap
		return nil
	})
	if err != nil {
		return nil, err
	}
	if historical == nil {
		if err := runtime.checkLease(s.Probe, epoch, time.Now()); err != nil {
			return nil, err
		}
		runtime.emit("adopt", s.Probe)
	}
	return s, nil
}

// HistoricalPoint verifies uninterrupted replayed block history [0..h.Number] and fills h.Hash.
func (v View) HistoricalPoint(ctx context.Context, tx postgres.Tx, h *Point, last Point) error {
	if h.Number > last.Number {
		return registry.WrapError(
			protocol.ErrCodeStateUnavailable,
			fmt.Sprintf("requested block %d after applied %d", h.Number, last.Number),
			ledger.ErrHistoryUnavailable,
		)
	}
	var count uint64
	err := tx.QueryRow(ctx, "SELECT count(*) FROM fabric_block WHERE deployment=$1 AND block_no<=$2", v.Deployment.DeploymentID, h.Number).Scan(&count)
	if err != nil {
		return err
	}
	if count != h.Number+1 {
		return registry.WrapError(
			protocol.ErrCodeStateUnavailable,
			fmt.Sprintf("history gap before or at block %d", h.Number),
			ledger.ErrHistoryUnavailable,
		)
	}
	if err := tx.QueryRow(ctx, "SELECT hash FROM fabric_block WHERE deployment=$1 AND block_no=$2", v.Deployment.DeploymentID, h.Number).Scan(&h.Hash); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return registry.WrapError(protocol.ErrCodeStateUnavailable, fmt.Sprintf("missing historical block hash %d", h.Number), ledger.ErrHistoryUnavailable)
		}
		return err
	}
	return nil
}

// FirstVersionCommit returns the earliest non-null VALID write transaction ID and block number
// recorded in fabric_version for key. When maxBlock > 0, the lookup is bounded to block_no <= maxBlock.
// Returns found=false, err=nil when no matching version exists in the local applied view.
func (v View) FirstVersionCommit(ctx context.Context, key string, maxBlock uint64) (txID string, blockNo int64, found bool, err error) {
	if v.DB == nil || v.Deployment == nil {
		return "", 0, false, registry.WrapError(protocol.ErrCodeStateUnavailable, "view database or deployment is nil", ledger.ErrUnavailable)
	}
	if maxBlock > 0 {
		err = v.DB.QueryRow(ctx, `SELECT tx_id, block_no FROM fabric_version
			WHERE deployment=$1 AND key=$2 AND block_no<=$3 AND value IS NOT NULL
			ORDER BY block_no ASC, tx_index ASC LIMIT 1`, v.Deployment.DeploymentID, key, maxBlock).Scan(&txID, &blockNo)
	} else {
		err = v.DB.QueryRow(ctx, `SELECT tx_id, block_no FROM fabric_version
			WHERE deployment=$1 AND key=$2 AND value IS NOT NULL
			ORDER BY block_no ASC, tx_index ASC LIMIT 1`, v.Deployment.DeploymentID, key).Scan(&txID, &blockNo)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, false, nil
	}
	if err != nil {
		return "", 0, false, err
	}
	return txID, blockNo, true, nil
}

// AppliedVersionValue returns the raw JSON value written by a specific independently verified VALID
// transaction at (key, txID, blockNo, blockHash, txIndex) in the local applied fabric_version/fabric_block
// history. Returns found=false, err=nil when the write is absent from the local applied view.
func (v View) AppliedVersionValue(ctx context.Context, key, txID string, blockNo int64, blockHash string, txIndex int) (raw []byte, found bool, err error) {
	if v.DB == nil || v.Deployment == nil {
		return nil, false, registry.WrapError(protocol.ErrCodeStateUnavailable, "view database or deployment is nil", ledger.ErrUnavailable)
	}
	err = v.DB.QueryRow(ctx, `SELECT v.value FROM fabric_version v
		JOIN fabric_block b ON b.deployment=v.deployment AND b.block_no=v.block_no
		WHERE v.deployment=$1 AND v.key=$2 AND v.tx_id=$3 AND v.block_no=$4 AND b.hash=$5 AND v.tx_index=$6`,
		v.Deployment.DeploymentID, key, txID, blockNo, blockHash, txIndex).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return raw, true, nil
}

// Online runs continuous full-block Deliver replay and periodic liveness probing against the pinned peer.
type Online struct {
	View
	Instance  *Instance
	Role      string
	Interval  time.Duration
	TimeLimit time.Duration
	Observe   func(string, any)

	started       time.Time
	probeIdentity registry.Management
	mu            sync.Mutex
	ready         bool
	hardError     error
	epoch         uint64
	attempts      map[string]time.Time
}

func (v *Online) emit(kind string, fields any) {
	if v.Observe != nil {
		v.Observe(kind, fields)
	}
}

// emitFailure records errors even when the event observer is unused. A known
// protocol or transport code preserves diagnostic context without logging Peer
// or database error strings, which can contain remote request data.
func (v *Online) emitFailure(ctx context.Context, kind string, err error) {
	if ctx.Err() != nil {
		return
	}
	code := registry.CodeOf(err)
	if !registry.IsKnownCode(code) {
		code = registry.ErrCodeStateUnavailable
		if transportCode := status.Code(err); transportCode != codes.Unknown {
			code = transportCode.String()
		}
	}
	slog.WarnContext(ctx, "Fabric state provider failure", "event", kind, "deploymentId", v.Deployment.DeploymentID, "probeRole", v.Role, "code", code)
	v.emit(kind, code)
}

func (v *Online) inhibit(ctx context.Context, err error) {
	v.mu.Lock()
	v.ready = false
	v.hardError = err
	v.epoch++
	clear(v.attempts)
	v.mu.Unlock()
	v.emitFailure(ctx, "view_rejected", err)
}

func (v *Online) resume() {
	v.mu.Lock()
	v.ready = true
	v.hardError = nil
	v.mu.Unlock()
}

func (v *Online) follow(ctx context.Context, peer *PeerClient) {
	for ctx.Err() == nil {
		err := v.followOnce(ctx, peer)
		if err != nil {
			v.emitFailure(ctx, "delivery_interrupted", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(350 * time.Millisecond):
		}
	}
}

func (v *Online) followOnce(ctx context.Context, peer *PeerClient) error {
	// Capture the checkpoint before querying the Peer so another consumer's
	// concurrent progress cannot be compared against an older height response.
	last, err := v.Head(ctx, v.DB, false)
	if err != nil {
		v.inhibit(ctx, err)
		return err
	}
	height, err := peer.Height(ctx)
	if err != nil {
		return err
	}
	if err := checkSourceHeight(height, last); err != nil {
		v.inhibit(ctx, err)
		return err
	}
	if err := v.Deployment.ValidatePeer(ctx, peer); err != nil {
		// Retry unavailable queries. A mismatch in the retrieved evidence blocks reads.
		if errors.Is(err, ledger.ErrDeploymentMismatch) {
			v.inhibit(ctx, err)
		}
		return err
	}
	next := uint64(0)
	if last != nil {
		observed, err := peer.GetBlock(ctx, last.Number)
		if err != nil {
			switch status.Code(err) {
			case codes.Canceled, codes.DeadlineExceeded, codes.Unavailable:
				// A transport interruption leaves existing probes bound to their original deadlines.
			default:
				v.inhibit(ctx, err)
			}
			return err
		}
		if observed.Hash != last.Hash {
			err := fmt.Errorf("checkpoint %d conflicts with the pinned Peer", last.Number)
			v.inhibit(ctx, err)
			return err
		}
		if err := v.Apply(ctx, observed, nil); err != nil {
			v.inhibit(ctx, err)
			return err
		}
		next = last.Number + 1
	}
	v.resume()
	c, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := peer.deliver(c, next, math.MaxUint64)
	if err != nil {
		return err
	}
	for ctx.Err() == nil {
		resp, err := stream.Recv()
		if err != nil {
			return err
		}
		if resp.GetBlock() == nil {
			err := fmt.Errorf("Peer Deliver status %s", resp.GetStatus())
			v.inhibit(ctx, err)
			return err
		}
		b, err := parseBlock(resp.GetBlock())
		var applied *BlockAppliedEvent
		if err == nil {
			applied, err = v.apply(ctx, b, nil)
		}
		if err != nil {
			if ctx.Err() == nil {
				v.inhibit(ctx, err)
			}
			return err
		}
		if applied != nil {
			v.emit("block_applied", *applied)
		}
	}
	return ctx.Err()
}

// WaitOnline waits until the online view has applied a fresh original probe and can assemble grant.
func (v *Online) WaitOnline(ctx context.Context, grant string) (*RawSnapshot, error) {
	var last error
	for ctx.Err() == nil {
		s, err := v.RawSnapshot(ctx, grant, nil, v, nil)
		if err == nil {
			return s, nil
		}
		if !errors.Is(err, ledger.ErrStale) && !errors.Is(err, ledger.ErrUnavailable) {
			return nil, err
		}
		v.mu.Lock()
		hard := v.hardError
		v.mu.Unlock()
		if hard != nil && !errors.Is(hard, context.DeadlineExceeded) {
			return nil, registry.WrapError(protocol.ErrCodeStateUnavailable, "online view inhibited", errors.Join(ledger.ErrUnavailable, hard))
		}
		last = err
		select {
		case <-ctx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
	return nil, errors.Join(last, ctx.Err())
}

func compareCheckpoint(raw []byte, b *Block) bool {
	known, err := decodeProto(raw, b.raw.ProtoReflect().New().Interface())
	return err == nil && proto.Equal(known, b.raw)
}

func checkSourceHeight(height uint64, last *Point) error {
	if last != nil && height <= last.Number {
		return fmt.Errorf("Peer height %d is below applied checkpoint %d", height, last.Number)
	}
	return nil
}

// Checkpoint captures the committed Fabric block height and hash anchored in fabric_head.
type Checkpoint struct {
	Height int64  `json:"blockNumber"`
	Hash   string `json:"blockHash"`
}

// BlockAppliedEvent reports a committed replay checkpoint. AppliedAt is the
// host time of the final checkpoint write inside the successful transaction.
type BlockAppliedEvent struct {
	BlockNumber uint64    `json:"blockNumber"`
	BlockHash   string    `json:"blockHash"`
	AppliedAt   time.Time `json:"appliedAt"`
}

// AdoptEvent reports a gateway instance adopting a consistent Fabric view height and probe lease.
type AdoptEvent struct {
	TxID           string    `json:"txId"`
	ProbeBlock     uint64    `json:"probeBlockNumber"`
	BlockNumber    uint64    `json:"blockNumber"`
	BlockHash      string    `json:"blockHash"`
	SentAt         time.Time `json:"sentAt"`
	Deadline       time.Time `json:"deadline"`
	AdoptedAt      time.Time `json:"adoptedAt"`
	SentMonoNs     int64     `json:"sentMonoNs"`
	DeadlineMonoNs int64     `json:"deadlineMonoNs"`
	AdoptedMonoNs  int64     `json:"adoptedMonoNs"`
}

// ConsistentProtocolView holds all protocol records, checkpoint metadata, and optional original
// probe evidence assembled inside a single REPEATABLE READ transaction.
type ConsistentProtocolView struct {
	DeploymentID string
	Checkpoint   Checkpoint
	Probe        ProbeEvidence
	Bootstrap    registry.Bootstrap
	Snapshot     *protocol.SnapshotView
}

// StateProvider assembles consistent protocol snapshots purely from PostgreSQL state views
// without ever falling back to querying Peer latest state. It implements ledger.StateSource
// and ledger.HistoricalStateSource.
type StateProvider struct {
	db           *pgxpool.Pool
	deploymentID string
	boot         registry.Bootstrap
	bootDigest   string
	runtime      *Online

	mu          sync.RWMutex
	staticProbe *ledger.ProbeLease
	lastProbe   *ledger.ProbeLease
	monoClock   func() time.Time
	afterRoot   func() error
}

// NewStateProvider constructs a StateProvider from a verified Deployment and optional Online runtime.
func NewStateProvider(db *pgxpool.Pool, d *Deployment, runtime *Online) *StateProvider {
	return &StateProvider{
		db:           db,
		deploymentID: d.DeploymentID,
		boot:         d.Bootstrap,
		bootDigest:   d.BootstrapDigest,
		runtime:      runtime,
		monoClock:    time.Now,
	}
}

// NewStateProviderFromBootstrap constructs a StateProvider with explicit deployment ID and Bootstrap anchor.
func NewStateProviderFromBootstrap(db *pgxpool.Pool, deploymentID string, boot registry.Bootstrap, runtime *Online) *StateProvider {
	raw, _ := json.Marshal(boot)
	return &StateProvider{
		db:           db,
		deploymentID: deploymentID,
		boot:         boot,
		bootDigest:   registry.Digest(raw),
		runtime:      runtime,
		monoClock:    time.Now,
	}
}

// SetAfterRootHook installs an optional deterministic test hook executed mid-REPEATABLE READ
// transaction after reading the root grant and before reading the leaf grant and dependencies.
func (sp *StateProvider) SetAfterRootHook(fn func() error) {
	sp.mu.Lock()
	sp.afterRoot = fn
	sp.mu.Unlock()
}

// StartStateProvider starts a continuous Fabric block follower and liveness probe loop with default cadence.
func (i *Instance) StartStateProvider(ctx context.Context, db *pgxpool.Pool, d *Deployment, probeRole, grant string) (*StateProvider, func(), error) {
	return i.StartObservedStateProvider(ctx, db, d, probeRole, grant, registry.ProbeInterval, registry.ProbeLifetime, nil)
}

// StartObservedStateProvider starts a continuous StateProvider with custom probe cadence/lifetime
// and an optional host-timebase observer for block_applied, adopt, probe_sent, and probe_commit_observed events.
// The observer's at argument records notification time. Typed details carry the transition time.
func (i *Instance) StartObservedStateProvider(
	ctx context.Context,
	db *pgxpool.Pool,
	d *Deployment,
	probeRole, grant string,
	probeInterval, probeLifetime time.Duration,
	observe func(event string, at time.Time, details any),
) (*StateProvider, func(), error) {
	if probeInterval <= 0 {
		probeInterval = registry.ProbeInterval
	}
	if probeLifetime <= 0 {
		probeLifetime = registry.ProbeLifetime
	}
	var rawObserve func(string, any)
	if observe != nil {
		rawObserve = func(kind string, fields any) {
			at := time.Now().UTC()
			switch v := fields.(type) {
			case *ProbeEvidence:
				if v != nil {
					observe(kind, at, AdoptEvent{
						TxID:           v.TxID,
						ProbeBlock:     v.ProbeBlock,
						BlockNumber:    v.View.Number,
						BlockHash:      v.View.Hash,
						SentAt:         v.Sent.UTC(),
						Deadline:       v.Deadline.UTC(),
						AdoptedAt:      v.Adopted.UTC(),
						SentMonoNs:     v.SentMono,
						DeadlineMonoNs: v.DeadlineMono,
						AdoptedMonoNs:  v.AdoptedMono,
					})
				}
			default:
				observe(kind, at, fields)
			}
		}
	}
	rt := &Online{
		View:      View{DB: db, Deployment: d},
		Instance:  i,
		Role:      probeRole,
		Interval:  probeInterval,
		TimeLimit: probeLifetime,
		Observe:   rawObserve,
	}
	stop, err := rt.Start(ctx)
	if err != nil {
		return nil, nil, err
	}
	wait, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if _, err := rt.WaitOnline(wait, grant); err != nil {
		stop()
		return nil, nil, err
	}
	return NewStateProvider(db, d, rt), stop, nil
}

// ApplyCommittedRegistry ensures migrations and pulls the committed block prefix reported by the trusted peer.
func (i *Instance) ApplyCommittedRegistry(ctx context.Context, db *pgxpool.Pool, d *Deployment) error {
	if err := postgres.Up(ctx, db); err != nil {
		return err
	}
	return i.SyncCommittedRegistry(ctx, db, d)
}

// SyncCommittedRegistry advances an initialized database to the local peer's
// committed prefix after verifying both the deployment and the stored checkpoint.
func (i *Instance) SyncCommittedRegistry(ctx context.Context, db *pgxpool.Pool, d *Deployment) error {
	peer, err := i.ReadPeer()
	if err != nil {
		return err
	}
	defer peer.Close()
	if err := d.ValidatePeer(ctx, peer); err != nil {
		return err
	}
	v := View{DB: db, Deployment: d}
	head, err := v.Head(ctx, db, false)
	if err != nil {
		return err
	}
	height, err := peer.Height(ctx)
	if err != nil {
		return err
	}
	var start uint64
	if head != nil {
		if head.Number >= height {
			return registry.WrapError(protocol.ErrCodeStateUnavailable, "local peer is behind applied registry", ledger.ErrUnavailable)
		}
		block, err := peer.GetBlock(ctx, head.Number)
		if err != nil {
			return err
		}
		if block.Point != *head {
			return fmt.Errorf("%w: committed checkpoint changed", ledger.ErrDeploymentMismatch)
		}
		start = head.Number + 1
	}
	for n := start; n < height; n++ {
		b, err := peer.GetBlock(ctx, n)
		if err != nil {
			return err
		}
		if err := v.Apply(ctx, b, nil); err != nil {
			return err
		}
	}
	return nil
}

// ReadAppliedRegistry returns the requested ledger records and their checkpoint in one REPEATABLE READ transaction.
func ReadAppliedRegistry(ctx context.Context, db *pgxpool.Pool, d *Deployment, keys []string) (*ledger.RegistryReadback, error) {
	view := View{DB: db, Deployment: d}
	return view.readAppliedRegistry(ctx, func(reader fabricSQLReader, head Point) (map[string]json.RawMessage, error) {
		records := make(map[string]json.RawMessage, len(keys))
		for _, key := range keys {
			raw, err := reader.ReadRecord(key)
			if errors.Is(err, ledger.ErrRecordNotFound) {
				return nil, registry.NewErrorWithAliases(
					protocol.ErrCodeStateUnavailable, fmt.Sprintf("missing dependency %s at block %d", key, head.Number),
					registry.ErrCodeMissingDependency,
				)
			}
			if err != nil {
				return nil, registry.WrapError(protocol.ErrCodeStateUnavailable, fmt.Sprintf("read %s", key), err)
			}
			records[key] = raw
		}
		return records, nil
	})
}

// ReadAppliedRegistryKind returns the current records of kind and their common checkpoint.
func (v View) ReadAppliedRegistryKind(ctx context.Context, kind string) (*ledger.RegistryReadback, error) {
	return v.ReadAppliedRegistryKinds(ctx, kind)
}

// ReadAppliedRegistryKinds reads the requested prefixes from one committed view.
func (v View) ReadAppliedRegistryKinds(ctx context.Context, kinds ...string) (*ledger.RegistryReadback, error) {
	return v.readRegistryKinds(ctx, nil, kinds)
}

// ReadCurrentRegistryKinds binds the records and the original probe to the
// same committed checkpoint. The probe must still be valid after the read.
func (sp *StateProvider) ReadCurrentRegistryKinds(ctx context.Context, kinds ...string) (*ledger.RegistryReadback, error) {
	sp.mu.RLock()
	rt, staticP, clock := sp.runtime, sp.staticProbe, sp.monoClock
	sp.mu.RUnlock()

	var probe checkpointProbe
	view := View{DB: sp.db, Deployment: &Deployment{
		DeploymentID: sp.deploymentID, Bootstrap: sp.boot, BootstrapDigest: sp.bootDigest,
	}}
	read, err := view.readRegistryKinds(ctx, func(reader fabricSQLReader, head Point) error {
		var err error
		probe, err = probeForCheckpoint(ctx, reader.tx, head, rt, staticP, clock)
		return err
	}, kinds)
	if err != nil {
		return nil, err
	}
	if err := probe.check(); err != nil {
		return nil, err
	}
	return read, nil
}

func (v View) readRegistryKinds(ctx context.Context, check func(fabricSQLReader, Point) error, kinds []string) (*ledger.RegistryReadback, error) {
	for _, kind := range kinds {
		if kind == "" || strings.Contains(kind, "/") {
			return nil, registry.NewError(protocol.ErrCodeInvalidSchema, "registry record kind must be a single prefix")
		}
	}
	return v.readAppliedRegistry(ctx, func(reader fabricSQLReader, head Point) (map[string]json.RawMessage, error) {
		if check != nil {
			if err := check(reader, head); err != nil {
				return nil, err
			}
		}
		records := make(map[string]json.RawMessage)
		for _, kind := range kinds {
			values, err := reader.ListPrefix(kind + "/")
			if err != nil {
				return nil, err
			}
			for key, raw := range values {
				records[key] = raw
			}
		}
		return records, nil
	})
}

func (v View) readAppliedRegistry(ctx context.Context, read func(fabricSQLReader, Point) (map[string]json.RawMessage, error)) (*ledger.RegistryReadback, error) {
	var out *ledger.RegistryReadback
	err := postgres.RunRepeatableReadTx(ctx, v.DB, func(tx postgres.Tx) error {
		head, err := v.Head(ctx, tx, false)
		if err != nil {
			return registry.WrapError(protocol.ErrCodeStateUnavailable, "query fabric_head", err)
		}
		if head == nil {
			return registry.WrapError(protocol.ErrCodeStateUnavailable, "fabric_head missing", ledger.ErrUnavailable)
		}
		reader := fabricSQLReader{ctx: ctx, tx: tx, deploymentID: v.Deployment.DeploymentID}
		boot, _, err := readVerifiedBootstrap(reader, v.Deployment.Bootstrap, v.Deployment.BootstrapDigest)
		if err != nil {
			return err
		}
		records, err := read(reader, *head)
		if err != nil {
			return err
		}
		out = &ledger.RegistryReadback{Number: head.Number, Hash: head.Hash, Root: boot.Root, Records: records}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// AssembleSnapshot implements ledger.StateSource directly against the PostgreSQL Fabric view.
func (sp *StateProvider) AssembleSnapshot(ctx context.Context, leafGrantID string, now time.Time) (*ledger.StateSnapshot, error) {
	view, err := sp.AssembleProtocolSnapshot(ctx, leafGrantID, now)
	if err != nil {
		return nil, err
	}
	return toStateSnapshot(view, false), nil
}

// LockCheckpoint implements ledger.StateSource by acquiring a FOR SHARE lock on fabric_head inside tx.
func (sp *StateProvider) LockCheckpoint(ctx context.Context, original *ledger.StateSnapshot) (bool, error) {
	tx, ok := postgres.Transaction(ctx)
	if !ok {
		return false, registry.NewError(protocol.ErrCodeStateUnavailable, "checkpoint lock requires an active transaction")
	}
	var height int64
	var hash string
	err := tx.QueryRow(ctx, `SELECT block_no, hash FROM fabric_head WHERE deployment=$1 FOR SHARE`, sp.deploymentID).Scan(&height, &hash)
	if err != nil {
		return false, registry.WrapError(protocol.ErrCodeStateUnavailable, "lock Fabric checkpoint", err)
	}
	return original != nil &&
		original.StateSource == ledger.SourceFabric &&
		original.Fabric != nil &&
		height == original.Fabric.BlockNumber &&
		hash == original.Fabric.BlockHash, nil
}

// CheckFresh implements ledger.StateSource by validating original's immutable monotonic probe deadline.
func (sp *StateProvider) CheckFresh(ctx context.Context, original *ledger.StateSnapshot) (ledger.FreshnessCheck, error) {
	var lease ledger.ProbeLease
	var err error
	if original == nil {
		lease, err = sp.IsProbeFresh()
	} else {
		if original.StateSource != ledger.SourceFabric || original.Fabric == nil || original.Fabric.Probe == nil {
			return ledger.FreshnessCheck{}, registry.WrapError(protocol.ErrCodeStateStale, "fabric snapshot missing original probe lease", ledger.ErrStale)
		}
		lease, err = sp.IsProbeFresh(*original.Fabric.Probe)
	}
	if err != nil {
		return ledger.FreshnessCheck{}, err
	}
	return ledger.FreshnessCheck{
		StateSource: ledger.SourceFabric,
		FabricProbe: &lease,
	}, nil
}

// AssembleHistoricalSnapshot implements ledger.HistoricalStateSource at an exact committed block height.
func (sp *StateProvider) AssembleHistoricalSnapshot(ctx context.Context, leafGrantID string, blockNo int64, now time.Time) (*ledger.StateSnapshot, error) {
	if blockNo <= 0 {
		return nil, registry.WrapError(protocol.ErrCodeStateUnavailable, "blockNo must be >= 1", ledger.ErrHistoryUnavailable)
	}
	view, err := sp.AssembleHistoricalProtocolSnapshot(ctx, leafGrantID, uint64(blockNo), now)
	if err != nil {
		return nil, err
	}
	return toStateSnapshot(view, true), nil
}

func toStateSnapshot(view *ConsistentProtocolView, historical bool) *ledger.StateSnapshot {
	cp := &ledger.FabricCheckpoint{
		BlockNumber: view.Checkpoint.Height,
		BlockHash:   view.Checkpoint.Hash,
	}
	if !historical {
		lease := view.Probe.Lease()
		cp.Probe = &lease
	}
	return &ledger.StateSnapshot{
		DeploymentID: view.DeploymentID,
		StateSource:  ledger.SourceFabric,
		Fabric:       cp,
		Snapshot:     view.Snapshot,
	}
}

// AssembleProtocolSnapshot reads fabric_head and all grant-chain protocol dependencies in one
// PostgreSQL REPEATABLE READ read-only transaction, checking original probe freshness without
// falling back to querying Peer latest state.
func (sp *StateProvider) AssembleProtocolSnapshot(ctx context.Context, leafGrantID string, now time.Time) (*ConsistentProtocolView, error) {
	return sp.assembleAtHeight(ctx, leafGrantID, nil, now)
}

// AssembleHistoricalProtocolSnapshot reconstructs an immutable historical SnapshotView at blockNo
// inside a single REPEATABLE READ transaction after verifying continuous replayed block history up to blockNo.
func (sp *StateProvider) AssembleHistoricalProtocolSnapshot(ctx context.Context, leafGrantID string, blockNo uint64, now time.Time) (*ConsistentProtocolView, error) {
	if blockNo == 0 {
		return nil, registry.WrapError(protocol.ErrCodeStateUnavailable, "blockNo must be >= 1", ledger.ErrHistoryUnavailable)
	}
	return sp.assembleAtHeight(ctx, leafGrantID, &blockNo, now)
}

func (sp *StateProvider) assembleAtHeight(ctx context.Context, leafGrantID string, historicalBlock *uint64, now time.Time) (*ConsistentProtocolView, error) {
	if sp == nil || sp.db == nil {
		return nil, registry.WrapError(protocol.ErrCodeStateUnavailable, "state provider database is nil", ledger.ErrUnavailable)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	var (
		rt        *Online
		snapPoint Point
		probeEv   checkpointProbe
		boot      registry.Bootstrap
		snapView  *protocol.SnapshotView
		inTx      bool
	)

	err := postgres.RunRepeatableReadTx(ctx, sp.db, func(tx postgres.Tx) error {
		inTx = true

		var h Point
		err := tx.QueryRow(ctx, "SELECT block_no, hash FROM fabric_head WHERE deployment=$1", sp.deploymentID).Scan(&h.Number, &h.Hash)
		if errors.Is(err, pgx.ErrNoRows) || h.Hash == "" {
			return registry.WrapError(protocol.ErrCodeStateUnavailable, "fabric_head checkpoint missing", ledger.ErrUnavailable)
		}
		if err != nil {
			return registry.WrapError(protocol.ErrCodeStateUnavailable, "query fabric_head", err)
		}

		sp.mu.RLock()
		rt = sp.runtime
		staticP := sp.staticProbe
		clock := sp.monoClock
		hook := sp.afterRoot
		sp.mu.RUnlock()

		d := &Deployment{DeploymentID: sp.deploymentID, Bootstrap: sp.boot, BootstrapDigest: sp.bootDigest}
		v := View{DB: sp.db, Deployment: d}

		snapPoint = h
		if historicalBlock != nil {
			snapPoint.Number = *historicalBlock
			if err := v.HistoricalPoint(ctx, tx, &snapPoint, h); err != nil {
				return err
			}
			hook = nil
		} else {
			probeEv, err = probeForCheckpoint(ctx, tx, h, rt, staticP, clock)
			if err != nil {
				return err
			}
		}

		reader := fabricSQLReader{
			ctx:             ctx,
			tx:              tx,
			deploymentID:    sp.deploymentID,
			historicalBlock: historicalBlock,
		}
		boot, _, err = readVerifiedBootstrap(reader, sp.boot, sp.bootDigest)
		if err != nil {
			return err
		}

		closure, err := ledger.AssembleDependencyClosure(reader, leafGrantID, ledger.ClosureOptions{
			DeploymentID:  sp.deploymentID,
			Root:          boot.Root,
			ResourceOwner: boot.ResourceOwner,
			Height:        snapPoint.Number,
			Now:           now,
			IncludeLinks:  true,
			AfterRoot:     hook,
		})
		if err != nil {
			return err
		}
		if err := verifyApprovedModes(closure.Snapshot.AuthModeRules, boot.AuthModeRules, leafGrantID == ""); err != nil {
			return err
		}
		snapView = closure.Snapshot
		return nil
	})
	if err != nil {
		if !inTx {
			return nil, registry.WrapError(protocol.ErrCodeStateUnavailable, "begin repeatable read transaction", err)
		}
		return nil, err
	}
	if historicalBlock == nil {
		if err := probeEv.check(); err != nil {
			return nil, err
		}
	}
	if historicalBlock == nil && rt != nil {
		lease := probeEv.Lease()
		sp.mu.Lock()
		sp.lastProbe = &lease
		sp.mu.Unlock()
		evCopy := probeEv.ProbeEvidence
		evCopy.View = snapPoint
		rt.emit("adopt", &evCopy)
	}

	return &ConsistentProtocolView{
		DeploymentID: sp.deploymentID,
		Checkpoint: Checkpoint{
			Height: int64(snapPoint.Number),
			Hash:   snapPoint.Hash,
		},
		Probe:     probeEv.ProbeEvidence,
		Bootstrap: boot,
		Snapshot:  snapView,
	}, nil
}

type versionStatusRow struct {
	BlockNo int64  `db:"block_no"`
	TxID    string `db:"tx_id"`
	Value   []byte `db:"value"`
}

// FindInactiveBlock searches fabric_version for the earliest VALID block >= afterBlock
// where (kind, id) entered SUSPENDED, REVOKED, or CANCELLED.
func (sp *StateProvider) FindInactiveBlock(ctx context.Context, kind, id string, afterBlock int64) (int64, string, bool, error) {
	if sp == nil || sp.db == nil {
		return 0, "", false, registry.WrapError(protocol.ErrCodeStateUnavailable, "state provider database is nil", ledger.ErrUnavailable)
	}
	if afterBlock < 1 {
		afterBlock = 1
	}
	key := registry.Key(kind, id)
	rows, err := sp.db.Query(ctx, `SELECT block_no, tx_id, value FROM fabric_version
		WHERE deployment=$1 AND key=$2 AND block_no >= $3
		ORDER BY block_no ASC, tx_index ASC`, sp.deploymentID, key, afterBlock)
	if err != nil {
		return 0, "", false, err
	}
	versions, err := pgx.CollectRows(rows, pgx.RowToStructByName[versionStatusRow])
	if err != nil {
		return 0, "", false, err
	}
	for _, row := range versions {
		if len(row.Value) == 0 {
			continue
		}
		var st struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal(row.Value, &st); err != nil {
			return 0, "", false, registry.WrapError(protocol.ErrCodeStateUnavailable, fmt.Sprintf("decode fabric_version %s at block %d", key, row.BlockNo), errors.Join(ledger.ErrHistoryUnavailable, err))
		}
		if st.Status == registry.Suspended || st.Status == registry.Revoked || st.Status == registry.Cancelled {
			return row.BlockNo, row.TxID, true, nil
		}
	}
	return 0, "", false, nil
}
