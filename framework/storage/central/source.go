// Package central implements a primary-database centralized registry state source
// satisfying ledger.StateSource and sharing ledger.AssembleDependencyClosure.
package central

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"grad/framework/ledger"
	"grad/framework/storage/postgres"
	"grad/protocol"
	"grad/protocol/registry"
)

// Source serves consistent registry snapshots directly from PostgreSQL without
// querying Fabric state or fabricating a Fabric probe lease.
type Source struct {
	DB            *pgxpool.Pool
	DeploymentID  string
	Root          registry.RootRecord
	resourceOwner string
	modeDigest    string
	// AfterRead is an optional deterministic concurrency test hook inside the read transaction.
	AfterRead func()
}

var _ ledger.StateSource = (*Source)(nil)

type registryRow struct {
	Revision int64     `db:"revision"`
	ReadAt   time.Time `db:"read_at"`
	Snapshot []byte    `db:"snapshot"`
}

// Initialize atomically installs the shared trusted registration input at revision 1.
func Initialize(ctx context.Context, db *pgxpool.Pool, snap *protocol.SnapshotView) (*Source, error) {
	if snap == nil || !registry.IsDigest(snap.DeploymentID) || snap.ResourceOwner == "" || len(snap.AuthModeRules) == 0 {
		return nil, fmt.Errorf("central registration input required")
	}
	for id, rule := range snap.AuthModeRules {
		if id != rule.ModeID || !rule.Valid() {
			return nil, fmt.Errorf("invalid central mode rule %q", id)
		}
	}
	modeDigest, err := digestModes(snap.AuthModeRules)
	if err != nil {
		return nil, err
	}
	if err := postgres.Up(ctx, db); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(ctx, `INSERT INTO centralized_registry(deployment_id, revision, snapshot) VALUES($1, 1, $2)`, snap.DeploymentID, raw); err != nil {
		return nil, err
	}
	return &Source{DB: db, DeploymentID: snap.DeploymentID, Root: snap.Root, resourceOwner: snap.ResourceOwner, modeDigest: modeDigest}, nil
}

