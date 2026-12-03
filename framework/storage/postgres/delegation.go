package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"grad/framework/delegation"
	preg "grad/protocol/registry"
)

var _ delegation.Repository = (*RegistryStore)(nil)

func (s *RegistryStore) PublishedGrant(ctx context.Context, key delegation.GrantKey) (delegation.Material, error) {
	return s.readGrant(ctx, "grant_outbox", key)
}

func (s *RegistryStore) ReceivedGrant(ctx context.Context, key delegation.GrantKey) (delegation.Material, error) {
	return s.readGrant(ctx, "wallet_receipts", key)
}

func (s *RegistryStore) readGrant(ctx context.Context, table string, key delegation.GrantKey) (delegation.Material, error) {
	var material delegation.Material
	err := s.pool.QueryRow(ctx, `SELECT package_json, package_digest FROM `+table+
		` WHERE deployment_id=$1 AND recipient=$2 AND grant_id=$3`,
		key.DeploymentID, key.Recipient, key.ID).Scan(&material.Canonical, &material.Digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return material, preg.NewError(preg.ErrCodeMaterialNotSynced, "grant material has not been delivered")
	}
	return material, err
}

// PublishGrant and ReceiveGrant preserve the first package for each key. A
// concurrent identical write is a no-op, while a different digest is rejected.
func (s *RegistryStore) PublishGrant(ctx context.Context, p delegation.Publication) error {
	return s.writeGrant(ctx, "grant_outbox", p.GrantKey, p.Material, func(tx Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO grant_outbox(
			deployment_id, recipient, grant_id, package_json, package_digest, tx_id, block_no, created_at
		) VALUES($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT DO NOTHING`,
			p.DeploymentID, p.Recipient, p.ID, p.Canonical, p.Digest, p.TxID, p.Commit.Number, p.PublishedAt)
		return err
	})
}

func (s *RegistryStore) ReceiveGrant(ctx context.Context, key delegation.GrantKey, material delegation.Material, now int64) error {
	return s.writeGrant(ctx, "wallet_receipts", key, material, func(tx Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO wallet_receipts(
			deployment_id, recipient, grant_id, package_json, package_digest, received_at
		) VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`,
			key.DeploymentID, key.Recipient, key.ID, material.Canonical, material.Digest, now)
		return err
	})
}

func (s *RegistryStore) writeGrant(ctx context.Context, table string, key delegation.GrantKey, material delegation.Material, insert func(Tx) error) error {
	return RunInTx(ctx, s.pool, func(tx Tx) error {
		if err := insert(tx); err != nil {
			return err
		}
		var digest string
		if err := tx.QueryRow(ctx, `SELECT package_digest FROM `+table+
			` WHERE deployment_id=$1 AND recipient=$2 AND grant_id=$3`,
			key.DeploymentID, key.Recipient, key.ID).Scan(&digest); err != nil {
			return err
		}
		if digest != material.Digest {
			return preg.NewError(preg.ErrCodeDeliveryConflict, "grant key is already bound to a different package")
		}
		return nil
	})
}
