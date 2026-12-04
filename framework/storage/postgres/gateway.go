package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"grad/framework/gateway"
	"grad/protocol"
	"grad/protocol/registry"
)

// GatewayStore opens and queries transaction-bound rows for one deployment.
type GatewayStore struct {
	db         *Database
	deployment string
}

func NewGatewayStore(db *Database, deploymentID string) (*GatewayStore, error) {
	if db == nil || !protocol.IsHexDigest(deploymentID, false) {
		return nil, errors.New("database and gateway deployment are required")
	}
	return &GatewayStore{db: db, deployment: deploymentID}, nil
}

var _ gateway.Store = (*GatewayStore)(nil)

func (s *GatewayStore) query(ctx context.Context) Querier {
	if tx, ok := Transaction(ctx); ok {
		return tx
	}
	return s.db
}

func (s *GatewayStore) Write(ctx context.Context, fn func(context.Context) error) error {
	return RunInTx(ctx, s.db, func(tx Tx) error { return fn(TransactionContext(ctx, tx)) })
}

func (s *GatewayStore) Ping(ctx context.Context) error { return s.db.Ping(ctx) }

func (s *GatewayStore) Clock(ctx context.Context) (time.Time, error) {
	var now time.Time
	err := s.query(ctx).QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now)
	return now.UTC(), err
}

func (s *GatewayStore) InsertChallenge(ctx context.Context, c gateway.Challenge) error {
	const query = `INSERT INTO challenges
		(deployment_id, challenge_id, actor, task_id, request_hash, nonce, audience, issued_at, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`
	_, err := s.query(ctx).Exec(ctx, query, s.deployment, c.ChallengeID, c.Actor, c.TaskID,
		c.RequestHash, c.Nonce, c.Audience, c.IssuedAt, c.ExpiresAt)
	return err
}

const challengeFields = "challenge_id, actor, task_id, request_hash, nonce, audience, issued_at, expires_at, consumed_at, decision_id"

func scanGatewayChallenge(row pgx.Row) (gateway.Challenge, error) {
	var c gateway.Challenge
	err := row.Scan(&c.ChallengeID, &c.Actor, &c.TaskID, &c.RequestHash, &c.Nonce, &c.Audience,
		&c.IssuedAt, &c.ExpiresAt, &c.ConsumedAt, &c.DecisionID)
	return c, gatewayLookupError(err)
}

func (s *GatewayStore) Challenge(ctx context.Context, id string, lock bool) (gateway.Challenge, error) {
	query := "SELECT " + challengeFields + " FROM challenges WHERE deployment_id=$1 AND challenge_id=$2"
	if lock {
		if _, ok := Transaction(ctx); !ok {
			return gateway.Challenge{}, errors.New("challenge lock requires an active transaction")
		}
		query += " FOR UPDATE"
	}
	return scanGatewayChallenge(s.query(ctx).QueryRow(ctx, query, s.deployment, id))
}

func (s *GatewayStore) LockActiveChallenges(ctx context.Context, k gateway.ChallengeKey) ([]gateway.Challenge, error) {
	tx, ok := Transaction(ctx)
	if !ok {
		return nil, errors.New("challenge lock requires an active transaction")
	}
	const query = "SELECT " + challengeFields + " FROM challenges WHERE deployment_id=$1 AND actor=$2 AND task_id=$3 AND request_hash=$4 ORDER BY challenge_id FOR UPDATE"
	rows, err := tx.Query(ctx, query, s.deployment, k.Actor, k.TaskID, k.RequestHash)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (gateway.Challenge, error) {
		return scanGatewayChallenge(row)
	})
}

func (s *GatewayStore) ConsumeChallenge(ctx context.Context, id, decisionID string, consumedAt int64) error {
	const query = `UPDATE challenges SET consumed_at=$3, decision_id=$4
		WHERE deployment_id=$1 AND challenge_id=$2 AND consumed_at IS NULL`
	tag, err := s.query(ctx).Exec(ctx, query, s.deployment, id, consumedAt, decisionID)
	return requireOne(tag, err)
}

