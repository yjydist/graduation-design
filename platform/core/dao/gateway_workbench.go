package dao

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"grad/platform/internal/gatewaymodel"
	"grad/protocol"
)

func (g *GatewayRepository) InsertWorkbenchProof(ctx context.Context, decisionID string, proof gatewaymodel.DecisionProof) error {
	_, err := g.query(ctx).Exec(ctx, `INSERT INTO workbench_decision_proof (deployment_id,decision_id,body)
        VALUES ($1,$2,$3)`, g.deploymentID, decisionID, proof)
	return err
}

func (g *GatewayRepository) InsertWorkbenchRejection(ctx context.Context, actor, taskID string, item gatewaymodel.DecisionSummary) error {
	_, err := g.query(ctx).Exec(ctx, `INSERT INTO workbench_gateway_rejections(deployment_id,request_id,actor,task_id,observed_at,body)
        VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`, g.deploymentID, item.RequestID, actor, taskID, item.DecisionAt, item)
	return err
}

func (g *GatewayRepository) ReadTaskEvidence(ctx context.Context, actor, taskID string) (*gatewaymodel.TaskEvidence, error) {
	evidence := &gatewaymodel.TaskEvidence{
		DecisionProof: gatewaymodel.DecisionProof{
			Identity:    []gatewaymodel.IdentityEvidence{},
			Disclosures: []gatewaymodel.DisclosureEvidence{},
			Delegations: []gatewaymodel.DelegationEvidence{},
		},
	}
	q := g.query(ctx)
	decisions, err := collectGatewayRows(ctx, q, scanDecisionSummary, `SELECT decision_id,action,outcome,code,quote_id,order_id,failed_object_id,
        COALESCE(block_number,0),COALESCE(block_hash,''),policy_digest,context_version,COALESCE(probe_deadline,0),decision_at
        FROM decisions WHERE deployment_id=$1 AND actor=$2 AND task_id=$3 ORDER BY decision_at,decision_id`, g.deploymentID, actor, taskID)
	if err != nil {
		return nil, err
	}
	for _, decision := range decisions {
		var proof gatewaymodel.DecisionProof
		err := q.QueryRow(ctx, `SELECT body FROM workbench_decision_proof WHERE deployment_id=$1 AND decision_id=$2`, g.deploymentID, decision.DecisionID).Scan(&proof)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		evidence.Identity = append(evidence.Identity, proof.Identity...)
		evidence.Disclosures = append(evidence.Disclosures, proof.Disclosures...)
		evidence.Delegations = append(evidence.Delegations, proof.Delegations...)
	}
	rejections, err := collectGatewayRows(ctx, q, pgx.RowTo[gatewaymodel.DecisionSummary], `SELECT body FROM workbench_gateway_rejections
        WHERE deployment_id=$1 AND actor=$2 AND task_id=$3 ORDER BY observed_at,request_id`, g.deploymentID, actor, taskID)
	if err != nil {
		return nil, err
	}
	evidence.Decisions = append(decisions, rejections...)
	evidence.Quotes, err = collectGatewayRows(ctx, q, pgx.RowToStructByPos[protocol.QuotePayload], `SELECT `+quoteColumns+`
        FROM quotes WHERE deployment_id=$1 AND actor=$2 AND task_id=$3 ORDER BY issued_at,quote_id`, g.deploymentID, actor, taskID)
	if err != nil {
		return nil, err
	}
	evidence.Orders, err = collectGatewayRows(ctx, q, pgx.RowToStructByPos[protocol.OrderPayload], `SELECT `+orderColumns+`
        FROM orders WHERE deployment_id=$1 AND actor=$2 AND task_id=$3 ORDER BY created_at,order_id`, g.deploymentID, actor, taskID)
	if err != nil {
		return nil, err
	}
	return evidence, nil
}

func scanDecisionSummary(row pgx.CollectableRow) (gatewaymodel.DecisionSummary, error) {
	var item gatewaymodel.DecisionSummary
	err := row.Scan(&item.DecisionID, &item.Action, &item.Outcome, &item.Code, &item.QuoteID, &item.OrderID, &item.FailedObjectID,
		&item.BlockNumber, &item.BlockHash, &item.PolicyDigest, &item.ContextVersion, &item.ProbeDeadline, &item.DecisionAt)
	return item, err
}
