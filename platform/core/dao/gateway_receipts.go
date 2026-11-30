package dao

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"grad/platform/internal/gatewaymodel"
	"grad/protocol"
)

// GatewayReceipts persists claims and delivery acknowledgements for the gateway outbox.
type GatewayReceipts struct {
	pool *pgxpool.Pool
}

func NewGatewayReceipts(pool *pgxpool.Pool) *GatewayReceipts {
	return &GatewayReceipts{pool: pool}
}

// ClaimReceipt serializes contenders on the outbox row, then commits the
// claim and attempt count together. A busy or delivered receipt needs no write.
func (g *GatewayReceipts) ClaimReceipt(ctx context.Context, key gatewaymodel.ReceiptKey, lease time.Duration) (gatewaymodel.ReceiptClaim, error) {
	var claim gatewaymodel.ReceiptClaim
	err := RunInTx(ctx, g.pool, func(tx Tx) error {
		var body []byte
		err := tx.QueryRow(ctx, `SELECT receipt_json, delivered_at IS NOT NULL FROM order_outcome_outbox
			WHERE deployment_id=$1 AND case_id=$2 AND send_revision=$3 AND check_no=$4 FOR UPDATE`,
			key.DeploymentID, key.CaseID, key.SendRevision, key.CheckNo).Scan(&body, &claim.Delivered)
		if err != nil || claim.Delivered {
			return err
		}
		var token string
		err = tx.QueryRow(ctx, `INSERT INTO order_outcome_delivery_leases
			(deployment_id, case_id, send_revision, check_no, claim_token, expires_at)
			VALUES ($1,$2,$3,$4,$5::uuid,clock_timestamp() + $6::bigint * interval '1 millisecond')
			ON CONFLICT (deployment_id, case_id, send_revision, check_no) DO UPDATE
			SET claim_token=EXCLUDED.claim_token, expires_at=EXCLUDED.expires_at
			WHERE order_outcome_delivery_leases.expires_at <= clock_timestamp()
			RETURNING claim_token::text`, key.DeploymentID, key.CaseID, key.SendRevision, key.CheckNo,
			protocol.NewUUID(), lease.Milliseconds()).Scan(&token)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := json.Unmarshal(body, &claim.Receipt); err != nil {
			return fmt.Errorf("decode persisted receipt: %w", err)
		}
		if claim.Receipt.DeploymentID != key.DeploymentID || claim.Receipt.CaseID != key.CaseID ||
			claim.Receipt.SendRevision != key.SendRevision || claim.Receipt.CheckNo != key.CheckNo {
			return errors.New("persisted receipt identity differs from outbox key")
		}
		claim.Token = token
		_, err = tx.Exec(ctx, `UPDATE order_outcome_outbox SET attempts=attempts+1
			WHERE deployment_id=$1 AND case_id=$2 AND send_revision=$3 AND check_no=$4`,
			key.DeploymentID, key.CaseID, key.SendRevision, key.CheckNo)
		return err
	})
	if err != nil {
		return gatewaymodel.ReceiptClaim{}, err
	}
	return claim, nil
}

// FinishReceipt records a result and releases the claim in one transaction.
// The outbox row is locked before the lease, matching ClaimReceipt's lock order.
func (g *GatewayReceipts) FinishReceipt(ctx context.Context, key gatewaymodel.ReceiptKey, token string, delivered bool, lastError string) (bool, error) {
	var finished bool
	err := RunInTx(ctx, g.pool, func(tx Tx) error {
		var pending bool
		err := tx.QueryRow(ctx, `SELECT delivered_at IS NULL FROM order_outcome_outbox
			WHERE deployment_id=$1 AND case_id=$2 AND send_revision=$3 AND check_no=$4 FOR UPDATE`,
			key.DeploymentID, key.CaseID, key.SendRevision, key.CheckNo).Scan(&pending)
		if err != nil || !pending {
			return err
		}
		removed, err := tx.Exec(ctx, `DELETE FROM order_outcome_delivery_leases
			WHERE deployment_id=$1 AND case_id=$2 AND send_revision=$3 AND check_no=$4
			AND claim_token=$5::uuid AND expires_at > clock_timestamp()`,
			key.DeploymentID, key.CaseID, key.SendRevision, key.CheckNo, token)
		if err != nil || removed.RowsAffected() == 0 {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE order_outcome_outbox
			SET last_error=$5, delivered_at=CASE WHEN $6 THEN EXTRACT(EPOCH FROM clock_timestamp())::bigint END
			WHERE deployment_id=$1 AND case_id=$2 AND send_revision=$3 AND check_no=$4`,
			key.DeploymentID, key.CaseID, key.SendRevision, key.CheckNo, lastError, delivered)
		finished = err == nil
		return err
	})
	return finished && err == nil, err
}

// PendingReceipts returns delivery keys in sequence order with no held connection.
func (g *GatewayReceipts) PendingReceipts(ctx context.Context, deploymentID string) ([]gatewaymodel.ReceiptKey, error) {
	rows, err := g.pool.Query(ctx, `SELECT deployment_id, case_id, send_revision, check_no
		FROM order_outcome_outbox WHERE deployment_id=$1 AND delivered_at IS NULL
		ORDER BY case_id, send_revision, check_no`, deploymentID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (gatewaymodel.ReceiptKey, error) {
		var key gatewaymodel.ReceiptKey
		err := row.Scan(&key.DeploymentID, &key.CaseID, &key.SendRevision, &key.CheckNo)
		return key, err
	})
}
