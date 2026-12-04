package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	frameworkdb "grad/framework/storage/postgres"
	"grad/procurement/domain"
	"grad/protocol"
	"grad/protocol/registry"
)

type WorkflowStore struct {
	db         *pgxpool.Pool
	deployment string
}

var _ domain.WorkflowRepository = (*WorkflowStore)(nil)

func NewWorkflowStore(db *pgxpool.Pool, deployment string) *WorkflowStore {
	return &WorkflowStore{db: db, deployment: deployment}
}

func (s *WorkflowStore) SaveDraft(ctx context.Context, owner string, draft domain.Draft) (domain.Draft, error) {
	expected := draft.Version
	draft.Version++
	save := func(tx frameworkdb.Tx) error {
		if expected == 0 {
			_, err := tx.Exec(ctx, `INSERT INTO drafts (deployment_id, owner, draft_id, version, terms)
				VALUES ($1,$2,$3,$4,$5)`, s.deployment, owner, draft.DraftID, draft.Version, draft)
			return err
		}
		var existing int64
		if err := tx.QueryRow(ctx, `SELECT version FROM drafts WHERE deployment_id=$1 AND owner=$2 AND draft_id=$3 FOR UPDATE`,
			s.deployment, owner, draft.DraftID).Scan(&existing); err != nil {
			return missing(err, "draft not found")
		}
		var confirmed bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM runs WHERE deployment_id=$1 AND owner=$2 AND draft_id=$3)`,
			s.deployment, owner, draft.DraftID).Scan(&confirmed); err != nil {
			return err
		}
		if existing != expected || confirmed {
			return registry.NewError("DRAFT_VERSION_CONFLICT", "draft has changed or was confirmed")
		}
		_, err := tx.Exec(ctx, `UPDATE drafts SET version=$4, terms=$5 WHERE deployment_id=$1 AND owner=$2 AND draft_id=$3`,
			s.deployment, owner, draft.DraftID, draft.Version, draft)
		return err
	}
	if tx, ok := frameworkdb.Transaction(ctx); ok {
		return draft, save(tx)
	}
	return draft, frameworkdb.RunInTx(ctx, s.db, save)
}

func (s *WorkflowStore) Draft(ctx context.Context, owner, id string) (domain.Draft, error) {
	var draft domain.Draft
	err := s.db.QueryRow(ctx, `SELECT terms FROM drafts WHERE deployment_id=$1 AND owner=$2 AND draft_id=$3`,
		s.deployment, owner, id).Scan(&draft)
	return draft, missing(err, "draft not found")
}

func (s *WorkflowStore) Confirm(ctx context.Context, owner, draftID string, version int64, newRun func(domain.Draft) (domain.Run, error)) (domain.Run, error) {
	var run domain.Run
	err := frameworkdb.RunInTx(ctx, s.db, func(tx frameworkdb.Tx) error {
		var draft domain.Draft
		var currentVersion int64
		if err := tx.QueryRow(ctx, `SELECT version, terms FROM drafts WHERE deployment_id=$1 AND owner=$2 AND draft_id=$3 FOR UPDATE`,
			s.deployment, owner, draftID).Scan(&currentVersion, &draft); err != nil {
			return missing(err, "draft not found")
		}
		if version != currentVersion {
			return registry.NewError("DRAFT_VERSION_CONFLICT", "draft has changed")
		}
		err := tx.QueryRow(ctx, `SELECT details FROM runs WHERE deployment_id=$1 AND owner=$2 AND draft_id=$3`,
			s.deployment, owner, draftID).Scan(&run)
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		run, err = newRun(draft)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO runs (deployment_id, owner, run_id, draft_id, task_id, stage, details)
			VALUES ($1,$2,$3,$4,$5,$6,$7)`,
			s.deployment, owner, run.RunID, draftID, run.TaskID, run.Stage, run)
		return err
	})
	return run, err
}

