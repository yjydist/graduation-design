package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	frameworkdb "grad/framework/storage/postgres"
	"grad/procurement/domain"
	"grad/protocol"
	"grad/protocol/registry"
)

// RunDispatches returns the bounded workbench assignments of one original run.
// A run has one original delegation, at most one replacement and two executions.
func (s *WorkflowStore) RunDispatches(ctx context.Context, runID string) ([]domain.Dispatch, error) {
	rows, err := s.db.Query(ctx, `SELECT `+dispatchColumns+` FROM dispatches d
		WHERE deployment_id=$1 AND run_id=$2 ORDER BY created_at,grant_id LIMIT 4`, s.deployment, runID)
	return collectDispatches(rows, err)
}

func (s *WorkflowStore) DispatchRetryAccepted(ctx context.Context, target domain.DispatchRetryTarget, key string) (bool, error) {
	return s.dispatchRetryAccepted(ctx, s.db, target, key)
}

func (s *WorkflowStore) dispatchRetryAccepted(ctx context.Context, q frameworkdb.Querier, target domain.DispatchRetryTarget, key string) (bool, error) {
	var original domain.DispatchRetryTarget
	err := q.QueryRow(ctx, `SELECT target FROM dispatch_retry_admissions
		WHERE deployment_id=$1 AND run_id=$2 AND request_key=$3`, s.deployment, target.RunID, key).Scan(&original)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err == nil && original != target {
		return false, registry.Reject(protocol.ErrCodeIdempotencyConflict)
	}
	return err == nil, err
}

// RestartDispatch starts one new bounded round and records its original
// approval in the same transaction. The caller must verify the grant path and
// order intent before calling. Workers recheck authorization before each action.
func (s *WorkflowStore) RestartDispatch(ctx context.Context, target domain.DispatchRetryTarget, key string) error {
	return frameworkdb.RunInTx(ctx, s.db, func(tx frameworkdb.Tx) error {
		if err := tx.AdvisoryXactLock(ctx, s.deployment+"/retry/"+target.RunID); err != nil {
			return err
		}
		accepted, err := s.dispatchRetryAccepted(ctx, tx, target, key)
		if accepted || err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE dispatches d SET retry_round=retry_round+1,failed_attempts=0,
			available_at=clock_timestamp(),order_recovery_done=FALSE
			WHERE deployment_id=$1 AND run_id=$2 AND task_id=$3 AND actor=$4 AND grant_id=$5 AND phase=$6
			AND retry_round=$7 AND failed_attempts=$8 AND status='QUEUED' AND NOT execution_retired
			AND (run_details #>> '{task,expiresAt}')::bigint > EXTRACT(EPOCH FROM clock_timestamp())
			AND NOT EXISTS (SELECT 1 FROM retired_dispatches r WHERE (r.deployment_id,r.run_id,r.grant_id)
				=(d.deployment_id,d.run_id,d.grant_id))`, s.deployment, target.RunID, target.TaskID, target.Actor,
			target.GrantID, target.Phase, target.Round, domain.DispatchAttemptLimit)
		if err := changed(err, tag.RowsAffected()); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO dispatch_retry_admissions(deployment_id,run_id,request_key,target)
			VALUES ($1,$2,$3,$4)`, s.deployment, target.RunID, key, target)
		return err
	})
}
