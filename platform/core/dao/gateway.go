package dao

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"grad/platform/internal/gatewaymodel"
	"grad/protocol"
)

// GatewayRepository scopes persistence to a single supplier gateway deployment.
type GatewayRepository struct {
	pool         *pgxpool.Pool
	deploymentID string
}

func NewGatewayRepository(pool *pgxpool.Pool, deploymentID string) *GatewayRepository {
	return &GatewayRepository{pool: pool, deploymentID: deploymentID}
}

// Write executes the domain operation in a read-committed transaction.
func (g *GatewayRepository) Write(ctx context.Context, fn func(context.Context) error) error {
	return RunInTx(ctx, g.pool, func(tx Tx) error { return fn(TransactionContext(ctx, tx)) })
}

// Read provides repeatable read across all repository reads in the callback.
func (g *GatewayRepository) Read(ctx context.Context, fn func(context.Context) error) error {
	return RunRepeatableReadTx(ctx, g.pool, func(tx Tx) error { return fn(TransactionContext(ctx, tx)) })
}

func (g *GatewayRepository) query(ctx context.Context) Querier {
	if tx, ok := Transaction(ctx); ok {
		return tx
	}
	return g.pool
}

func (g *GatewayRepository) ClockEpochSeconds(ctx context.Context) (int64, error) {
	tx, ok := Transaction(ctx)
	if !ok {
		return 0, errors.New("gateway clock requires an active transaction")
	}
	return tx.ClockEpochSeconds(ctx)
}

func (g *GatewayRepository) Ping(ctx context.Context) error { return g.pool.Ping(ctx) }

