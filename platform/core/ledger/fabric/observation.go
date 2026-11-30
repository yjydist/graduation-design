package fabric

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"math"

	"github.com/jackc/pgx/v5"

	"grad/platform/core/ledger"
)

// AppliedBlock holds the verified block index and the original bytes persisted by replay.
type AppliedBlock struct {
	Block *Block
	Raw   []byte
}

// AppliedVersion identifies the latest VALID write or delete of a registry key
// at or below a requested block height. Value is the original registry payload.
type AppliedVersion struct {
	Point
	Key              string
	TransactionID    string
	TransactionIndex int
	Value            []byte
	Deleted          bool
}

// ListAppliedBlocks streams the deployment's committed local blocks from first
// through the head visible when iteration starts, in ascending order. Breaking
// iteration releases the database connection. The iteration stops on its first error.
func (v View) ListAppliedBlocks(ctx context.Context, first uint64) iter.Seq2[AppliedBlock, error] {
	return func(yield func(AppliedBlock, error) bool) {
		if v.DB == nil || v.Deployment == nil || v.Deployment.DeploymentID == "" {
			yield(AppliedBlock{}, fmt.Errorf("%w: Fabric observation requires a database and deployment", ledger.ErrUnavailable))
			return
		}
		if first > math.MaxInt64 {
			return
		}
		rows, err := v.DB.Query(ctx, `SELECT b.block_no, COALESCE(b.hash,''), COALESCE(b.parent,''), b.data, h.block_no, h.hash
			FROM fabric_head h LEFT JOIN fabric_block b ON b.deployment=h.deployment AND b.block_no BETWEEN $2 AND h.block_no
			WHERE h.deployment=$1 AND h.block_no >= $2
			ORDER BY b.block_no`, v.Deployment.DeploymentID, first)
		if err != nil {
			yield(AppliedBlock{}, err)
			return
		}
		defer rows.Close()

		next := first
		var previous, head Point
		for rows.Next() {
			var point Point
			var number *uint64
			var parent string
			var raw []byte
			if err := rows.Scan(&number, &point.Hash, &parent, &raw, &head.Number, &head.Hash); err != nil {
				yield(AppliedBlock{}, err)
				return
			}
			if number == nil {
				yield(AppliedBlock{}, fmt.Errorf("%w: applied block history missing at %d", ledger.ErrDeploymentMismatch, first))
				return
			}
			point.Number = *number
			block, err := DecodeBlock(raw)
			if err != nil {
				yield(AppliedBlock{}, fmt.Errorf("decode applied block %d: %w", point.Number, err))
				return
			}
			if point.Number != next || block.Point != point || block.Parent != parent ||
				(next > first && parent != previous.Hash) || (point.Number == head.Number && point.Hash != head.Hash) {
				yield(AppliedBlock{}, fmt.Errorf("%w: applied block %d differs from its checkpoint or chain", ledger.ErrDeploymentMismatch, point.Number))
				return
			}
			if !yield(AppliedBlock{Block: block, Raw: raw}, nil) {
				return
			}
			previous, next = point, next+1
		}
		if err := rows.Err(); err != nil {
			yield(AppliedBlock{}, err)
		} else if next > first && previous != head {
			yield(AppliedBlock{}, fmt.Errorf("%w: applied block history ends before its checkpoint", ledger.ErrDeploymentMismatch))
		}
	}
}

// ReadAppliedVersion returns the highest applied version of key at or below
// height. It returns nil for an unwritten key and preserves deletion markers
// so callers can distinguish a delete from an absent version.
func (v View) ReadAppliedVersion(ctx context.Context, key string, height uint64) (*AppliedVersion, error) {
	if v.DB == nil || v.Deployment == nil || v.Deployment.DeploymentID == "" {
		return nil, fmt.Errorf("%w: Fabric observation requires a database and deployment", ledger.ErrUnavailable)
	}
	version := AppliedVersion{Key: key}
	err := v.DB.QueryRow(ctx, `SELECT v.block_no, b.hash, v.tx_index, v.tx_id, v.value, v.value IS NULL
		FROM fabric_version v JOIN fabric_block b USING (deployment, block_no)
		JOIN fabric_head h ON h.deployment=v.deployment
		WHERE v.deployment=$1 AND v.key=$2 AND v.block_no<=LEAST($3, h.block_no)
		ORDER BY v.block_no DESC, v.tx_index DESC LIMIT 1`, v.Deployment.DeploymentID, key, min(height, math.MaxInt64)).Scan(
		&version.Number, &version.Hash, &version.TransactionIndex, &version.TransactionID, &version.Value, &version.Deleted,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &version, nil
}
