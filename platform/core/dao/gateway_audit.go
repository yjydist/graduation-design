package dao

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"grad/platform/internal/gatewaymodel"
	"grad/protocol"
)

const outcomeCaseColumns = `case_id, send_revision, actor, task_id, idempotency_key, request_hash, challenge_ids, request_json, created_at`

func (g *GatewayRepository) LockOutcomeCase(ctx context.Context, id string) (gatewaymodel.OutcomeCase, error) {
	row := g.query(ctx).QueryRow(ctx, `SELECT `+outcomeCaseColumns+` FROM order_outcome_cases
        WHERE deployment_id=$1 AND case_id=$2 FOR UPDATE`, g.deploymentID, id)
	return scanOutcomeCase(row)
}

func (g *GatewayRepository) LockOutcomeCaseForOrder(ctx context.Context, key gatewaymodel.ActionKey) (gatewaymodel.OutcomeCase, error) {
	row := g.query(ctx).QueryRow(ctx, `SELECT `+outcomeCaseColumns+` FROM order_outcome_cases
        WHERE deployment_id=$1 AND actor=$2 AND task_id=$3 AND idempotency_key=$4 FOR UPDATE`, g.deploymentID, key.Actor, key.TaskID, key.IdempotencyKey)
	return scanOutcomeCase(row)
}

func scanOutcomeCase(row pgx.Row) (gatewaymodel.OutcomeCase, error) {
	var c gatewaymodel.OutcomeCase
	err := row.Scan(&c.CaseID, &c.SendRevision, &c.Actor, &c.TaskID, &c.IdempotencyKey, &c.RequestHash, &c.ChallengeIDs, &c.RequestJSON, &c.CreatedAt)
	return c, gatewayNotFound(err)
}

func (g *GatewayRepository) InsertOutcomeCase(ctx context.Context, c gatewaymodel.OutcomeCase) (bool, error) {
	tag, err := g.query(ctx).Exec(ctx, `INSERT INTO order_outcome_cases (deployment_id, `+outcomeCaseColumns+`)
        VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT DO NOTHING`, g.deploymentID, c.CaseID, c.SendRevision,
		c.Actor, c.TaskID, c.IdempotencyKey, c.RequestHash, c.ChallengeIDs, c.RequestJSON, c.CreatedAt)
	return tag.RowsAffected() == 1, err
}

func (g *GatewayRepository) ListBoundChallengeIDs(ctx context.Context, actor, taskID, hash string) ([]string, error) {
	return collectGatewayRows(ctx, g.query(ctx), pgx.RowTo[string], `SELECT challenge_id
        FROM challenges WHERE deployment_id=$1 AND actor=$2 AND task_id=$3 AND request_hash=$4`,
		g.deploymentID, actor, taskID, hash)
}

func (g *GatewayRepository) LockBoundChallenges(ctx context.Context, ids []string) ([]gatewaymodel.Challenge, error) {
	return collectGatewayRows(ctx, g.query(ctx), func(row pgx.CollectableRow) (gatewaymodel.Challenge, error) {
		var ch gatewaymodel.Challenge
		err := row.Scan(&ch.ChallengeID, &ch.Actor, &ch.TaskID, &ch.RequestHash, &ch.ExpiresAt, &ch.ConsumedAt, &ch.DecisionID)
		return ch, err
	}, `SELECT challenge_id, actor, task_id, request_hash, expires_at, consumed_at, decision_id
        FROM challenges WHERE deployment_id=$1 AND challenge_id=ANY($2) ORDER BY challenge_id FOR UPDATE`, g.deploymentID, ids)
}

func (g *GatewayRepository) ReadLockedBusinessKey(ctx context.Context, key gatewaymodel.ActionKey) (gatewaymodel.BusinessKey, error) {
	return g.readBusinessKey(ctx, key, false)
}

func (g *GatewayRepository) LockOrderForAudit(ctx context.Context, key gatewaymodel.ActionKey) (gatewaymodel.AuditedOrder, error) {
	var record gatewaymodel.AuditedOrder
	o := &record.Order
	err := g.query(ctx).QueryRow(ctx, `SELECT `+orderColumns+`,decision_id FROM orders
        WHERE deployment_id=$1 AND actor=$2 AND task_id=$3 AND idempotency_key=$4 FOR SHARE`,
		g.deploymentID, key.Actor, key.TaskID, key.IdempotencyKey).Scan(&o.OrderID, &o.QuoteID, &o.TaskID, &o.Actor, &o.SupplierID, &o.ProductID,
		&o.Quantity, &o.Currency, &o.TotalAmountMinor, &o.IdempotencyKey, &o.Status, &o.CreatedAt, &record.DecisionID)
	return record, gatewayNotFound(err)
}

func (g *GatewayRepository) HasAllowedDecision(ctx context.Context, key gatewaymodel.ActionKey) (bool, error) {
	var found bool
	err := g.query(ctx).QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM decisions WHERE deployment_id=$1 AND actor=$2
        AND task_id=$3 AND action=$4 AND idempotency_key=$5 AND outcome='ALLOW')`,
		g.deploymentID, key.Actor, key.TaskID, key.Action, key.IdempotencyKey).Scan(&found)
	return found, err
}

func (g *GatewayRepository) GetDecisionOutcome(ctx context.Context, id string) (string, error) {
	var outcome string
	err := g.query(ctx).QueryRow(ctx, `SELECT outcome FROM decisions WHERE deployment_id=$1 AND decision_id=$2`, g.deploymentID, id).Scan(&outcome)
	return outcome, gatewayNotFound(err)
}

func (g *GatewayRepository) NextAuditCheck(ctx context.Context, caseID string) (int64, error) {
	tx, ok := Transaction(ctx)
	if !ok {
		return 0, errors.New("audit sequence requires an active transaction")
	}
	// Cases without a stop-send registration and forks across historical replay
	// still serialize allocation on the same immutable receipt key.
	if err := tx.AdvisoryXactLock(ctx, "gateway/audit/"+g.deploymentID+"/"+caseID); err != nil {
		return 0, err
	}
	var checkNo int64
	err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(check_no),0)+1 FROM order_outcome_audits
        WHERE deployment_id=$1 AND case_id=$2`, g.deploymentID, caseID).Scan(&checkNo)
	return checkNo, err
}

// InsertAudit appends the audit and its immutable receipt in the caller's transaction.
func (g *GatewayRepository) InsertAudit(ctx context.Context, audit protocol.AuditOrderOutcomeResponse) error {
	q := g.query(ctx)
	_, err := q.Exec(ctx, `INSERT INTO order_outcome_audits(
        deployment_id, case_id, check_no, send_revision, actor, task_id, idempotency_key,
        request_hash, outcome, order_id, creation_decision_id, historical_status, historical_reason, verifier_id, audit_at
    ) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`, g.deploymentID, audit.CaseID, audit.CheckNo, audit.SendRevision,
		audit.Actor, audit.TaskID, audit.IdempotencyKey, audit.RequestHash, audit.Outcome, audit.OrderID, audit.CreationDecisionID,
		audit.HistoricalStatus, audit.HistoricalReason, audit.VerifierID, audit.AuditAt)
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, `INSERT INTO order_outcome_outbox (deployment_id, case_id, send_revision, check_no, receipt_json)
        VALUES($1,$2,$3,$4,$5)`, g.deploymentID, audit.CaseID, audit.SendRevision, audit.CheckNo, audit.Receipt)
	return err
}
