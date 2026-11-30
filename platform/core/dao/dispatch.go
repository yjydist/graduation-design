package dao

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	m "grad/platform/internal/workbenchmodel"
	"grad/protocol"
	preg "grad/protocol/registry"
)

// DispatchStore persists the Domain B execution queue and its committed results.
type DispatchStore struct {
	workbenchTraces
}

func NewDispatchStore(pool *pgxpool.Pool, deploymentID string) *DispatchStore {
	return &DispatchStore{workbenchTraces{pool: pool, deploymentID: deploymentID, domainID: "B"}}
}

func (s *DispatchStore) AddDispatch(ctx context.Context, run m.Run, view m.DispatchStatusView) (bool, error) {
	tag, err := s.pool.Exec(ctx, `INSERT INTO workbench_dispatch(deployment_id,run_id,task_id,status,body,result)
		SELECT $1,$2,$3,$4,$5,$6 WHERE clock_timestamp()<to_timestamp($7)
		ON CONFLICT DO NOTHING`, s.deploymentID, run.RunID, run.TaskID, view.Status, run, view, run.Task.ExpiresAt)
	return tag.RowsAffected() != 0, err
}

func (s *DispatchStore) Dispatch(ctx context.Context, id string) (m.Run, m.DispatchStatusView, error) {
	var run m.Run
	var view m.DispatchStatusView
	err := s.pool.QueryRow(ctx, `SELECT body,result FROM workbench_dispatch WHERE deployment_id=$1 AND run_id=$2`,
		s.deploymentID, id).Scan(&run, &view)
	return run, view, workbenchLookup(err)
}

func (s *DispatchStore) PendingDispatches(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT run_id FROM workbench_dispatch WHERE deployment_id=$1
		AND status IN ('PENDING','OUTCOME_UNKNOWN') AND next_attempt_at<=statement_timestamp()
		AND (lease_until IS NULL OR lease_until<=statement_timestamp())
		ORDER BY next_attempt_at,run_id LIMIT 50`, s.deploymentID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *DispatchStore) ClaimDispatch(ctx context.Context, id string, advance bool, ttl time.Duration) (m.DispatchClaim, error) {
	var claim m.DispatchClaim
	err := s.pool.QueryRow(ctx, `UPDATE workbench_dispatch SET lease_token=$3::uuid,
		lease_until=clock_timestamp()+$4::bigint*interval '1 millisecond',
		next_attempt_at=CASE WHEN $5 THEN clock_timestamp() ELSE next_attempt_at END
		WHERE deployment_id=$1 AND run_id=$2 AND (lease_until IS NULL OR lease_until<=clock_timestamp())
		AND (NOT $5 OR (status IN ('PENDING','OUTCOME_UNKNOWN') AND next_attempt_at<=statement_timestamp()))
		RETURNING body,result,lease_token::text`, s.deploymentID, id, protocol.NewUUID(), ttl.Milliseconds(), advance).
		Scan(&claim.Run, &claim.View, &claim.Token)
	if errors.Is(err, pgx.ErrNoRows) {
		_, _, err = s.Dispatch(ctx, id)
	}
	return claim, err
}

func (s *DispatchStore) SaveDispatch(ctx context.Context, id, token string, view m.DispatchStatusView) error {
	tag, err := s.pool.Exec(ctx, `UPDATE workbench_dispatch SET status=$4,result=$5,lease_token=NULL,lease_until=NULL
		WHERE deployment_id=$1 AND run_id=$2 AND lease_token=$3::uuid AND lease_until>clock_timestamp()`,
		s.deploymentID, id, token, view.Status, view)
	if err == nil && tag.RowsAffected() == 0 {
		return preg.NewError(preg.ErrCodeStateChanged, "dispatch claim expired")
	}
	return err
}

func (s *DispatchStore) ReleaseDispatch(ctx context.Context, id, token string) error {
	_, err := s.pool.Exec(ctx, `UPDATE workbench_dispatch SET lease_token=NULL,lease_until=NULL
		WHERE deployment_id=$1 AND run_id=$2 AND lease_token=$3::uuid`, s.deploymentID, id, token)
	return err
}