func (s *WorkflowStore) Run(ctx context.Context, owner, id string) (domain.Run, error) {
	var run domain.Run
	err := s.db.QueryRow(ctx, `SELECT details FROM runs WHERE deployment_id=$1 AND owner=$2 AND run_id=$3`,
		s.deployment, owner, id).Scan(&run)
	return run, missing(err, "run not found")
}

// Runs returns the next page in descending confirmation order within the owner's matching runs.
func (s *WorkflowStore) Runs(ctx context.Context, owner string, filter domain.RunFilter) (domain.RunPage, error) {
	const pageSize = 100
	var beforeAt int64
	var beforeID string
	if filter.Before != nil {
		beforeAt, beforeID = filter.Before.ConfirmedAt, filter.Before.RunID
	}
	rows, err := s.db.Query(ctx, `SELECT details FROM runs
		WHERE deployment_id=$1 AND owner=$2
		AND ($3='' OR (COALESCE((details->>'confirmedAt')::bigint,0),run_id)<($4,$3))
		AND ($5='' OR details->>'status'=$5)
		AND ($6='' OR details->'task'->>'mode'=$6)
		AND ($7='' OR strpos(lower(run_id),lower($7))>0 OR strpos(lower(task_id),lower($7))>0
			OR strpos(lower(details->'task'->>'productId'),lower($7))>0
			OR strpos(lower(details->'task'->>'description'),lower($7))>0)
		ORDER BY COALESCE((details->>'confirmedAt')::bigint,0) DESC,run_id DESC LIMIT $8`,
		s.deployment, owner, beforeID, beforeAt, filter.Status, filter.Mode, filter.Search, pageSize+1)
	if err != nil {
		return domain.RunPage{}, err
	}
	runs, err := pgx.CollectRows(rows, pgx.RowTo[domain.Run])
	if err != nil {
		return domain.RunPage{}, err
	}
	page := domain.RunPage{Runs: runs}
	if page.Runs == nil {
		page.Runs = []domain.Run{}
	}
	if len(runs) > pageSize {
		last := runs[pageSize-1]
		page.Runs = runs[:pageSize]
		page.Next = &domain.RunCursor{ConfirmedAt: last.ConfirmedAt, RunID: last.RunID}
	}
	return page, nil
}