func (s *GatewayStore) LockActionKey(ctx context.Context, key gateway.ActionKey) error {
	tx, ok := Transaction(ctx)
	if !ok {
		return errors.New("business key lock requires an active transaction")
	}
	hash, err := protocol.DigestValueJCS([]string{s.deployment, key.Actor, key.TaskID, key.Action, key.IdempotencyKey})
	if err != nil {
		return err
	}
	return tx.AdvisoryXactLock(ctx, "action:"+hash)
}

func (s *GatewayStore) BusinessKey(ctx context.Context, key gateway.ActionKey) (gateway.BusinessKey, error) {
	query := `SELECT request_hash, COALESCE(decision_id, ''), action_result
		FROM business_keys WHERE deployment_id=$1 AND actor=$2 AND task_id=$3 AND action=$4 AND idempotency_key=$5`
	if _, ok := Transaction(ctx); ok {
		query += " FOR UPDATE"
	}
	row := s.query(ctx).QueryRow(ctx, query, s.deployment, key.Actor, key.TaskID, key.Action, key.IdempotencyKey)
	business := gateway.BusinessKey{ActionKey: key}
	var raw json.RawMessage
	if err := row.Scan(&business.RequestHash, &business.DecisionID, &raw); err != nil {
		return gateway.BusinessKey{}, gatewayLookupError(err)
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &business.Result); err != nil {
			return gateway.BusinessKey{}, err
		}
	}
	return business, nil
}

func (s *GatewayStore) BeginBusinessKey(ctx context.Context, k gateway.ActionKey, hash string) error {
	const query = `INSERT INTO business_keys (deployment_id,actor,task_id,action,idempotency_key,request_hash)
		VALUES ($1,$2,$3,$4,$5,$6)`
	_, err := s.query(ctx).Exec(ctx, query, s.deployment, k.Actor, k.TaskID, k.Action, k.IdempotencyKey, hash)
	return err
}

func (s *GatewayStore) DiscardBusinessKey(ctx context.Context, k gateway.ActionKey) error {
	const query = `DELETE FROM business_keys WHERE deployment_id=$1
		AND actor=$2 AND task_id=$3 AND action=$4 AND idempotency_key=$5 AND decision_id IS NULL`
	tag, err := s.query(ctx).Exec(ctx, query, s.deployment, k.Actor, k.TaskID, k.Action, k.IdempotencyKey)
	return requireOne(tag, err)
}

func (s *GatewayStore) CompleteBusinessKey(ctx context.Context, k gateway.BusinessKey) error {
	const query = `UPDATE business_keys SET decision_id=$7, action_result=$8
		WHERE deployment_id=$1 AND actor=$2 AND task_id=$3 AND action=$4 AND idempotency_key=$5
			AND request_hash=$6 AND decision_id IS NULL`
	tag, err := s.query(ctx).Exec(ctx, query, s.deployment, k.Actor, k.TaskID, k.Action, k.IdempotencyKey, k.RequestHash, k.DecisionID, k.Result)
	return requireOne(tag, err)
}

func (s *GatewayStore) AdvanceContext(ctx context.Context, c gateway.TrustedContext) (bool, error) {
	const insert = `INSERT INTO trusted_contexts (deployment_id,task_id,context_version,source_id,observed_at,risk_level,access_deadline)
		VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING`
	const update = `UPDATE trusted_contexts SET context_version=$3, source_id=$4, observed_at=$5, risk_level=$6, access_deadline=$7
		WHERE deployment_id=$1 AND task_id=$2 AND context_version=$3-1 AND observed_at<=$5`
	query := update
	if c.ContextVersion == 1 {
		query = insert
	}
	tag, err := s.query(ctx).Exec(ctx, query, s.deployment, c.TaskID, c.ContextVersion, c.SourceID, c.ObservedAt, c.RiskLevel, c.AccessDeadline)
	return tag.RowsAffected() == 1, err
}

