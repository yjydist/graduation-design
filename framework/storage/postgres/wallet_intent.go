package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"grad/framework/wallet"
	"grad/protocol"
)

// WalletIntentStore serializes deployment-local client action mutations using
// short transactions. Sending begins only after Update has released the pool.
type WalletIntentStore struct {
	db         *Database
	deployment string
}

func NewWalletIntentStore(db *Database, deploymentID string) (*WalletIntentStore, error) {
	if db == nil || !protocol.IsHexDigest(deploymentID, false) {
		return nil, errors.New("database and wallet deployment are required")
	}
	return &WalletIntentStore{db: db, deployment: deploymentID}, nil
}

var _ wallet.IntentStore = (*WalletIntentStore)(nil)

const readWalletIntent = `SELECT payload FROM client_actions
	WHERE deployment_id=$1 AND actor=$2 AND task_id=$3 AND action=$4 AND idempotency_key=$5`

func readIntent(row pgx.Row) (wallet.Intent, error) {
	var intent wallet.Intent
	err := row.Scan(&intent)
	if errors.Is(err, pgx.ErrNoRows) {
		return wallet.Intent{}, wallet.ErrNotFound
	}
	return intent, err
}

func (s *WalletIntentStore) Get(ctx context.Context, key wallet.IntentKey) (wallet.Intent, error) {
	return readIntent(s.db.QueryRow(ctx, readWalletIntent, s.deployment, key.Actor, key.TaskID, key.Action, key.IdempotencyKey))
}

func (s *WalletIntentStore) Update(ctx context.Context, key wallet.IntentKey, apply func(*wallet.Intent) error) (wallet.Intent, error) {
	const persist = `INSERT INTO client_actions (deployment_id,actor,task_id,action,idempotency_key,payload)
		VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT (deployment_id,actor,task_id,action,idempotency_key)
		DO UPDATE SET payload=EXCLUDED.payload`
	digest, err := protocol.DigestValueJCS([]string{s.deployment, key.Actor, key.TaskID, key.Action, key.IdempotencyKey})
	if err != nil {
		return wallet.Intent{}, err
	}
	var intent wallet.Intent
	err = RunInTx(ctx, s.db, func(tx Tx) error {
		if err := tx.AdvisoryXactLock(ctx, "wallet:"+digest); err != nil {
			return err
		}
		stored, err := readIntent(tx.QueryRow(ctx, readWalletIntent+" FOR UPDATE", s.deployment, key.Actor, key.TaskID, key.Action, key.IdempotencyKey))
		if err != nil && !errors.Is(err, wallet.ErrNotFound) {
			return err
		}
		if err := apply(&stored); err != nil {
			return err
		}
		intent = stored
		if intent.IntentID == "" {
			return nil
		}
		_, err = tx.Exec(ctx, persist, s.deployment, key.Actor, key.TaskID, key.Action, key.IdempotencyKey, intent)
		return err
	})
	if err != nil {
		return wallet.Intent{}, err
	}
	return intent, nil
}
