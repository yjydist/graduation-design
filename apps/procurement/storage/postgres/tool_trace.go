package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/jackc/pgx/v5/pgxpool"

	"grad/procurement/auth"
	"grad/procurement/domain"
)

// ToolTraceStore writes sanitized trace relationships in one deployment and domain.
type ToolTraceStore struct {
	pool         *pgxpool.Pool
	deploymentID string
	domainID     string
}

func NewToolTraceStore(pool *pgxpool.Pool, deploymentID, domainID string) *ToolTraceStore {
	return &ToolTraceStore{pool: pool, deploymentID: deploymentID, domainID: domainID}
}

func (s *ToolTraceStore) StartToolTrace(ctx context.Context, identity auth.MCPIdentity, tool string) (int64, error) {
	if identity.DeploymentID != s.deploymentID || identity.DomainID != s.domainID {
		return 0, auth.ErrScopeForbidden
	}
	var id int64
	err := s.pool.QueryRow(ctx, `INSERT INTO tool_traces (deployment_id, domain_id, subject_did, principal_kind, tool)
		VALUES ($1,$2,$3,$4,$5) RETURNING trace_id`, s.deploymentID, s.domainID, identity.SubjectDID, identity.Kind, tool).Scan(&id)
	return id, err
}

func (s *ToolTraceStore) FinishToolTrace(ctx context.Context, id int64, outcome domain.ToolTraceOutcome) error {
	_, err := s.pool.Exec(ctx, `UPDATE tool_traces SET task_id=NULLIF($1,''), run_id=NULLIF($2,''),
		code=$3, finished_at=clock_timestamp()
		WHERE deployment_id=$4 AND domain_id=$5 AND trace_id=$6 AND finished_at IS NULL`,
		outcome.TaskID, outcome.RunID, outcome.Code, s.deploymentID, s.domainID, id)
	return err
}

// ToolTraces retrieves a run's audit projection. The caller authorizes the
// requested run before using this storage method.
func (s *ToolTraceStore) ToolTraces(ctx context.Context, runID string) ([]domain.ToolTrace, error) {
	return s.ToolTracesForRuns(ctx, []string{runID})
}

// ToolTracesForRuns reads traces for the requested local runs in one query.
func (s *ToolTraceStore) ToolTracesForRuns(ctx context.Context, runIDs []string) ([]domain.ToolTrace, error) {
	rows, err := s.pool.Query(ctx, `SELECT trace_id, subject_did, principal_kind, tool, COALESCE(task_id,''), COALESCE(run_id,''),
		code, started_at, finished_at FROM tool_traces
		WHERE deployment_id=$1 AND domain_id=$2 AND run_id=ANY($3::text[]) ORDER BY trace_id`, s.deploymentID, s.domainID, runIDs)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.ToolTrace, error) {
		trace := domain.ToolTrace{DomainID: s.domainID}
		err := row.Scan(&trace.ID, &trace.SubjectDID, &trace.Kind, &trace.Tool, &trace.TaskID, &trace.RunID,
			&trace.Code, &trace.StartedAt, &trace.FinishedAt)
		return trace, err
	})
}