func (g *GatewayRepository) InsertChallenge(ctx context.Context, ch gatewaymodel.Challenge) error {
	_, err := g.query(ctx).Exec(ctx, `INSERT INTO challenges(
		deployment_id, challenge_id, nonce, actor, task_id, request_hash, audience, issued_at, expires_at
	) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
		g.deploymentID, ch.ChallengeID, ch.Nonce, ch.Actor, ch.TaskID, ch.RequestHash, ch.Audience, ch.IssuedAt, ch.ExpiresAt)
	return err
}

func (g *GatewayRepository) GetChallenge(ctx context.Context, id string, lock bool) (gatewaymodel.Challenge, error) {
	sql := `SELECT nonce, actor, task_id, request_hash, audience, issued_at, expires_at, consumed_at, decision_id
		FROM challenges WHERE deployment_id=$1 AND challenge_id=$2`
	if lock {
		sql += ` FOR UPDATE`
	}
	var ch gatewaymodel.Challenge
	ch.ChallengeID = id
	err := g.query(ctx).QueryRow(ctx, sql, g.deploymentID, id).Scan(&ch.Nonce, &ch.Actor, &ch.TaskID,
		&ch.RequestHash, &ch.Audience, &ch.IssuedAt, &ch.ExpiresAt, &ch.ConsumedAt, &ch.DecisionID)
	return ch, gatewayNotFound(err)
}

func (g *GatewayRepository) ConsumeChallenge(ctx context.Context, id, decision string, consumedAt int64) error {
	_, err := g.query(ctx).Exec(ctx, `UPDATE challenges SET consumed_at=$1, decision_id=$2
		WHERE deployment_id=$3 AND challenge_id=$4`, consumedAt, decision, g.deploymentID, id)
	return err
}

func (g *GatewayRepository) LockBusinessKey(ctx context.Context, key gatewaymodel.ActionKey) (gatewaymodel.BusinessKey, error) {
	return g.readBusinessKey(ctx, key, true)
}

func (g *GatewayRepository) readBusinessKey(ctx context.Context, key gatewaymodel.ActionKey, exclusive bool) (gatewaymodel.BusinessKey, error) {
	sql := `SELECT request_hash, status, resource_id, decision_id FROM business_keys
        WHERE deployment_id=$1 AND actor=$2 AND task_id=$3 AND action=$4 AND idempotency_key=$5`
	if exclusive {
		sql += ` FOR UPDATE`
	} else {
		sql += ` FOR SHARE`
	}
	var record gatewaymodel.BusinessKey
	err := g.query(ctx).QueryRow(ctx, sql, g.deploymentID, key.Actor, key.TaskID, key.Action, key.IdempotencyKey).
		Scan(&record.RequestHash, &record.Status, &record.ResourceID, &record.DecisionID)
	return record, gatewayNotFound(err)
}

func (g *GatewayRepository) BeginBusinessKey(ctx context.Context, key gatewaymodel.ActionKey, hash string) (bool, error) {
	command, err := g.query(ctx).Exec(ctx, `INSERT INTO business_keys
		(deployment_id, actor, task_id, action, idempotency_key, request_hash, status)
		VALUES ($1,$2,$3,$4,$5,$6,'IN_PROGRESS') ON CONFLICT DO NOTHING`,
		g.deploymentID, key.Actor, key.TaskID, key.Action, key.IdempotencyKey, hash)
	return command.RowsAffected() == 1, err
}

func (g *GatewayRepository) DiscardBusinessKey(ctx context.Context, key gatewaymodel.ActionKey) error {
	_, err := g.query(ctx).Exec(ctx, `DELETE FROM business_keys
		WHERE deployment_id=$1 AND actor=$2 AND task_id=$3 AND action=$4 AND idempotency_key=$5`,
		g.deploymentID, key.Actor, key.TaskID, key.Action, key.IdempotencyKey)
	return err
}

func (g *GatewayRepository) CompleteBusinessKey(ctx context.Context, key gatewaymodel.ActionKey, resource, decision string) error {
	_, err := g.query(ctx).Exec(ctx, `UPDATE business_keys SET status='COMPLETED', resource_id=$1, decision_id=$2, updated_at=NOW()
		WHERE deployment_id=$3 AND actor=$4 AND task_id=$5 AND action=$6 AND idempotency_key=$7`,
		resource, decision, g.deploymentID, key.Actor, key.TaskID, key.Action, key.IdempotencyKey)
	return err
}

func (g *GatewayRepository) AdvanceTrustedContext(ctx context.Context, next gatewaymodel.TrustedContext) (bool, error) {
	if next.ContextVersion == 1 {
		command, err := g.query(ctx).Exec(ctx, `INSERT INTO trusted_contexts
			(deployment_id, task_id, context_version, source_id, observed_at, risk_level, access_deadline)
			VALUES ($1,$2,1,$3,$4,$5,$6) ON CONFLICT DO NOTHING`,
			g.deploymentID, next.TaskID, next.SourceID, next.ObservedAt, next.RiskLevel, next.AccessDeadline)
		return command.RowsAffected() == 1, err
	}
	command, err := g.query(ctx).Exec(ctx, `UPDATE trusted_contexts SET
		context_version=$1, source_id=$2, observed_at=$3, risk_level=$4, access_deadline=$5, updated_at=NOW()
		WHERE deployment_id=$6 AND task_id=$7 AND context_version=$1-1`, next.ContextVersion, next.SourceID,
		next.ObservedAt, next.RiskLevel, next.AccessDeadline, g.deploymentID, next.TaskID)
	return command.RowsAffected() == 1, err
}

func (g *GatewayRepository) LockTrustedContext(ctx context.Context, taskID string) (gatewaymodel.TrustedContext, error) {
	return g.readTrustedContext(ctx, taskID, true)
}

func (g *GatewayRepository) readTrustedContext(ctx context.Context, taskID string, lock bool) (gatewaymodel.TrustedContext, error) {
	sql := `SELECT context_version, source_id, observed_at, risk_level, access_deadline
		FROM trusted_contexts WHERE deployment_id=$1 AND task_id=$2`
	if lock {
		sql += ` FOR SHARE`
	}
	observation := gatewaymodel.TrustedContext{DeploymentID: g.deploymentID, TaskID: taskID}
	err := g.query(ctx).QueryRow(ctx, sql, g.deploymentID, taskID).Scan(&observation.ContextVersion,
		&observation.SourceID, &observation.ObservedAt, &observation.RiskLevel, &observation.AccessDeadline)
	return observation, gatewayNotFound(err)
}

func (g *GatewayRepository) LockCatalogPrice(ctx context.Context, productID string) (gatewaymodel.CatalogPrice, error) {
	price := gatewaymodel.CatalogPrice{ProductID: productID}
	err := g.query(ctx).QueryRow(ctx, `SELECT supplier_id, currency, unit_price_minor
		FROM catalog_prices WHERE deployment_id=$1 AND product_id=$2 FOR SHARE`, g.deploymentID, productID).
		Scan(&price.SupplierID, &price.Currency, &price.UnitPriceMinor)
	return price, gatewayNotFound(err)
}

func (g *GatewayRepository) GetQuote(ctx context.Context, quoteID string, lock bool) (protocol.QuotePayload, error) {
	sql := `SELECT ` + quoteColumns + ` FROM quotes WHERE deployment_id=$1 AND quote_id=$2`
	if lock {
		sql += ` FOR UPDATE`
	}
	rows, err := g.query(ctx).Query(ctx, sql, g.deploymentID, quoteID)
	if err != nil {
		return protocol.QuotePayload{}, err
	}
	quote, err := pgx.CollectOneRow(rows, pgx.RowToStructByPos[protocol.QuotePayload])
	return quote, gatewayNotFound(err)
}

func (g *GatewayRepository) GetOrder(ctx context.Context, orderID string) (protocol.OrderPayload, error) {
	rows, err := g.query(ctx).Query(ctx, `SELECT `+orderColumns+`
		FROM orders WHERE deployment_id=$1 AND order_id=$2`, g.deploymentID, orderID)
	if err != nil {
		return protocol.OrderPayload{}, err
	}
	order, err := pgx.CollectOneRow(rows, pgx.RowToStructByPos[protocol.OrderPayload])
	return order, gatewayNotFound(err)
}

func (g *GatewayRepository) InsertQuote(ctx context.Context, q protocol.QuotePayload, decisionID string) error {
	_, err := g.query(ctx).Exec(ctx, `INSERT INTO quotes (deployment_id, `+quoteColumns+`, decision_id)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`, g.deploymentID, q.QuoteID, q.TaskID, q.Actor,
		q.SupplierID, q.ProductID, q.Quantity, q.Currency, q.UnitPriceMinor, q.TotalAmountMinor, q.IssuedAt, q.ValidUntil, decisionID)
	return err
}

func (g *GatewayRepository) InsertOrder(ctx context.Context, o protocol.OrderPayload, decisionID string) error {
	_, err := g.query(ctx).Exec(ctx, `INSERT INTO orders (deployment_id, `+orderColumns+`, decision_id)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`, g.deploymentID, o.OrderID, o.QuoteID, o.TaskID, o.Actor,
		o.SupplierID, o.ProductID, o.Quantity, o.Currency, o.TotalAmountMinor, o.IdempotencyKey, o.Status, o.CreatedAt, decisionID)
	return err
}

func (g *GatewayRepository) InsertDecisionEvidence(ctx context.Context, decisionID string, evidence gatewaymodel.DecisionEvidence) error {
	_, err := g.query(ctx).Exec(ctx, `INSERT INTO decision_evidence
		(deployment_id, decision_id, package_json, did_documents, checked_mono_ns) VALUES($1,$2,$3,$4,$5)`,
		g.deploymentID, decisionID, evidence.PackageJSON, evidence.DIDDocuments, evidence.CheckedMonoNs)
	return err
}

func (g *GatewayRepository) GetDecisionEvidence(ctx context.Context, id string) (gatewaymodel.DecisionEvidence, error) {
	var evidence gatewaymodel.DecisionEvidence
	err := g.query(ctx).QueryRow(ctx, `SELECT package_json, did_documents, checked_mono_ns
		FROM decision_evidence WHERE deployment_id=$1 AND decision_id=$2`, g.deploymentID, id).
		Scan(&evidence.PackageJSON, &evidence.DIDDocuments, &evidence.CheckedMonoNs)
	return evidence, gatewayNotFound(err)
}

func (g *GatewayRepository) HasOutcomeCase(ctx context.Context, caseID, actor, taskID, hash string) (bool, error) {
	var exists bool
	err := g.query(ctx).QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM order_outcome_cases
		WHERE deployment_id=$1 AND case_id=$2 AND actor=$3 AND task_id=$4 AND request_hash=$5)`,
		g.deploymentID, caseID, actor, taskID, hash).Scan(&exists)
	return exists, err
}

func (g *GatewayRepository) PutCatalogPrice(ctx context.Context, price gatewaymodel.CatalogPrice) error {
	_, err := g.query(ctx).Exec(ctx, `INSERT INTO catalog_prices
		(deployment_id, product_id, supplier_id, currency, unit_price_minor) VALUES ($1,$2,$3,$4,$5)
		ON CONFLICT DO NOTHING`, g.deploymentID, price.ProductID, price.SupplierID, price.Currency, price.UnitPriceMinor)
	return err
}

func (g *GatewayRepository) SetCatalogPrice(ctx context.Context, productID string, price int64) (bool, error) {
	tag, err := g.query(ctx).Exec(ctx, `UPDATE catalog_prices SET unit_price_minor=$3 WHERE deployment_id=$1 AND product_id=$2`,
		g.deploymentID, productID, price)
	return tag.RowsAffected() == 1, err
}

func gatewayNotFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return gatewaymodel.ErrNotFound
	}
	return err
}
