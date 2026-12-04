package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"grad/procurement/domain"
)

// RememberDispatchProgress records a peer observation for an exact grant.
// A delayed HTTP response cannot replace a newer observation of that grant.
func (s *WorkflowStore) RememberDispatchProgress(ctx context.Context, target domain.DispatchRetryTarget, at time.Time, progress domain.RunProgress) error {
	_, err := s.db.Exec(ctx, `INSERT INTO run_dispatch_progress(deployment_id,run_id,actor,grant_id,observed_at,progress)
		VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT (deployment_id,run_id,actor,grant_id) DO UPDATE
		SET observed_at=excluded.observed_at,progress=excluded.progress WHERE run_dispatch_progress.observed_at<excluded.observed_at`,
		s.deployment, target.RunID, target.Actor, target.GrantID, at, progress)
	return err
}

// RememberedDispatchProgress reads the latest observation for the currently
// approved actor and, when known, its exact grant.
func (s *WorkflowStore) RememberedDispatchProgress(ctx context.Context, runID, actor, grantID string) (domain.RunProgress, error) {
	var progress domain.RunProgress
	err := s.db.QueryRow(ctx, `SELECT progress FROM run_dispatch_progress WHERE deployment_id=$1 AND run_id=$2
		AND actor=$3 AND ($4='' OR grant_id=$4) ORDER BY observed_at DESC LIMIT 1`,
		s.deployment, runID, actor, grantID).Scan(&progress)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return progress, err
}
