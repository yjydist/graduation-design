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

type ApprovedReassignment struct {
	domain.Reassignment
	RequestKey       string
	DeliveredGrantID string
}

func (s *WorkflowStore) Reassignment(ctx context.Context, runID string) (ApprovedReassignment, bool, error) {
	var record ApprovedReassignment
	err := s.db.QueryRow(ctx, `SELECT request_key,details,COALESCE(delivered_grant_id,'') FROM reassignment_requests
		WHERE deployment_id=$1 AND run_id=$2`, s.deployment, runID).Scan(&record.RequestKey, &record.Reassignment, &record.DeliveredGrantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return record, false, nil
	}
	return record, err == nil, err
}

func (s *WorkflowStore) CanReassign(ctx context.Context, runID string) (bool, error) {
	var eligible bool
	err := s.db.QueryRow(ctx, `SELECT
		EXISTS (SELECT 1 FROM dispatches WHERE deployment_id=$1 AND run_id=$2 AND phase='DELEGATE' AND status='COMPLETED')
		AND NOT EXISTS (SELECT 1 FROM reassignment_requests WHERE deployment_id=$1 AND run_id=$2)`,
		s.deployment, runID).Scan(&eligible)
	return eligible, err
}

// ApproveReassignment persists the owner-authorized replacement and queues its
// A1 claim atomically. The original delegation must already be handed off.
func (s *WorkflowStore) ApproveReassignment(ctx context.Context, owner, key string, run domain.Run, record domain.Reassignment) error {
	return frameworkdb.RunInTx(ctx, s.db, func(tx frameworkdb.Tx) error {
		var current domain.Run
		var coordinating bool
		if err := tx.QueryRow(ctx, `SELECT details, COALESCE(leased_until > clock_timestamp(),false)
			FROM runs WHERE deployment_id=$1 AND run_id=$2 AND owner=$3 FOR UPDATE`,
			s.deployment, run.RunID, owner).Scan(&current, &coordinating); err != nil {
			return missing(err, "run not found")
		}
		var previous string
		err := tx.QueryRow(ctx, `SELECT request_key FROM reassignment_requests WHERE deployment_id=$1 AND run_id=$2`,
			s.deployment, run.RunID).Scan(&previous)
		if err == nil {
			if key == previous {
				return nil
			}
			return registry.Reject(protocol.ErrCodeIdempotencyConflict)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if coordinating || current.RunID != record.RunID || current.TaskID != record.TaskID || current.GrantStatus != registry.Active ||
			current.Status != "WAITING_AGENT" || current.GrantRevision != run.GrantRevision {
			return registry.Reject(protocol.ErrCodeStateChanged)
		}
		var status string
		if err := tx.QueryRow(ctx, `SELECT status FROM dispatches WHERE deployment_id=$1 AND run_id=$2
			AND grant_id=$3 AND phase='DELEGATE' AND actor=$4 FOR UPDATE`,
			s.deployment, record.RunID, record.ParentGrantID, record.Actor).Scan(&status); err != nil {
			return missing(err, "original delegation dispatch not found")
		}
		if status != "COMPLETED" {
			return registry.Reject(protocol.ErrCodeStateChanged)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO reassignment_requests (deployment_id,run_id,request_key,details)
			VALUES ($1,$2,$3,$4)`, s.deployment, record.RunID, key, record); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO dispatches
			(deployment_id,run_id,task_id,actor,grant_id,phase,status,run_details) VALUES ($1,$2,$3,$4,$5,'REASSIGN','QUEUED',$6)`,
			s.deployment, record.RunID, record.TaskID, record.Actor, record.ParentGrantID, current)
		return err
	})
}

func (s *WorkflowStore) RecordReassignmentDelivery(ctx context.Context, runID, grantID string) error {
	tag, err := s.db.Exec(ctx, `UPDATE reassignment_requests SET delivered_grant_id=$3 WHERE deployment_id=$1 AND run_id=$2
		AND (delivered_grant_id IS NULL OR delivered_grant_id=$3)`, s.deployment, runID, grantID)
	return changed(err, tag.RowsAffected())
}

// EnqueueReassignment retires fresh execution under the predecessor and
// publishes the replacement grant in one B-domain transaction. The old row
// remains available for only its original wallet intent reconciliation.
func (s *WorkflowStore) EnqueueReassignment(ctx context.Context, oldID, oldActor string, next domain.Dispatch) error {
	return frameworkdb.RunInTx(ctx, s.db, func(tx frameworkdb.Tx) error {
		var task string
		err := tx.QueryRow(ctx, `SELECT task_id FROM dispatches WHERE deployment_id=$1 AND run_id=$2
			AND grant_id=$3 AND actor=$4 AND phase='EXECUTE' FOR UPDATE`, s.deployment, next.RunID, oldID, oldActor).Scan(&task)
		if err != nil {
			return missing(err, "prior execution dispatch not found")
		}
		if task != next.TaskID {
			return registry.Reject(protocol.ErrCodeTaskScopeMismatch)
		}
		var actual string
		err = tx.QueryRow(ctx, `INSERT INTO retired_dispatches VALUES ($1,$2,$3,$4)
			ON CONFLICT (deployment_id,run_id,grant_id) DO UPDATE SET replacement_grant_id=retired_dispatches.replacement_grant_id
			RETURNING replacement_grant_id`, s.deployment, next.RunID, oldID, next.GrantID).Scan(&actual)
		if err != nil {
			return err
		}
		if actual != next.GrantID {
			return registry.Reject(protocol.ErrCodeIdempotencyConflict)
		}
		_, err = tx.Exec(ctx, `INSERT INTO dispatches
			(deployment_id,run_id,task_id,actor,grant_id,phase,status,run_details) VALUES ($1,$2,$3,$4,$5,'EXECUTE','QUEUED',$6)
			ON CONFLICT (deployment_id,run_id,grant_id,phase) DO NOTHING`,
			s.deployment, next.RunID, next.TaskID, next.Actor, next.GrantID, next.Run)
		return err
	})
}
