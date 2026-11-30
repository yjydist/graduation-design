package dao

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"grad/platform/internal/gatewaymodel"
	"grad/protocol"
)

const selectDecisionColumns = `
	deployment_id, decision_id, request_id, challenge_id, actor, task_id, action, idempotency_key,
	outcome, code, COALESCE(reason, '') AS reason, quote_id, order_id,
	COALESCE(block_number, 0) AS block_number,
	COALESCE(block_hash, '') AS block_hash,
	COALESCE(revocation_epoch, 0) AS revocation_epoch,
	COALESCE(probe_tx_id, '') AS probe_tx_id,
	COALESCE(probe_block, 0) AS probe_block,
	COALESCE(probe_sent_at, 0) AS probe_sent_at,
	COALESCE(probe_deadline, 0) AS probe_deadline,
	COALESCE(probe_sent_mono_ns, 0) AS probe_sent_mono_ns,
	COALESCE(probe_deadline_mono_ns, 0) AS probe_deadline_mono_ns,
	decision_at, root_did, root_key_version,
	COALESCE(domain_id, '') AS domain_id,
	COALESCE(certification_id, '') AS certification_id,
	COALESCE(certification_digest, '') AS certification_digest,
	domain_revision,
	COALESCE(identity_issuer, '') AS identity_issuer,
	policy_digest, context_version, context_risk_level, context_observed_at,
	context_access_deadline, effective_deadline, grant_path, failed_object_id,
	state_source, revision, state_read_at, state_rechecks, probe_checked_mono_ns,
	decision_at_ns, probe_sent_at_ns, probe_deadline_ns`

// ReadTask reads correlated facts at a single repeatable-read checkpoint.
func (g *GatewayRepository) ReadTask(ctx context.Context, taskID string) (gatewaymodel.TaskObservation, error) {
	var observation gatewaymodel.TaskObservation
	err := g.Read(ctx, func(at context.Context) error {
		var err error
		if observation.Decisions, err = g.ListDecisions(at, taskID); err != nil {
			return err
		}
		if observation.Challenges, err = g.ListChallenges(at, taskID); err != nil {
			return err
		}
		if observation.Quotes, err = g.ListQuotes(at, taskID); err != nil {
			return err
		}
		if observation.Orders, err = collectGatewayRows(at, g.query(at), pgx.RowToStructByPos[gatewaymodel.CommittedOrder], `SELECT `+orderColumns+`, decision_id
			FROM orders WHERE deployment_id=$1 AND ($2='' OR task_id=$2) ORDER BY created_at,order_id`, g.deploymentID, taskID); err != nil {
			return err
		}
		observation.BusinessKeys, err = g.ListBusinessKeys(at, taskID)
		return err
	})
	return observation, err
}

func (g *GatewayRepository) ListDecisions(ctx context.Context, taskID string) ([]gatewaymodel.DecisionRecord, error) {
	return collectGatewayRows(ctx, g.query(ctx), scanDecision, `SELECT `+selectDecisionColumns+`
        FROM decisions WHERE deployment_id=$1 AND ($2='' OR task_id=$2) ORDER BY decision_at,decision_id`, g.deploymentID, taskID)
}

func (g *GatewayRepository) ListChallenges(ctx context.Context, taskID string) ([]gatewaymodel.ChallengeObservation, error) {
	return collectGatewayRows(ctx, g.query(ctx), pgx.RowToStructByPos[gatewaymodel.ChallengeObservation], `SELECT
        challenge_id, actor, task_id, request_hash, audience, issued_at, expires_at, consumed_at, decision_id
        FROM challenges WHERE deployment_id=$1 AND ($2='' OR task_id=$2) ORDER BY issued_at,challenge_id`, g.deploymentID, taskID)
}

const quoteColumns = `quote_id, task_id, actor, supplier_id, product_id, quantity, currency,
    unit_price_minor, total_amount_minor, issued_at, valid_until`
const orderColumns = `order_id, quote_id, task_id, actor, supplier_id, product_id, quantity, currency,
    total_amount_minor, idempotency_key, status, created_at`

func (g *GatewayRepository) ListQuotes(ctx context.Context, taskID string) ([]protocol.QuotePayload, error) {
	return collectGatewayRows(ctx, g.query(ctx), pgx.RowToStructByPos[protocol.QuotePayload], `SELECT `+quoteColumns+`
        FROM quotes WHERE deployment_id=$1 AND ($2='' OR task_id=$2) ORDER BY issued_at,quote_id`, g.deploymentID, taskID)
}

