package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"grad/protocol"
)

// FabricOperationLease fences persistence of an original transaction while
// its signer or peer is in use. The lease owns no database connection.
type FabricOperationLease struct {
	pool       *pgxpool.Pool
	deployment string
	key        string
	token      string
}

// ClaimFabricOperation returns nil when another worker holds a live claim.
func ClaimFabricOperation(ctx context.Context, pool *pgxpool.Pool, deployment, key string, ttl time.Duration) (*FabricOperationLease, error) {
	var token string
	err := pool.QueryRow(ctx, `INSERT INTO fabric_operation_leases (deployment, operation_key, claim_token, expires_at)
		VALUES ($1,$2,$3::uuid,clock_timestamp() + $4::bigint * interval '1 millisecond')
		ON CONFLICT (deployment, operation_key) DO UPDATE
		SET claim_token=EXCLUDED.claim_token, expires_at=clock_timestamp() + $4::bigint * interval '1 millisecond'
		WHERE fabric_operation_leases.expires_at <= clock_timestamp()
		RETURNING claim_token::text`, deployment, key, protocol.NewUUID(), ttl.Milliseconds()).Scan(&token)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &FabricOperationLease{pool: pool, deployment: deployment, key: key, token: token}, nil
}

// Save persists journal bytes only while this claim is current. Locking the
// lease row during this statement makes the token check atomic with the write.
func (lease *FabricOperationLease) Save(ctx context.Context, raw []byte) error {
	command, err := lease.pool.Exec(ctx, `WITH claim AS MATERIALIZED (
		SELECT deployment, operation_key FROM fabric_operation_leases
		WHERE deployment=$1 AND operation_key=$2 AND claim_token=$3::uuid AND expires_at > clock_timestamp()
		FOR UPDATE
	)
	INSERT INTO fabric_operation(deployment, operation_key, data)
	SELECT deployment, operation_key, $4::jsonb FROM claim
	ON CONFLICT (deployment, operation_key) DO UPDATE SET data=EXCLUDED.data`,
		lease.deployment, lease.key, lease.token, raw)
	if err != nil {
		return err
	}
	if command.RowsAffected() != 1 {
		return fmt.Errorf("Fabric operation %q claim expired", lease.key)
	}
	return nil
}

// Renew extends only a live claim and cannot reclaim an expired or stolen lease.
func (lease *FabricOperationLease) Renew(ctx context.Context, ttl time.Duration) error {
	command, err := lease.pool.Exec(ctx, `UPDATE fabric_operation_leases
		SET expires_at=clock_timestamp() + $4::bigint * interval '1 millisecond'
		WHERE deployment=$1 AND operation_key=$2 AND claim_token=$3::uuid AND expires_at > clock_timestamp()`,
		lease.deployment, lease.key, lease.token, ttl.Milliseconds())
	if err != nil {
		return err
	}
	if command.RowsAffected() != 1 {
		return fmt.Errorf("Fabric operation %q claim expired", lease.key)
	}
	return nil
}

func (lease *FabricOperationLease) Release(ctx context.Context) error {
	_, err := lease.pool.Exec(ctx, `DELETE FROM fabric_operation_leases WHERE deployment=$1 AND operation_key=$2 AND claim_token=$3::uuid`,
		lease.deployment, lease.key, lease.token)
	return err
}