func (s *GatewayStore) Context(ctx context.Context, id string, lock bool) (gateway.TrustedContext, error) {
	query := `SELECT task_id,context_version,source_id,observed_at,risk_level,access_deadline
		FROM trusted_contexts WHERE deployment_id=$1 AND task_id=$2`
	if lock {
		if _, ok := Transaction(ctx); !ok {
			return gateway.TrustedContext{}, errors.New("trusted context lock requires an active transaction")
		}
		query += " FOR SHARE"
	}
	var c gateway.TrustedContext
	err := s.query(ctx).QueryRow(ctx, query, s.deployment, id).
		Scan(&c.TaskID, &c.ContextVersion, &c.SourceID, &c.ObservedAt, &c.RiskLevel, &c.AccessDeadline)
	return c, gatewayLookupError(err)
}

func (s *GatewayStore) RecordPrecheck(ctx context.Context, observation gateway.PrecheckObservation) error {
	_, err := s.query(ctx).Exec(ctx, `INSERT INTO gateway_prechecks (deployment_id, request_id, observation) VALUES ($1,$2,$3)`,
		s.deployment, observation.RequestID, observation)
	return err
}

func (s *GatewayStore) PrecheckObservations(ctx context.Context, requestID string) ([]gateway.PrecheckObservation, error) {
	rows, err := s.query(ctx).Query(ctx, `SELECT observation FROM gateway_prechecks
		WHERE deployment_id=$1 AND request_id=$2 ORDER BY observation_id`, s.deployment, requestID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[gateway.PrecheckObservation])
}

func (s *GatewayStore) InsertDecision(ctx context.Context, d gateway.DecisionRecord, evidence *gateway.DecisionEvidence) error {
	const insertDecision = `INSERT INTO decisions (deployment_id,decision_id,challenge_id,actor,task_id,decision_at,payload)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`
	const insertEvidence = `INSERT INTO decision_evidence (deployment_id,decision_id,evidence) VALUES ($1,$2,$3)`
	tx, ok := Transaction(ctx)
	if !ok {
		return errors.New("decision requires an active transaction")
	}
	_, err := tx.Exec(ctx, insertDecision, s.deployment, d.DecisionID, d.ChallengeID, d.Actor, d.TaskID, d.DecisionAt, d)
	if err != nil || evidence == nil {
		return err
	}
	_, err = tx.Exec(ctx, insertEvidence, s.deployment, d.DecisionID, evidence)
	return err
}

func scanGatewayJSON[T any](row pgx.Row) (T, error) {
	var value T
	if err := row.Scan(&value); err != nil {
		return value, gatewayLookupError(err)
	}
	return value, nil
}

func (s *GatewayStore) Decision(ctx context.Context, id string) (gateway.DecisionRecord, error) {
	return scanGatewayJSON[gateway.DecisionRecord](s.query(ctx).QueryRow(ctx,
		"SELECT payload FROM decisions WHERE deployment_id=$1 AND decision_id=$2", s.deployment, id))
}

func (s *GatewayStore) DecisionEvidence(ctx context.Context, id string) (gateway.DecisionEvidence, error) {
	return scanGatewayJSON[gateway.DecisionEvidence](s.query(ctx).QueryRow(ctx,
		"SELECT evidence FROM decision_evidence WHERE deployment_id=$1 AND decision_id=$2", s.deployment, id))
}

func (s *GatewayStore) DecisionRecords(ctx context.Context, actor, taskID string) ([]gateway.DecisionRecord, error) {
	return s.DecisionPage(ctx, actor, taskID, 0, nil)
}

// DecisionPage returns a chronological slice of decision records.
func (s *GatewayStore) DecisionPage(ctx context.Context, actor, taskID string, offset int, limit *int) ([]gateway.DecisionRecord, error) {
	const query = `SELECT payload FROM decisions WHERE deployment_id=$1 AND task_id=$3 AND ($2::text='' OR actor=$2)
		ORDER BY decision_at, decision_id OFFSET $4 LIMIT $5`
	rows, err := s.query(ctx).Query(ctx, query, s.deployment, actor, taskID, offset, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (gateway.DecisionRecord, error) {
		return scanGatewayJSON[gateway.DecisionRecord](row)
	})
}