func (g *GatewayRepository) ListOrders(ctx context.Context, taskID string) ([]protocol.OrderPayload, error) {
	return collectGatewayRows(ctx, g.query(ctx), pgx.RowToStructByPos[protocol.OrderPayload], `SELECT `+orderColumns+`
        FROM orders WHERE deployment_id=$1 AND ($2='' OR task_id=$2) ORDER BY created_at,order_id`, g.deploymentID, taskID)
}

func (g *GatewayRepository) ListBusinessKeys(ctx context.Context, taskID string) ([]gatewaymodel.BusinessKeyObservation, error) {
	return collectGatewayRows(ctx, g.query(ctx), pgx.RowToStructByPos[gatewaymodel.BusinessKeyObservation], `SELECT
        actor, task_id, action, idempotency_key, request_hash, status, resource_id, decision_id
        FROM business_keys WHERE deployment_id=$1 AND ($2='' OR task_id=$2)
        ORDER BY actor,task_id,action,idempotency_key`, g.deploymentID, taskID)
}

func (g *GatewayRepository) ListCatalogPrices(ctx context.Context) ([]gatewaymodel.CatalogPrice, error) {
	return collectGatewayRows(ctx, g.query(ctx), pgx.RowToStructByPos[gatewaymodel.CatalogPrice], `SELECT
        product_id, supplier_id, currency, unit_price_minor FROM catalog_prices WHERE deployment_id=$1 ORDER BY product_id`, g.deploymentID)
}

func (g *GatewayRepository) GetTrustedContext(ctx context.Context, taskID string) (*gatewaymodel.TrustedContext, error) {
	observation, err := g.readTrustedContext(ctx, taskID, false)
	if errors.Is(err, gatewaymodel.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &observation, nil
}

func (g *GatewayRepository) GetDecision(ctx context.Context, id, actor string, auditor bool) (gatewaymodel.DecisionRecord, error) {
	rows, err := g.query(ctx).Query(ctx, `SELECT `+selectDecisionColumns+`
        FROM decisions WHERE deployment_id=$1 AND decision_id=$2 AND (actor=$3 OR $4)`, g.deploymentID, id, actor, auditor)
	if err != nil {
		return gatewaymodel.DecisionRecord{}, err
	}
	value, err := pgx.CollectOneRow(rows, scanDecision)
	return value, gatewayNotFound(err)
}

func collectGatewayRows[T any](ctx context.Context, q Querier, scan pgx.RowToFunc[T], sql string, args ...any) ([]T, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scan)
}

func scanDecision(row pgx.CollectableRow) (gatewaymodel.DecisionRecord, error) {
	var decision gatewaymodel.DecisionRecord
	var fabric gatewaymodel.FabricCheckpoint
	var central gatewaymodel.CentralCheckpoint
	err := row.Scan(
		&decision.DeploymentID, &decision.DecisionID, &decision.RequestID, &decision.ChallengeID, &decision.Actor,
		&decision.TaskID, &decision.Action, &decision.IdempotencyKey, &decision.Outcome, &decision.Code,
		&decision.Reason, &decision.QuoteID, &decision.OrderID, &fabric.BlockNumber, &fabric.BlockHash,
		&fabric.RevocationEpoch, &fabric.ProbeTxID, &fabric.ProbeBlock, &fabric.ProbeSentAt, &fabric.ProbeDeadline,
		&fabric.ProbeSentMonoNs, &fabric.ProbeDeadlineMonoNs, &decision.DecisionAt, &decision.RootDID, &decision.RootKeyVersion,
		&decision.DomainID, &decision.CertificationID, &decision.CertificationDigest, &decision.DomainRevision, &decision.IdentityIssuer,
		&decision.PolicyDigest, &decision.ContextVersion, &decision.ContextRiskLevel, &decision.ContextObservedAt, &decision.ContextAccessDeadline,
		&decision.EffectiveDeadline, &decision.GrantPath, &decision.FailedObjectID, &decision.StateSource, &central.Revision,
		&central.StateReadAt, &decision.StateRechecks, &decision.ProbeCheckedMonoNs, &decision.DecisionAtNs, &fabric.ProbeSentAtNs,
		&fabric.ProbeDeadlineNs,
	)
	if decision.StateSource == "centralized" {
		decision.CentralCheckpoint = &central
	} else {
		decision.FabricCheckpoint = &fabric
	}
	return decision, err
}

