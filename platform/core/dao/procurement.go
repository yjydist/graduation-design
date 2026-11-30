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

// ProcurementStore persists drafts, runs, controls and audit traces scoped to a workbench.
type ProcurementStore struct {
	workbenchTraces
}

func NewProcurementStore(pool *pgxpool.Pool, deploymentID, domainID string) *ProcurementStore {
	return &ProcurementStore{workbenchTraces{pool: pool, deploymentID: deploymentID, domainID: domainID}}
}

// workbenchTraces shares evidence persistence without sharing the run and
// dispatch queues or their leases.
type workbenchTraces struct {
	pool         *pgxpool.Pool
	deploymentID string
	domainID     string
}

func (s workbenchTraces) Traces(ctx context.Context, id string) ([]m.ToolTrace, error) {
	rows, err := s.pool.Query(ctx, `SELECT body FROM workbench_tool_trace
		WHERE deployment_id=$1 AND domain_id=$2 AND run_id=$3 ORDER BY seq`, s.deploymentID, s.domainID, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[m.ToolTrace])
}

func (s workbenchTraces) AddTrace(ctx context.Context, id string, trace m.ToolTrace) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO workbench_tool_trace(deployment_id,domain_id,run_id,body)
		VALUES($1,$2,$3,$4)`, s.deploymentID, s.domainID, id, trace)
	return err
}

func (s *ProcurementStore) Write(ctx context.Context, fn func(context.Context) error) error {
	return RunInTx(ctx, s.pool, func(tx Tx) error {
		return fn(TransactionContext(ctx, tx))
	})
}

func (s *ProcurementStore) db(ctx context.Context) Querier {
	if tx, ok := Transaction(ctx); ok {
		return tx
	}
	return s.pool
}

func workbenchLookup(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return m.ErrNotFound
	}
	return err
}

func (s *ProcurementStore) AddDraft(ctx context.Context, owner string, draft m.Draft) error {
	_, err := s.db(ctx).Exec(ctx, `INSERT INTO workbench_drafts(deployment_id,domain_id,owner_id,draft_id,version,body)
		VALUES($1,$2,$3,$4,$5,$6)`, s.deploymentID, s.domainID, owner, draft.DraftID, draft.Version, draft)
	return err
}

func (s *ProcurementStore) Draft(ctx context.Context, owner, id string) (m.Draft, error) {
	var draft m.Draft
	err := s.db(ctx).QueryRow(ctx, `SELECT body FROM workbench_drafts WHERE deployment_id=$1 AND domain_id=$2 AND owner_id=$3 AND draft_id=$4`,
		s.deploymentID, s.domainID, owner, id).Scan(&draft)
	return draft, workbenchLookup(err)
}

func (s *ProcurementStore) UpdateDraft(ctx context.Context, owner string, priorVersion int64, draft m.Draft) (bool, error) {
	tag, err := s.db(ctx).Exec(ctx, `UPDATE workbench_drafts SET version=$6,body=$7
		WHERE deployment_id=$1 AND domain_id=$2 AND owner_id=$3 AND draft_id=$4 AND version=$5 AND run_id IS NULL`,
		s.deploymentID, s.domainID, owner, draft.DraftID, priorVersion, draft.Version, draft)
	return tag.RowsAffected() == 1, err
}

func (s *ProcurementStore) LockDraft(ctx context.Context, owner, id string) (m.Draft, *string, error) {
	var draft m.Draft
	var existing *string
	err := s.db(ctx).QueryRow(ctx, `SELECT body,run_id FROM workbench_drafts
		WHERE deployment_id=$1 AND domain_id=$2 AND owner_id=$3 AND draft_id=$4 FOR UPDATE`,
		s.deploymentID, s.domainID, owner, id).Scan(&draft, &existing)
	return draft, existing, workbenchLookup(err)
}

func (s *ProcurementStore) AddRun(ctx context.Context, owner string, run m.Run) error {
	q := s.db(ctx)
	_, err := q.Exec(ctx, `INSERT INTO workbench_runs(deployment_id,domain_id,owner_id,run_id,task_id,status,body)
		VALUES($1,$2,$3,$4,$5,$6,$7)`, s.deploymentID, s.domainID, owner, run.RunID, run.TaskID, run.Status, run)
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, `UPDATE workbench_drafts SET run_id=$5 WHERE deployment_id=$1 AND domain_id=$2 AND owner_id=$3 AND draft_id=$4`,
		s.deploymentID, s.domainID, owner, run.DraftID, run.RunID)
	return err
}

func (s *ProcurementStore) Run(ctx context.Context, owner, id string) (m.Run, error) {
	var run m.Run
	err := s.db(ctx).QueryRow(ctx, `SELECT body FROM workbench_runs WHERE deployment_id=$1 AND domain_id=$2 AND owner_id=$3 AND run_id=$4`,
		s.deploymentID, s.domainID, owner, id).Scan(&run)
	return run, workbenchLookup(err)
}

func (s *ProcurementStore) Runs(ctx context.Context, owner string) ([]m.Run, error) {
	rows, err := s.db(ctx).Query(ctx, `SELECT body FROM workbench_runs
		WHERE deployment_id=$1 AND domain_id=$2 AND owner_id=$3 ORDER BY created_at DESC`, s.deploymentID, s.domainID, owner)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[m.Run])
}

func (s *ProcurementStore) Control(ctx context.Context, runID, key string) (m.Control, error) {
	c := m.Control{RunKey: m.RunKey{ID: runID}, Key: key}
	err := s.db(ctx).QueryRow(ctx, `SELECT method,input FROM workbench_grant_controls
		WHERE deployment_id=$1 AND domain_id=$2 AND run_id=$3 AND request_key=$4`, s.deploymentID, s.domainID, runID, key).Scan(&c.Method, &c.Input)
	return c, workbenchLookup(err)
}

func (s *ProcurementStore) AddControl(ctx context.Context, c m.Control) error {
	_, err := s.db(ctx).Exec(ctx, `INSERT INTO workbench_grant_controls(deployment_id,domain_id,run_id,request_key,method,input)
		VALUES($1,$2,$3,$4,$5,$6)`, s.deploymentID, s.domainID, c.ID, c.Key, c.Method, c.Input)
	return err
}

func (s *ProcurementStore) PendingControls(ctx context.Context) ([]m.Control, error) {
	rows, err := s.db(ctx).Query(ctx, `SELECT r.owner_id,c.run_id,c.request_key,c.method,c.input
		FROM workbench_grant_controls c JOIN workbench_runs r USING(deployment_id,domain_id,run_id)
		WHERE c.deployment_id=$1 AND c.domain_id=$2 AND NOT c.terminal`, s.deploymentID, s.domainID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (m.Control, error) {
		var c m.Control
		err := row.Scan(&c.Owner, &c.ID, &c.Key, &c.Method, &c.Input)
		return c, err
	})
}

func (s *ProcurementStore) CompleteControl(ctx context.Context, runID, key string) error {
	_, err := s.db(ctx).Exec(ctx, `UPDATE workbench_grant_controls SET terminal=true
		WHERE deployment_id=$1 AND domain_id=$2 AND run_id=$3 AND request_key=$4`, s.deploymentID, s.domainID, runID, key)
	return err
}

func (s *ProcurementStore) PendingRuns(ctx context.Context) ([]m.RunKey, error) {
	rows, err := s.db(ctx).Query(ctx, `SELECT owner_id,run_id FROM workbench_runs
		WHERE deployment_id=$1 AND domain_id=$2 AND status IN ('PENDING','OUTCOME_UNKNOWN')
		AND next_attempt_at<=statement_timestamp() AND (lease_until IS NULL OR lease_until<=statement_timestamp())
		ORDER BY next_attempt_at,run_id LIMIT 50`, s.deploymentID, s.domainID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (m.RunKey, error) {
		var k m.RunKey
		err := row.Scan(&k.Owner, &k.ID)
		return k, err
	})
}

// ClaimRun returns a persisted lease token and releases the connection before
// the caller invokes agents or peers. An empty token means the run is busy.
func (s *ProcurementStore) ClaimRun(ctx context.Context, owner, id string, advance bool, ttl time.Duration) (m.Run, string, error) {
	var run m.Run
	var token string
	err := s.db(ctx).QueryRow(ctx, `UPDATE workbench_runs SET lease_token=$5::uuid,
		lease_until=clock_timestamp()+$6::bigint*interval '1 millisecond',
		next_attempt_at=CASE WHEN $7 THEN clock_timestamp() ELSE next_attempt_at END
		WHERE deployment_id=$1 AND domain_id=$2 AND owner_id=$3 AND run_id=$4
		AND (lease_until IS NULL OR lease_until<=clock_timestamp())
		AND (NOT $7 OR (status IN ('PENDING','OUTCOME_UNKNOWN') AND next_attempt_at<=statement_timestamp()))
		RETURNING body,lease_token::text`, s.deploymentID, s.domainID, owner, id, protocol.NewUUID(), ttl.Milliseconds(), advance).Scan(&run, &token)
	if errors.Is(err, pgx.ErrNoRows) {
		_, err = s.Run(ctx, owner, id)
	}
	return run, token, err
}

func (s *ProcurementStore) SaveRun(ctx context.Context, owner, token string, run m.Run) error {
	tag, err := s.db(ctx).Exec(ctx, `UPDATE workbench_runs SET status=$6,body=$7,lease_token=NULL,lease_until=NULL
		WHERE deployment_id=$1 AND domain_id=$2 AND owner_id=$3 AND run_id=$4
		AND lease_token=$5::uuid AND lease_until>clock_timestamp()`,
		s.deploymentID, s.domainID, owner, run.RunID, token, run.Status, run)
	if err == nil && tag.RowsAffected() == 0 {
		return preg.NewError(preg.ErrCodeStateChanged, "procurement run claim expired")
	}
	return err
}

func (s *ProcurementStore) ReleaseRun(ctx context.Context, owner, id, token string) error {
	_, err := s.db(ctx).Exec(ctx, `UPDATE workbench_runs SET lease_token=NULL,lease_until=NULL
		WHERE deployment_id=$1 AND domain_id=$2 AND owner_id=$3 AND run_id=$4 AND lease_token=$5::uuid`,
		s.deploymentID, s.domainID, owner, id, token)
	return err
}