// TaskDenial returns the first matching committed denial. Empty actor
// and code filters match all actors and denial codes respectively.
func (s *GatewayStore) TaskDenial(ctx context.Context, task, actor, action, code string) (gateway.DecisionRecord, error) {
	var denial gateway.DecisionRecord
	err := s.query(ctx).QueryRow(ctx, `SELECT payload FROM decisions WHERE deployment_id=$1 AND task_id=$2
		AND ($3='' OR actor=$3) AND payload->>'action'=$4 AND payload->>'outcome'='DENY'
		AND ($5='' OR payload->>'code'=$5) ORDER BY decision_at, decision_id LIMIT 1`,
		s.deployment, task, actor, action, code).Scan(&denial)
	if errors.Is(err, pgx.ErrNoRows) {
		return gateway.DecisionRecord{}, nil
	}
	return denial, err
}

func (s *GatewayStore) Case(ctx context.Context, id string) (protocol.ReconciliationCaseRequest, error) {
	return scanGatewayJSON[protocol.ReconciliationCaseRequest](s.query(ctx).QueryRow(ctx,
		"SELECT payload FROM reconciliation_cases WHERE deployment_id=$1 AND case_id=$2", s.deployment, id))
}

// ReconciliationAudit reads one recorded check, or the latest check when
// checkNo is zero. It creates no new audit or receipt.
func (s *GatewayStore) ReconciliationAudit(ctx context.Context, id string, checkNo int64) (protocol.AuditReconciliationResponse, error) {
	return scanGatewayJSON[protocol.AuditReconciliationResponse](s.query(ctx).QueryRow(ctx,
		`SELECT payload FROM reconciliation_audits WHERE deployment_id=$1 AND case_id=$2
		AND ($3=0 OR check_no=$3) ORDER BY check_no DESC LIMIT 1`, s.deployment, id, checkNo))
}

func (s *GatewayStore) CaseForAction(ctx context.Context, k gateway.ActionKey) (protocol.ReconciliationCaseRequest, error) {
	const query = `SELECT payload FROM reconciliation_cases WHERE deployment_id=$1
		AND actor=$2 AND task_id=$3 AND action=$4 AND idempotency_key=$5`
	return scanGatewayJSON[protocol.ReconciliationCaseRequest](s.query(ctx).QueryRow(ctx, query, s.deployment, k.Actor, k.TaskID, k.Action, k.IdempotencyKey))
}

func (s *GatewayStore) InsertCase(ctx context.Context, c protocol.ReconciliationCaseRequest) error {
	const query = `INSERT INTO reconciliation_cases (deployment_id,case_id,actor,task_id,action,idempotency_key,payload)
		VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING`
	req := c.Request
	tag, err := s.query(ctx).Exec(ctx, query, s.deployment, c.CaseID, req.Actor, req.TaskID, req.Action, req.IdempotencyKey, c)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return registry.NewError(protocol.ErrCodeIdempotencyConflict, "reconciliation case key already used")
	}
	return nil
}

