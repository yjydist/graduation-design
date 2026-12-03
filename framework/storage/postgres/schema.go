package postgres

import (
	"context"
	_ "embed"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema.sql
var schema string

const schemaLockID int64 = 376602444033251

// Up installs the framework schema atomically. Concurrent calls targeting the
// same database wait for the preceding schema transaction.
func Up(ctx context.Context, pool *pgxpool.Pool) error {
	return RunInTx(ctx, pool, func(tx Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", schemaLockID); err != nil {
			return fmt.Errorf("lock framework schema: %w", err)
		}
		if _, err := tx.Exec(ctx, schema, pgx.QueryExecModeSimpleProtocol); err != nil {
			return fmt.Errorf("install framework schema: %w", err)
		}
		return nil
	})
}