func (g *GatewayRepository) InsertDecision(ctx context.Context, d gatewaymodel.DecisionRecord) error {
	var reasonPtr, domPtr, certPtr, certDigPtr, idIssPtr *string
	if d.Reason != "" {
		reasonPtr = &d.Reason
	}
	if d.DomainID != "" {
		domPtr = &d.DomainID
	}
	if d.CertificationID != "" {
		certPtr = &d.CertificationID
	}
	if d.CertificationDigest != "" {
		certDigPtr = &d.CertificationDigest
	}
	if d.IdentityIssuer != "" {
		idIssPtr = &d.IdentityIssuer
	}
	fabric := d.FabricCheckpoint
	if fabric == nil {
		fabric = &gatewaymodel.FabricCheckpoint{}
	}
	central := d.CentralCheckpoint
	if central == nil {
		central = &gatewaymodel.CentralCheckpoint{}
	}
	_, err := g.query(ctx).Exec(ctx, `INSERT INTO decisions(
		deployment_id, decision_id, request_id, challenge_id, actor, task_id, action, idempotency_key,
		outcome, code, reason, quote_id, order_id, block_number, block_hash, revocation_epoch,
		probe_tx_id, probe_block, probe_sent_at, probe_deadline, probe_sent_mono_ns, probe_deadline_mono_ns, decision_at,
		root_did, root_key_version, domain_id, certification_id, certification_digest, domain_revision,
		identity_issuer, policy_digest, context_version, context_risk_level, context_observed_at,
		context_access_deadline, effective_deadline, grant_path, failed_object_id, state_source, revision, state_read_at, state_rechecks, probe_checked_mono_ns,
		decision_at_ns, probe_sent_at_ns, probe_deadline_ns
	) VALUES(
		$1,$2,$3,$4,$5,$6,$7,$8,
		$9,$10,$11,$12,$13,$14,$15,$16,
		$17,$18,$19,$20,$21,$22,$23,
		$24,$25,$26,$27,$28,$29,
		$30,$31,$32,$33,$34,
		$35,$36,$37,$38,$39,$40,$41,$42,$43,
		$44,$45,$46
	)`,
		g.deploymentID, d.DecisionID, d.RequestID, d.ChallengeID, d.Actor, d.TaskID, d.Action, d.IdempotencyKey,
		d.Outcome, d.Code, reasonPtr, d.QuoteID, d.OrderID, fabricColumn(d.FabricCheckpoint, fabric.BlockNumber), fabricColumn(d.FabricCheckpoint, fabric.BlockHash), fabricColumn(d.FabricCheckpoint, fabric.RevocationEpoch),
		fabricColumn(d.FabricCheckpoint, fabric.ProbeTxID), fabricColumn(d.FabricCheckpoint, fabric.ProbeBlock), fabricColumn(d.FabricCheckpoint, fabric.ProbeSentAt), fabricColumn(d.FabricCheckpoint, fabric.ProbeDeadline), fabricColumn(d.FabricCheckpoint, fabric.ProbeSentMonoNs), fabricColumn(d.FabricCheckpoint, fabric.ProbeDeadlineMonoNs), d.DecisionAt,
		d.RootDID, d.RootKeyVersion, domPtr, certPtr, certDigPtr, d.DomainRevision,
		idIssPtr, d.PolicyDigest, d.ContextVersion, d.ContextRiskLevel, d.ContextObservedAt,
		d.ContextAccessDeadline, d.EffectiveDeadline, d.GrantPath, d.FailedObjectID,
		d.StateSource, central.Revision, central.StateReadAt, d.StateRechecks, d.ProbeCheckedMonoNs,
		d.DecisionAtNs, fabricColumn(d.FabricCheckpoint, fabric.ProbeSentAtNs), fabricColumn(d.FabricCheckpoint, fabric.ProbeDeadlineNs),
	)
	return err
}

func fabricColumn(checkpoint *gatewaymodel.FabricCheckpoint, value any) any {
	if checkpoint == nil {
		return nil
	}
	return value
}