// ClaimReconciliationAudit selects the oldest due case without a terminal check.
// The next attempt is deferred in the same statement, so audit work runs without
// row locks and interrupted work becomes eligible again after retryAfter.
func (s *GatewayStore) ClaimReconciliationAudit(ctx context.Context, retryAfter time.Duration) (string, error) {
	if retryAfter <= 0 {
		return "", errors.New("reconciliation retry interval must be positive")
	}
	const query = `WITH due AS (
		SELECT candidate.case_id FROM reconciliation_cases candidate
		WHERE candidate.deployment_id=$1 AND candidate.next_audit_at<=statement_timestamp()
			AND NOT EXISTS (SELECT 1 FROM reconciliation_audits audit
				WHERE audit.deployment_id=candidate.deployment_id AND audit.case_id=candidate.case_id
					AND audit.payload->>'outcome' IN ('CREATED','NOT_CREATED'))
		ORDER BY candidate.next_audit_at,candidate.case_id FOR UPDATE SKIP LOCKED LIMIT 1
	)
	UPDATE reconciliation_cases AS chosen
	SET next_audit_at=statement_timestamp()+($2::bigint * interval '1 microsecond')
	FROM due WHERE chosen.deployment_id=$1 AND chosen.case_id=due.case_id RETURNING chosen.case_id`
	var id string
	err := s.db.QueryRow(ctx, query, s.deployment, retryAfter.Microseconds()).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

func (s *GatewayStore) NextAuditCheck(ctx context.Context, id string) (int64, error) {
	tx, ok := Transaction(ctx)
	if !ok {
		return 0, errors.New("audit sequence requires an active transaction")
	}
	if err := tx.AdvisoryXactLock(ctx, "audit:"+s.deployment+":"+id); err != nil {
		return 0, err
	}
	var next int64
	err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(check_no),0)+1 FROM reconciliation_audits WHERE deployment_id=$1 AND case_id=$2`,
		s.deployment, id).Scan(&next)
	return next, err
}

func (s *GatewayStore) InsertAudit(ctx context.Context, audit protocol.AuditReconciliationResponse) error {
	tx, ok := Transaction(ctx)
	if !ok {
		return errors.New("audit requires an active transaction")
	}
	_, err := tx.Exec(ctx, `INSERT INTO reconciliation_audits (deployment_id,case_id,check_no,payload) VALUES ($1,$2,$3,$4)`,
		s.deployment, audit.CaseID, audit.CheckNo, audit)
	if err != nil || audit.SendRevision == 1 {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO reconciliation_outbox (deployment_id,case_id,check_no,receipt) VALUES ($1,$2,$3,$4)`,
		s.deployment, audit.CaseID, audit.CheckNo, audit.Receipt)
	return err
}

func (s *GatewayStore) PendingReceipts(ctx context.Context) ([]gateway.ReceiptKey, error) {
	const query = `SELECT case_id,check_no FROM reconciliation_outbox WHERE deployment_id=$1 AND delivered_at IS NULL
		AND (lease_deadline IS NULL OR lease_deadline<=clock_timestamp()) ORDER BY last_attempted_at NULLS FIRST,case_id,check_no LIMIT 256`
	rows, err := s.db.Query(ctx, query, s.deployment)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (gateway.ReceiptKey, error) {
		var key gateway.ReceiptKey
		err := row.Scan(&key.CaseID, &key.CheckNo)
		return key, err
	})
}

func (s *GatewayStore) ClaimReceipt(ctx context.Context, key gateway.ReceiptKey, duration time.Duration) (gateway.ReceiptClaim, error) {
	const query = `UPDATE reconciliation_outbox SET lease_token=$4, last_attempted_at=clock_timestamp(), lease_deadline=clock_timestamp()+($5::bigint * interval '1 microsecond')
		WHERE deployment_id=$1 AND case_id=$2 AND check_no=$3 AND delivered_at IS NULL
			AND (lease_deadline IS NULL OR lease_deadline<=clock_timestamp()) RETURNING receipt`
	claim := gateway.ReceiptClaim{Token: protocol.NewUUID()}
	err := s.db.QueryRow(ctx, query, s.deployment, key.CaseID, key.CheckNo, claim.Token, duration.Microseconds()).Scan(&claim.Receipt)
	if errors.Is(err, pgx.ErrNoRows) {
		return gateway.ReceiptClaim{}, nil
	}
	return claim, err
}

func (s *GatewayStore) FinishReceipt(ctx context.Context, key gateway.ReceiptKey, token string, delivered bool) (bool, error) {
	const query = `UPDATE reconciliation_outbox SET lease_token=NULL, lease_deadline=NULL,
		delivered_at=CASE WHEN $5 THEN clock_timestamp() ELSE NULL END WHERE deployment_id=$1 AND case_id=$2 AND check_no=$3
		AND lease_token=$4 AND lease_deadline>clock_timestamp() AND delivered_at IS NULL`
	tag, err := s.db.Exec(ctx, query, s.deployment, key.CaseID, key.CheckNo, token, delivered)
	return tag.RowsAffected() == 1, err
}

func gatewayLookupError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return gateway.ErrNotFound
	}
	return err
}

func requireOne(tag pgconn.CommandTag, err error) error {
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("expected one persisted row, touched %d", tag.RowsAffected())
	}
	return nil
}