// OwnsTask checks ownership independently of listing and pagination.
func (s *WorkflowStore) OwnsTask(ctx context.Context, owner, taskID string) (bool, error) {
	var owned bool
	err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM runs WHERE deployment_id=$1 AND owner=$2 AND task_id=$3)`,
		s.deployment, owner, taskID).Scan(&owned)
	return owned, err
}

type RunClaim struct {
	Owner, Lease string
	Run          domain.Run
}

// ClaimRun leases the least recently attempted unsettled run at a stage.
// Legacy runs can have been marked GATEWAY_DENIED while the task was still
// active. They remain claimable until the coordinator settles them at expiry.
func (s *WorkflowStore) ClaimRun(ctx context.Context, stage string, ttl time.Duration) (RunClaim, bool, error) {
	lease := protocol.NewUUID()
	claim := RunClaim{Lease: lease}
	err := s.db.QueryRow(ctx, `WITH candidate AS (
	    SELECT owner, run_id FROM runs WHERE deployment_id=$1 AND stage=$2
	    AND details ->> 'status' NOT IN ('EXPIRED', 'DECIDED', 'FAILED')
        AND NOT (details ->> 'status' = 'GATEWAY_DENIED'
            AND details @> '{"steps":[{"stage":"EXECUTE","status":"GATEWAY_DENIED"}]}'::jsonb
            AND ((details #>> '{task,expiresAt}')::bigint <= FLOOR(EXTRACT(EPOCH FROM clock_timestamp()))
                OR details @> jsonb_build_object('steps', jsonb_build_array(jsonb_build_object(
                    'stage', 'EXECUTE', 'status', 'GATEWAY_DENIED', 'code', $5::text)))))
	    AND (leased_until IS NULL OR leased_until <= clock_timestamp())
	    ORDER BY last_claimed_at, run_id FOR UPDATE SKIP LOCKED LIMIT 1
	)
	UPDATE runs r SET lease_id=$3::uuid,leased_until=clock_timestamp()+$4::bigint*interval '1 millisecond',
	    last_claimed_at=clock_timestamp()
	FROM candidate c WHERE r.deployment_id=$1 AND r.owner=c.owner AND r.run_id=c.run_id
	RETURNING r.owner,r.details`, s.deployment, stage, lease, ttl.Milliseconds(), domain.CodeAmountLimit).Scan(&claim.Owner, &claim.Run)
	if errors.Is(err, pgx.ErrNoRows) {
		return RunClaim{}, false, nil
	}
	return claim, err == nil, err
}

func (s *WorkflowStore) FinishRun(ctx context.Context, claim RunClaim, next domain.Run) error {
	_, err := s.finishRun(ctx, s.db, claim, next)
	return err
}

// PublishDelegation advances a leased run and makes its A1 assignment visible
// in one transaction. A stale claim or a newer grant revision cannot publish.
func (s *WorkflowStore) PublishDelegation(ctx context.Context, claim RunClaim, next domain.Run, actor string) error {
	return frameworkdb.RunInTx(ctx, s.db, func(tx frameworkdb.Tx) error {
		advanced, err := s.finishRun(ctx, tx, claim, next)
		if err != nil || !advanced {
			return err
		}
		return s.enqueue(ctx, tx, domain.Dispatch{Run: next, Actor: actor, GrantID: next.GrantID("G1"), Phase: "DELEGATE"})
	})
}

func (s *WorkflowStore) finishRun(ctx context.Context, q frameworkdb.Querier, claim RunClaim, next domain.Run) (bool, error) {
	// Keep any newer grant state written by browser control while releasing the lease.
	var advanced bool
	err := q.QueryRow(ctx, `UPDATE runs SET
        stage=CASE WHEN COALESCE((details ->> 'grantRevision')::bigint,0)=$7 THEN $5 ELSE stage END,
        details=CASE WHEN COALESCE((details ->> 'grantRevision')::bigint,0)=$7 THEN $6::jsonb ELSE details END,
        lease_id=NULL, leased_until=NULL
        WHERE deployment_id=$1 AND owner=$2 AND run_id=$3 AND lease_id=$4::uuid AND leased_until>clock_timestamp()
        RETURNING stage=$5`,
		s.deployment, claim.Owner, claim.Run.RunID, claim.Lease, next.Stage, next, claim.Run.GrantRevision).Scan(&advanced)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, changed(nil, 0)
	}
	return advanced, err
}

func (s *WorkflowStore) Enqueue(ctx context.Context, work domain.Dispatch) error {
	return s.enqueue(ctx, s.db, work)
}

func (s *WorkflowStore) enqueue(ctx context.Context, q frameworkdb.Querier, work domain.Dispatch) error {
	_, err := q.Exec(ctx, `INSERT INTO dispatches
		(deployment_id,run_id,task_id,actor,grant_id,phase,status,run_details) VALUES ($1,$2,$3,$4,$5,$6,'QUEUED',$7)
		ON CONFLICT (deployment_id,run_id,grant_id,phase) DO NOTHING`,
		s.deployment, work.RunID, work.TaskID, work.Actor, work.GrantID, work.Phase, work.Run)
	return err
}

const dispatchColumns = `d.run_details, d.actor, d.grant_id, d.phase, d.status,
	COALESCE(d.token_id, ''), COALESCE(d.lease_id::text, ''), COALESCE(FLOOR(EXTRACT(EPOCH FROM d.leased_until))::bigint,0),
	(d.execution_retired OR EXISTS (SELECT 1 FROM retired_dispatches r WHERE (r.deployment_id,r.run_id,r.grant_id)=(d.deployment_id,d.run_id,d.grant_id))),
	d.retry_round,d.failed_attempts,d.last_failure,CASE WHEN isfinite(d.available_at) THEN d.available_at END`

func scanDispatch(row pgx.Row) (domain.Dispatch, error) {
	var dispatch domain.Dispatch
	err := row.Scan(&dispatch.Run, &dispatch.Actor, &dispatch.GrantID, &dispatch.Phase,
		&dispatch.Status, &dispatch.TokenID, &dispatch.LeaseID, &dispatch.LeaseUntil, &dispatch.ReconcileOnly,
		&dispatch.Attempts.Round, &dispatch.Attempts.Failures, &dispatch.Attempts.LastFailure, &dispatch.Attempts.AvailableAt)
	return dispatch, err
}

func (s *WorkflowStore) ClaimDispatch(ctx context.Context, actor, token string, ttl time.Duration) (domain.Dispatch, bool, error) {
	var dispatch domain.Dispatch
	err := frameworkdb.RunInTx(ctx, s.db, func(tx frameworkdb.Tx) error {
		if err := tx.AdvisoryXactLock(ctx, s.deployment+"/dispatch/"+actor); err != nil {
			return err
		}
		if err := s.reapExpiredDispatches(ctx, tx, actor); err != nil {
			return err
		}
		current, err := scanDispatch(tx.QueryRow(ctx, `SELECT `+dispatchColumns+` FROM dispatches d
			WHERE deployment_id=$1 AND actor=$2 AND status='CLAIMED' AND leased_until > clock_timestamp() LIMIT 1`,
			s.deployment, actor))
		if err == nil {
			if current.TokenID == token {
				dispatch = current
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		dispatch, err = scanDispatch(tx.QueryRow(ctx, `WITH candidate AS (
			SELECT run_id,grant_id,phase FROM dispatches WHERE deployment_id=$1 AND actor=$2 AND status='QUEUED'
			AND failed_attempts<$6 AND available_at <= clock_timestamp()
			AND COALESCE(NULLIF((run_details #>> '{task,expiresAt}')::bigint,0)>EXTRACT(EPOCH FROM clock_timestamp()),true)
			ORDER BY last_claimed_at, created_at, run_id FOR UPDATE SKIP LOCKED LIMIT 1
		)
		UPDATE dispatches d SET last_claimed_at=clock_timestamp(),status='CLAIMED',token_id=$3,lease_id=$5::uuid,leased_until=clock_timestamp()+$4::bigint*interval '1 millisecond'
		FROM candidate c WHERE d.deployment_id=$1 AND (d.run_id,d.grant_id,d.phase)=(c.run_id,c.grant_id,c.phase)
		RETURNING `+dispatchColumns,
			s.deployment, actor, token, ttl.Milliseconds(), protocol.NewUUID(), domain.DispatchAttemptLimit))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	return dispatch, dispatch.RunID != "", err
}

// A failure consumes the current lease, so a duplicate release and the
// expiry sweep cannot charge the same attempt. An exhausted row keeps its
// work and original grant for later recovery.
const dispatchFailureUpdate = `status='QUEUED',token_id=NULL,lease_id=NULL,leased_until=NULL,
	failed_attempts=d.failed_attempts+1, order_recovery_done=FALSE, available_at=CASE d.failed_attempts
		WHEN 0 THEN clock_timestamp()+interval '5 seconds'
		WHEN 1 THEN clock_timestamp()+interval '15 seconds'
		ELSE 'infinity'::timestamptz END`

// ReapExpiredDispatches advances abandoned leases even when no worker polls
// the queue. Claim also sweeps expirations for its own actor before selecting.
func (s *WorkflowStore) ReapExpiredDispatches(ctx context.Context) error {
	return s.reapExpiredDispatches(ctx, s.db, "")
}

func (s *WorkflowStore) reapExpiredDispatches(ctx context.Context, q frameworkdb.Querier, actor string) error {
	_, err := q.Exec(ctx, `WITH expired AS (
		SELECT run_id,grant_id,phase FROM dispatches WHERE deployment_id=$1 AND ($2='' OR actor=$2)
		AND status='CLAIMED' AND leased_until<=clock_timestamp()
		ORDER BY leased_until FOR UPDATE SKIP LOCKED LIMIT 32
	) UPDATE dispatches d SET `+dispatchFailureUpdate+`,last_failure=$3
	FROM expired e WHERE d.deployment_id=$1 AND (d.run_id,d.grant_id,d.phase)=(e.run_id,e.grant_id,e.phase)`,
		s.deployment, actor, domain.DispatchLeaseExpired)
	return err
}

func (s *WorkflowStore) DispatchByClaim(ctx context.Context, actor, token string) (domain.Dispatch, error) {
	item, err := scanDispatch(s.db.QueryRow(ctx, `SELECT `+dispatchColumns+` FROM dispatches d
		WHERE deployment_id=$1 AND actor=$2 AND token_id=$3 AND status='CLAIMED' AND leased_until > clock_timestamp()`,
		s.deployment, actor, token))
	return item, missing(err, "active task claim not found")
}

func (s *WorkflowStore) Dispatches(ctx context.Context, actor string) ([]domain.Dispatch, error) {
	rows, err := s.db.Query(ctx, `SELECT `+dispatchColumns+` FROM dispatches d
		WHERE deployment_id=$1 AND ($2='' OR actor=$2) ORDER BY created_at DESC LIMIT 100`, s.deployment, actor)
	return collectDispatches(rows, err)
}

func (s *WorkflowStore) ExecutionDispatches(ctx context.Context, runID string) ([]domain.Dispatch, error) {
	rows, err := s.db.Query(ctx, `SELECT `+dispatchColumns+` FROM dispatches d
        WHERE deployment_id=$1 AND run_id=$2 AND phase='EXECUTE'`, s.deployment, runID)
	return collectDispatches(rows, err)
}

// RecoverableOrders pages through retired, expired and released execution dispatches.
// The cursor advances even if a peer is temporarily unavailable.
func (s *WorkflowStore) RecoverableOrders(ctx context.Context, after domain.Dispatch) ([]domain.Dispatch, error) {
	rows, err := s.db.Query(ctx, `SELECT `+dispatchColumns+` FROM dispatches d
		WHERE deployment_id=$1 AND phase='EXECUTE' AND NOT order_recovery_done
		AND (run_id, grant_id) > ($2, $3)
		AND ((run_details #>> '{task,expiresAt}')::bigint <= FLOOR(EXTRACT(EPOCH FROM clock_timestamp()))
			OR (status='QUEUED' AND available_at>'-infinity'::timestamptz)
			OR execution_retired OR EXISTS (SELECT 1 FROM retired_dispatches r
				WHERE (r.deployment_id,r.run_id,r.grant_id)=(d.deployment_id,d.run_id,d.grant_id)))
		ORDER BY run_id, grant_id LIMIT 16`, s.deployment, after.RunID, after.GrantID)
	return collectDispatches(rows, err)
}

// CompleteOrderRecovery marks a dispatch with a definitive local outcome.
func (s *WorkflowStore) CompleteOrderRecovery(ctx context.Context, item domain.Dispatch) error {
	_, err := s.db.Exec(ctx, `UPDATE dispatches d SET order_recovery_done=TRUE
		WHERE deployment_id=$1 AND run_id=$2 AND grant_id=$3 AND phase='EXECUTE'
		AND retry_round=$4 AND failed_attempts=$5 AND (status='QUEUED' OR execution_retired
			OR EXISTS (SELECT 1 FROM retired_dispatches r WHERE (r.deployment_id,r.run_id,r.grant_id)=(d.deployment_id,d.run_id,d.grant_id))
			OR (run_details #>> '{task,expiresAt}')::bigint <= FLOOR(EXTRACT(EPOCH FROM clock_timestamp())))`,
		s.deployment, item.RunID, item.GrantID, item.Attempts.Round, item.Attempts.Failures)
	return err
}

func collectDispatches(rows pgx.Rows, err error) ([]domain.Dispatch, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]domain.Dispatch, 0)
	for rows.Next() {
		item, err := scanDispatch(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *WorkflowStore) CompleteDispatch(ctx context.Context, item domain.Dispatch) error {
	return s.releaseDispatch(ctx, item, "COMPLETED", 0)
}

// FailDispatch releases the exact active lease and records a canonical reason.
func (s *WorkflowStore) FailDispatch(ctx context.Context, item domain.Dispatch, failure domain.DispatchFailure) error {
	tag, err := s.db.Exec(ctx, `UPDATE dispatches d SET `+dispatchFailureUpdate+`,last_failure=$8
		WHERE deployment_id=$1 AND run_id=$2 AND grant_id=$3 AND phase=$4 AND actor=$5 AND token_id=$6 AND lease_id=$7::uuid
		AND leased_until>clock_timestamp() AND status='CLAIMED'`,
		s.deployment, item.RunID, item.GrantID, item.Phase, item.Actor, item.TokenID, item.LeaseID, failure)
	return changed(err, tag.RowsAffected())
}

// DeferDispatch frees this lease and delays its next eligibility so an
// unavailable authorization or dependency cannot monopolize the actor.
func (s *WorkflowStore) DeferDispatch(ctx context.Context, item domain.Dispatch) error {
	return s.releaseDispatch(ctx, item, "QUEUED", 5*time.Second)
}

func (s *WorkflowStore) releaseDispatch(ctx context.Context, item domain.Dispatch, next string, delay time.Duration) error {
	result, err := s.db.Exec(ctx, `UPDATE dispatches SET status=$8,token_id=NULL,lease_id=NULL,leased_until=NULL,
        available_at=clock_timestamp()+$9::bigint*interval '1 millisecond',
		order_recovery_done=CASE WHEN $8='QUEUED' THEN FALSE ELSE order_recovery_done END
        WHERE deployment_id=$1 AND run_id=$2 AND grant_id=$3 AND phase=$4 AND actor=$5 AND token_id=$6 AND lease_id=$7::uuid
        AND leased_until > clock_timestamp() AND status='CLAIMED'`,
		s.deployment, item.RunID, item.GrantID, item.Phase, item.Actor, item.TokenID, item.LeaseID, next, delay.Milliseconds())
	return changed(err, result.RowsAffected())
}

// RetireDispatch makes the current lease and any later claims reconciliation-only.
func (s *WorkflowStore) RetireDispatch(ctx context.Context, item domain.Dispatch) error {
	result, err := s.db.Exec(ctx, `UPDATE dispatches SET execution_retired=TRUE
        WHERE deployment_id=$1 AND run_id=$2 AND grant_id=$3 AND phase=$4 AND actor=$5 AND token_id=$6 AND lease_id=$7::uuid
        AND leased_until > clock_timestamp() AND status='CLAIMED'`,
		s.deployment, item.RunID, item.GrantID, item.Phase, item.Actor, item.TokenID, item.LeaseID)
	return changed(err, result.RowsAffected())
}

func changed(err error, rows int64) error {
	if err == nil && rows != 1 {
		return registry.NewError(protocol.ErrCodeStateChanged, "task lease changed")
	}
	return err
}

func missing(err error, message string) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return registry.NewError("NOT_FOUND", message)
	}
	return err
}

func (s *WorkflowStore) HasDispatch(ctx context.Context, runId string) (bool, error) {
	var found bool
	err := s.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM dispatches WHERE deployment_id=$1 AND run_id=$2)`, s.deployment, runId).Scan(&found)
	return found, err
}