// Update serializes writers on the version row and commits all records with their new revision.
func (s *Source) Update(ctx context.Context, expected int64, change func(*protocol.SnapshotView) error) error {
	if s == nil {
		return fmt.Errorf("central registry source is nil")
	}
	return postgres.RunInTx(ctx, s.DB, func(tx postgres.Tx) error {
		var revision int64
		var raw []byte
		if err := tx.QueryRow(ctx, `SELECT revision, snapshot FROM centralized_registry WHERE deployment_id=$1 FOR UPDATE`, s.DeploymentID).Scan(&revision, &raw); err != nil {
			return err
		}
		if revision != expected {
			return registry.NewError(protocol.ErrCodeStateChanged, "central registry revision changed")
		}
		var snap protocol.SnapshotView
		if err := json.Unmarshal(raw, &snap); err != nil {
			return err
		}
		if err := change(&snap); err != nil {
			return err
		}
		if err := s.verifyAnchors(&snap); err != nil {
			return err
		}
		raw, err := json.Marshal(&snap)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE centralized_registry SET revision=revision+1, snapshot=$2 WHERE deployment_id=$1`, s.DeploymentID, raw); err != nil {
			return err
		}
		return nil
	})
}

// AssembleSnapshot reads the centralized registry in a REPEATABLE READ transaction
// and narrows the returned SnapshotView via the shared ledger.AssembleDependencyClosure.
func (s *Source) AssembleSnapshot(ctx context.Context, leafGrantID string, now time.Time) (*ledger.StateSnapshot, error) {
	view, err := s.ReadRegistry(ctx)
	if err != nil {
		return nil, err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	reader, err := newSnapshotStateReader(view.Snapshot)
	if err != nil {
		return nil, unavailable(err)
	}
	closure, err := ledger.AssembleDependencyClosure(reader, leafGrantID, ledger.ClosureOptions{
		DeploymentID:  s.DeploymentID,
		Root:          s.Root,
		ResourceOwner: view.Snapshot.ResourceOwner,
		Height:        0,
		Now:           now,
		IncludeLinks:  true,
	})
	if err != nil {
		return nil, err
	}
	view.Snapshot = closure.Snapshot
	return view, nil
}

// ReadRegistry reads all persisted anchors and their revision checkpoint in one REPEATABLE READ snapshot.
func (s *Source) ReadRegistry(ctx context.Context) (*ledger.StateSnapshot, error) {
	if s == nil || s.DB == nil {
		return nil, unavailable(fmt.Errorf("central registry database is nil"))
	}
	var out *ledger.StateSnapshot
	err := postgres.RunRepeatableReadTx(ctx, s.DB, func(tx postgres.Tx) error {
		rows, err := tx.Query(ctx, `SELECT revision, clock_timestamp() AS read_at, snapshot FROM centralized_registry WHERE deployment_id=$1`, s.DeploymentID)
		if err != nil {
			return err
		}
		row, err := pgx.CollectOneRow(rows, pgx.RowToStructByName[registryRow])
		if err != nil {
			return err
		}
		if s.AfterRead != nil {
			s.AfterRead()
		}
		var snap protocol.SnapshotView
		if err := json.Unmarshal(row.Snapshot, &snap); err != nil {
			return err
		}
		if err := s.verifyAnchors(&snap); err != nil {
			return err
		}
		out = &ledger.StateSnapshot{
			DeploymentID: s.DeploymentID,
			StateSource:  ledger.SourceCentralized,
			Centralized: &ledger.CentralSnapshotMeta{
				Revision:    row.Revision,
				StateReadAt: row.ReadAt.UTC(),
			},
			Snapshot: &snap,
		}
		return nil
	})
	if err != nil {
		return nil, unavailable(err)
	}
	return out, nil
}

func (s *Source) verifyAnchors(snap *protocol.SnapshotView) error {
	modeDigest, err := digestModes(snap.AuthModeRules)
	if err != nil {
		return err
	}
	if snap.DeploymentID != s.DeploymentID || snap.Root != s.Root || snap.ResourceOwner != s.resourceOwner || modeDigest != s.modeDigest {
		return fmt.Errorf("%w: central registry anchors changed", ledger.ErrDeploymentMismatch)
	}
	return nil
}

func digestModes(rules map[string]registry.AuthModeRule) (string, error) {
	raw, err := json.Marshal(rules)
	if err != nil {
		return "", err
	}
	return registry.Digest(raw), nil
}

// LockCheckpoint acquires a FOR SHARE lock on the centralized registry row inside tx
// and reports whether the committed revision still matches original.
func (s *Source) LockCheckpoint(ctx context.Context, original *ledger.StateSnapshot) (bool, error) {
	tx, ok := postgres.Transaction(ctx)
	if !ok {
		return false, registry.NewError(protocol.ErrCodeStateUnavailable, "checkpoint lock requires an active transaction")
	}
	var revision int64
	if err := tx.QueryRow(ctx, `SELECT revision FROM centralized_registry WHERE deployment_id=$1 FOR SHARE`, s.DeploymentID).Scan(&revision); err != nil {
		return false, unavailable(err)
	}
	return original != nil &&
		original.StateSource == ledger.SourceCentralized &&
		original.Centralized != nil &&
		original.Centralized.Revision == revision, nil
}

// CheckFresh validates that original carries centralized snapshot metadata without
// fabricating any Fabric probe lease.
func (s *Source) CheckFresh(ctx context.Context, original *ledger.StateSnapshot) (ledger.FreshnessCheck, error) {
	if original == nil ||
		original.StateSource != ledger.SourceCentralized ||
		original.Centralized == nil ||
		original.Centralized.Revision < 1 ||
		original.Centralized.StateReadAt.IsZero() {
		return ledger.FreshnessCheck{}, unavailable(fmt.Errorf("central snapshot metadata missing"))
	}
	meta := *original.Centralized
	return ledger.FreshnessCheck{
		StateSource: ledger.SourceCentralized,
		Centralized: &meta,
	}, nil
}

func unavailable(err error) error {
	return registry.WrapError(protocol.ErrCodeStateUnavailable, "central registry read/lock failed", err)
}

// snapshotStateReader adapts an in-memory protocol.SnapshotView to ledger.StateReader
// so centralized snapshots run the exact same AssembleDependencyClosure logic as Fabric views.
type snapshotStateReader struct {
	records map[string][]byte
}

// newSnapshotStateReader indexes each typed anchor once so centralized reads use
// the same record keys and closure logic as the fixed-height view.
func newSnapshotStateReader(s *protocol.SnapshotView) (*snapshotStateReader, error) {
	if s == nil {
		return nil, fmt.Errorf("snapshot view is nil")
	}
	records := make(map[string][]byte,
		len(s.AuthModeRules)+len(s.Domains)+len(s.Certifications)+len(s.Identities)+len(s.Credentials)+len(s.Tasks)+len(s.Grants)+len(s.Links))
	if err := errors.Join(
		addRecords(records, registry.KeyKindMode, s.AuthModeRules),
		addRecords(records, registry.KeyKindDomain, s.Domains),
		addRecords(records, registry.KeyKindCertification, s.Certifications),
		addRecords(records, registry.KeyKindIdentity, s.Identities),
		addRecords(records, registry.KeyKindCredential, s.Credentials),
		addRecords(records, registry.KeyKindTask, s.Tasks),
		addRecords(records, registry.KeyKindGrant, s.Grants),
		addRecords(records, registry.KeyKindLink, s.Links),
	); err != nil {
		return nil, err
	}
	return &snapshotStateReader{records: records}, nil
}

func addRecords[T any](records map[string][]byte, kind string, entries map[string]T) error {
	for id, value := range entries {
		raw, err := json.Marshal(value)
		if err != nil {
			return fmt.Errorf("encode %s %q: %w", kind, id, err)
		}
		records[registry.Key(kind, id)] = raw
	}
	return nil
}

func (r *snapshotStateReader) ReadRecord(key string) ([]byte, error) {
	raw, ok := r.records[key]
	if !ok || len(raw) == 0 {
		return nil, ledger.ErrRecordNotFound
	}
	return raw, nil
}

func (r *snapshotStateReader) ListPrefix(prefix string) (map[string][]byte, error) {
	out := make(map[string][]byte)
	for k, v := range r.records {
		if strings.HasPrefix(k, prefix) {
			out[k] = v
		}
	}
	return out, nil
}
