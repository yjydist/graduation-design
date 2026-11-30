package dao

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"grad/protocol"
	"grad/protocol/registry"
)

// ErrNotFound indicates a requested persisted record does not exist.
// Both PostgresActionRepository and MemoryActionRepository return ErrNotFound
// instead of leaking driver-specific sentinel errors such as pgx.ErrNoRows.
var ErrNotFound = errors.New("dao: record not found")

const (
	// ActionStatusPending marks an action row prior to network dispatch.
	ActionStatusPending = "PENDING"
	// ActionStatusOutcomeUnknown marks a persisted order intent whose gateway outcome is not yet known.
	ActionStatusOutcomeUnknown = "OUTCOME_UNKNOWN"
	// ActionStatusSubmitted marks an action explicitly recorded as submitted.
	ActionStatusSubmitted = "SUBMITTED"
	// ActionStatusCompleted marks an order intent confirmed directly by a 200 OK gateway response.
	ActionStatusCompleted = "COMPLETED"
	// ActionStatusReconciled marks an order intent finalized via C audit receipt (CREATED or NOT_CREATED).
	ActionStatusReconciled = "RECONCILED"
	// ActionStatusFailed marks an order intent definitively rejected by a 4xx gateway response.
	ActionStatusFailed = "FAILED"
)

// ClientAction models a durable client_actions intent lock row from 005_agent.sql.
type ClientAction struct {
	DeploymentID   string   `db:"deployment_id" json:"deploymentId"`
	ActionID       string   `db:"action_id" json:"actionId"`
	Actor          string   `db:"actor" json:"actor"`
	TaskID         string   `db:"task_id" json:"taskId"`
	Action         string   `db:"action" json:"action"`
	IdempotencyKey string   `db:"idempotency_key" json:"idempotencyKey"`
	RequestHash    string   `db:"request_hash" json:"requestHash"`
	RequestJSON    string   `db:"request_json" json:"-"`
	SendRevision   int64    `db:"send_revision" json:"sendRevision"`
	ChallengeID    string   `db:"challenge_id" json:"challengeId,omitempty"`
	ChallengeIDs   []string `db:"challenge_ids" json:"challengeIds,omitempty"`
	QuoteID        string   `db:"quote_id" json:"quoteId,omitempty"`
	OrderID        string   `db:"order_id" json:"orderId,omitempty"`
	DecisionID     string   `db:"decision_id" json:"decisionId,omitempty"`
	CaseID         string   `db:"case_id" json:"caseId,omitempty"`
	Outcome        string   `db:"outcome" json:"outcome,omitempty"`
	Status         string   `db:"status" json:"status"`
	CreatedAt      int64    `db:"created_at" json:"createdAt"`
	UpdatedAt      int64    `db:"updated_at" json:"updatedAt"`
}

// BoundQuote models a row in wallet_bound_quotes (012_bound_quotes.sql).
type BoundQuote struct {
	DeploymentID     string
	Actor            string
	TaskID           string
	QuoteKey         string
	QuoteID          string
	Currency         string
	TotalAmountMinor int64
}

// ReceiptMutation specifies the atomic client_actions state transition decided by
// the wallet domain layer inside ApplyOrderOutcomeReceipt.
type ReceiptMutation struct {
	ResponseStatus string
	UpdateAction   bool
	NewStatus      string
	NewOutcome     string
	OrderID        string
	DecisionID     string
	CaseID         string
}

// ReceiptApplication reports the persisted reconciliation status produced by
// ApplyOrderOutcomeReceipt without coupling the DAO layer to HTTP response DTOs.
type ReceiptApplication struct {
	Status             string
	ClientActionStatus string
}

// ActionRepository is the pure persistence contract for client_actions,
// order_outcome_receipts (005_agent.sql), and wallet_bound_quotes (012_bound_quotes.sql).
//
// PostgresActionRepository and MemoryActionRepository provide semantically equivalent
// implementations:
//   - Missing lookups/targets return ErrNotFound (never pgx.ErrNoRows).
//   - Revision/state conflicts return typed protocol error codes (STATE_CHANGED,
//     IDEMPOTENCY_CONFLICT, INVALID_SCHEMA).
//   - VerifyDispatchAllowed runs in a short transaction that releases its DB connection
//     before returning, so callers never hold row locks across remote network I/O.
type ActionRepository interface {
	BeginClientAction(ctx context.Context, actor, taskID, action, idempotencyKey, requestHash, requestJSON string) (*ClientAction, error)
	GetClientActionByKey(ctx context.Context, actor, taskID, action, idempotencyKey string) (*ClientAction, error)
	ListClientActions(ctx context.Context, actor, taskID string) ([]ClientAction, error)
	RecordClientActionChallenge(ctx context.Context, actionID string, expectedSendRevision int64, challengeID, requestJSON string) (*ClientAction, error)
	VerifyDispatchAllowed(ctx context.Context, actionID string, expectedSendRevision int64) error
	StopClientActionSend(ctx context.Context, actor, taskID, action, idempotencyKey, caseID, requestJSON string) (*ClientAction, error)
	UpdateClientAction(ctx context.Context, actionID, status, challengeID, quoteID, orderID, decisionID string) error
	SaveBoundQuote(ctx context.Context, q BoundQuote) (bool, error)
	GetBoundQuote(ctx context.Context, deploymentID, actor, taskID, quoteKey string) (BoundQuote, error)
	ApplyOrderOutcomeReceipt(ctx context.Context, rec protocol.OrderOutcomeReceipt, decide func(matched *ClientAction) (ReceiptMutation, error)) (ReceiptApplication, error)
}

// NewActionRepository returns a PostgresActionRepository when db is non-nil,
// or an equivalent concurrency-safe MemoryActionRepository when db is nil.
func NewActionRepository(db *pgxpool.Pool, deploymentID string, now func() time.Time) ActionRepository {
	if db != nil {
		return NewPostgresActionRepository(db, deploymentID, now)
	}
	return NewMemoryActionRepository(deploymentID, now)
}

const clientActionSelectCols = `
	deployment_id, action_id, actor, task_id, action, idempotency_key,
	request_hash, request_json, send_revision,
	COALESCE(challenge_id, '') AS challenge_id, challenge_ids,
	COALESCE(quote_id, '') AS quote_id, COALESCE(order_id, '') AS order_id,
	COALESCE(decision_id, '') AS decision_id, COALESCE(case_id, '') AS case_id,
	COALESCE(outcome, '') AS outcome, status, created_at, updated_at`

type storedReceiptRow struct {
	DeploymentID       string  `db:"deployment_id"`
	CaseID             string  `db:"case_id"`
	CheckNo            int64   `db:"check_no"`
	SendRevision       int64   `db:"send_revision"`
	Actor              string  `db:"actor"`
	TaskID             string  `db:"task_id"`
	RequestHash        string  `db:"request_hash"`
	Outcome            string  `db:"outcome"`
	OrderID            *string `db:"order_id"`
	CreationDecisionID *string `db:"creation_decision_id"`
	HistoricalStatus   string  `db:"historical_status"`
	AuditAt            int64   `db:"audit_at"`
	ReceivedAt         int64   `db:"received_at"`
}

// PostgresActionRepository persists client actions, reconciliation receipts,
// and bound quotes in PostgreSQL.
type PostgresActionRepository struct {
	db           *pgxpool.Pool
	deploymentID string
	now          func() time.Time
}

// NewPostgresActionRepository constructs a PostgreSQL-backed ActionRepository.
func NewPostgresActionRepository(db *pgxpool.Pool, deploymentID string, now func() time.Time) *PostgresActionRepository {
	if now == nil {
		now = time.Now
	}
	return &PostgresActionRepository{
		db:           db,
		deploymentID: deploymentID,
		now:          now,
	}
}

func (r *PostgresActionRepository) requirePool() error {
	if r == nil || r.db == nil {
		return registry.NewError(protocol.ErrCodeStateUnavailable, "postgres action repository requires non-nil database pool")
	}
	return nil
}

// BeginClientAction idempotently persists a local intent lock with status OUTCOME_UNKNOWN
// and sendRevision=1 prior to network dispatch.
func (r *PostgresActionRepository) BeginClientAction(
	ctx context.Context,
	actor, taskID, action, idempotencyKey, requestHash, requestJSON string,
) (*ClientAction, error) {
	if err := validateBeginClientAction(actor, taskID, action, idempotencyKey, requestHash); err != nil {
		return nil, err
	}
	if err := r.requirePool(); err != nil {
		return nil, err
	}
	nowSec := r.now().UTC().Unix()
	actionID := "urn:grad:action:" + protocol.NewUUID()
	if _, err := r.db.Exec(ctx, `INSERT INTO client_actions(
			deployment_id, action_id, actor, task_id, action, idempotency_key,
			request_hash, request_json, send_revision, status, created_at, updated_at
		) VALUES($1,$2,$3,$4,$5,$6,$7,$8,1,$9,$10,$10)
		ON CONFLICT (deployment_id, actor, task_id, action, idempotency_key) DO NOTHING`,
		r.deploymentID, actionID, actor, taskID, action, idempotencyKey,
		requestHash, requestJSON, ActionStatusOutcomeUnknown, nowSec,
	); err != nil {
		return nil, registry.WrapError(protocol.ErrCodeStateUnavailable, "insert client_actions row", err)
	}
	rec, err := r.GetClientActionByKey(ctx, actor, taskID, action, idempotencyKey)
	if err != nil {
		return nil, err
	}
	if rec.RequestHash != requestHash {
		return nil, registry.NewError(protocol.ErrCodeIdempotencyConflict, "client action idempotencyKey bound to different requestHash")
	}
	return rec, nil
}

// GetClientActionByKey loads an existing client_actions row by its unique idempotency tuple.
// Returns ErrNotFound when no matching row exists.
func (r *PostgresActionRepository) GetClientActionByKey(
	ctx context.Context,
	actor, taskID, action, idempotencyKey string,
) (*ClientAction, error) {
	if err := r.requirePool(); err != nil {
		return nil, err
	}
	rows, err := r.db.Query(ctx, `SELECT `+clientActionSelectCols+`
		FROM client_actions
		WHERE deployment_id=$1 AND actor=$2 AND task_id=$3 AND action=$4 AND idempotency_key=$5`,
		r.deploymentID, actor, taskID, action, idempotencyKey,
	)
	if err != nil {
		return nil, registry.WrapError(protocol.ErrCodeStateUnavailable, "query client_actions", err)
	}
	rec, err := pgx.CollectOneRow(rows, pgx.RowToStructByName[ClientAction])
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, registry.WrapError(protocol.ErrCodeStateUnavailable, "scan client_actions", err)
	}
	normalizeClientAction(&rec)
	return &rec, nil
}

// ListClientActions returns persisted client_actions rows filtered by optional actor and taskID.
func (r *PostgresActionRepository) ListClientActions(ctx context.Context, actor, taskID string) ([]ClientAction, error) {
	if err := r.requirePool(); err != nil {
		return nil, err
	}
	rows, err := r.db.Query(ctx, `SELECT `+clientActionSelectCols+`
		FROM client_actions
		WHERE deployment_id=$1
		  AND ($2 = '' OR actor = $2)
		  AND ($3 = '' OR task_id = $3)
		ORDER BY created_at ASC, action_id ASC`,
		r.deploymentID, actor, taskID,
	)
	if err != nil {
		return nil, registry.WrapError(protocol.ErrCodeStateUnavailable, "list client_actions", err)
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByName[ClientAction])
	if err != nil {
		return nil, registry.WrapError(protocol.ErrCodeStateUnavailable, "collect client_actions", err)
	}
	for i := range list {
		normalizeClientAction(&list[i])
	}
	return list, nil
}

// RecordClientActionChallenge atomically binds a challenge attempt to an active sendRevision
// and keeps the intent in OUTCOME_UNKNOWN before network dispatch.
func (r *PostgresActionRepository) RecordClientActionChallenge(
	ctx context.Context,
	actionID string,
	expectedSendRevision int64,
	challengeID, requestJSON string,
) (*ClientAction, error) {
	if err := r.requirePool(); err != nil {
		return nil, err
	}
	nowSec := r.now().UTC().Unix()
	var out ClientAction
	err := RunInTx(ctx, r.db, func(tx Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+clientActionSelectCols+`
			FROM client_actions
			WHERE deployment_id=$1 AND action_id=$2
			FOR UPDATE`,
			r.deploymentID, actionID,
		)
		if err != nil {
			return registry.WrapError(protocol.ErrCodeStateUnavailable, "lock client_actions for challenge", err)
		}
		existing, err := pgx.CollectOneRow(rows, pgx.RowToStructByName[ClientAction])
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return registry.WrapError(protocol.ErrCodeStateUnavailable, "scan client_actions for challenge", err)
		}
		if existing.CaseID != "" || existing.SendRevision != expectedSendRevision || !isRetryableActionStatus(existing.Status) {
			return registry.NewError(protocol.ErrCodeStateChanged, "client action send_revision mismatch or already stopped/finalized")
		}

		uRows, err := tx.Query(ctx, `UPDATE client_actions
			SET status=$1,
			    challenge_id=COALESCE(NULLIF($2,''), challenge_id),
			    challenge_ids=CASE WHEN $2 <> '' AND NOT ($2 = ANY(challenge_ids)) THEN array_append(challenge_ids, $2) ELSE challenge_ids END,
			    request_json=COALESCE(NULLIF(request_json,''), NULLIF($3,''), ''),
			    updated_at=$4
			WHERE deployment_id=$5 AND action_id=$6
			RETURNING `+clientActionSelectCols,
			ActionStatusOutcomeUnknown, challengeID, requestJSON, nowSec, r.deploymentID, actionID,
		)
		if err != nil {
			return registry.WrapError(protocol.ErrCodeStateUnavailable, "record client action challenge", err)
		}
		updated, err := pgx.CollectOneRow(uRows, pgx.RowToStructByName[ClientAction])
		if err != nil {
			return registry.WrapError(protocol.ErrCodeStateUnavailable, "scan updated client action challenge", err)
		}
		normalizeClientAction(&updated)
		out = updated
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// VerifyDispatchAllowed checks in a short transaction (committed and released before
// returning) that actionID still matches expectedSendRevision and may be dispatched.
func (r *PostgresActionRepository) VerifyDispatchAllowed(
	ctx context.Context,
	actionID string,
	expectedSendRevision int64,
) error {
	if err := r.requirePool(); err != nil {
		return err
	}
	return RunInTx(ctx, r.db, func(tx Tx) error {
		var current int64
		var status string
		var caseID *string
		err := tx.QueryRow(ctx, `SELECT send_revision, status, case_id
			FROM client_actions
			WHERE deployment_id=$1 AND action_id=$2
			FOR SHARE`,
			r.deploymentID, actionID,
		).Scan(&current, &status, &caseID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return registry.WrapError(protocol.ErrCodeStateUnavailable, "verify client action for dispatch", err)
		}
		if current != expectedSendRevision || (caseID != nil && *caseID != "") || !isRetryableActionStatus(status) {
			return registry.NewError(protocol.ErrCodeStateChanged, "client action is stopped, stale, or finalized")
		}
		return nil
	})
}

// StopClientActionSend atomically increments sendRevision (once per stopped intent)
// and binds a caseID so delayed workers carrying older sendRevision values cannot
// dispatch further retries.
func (r *PostgresActionRepository) StopClientActionSend(
	ctx context.Context,
	actor, taskID, action, idempotencyKey, caseID, requestJSON string,
) (*ClientAction, error) {
	if err := r.requirePool(); err != nil {
		return nil, err
	}
	nowSec := r.now().UTC().Unix()
	requestedCaseID := strings.TrimSpace(caseID)
	effectiveCaseID := requestedCaseID
	if effectiveCaseID == "" {
		effectiveCaseID = "urn:grad:case:" + protocol.NewUUID()
	}

	var out ClientAction
	err := RunInTx(ctx, r.db, func(tx Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+clientActionSelectCols+`
			FROM client_actions
			WHERE deployment_id=$1 AND actor=$2 AND task_id=$3 AND action=$4 AND idempotency_key=$5
			FOR UPDATE`,
			r.deploymentID, actor, taskID, action, idempotencyKey,
		)
		if err != nil {
			return registry.WrapError(protocol.ErrCodeStateUnavailable, "lock client_actions on stop send", err)
		}
		existing, err := pgx.CollectOneRow(rows, pgx.RowToStructByName[ClientAction])
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return registry.WrapError(protocol.ErrCodeStateUnavailable, "scan client_actions on stop send", err)
		}
		if !isRetryableActionStatus(existing.Status) {
			return registry.NewError(protocol.ErrCodeStateChanged, fmt.Sprintf("client action already in terminal state %s", existing.Status))
		}
		if requestedCaseID != "" && existing.CaseID != "" && existing.CaseID != requestedCaseID {
			return registry.NewError(protocol.ErrCodeIdempotencyConflict, fmt.Sprintf("client action already bound to caseId %s", existing.CaseID))
		}

		uRows, err := tx.Query(ctx, `UPDATE client_actions
			SET send_revision = CASE WHEN COALESCE(case_id, '') = '' THEN send_revision + 1 ELSE send_revision END,
			    status = $1,
			    case_id = COALESCE(NULLIF(case_id, ''), NULLIF($2, '')),
			    request_json = COALESCE(NULLIF(request_json, ''), NULLIF($3, ''), ''),
			    updated_at = $4
			WHERE deployment_id=$5 AND action_id=$6
			RETURNING `+clientActionSelectCols,
			ActionStatusOutcomeUnknown, effectiveCaseID, requestJSON, nowSec,
			r.deploymentID, existing.ActionID,
		)
		if err != nil {
			return registry.WrapError(protocol.ErrCodeStateUnavailable, "stop client action send", err)
		}
		updated, err := pgx.CollectOneRow(uRows, pgx.RowToStructByName[ClientAction])
		if err != nil {
			return registry.WrapError(protocol.ErrCodeStateUnavailable, "scan stopped client action", err)
		}
		normalizeClientAction(&updated)
		out = updated
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateClientAction updates correlated references and monotonically advances status
// without ever downgrading a terminal RECONCILED row (or downgrading COMPLETED to FAILED).
func (r *PostgresActionRepository) UpdateClientAction(
	ctx context.Context,
	actionID, status, challengeID, quoteID, orderID, decisionID string,
) error {
	if err := r.requirePool(); err != nil {
		return err
	}
	nowSec := r.now().UTC().Unix()
	tag, err := r.db.Exec(ctx, `UPDATE client_actions
		SET status = CASE
		        WHEN status = 'RECONCILED' THEN status
		        WHEN status = 'COMPLETED' AND $1 <> 'RECONCILED' THEN status
		        ELSE $1
		    END,
		    challenge_id=COALESCE(NULLIF($2,''), challenge_id),
		    challenge_ids=CASE WHEN $2 <> '' AND NOT ($2 = ANY(challenge_ids)) THEN array_append(challenge_ids, $2) ELSE challenge_ids END,
		    quote_id=COALESCE(NULLIF($3,''), quote_id),
		    order_id=COALESCE(NULLIF($4,''), order_id),
		    decision_id=COALESCE(NULLIF($5,''), decision_id),
		    updated_at=$6
		WHERE deployment_id=$7 AND action_id=$8`,
		status, challengeID, quoteID, orderID, decisionID, nowSec, r.deploymentID, actionID,
	)
	if err != nil {
		return registry.WrapError(protocol.ErrCodeStateUnavailable, "update client_actions", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// SaveBoundQuote idempotently stores immutable quote terms for a confirmed run.
// Returns matched=false when an existing row has conflicting terms.
func (r *PostgresActionRepository) SaveBoundQuote(ctx context.Context, q BoundQuote) (bool, error) {
	if err := validateBoundQuote(q); err != nil {
		return false, err
	}
	if err := r.requirePool(); err != nil {
		return false, err
	}
	tag, err := r.db.Exec(ctx, `INSERT INTO wallet_bound_quotes
		(deployment_id, actor, task_id, quote_key, quote_id, currency, total_amount_minor)
		VALUES ($1,$2,$3,$4,$5,$6,$7)
		ON CONFLICT (deployment_id, actor, task_id, quote_key) DO UPDATE SET quote_id=EXCLUDED.quote_id
		WHERE (wallet_bound_quotes.quote_id, wallet_bound_quotes.currency, wallet_bound_quotes.total_amount_minor)
			= (EXCLUDED.quote_id, EXCLUDED.currency, EXCLUDED.total_amount_minor)`,
		q.DeploymentID, q.Actor, q.TaskID, q.QuoteKey, q.QuoteID, q.Currency, q.TotalAmountMinor)
	if err != nil {
		return false, registry.WrapError(protocol.ErrCodeStateUnavailable, "save wallet_bound_quotes", err)
	}
	return tag.RowsAffected() > 0, nil
}

// GetBoundQuote loads the persisted bound quote for (deploymentID, actor, taskID, quoteKey).
// Returns ErrNotFound if absent.
func (r *PostgresActionRepository) GetBoundQuote(ctx context.Context, deploymentID, actor, taskID, quoteKey string) (BoundQuote, error) {
	if err := r.requirePool(); err != nil {
		return BoundQuote{}, err
	}
	out := BoundQuote{
		DeploymentID: deploymentID,
		Actor:        actor,
		TaskID:       taskID,
		QuoteKey:     quoteKey,
	}
	err := r.db.QueryRow(ctx, `SELECT quote_id, currency, total_amount_minor FROM wallet_bound_quotes
		WHERE deployment_id=$1 AND actor=$2 AND task_id=$3 AND quote_key=$4`,
		deploymentID, actor, taskID, quoteKey).Scan(&out.QuoteID, &out.Currency, &out.TotalAmountMinor)
	if errors.Is(err, pgx.ErrNoRows) {
		return BoundQuote{}, ErrNotFound
	}
	if err != nil {
		return BoundQuote{}, registry.WrapError(protocol.ErrCodeStateUnavailable, "get wallet_bound_quotes", err)
	}
	return out, nil
}

// ApplyOrderOutcomeReceipt atomically deduplicates rec in order_outcome_receipts,
// locks any matching client_actions row, invokes the domain transition callback decide,
// and commits both the receipt insert and action update within one transaction.
func (r *PostgresActionRepository) ApplyOrderOutcomeReceipt(
	ctx context.Context,
	rec protocol.OrderOutcomeReceipt,
	decide func(matched *ClientAction) (ReceiptMutation, error),
) (ReceiptApplication, error) {
	if decide == nil {
		return ReceiptApplication{}, registry.NewError(protocol.ErrCodeInvalidSchema, "receipt transition callback is required")
	}
	if err := r.requirePool(); err != nil {
		return ReceiptApplication{}, err
	}
	nowSec := r.now().UTC().Unix()
	var app ReceiptApplication
	err := RunInTx(ctx, r.db, func(tx Tx) error {
		// 0. Serialize concurrent deliveries of the same receipt key so the second
		// arrival observes the committed row and returns IDEMPOTENT_REPLAY instead of 23505.
		receiptLockKey := fmt.Sprintf("receipt:%s:%s:%d:%d", r.deploymentID, rec.CaseID, rec.SendRevision, rec.CheckNo)
		if err := tx.AdvisoryXactLock(ctx, receiptLockKey); err != nil {
			return registry.WrapError(protocol.ErrCodeStateUnavailable, "lock order_outcome_receipts key", err)
		}
		// 1. Idempotent deduplication by (deployment_id, case_id, send_revision, check_no).
		rows, err := tx.Query(ctx, `SELECT
				deployment_id, case_id, check_no, send_revision, actor, task_id, request_hash,
				outcome, order_id, creation_decision_id, historical_status, audit_at, received_at
			FROM order_outcome_receipts
			WHERE deployment_id=$1 AND case_id=$2 AND send_revision=$3 AND check_no=$4
			FOR UPDATE`,
			r.deploymentID, rec.CaseID, rec.SendRevision, rec.CheckNo,
		)
		if err != nil {
			return registry.WrapError(protocol.ErrCodeStateUnavailable, "query existing order_outcome_receipts", err)
		}
		existing, err := pgx.CollectOneRow(rows, pgx.RowToStructByName[storedReceiptRow])
		if err == nil {
			if !receiptMatchesRow(rec, existing) {
				return registry.NewError(protocol.ErrCodeIdempotencyConflict, "conflicting receipt payload for (caseId, sendRevision, checkNo)")
			}
			var actStatus string
			err := tx.QueryRow(ctx, `SELECT status FROM client_actions
				WHERE deployment_id=$1 AND (case_id=$2 OR (actor=$3 AND task_id=$4 AND action='order.create' AND request_hash=$5))
				ORDER BY updated_at DESC, action_id ASC LIMIT 1`,
				r.deploymentID, rec.CaseID, rec.Actor, rec.TaskID, rec.RequestHash,
			).Scan(&actStatus)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return registry.WrapError(protocol.ErrCodeStateUnavailable, "query client_actions status on receipt replay", err)
			}
			app = ReceiptApplication{
				Status:             "IDEMPOTENT_REPLAY",
				ClientActionStatus: actStatus,
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return registry.WrapError(protocol.ErrCodeStateUnavailable, "scan existing order_outcome_receipts", err)
		}

		// 2. Locate and lock any matching client_actions row before deciding mutation.
		actRows, err := tx.Query(ctx, `SELECT `+clientActionSelectCols+`
			FROM client_actions
			WHERE deployment_id=$1 AND (case_id=$2 OR (actor=$3 AND task_id=$4 AND action='order.create' AND request_hash=$5))
			ORDER BY updated_at DESC, action_id ASC LIMIT 1
			FOR UPDATE`,
			r.deploymentID, rec.CaseID, rec.Actor, rec.TaskID, rec.RequestHash,
		)
		if err != nil {
			return registry.WrapError(protocol.ErrCodeStateUnavailable, "query client_actions for receipt", err)
		}
		var matched *ClientAction
		act, actErr := pgx.CollectOneRow(actRows, pgx.RowToStructByName[ClientAction])
		if actErr == nil {
			normalizeClientAction(&act)
			matched = &act
		} else if !errors.Is(actErr, pgx.ErrNoRows) {
			return registry.WrapError(protocol.ErrCodeStateUnavailable, "scan client_actions for receipt", actErr)
		}

		mut, err := decide(cloneClientAction(matched))
		if err != nil {
			return err
		}

		// 3. Persist receipt row.
		if _, err := tx.Exec(ctx, `INSERT INTO order_outcome_receipts(
				deployment_id, case_id, check_no, send_revision, actor, task_id, request_hash,
				outcome, order_id, creation_decision_id, historical_status, audit_at, received_at
			) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
			r.deploymentID, rec.CaseID, rec.CheckNo, rec.SendRevision, rec.Actor, rec.TaskID,
			rec.RequestHash, rec.Outcome, rec.OrderID, rec.CreationDecisionID, rec.HistoricalStatus, rec.AuditAt, nowSec,
		); err != nil {
			return registry.WrapError(protocol.ErrCodeStateUnavailable, "insert order_outcome_receipts", err)
		}

		finalActStatus := ""
		if matched != nil {
			finalActStatus = matched.Status
			if mut.UpdateAction {
				newStatus := mut.NewStatus
				if newStatus == "" {
					newStatus = matched.Status
				}
				if _, err := tx.Exec(ctx, `UPDATE client_actions
					SET status=$1,
					    outcome=COALESCE(NULLIF($2,''), outcome),
					    order_id=COALESCE(NULLIF($3,''), order_id),
					    decision_id=COALESCE(NULLIF($4,''), decision_id),
					    case_id=COALESCE(NULLIF(case_id,''), NULLIF($5,'')),
					    updated_at=$6
					WHERE deployment_id=$7 AND action_id=$8`,
					newStatus, mut.NewOutcome, mut.OrderID, mut.DecisionID, mut.CaseID,
					nowSec, r.deploymentID, matched.ActionID,
				); err != nil {
					return registry.WrapError(protocol.ErrCodeStateUnavailable, "apply receipt mutation to client_actions", err)
				}
				finalActStatus = newStatus
			}
		}

		app = ReceiptApplication{
			Status:             mut.ResponseStatus,
			ClientActionStatus: finalActStatus,
		}
		return nil
	})
	if err != nil {
		return ReceiptApplication{}, err
	}
	return app, nil
}

type actionBizKey struct {
	actor          string
	taskID         string
	action         string
	idempotencyKey string
}

type boundQuoteKey struct {
	deploymentID string
	actor        string
	taskID       string
	quoteKey     string
}

type receiptKey struct {
	deploymentID string
	caseID       string
	sendRevision int64
	checkNo      int64
}

// MemoryActionRepository is a concurrency-safe in-memory ActionRepository with
// identical semantics to PostgresActionRepository, using typed struct keys and
// a single mutex to guarantee lock-order safety.
type MemoryActionRepository struct {
	deploymentID string
	now          func() time.Time

	mu          sync.Mutex
	actions     map[string]*ClientAction
	byBizKey    map[actionBizKey]string
	boundQuotes map[boundQuoteKey]BoundQuote
	receipts    map[receiptKey]protocol.OrderOutcomeReceipt
}

// NewMemoryActionRepository constructs an in-memory ActionRepository bound to deploymentID.
func NewMemoryActionRepository(deploymentID string, now func() time.Time) *MemoryActionRepository {
	if now == nil {
		now = time.Now
	}
	return &MemoryActionRepository{
		deploymentID: deploymentID,
		now:          now,
		actions:      make(map[string]*ClientAction),
		byBizKey:     make(map[actionBizKey]string),
		boundQuotes:  make(map[boundQuoteKey]BoundQuote),
		receipts:     make(map[receiptKey]protocol.OrderOutcomeReceipt),
	}
}

// BeginClientAction idempotently stores an OUTCOME_UNKNOWN intent lock with sendRevision=1.
func (r *MemoryActionRepository) BeginClientAction(
	_ context.Context,
	actor, taskID, action, idempotencyKey, requestHash, requestJSON string,
) (*ClientAction, error) {
	if err := validateBeginClientAction(actor, taskID, action, idempotencyKey, requestHash); err != nil {
		return nil, err
	}
	nowSec := r.now().UTC().Unix()
	key := actionBizKey{actor: actor, taskID: taskID, action: action, idempotencyKey: idempotencyKey}

	r.mu.Lock()
	defer r.mu.Unlock()
	if id, ok := r.byBizKey[key]; ok {
		existing := r.actions[id]
		if existing.RequestHash != requestHash {
			return nil, registry.NewError(protocol.ErrCodeIdempotencyConflict, "client action idempotencyKey bound to different requestHash")
		}
		return cloneClientAction(existing), nil
	}
	rec := &ClientAction{
		DeploymentID:   r.deploymentID,
		ActionID:       "urn:grad:action:" + protocol.NewUUID(),
		Actor:          actor,
		TaskID:         taskID,
		Action:         action,
		IdempotencyKey: idempotencyKey,
		RequestHash:    requestHash,
		RequestJSON:    requestJSON,
		SendRevision:   1,
		ChallengeIDs:   []string{},
		Status:         ActionStatusOutcomeUnknown,
		CreatedAt:      nowSec,
		UpdatedAt:      nowSec,
	}
	r.actions[rec.ActionID] = rec
	r.byBizKey[key] = rec.ActionID
	return cloneClientAction(rec), nil
}

// GetClientActionByKey returns the stored action for the idempotency tuple, or ErrNotFound.
func (r *MemoryActionRepository) GetClientActionByKey(
	_ context.Context,
	actor, taskID, action, idempotencyKey string,
) (*ClientAction, error) {
	key := actionBizKey{actor: actor, taskID: taskID, action: action, idempotencyKey: idempotencyKey}

	r.mu.Lock()
	defer r.mu.Unlock()
	id, ok := r.byBizKey[key]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneClientAction(r.actions[id]), nil
}

// ListClientActions returns actions filtered by optional actor and taskID, sorted by (created_at, action_id).
func (r *MemoryActionRepository) ListClientActions(_ context.Context, actor, taskID string) ([]ClientAction, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]ClientAction, 0, len(r.actions))
	for _, rec := range r.actions {
		if actor != "" && rec.Actor != actor {
			continue
		}
		if taskID != "" && rec.TaskID != taskID {
			continue
		}
		out = append(out, *cloneClientAction(rec))
	}
	slices.SortFunc(out, func(a, b ClientAction) int {
		if a.CreatedAt != b.CreatedAt {
			if a.CreatedAt < b.CreatedAt {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ActionID, b.ActionID)
	})
	return out, nil
}

// RecordClientActionChallenge atomically binds a challenge attempt to an active sendRevision.
func (r *MemoryActionRepository) RecordClientActionChallenge(
	_ context.Context,
	actionID string,
	expectedSendRevision int64,
	challengeID, requestJSON string,
) (*ClientAction, error) {
	nowSec := r.now().UTC().Unix()

	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.actions[actionID]
	if !ok {
		return nil, ErrNotFound
	}
	if rec.CaseID != "" || rec.SendRevision != expectedSendRevision || !isRetryableActionStatus(rec.Status) {
		return nil, registry.NewError(protocol.ErrCodeStateChanged, "client action send_revision mismatch or already stopped/finalized")
	}
	rec.Status = ActionStatusOutcomeUnknown
	if challengeID != "" {
		rec.ChallengeID = challengeID
		if !slices.Contains(rec.ChallengeIDs, challengeID) {
			rec.ChallengeIDs = append(rec.ChallengeIDs, challengeID)
		}
	}
	if rec.RequestJSON == "" && requestJSON != "" {
		rec.RequestJSON = requestJSON
	}
	rec.UpdatedAt = nowSec
	return cloneClientAction(rec), nil
}

// VerifyDispatchAllowed atomically verifies actionID matches expectedSendRevision and may be dispatched.
func (r *MemoryActionRepository) VerifyDispatchAllowed(
	_ context.Context,
	actionID string,
	expectedSendRevision int64,
) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.actions[actionID]
	if !ok {
		return ErrNotFound
	}
	if rec.SendRevision != expectedSendRevision || rec.CaseID != "" || !isRetryableActionStatus(rec.Status) {
		return registry.NewError(protocol.ErrCodeStateChanged, "client action is stopped, stale, or finalized")
	}
	return nil
}

// StopClientActionSend atomically increments sendRevision once and binds caseID.
func (r *MemoryActionRepository) StopClientActionSend(
	_ context.Context,
	actor, taskID, action, idempotencyKey, caseID, requestJSON string,
) (*ClientAction, error) {
	nowSec := r.now().UTC().Unix()
	requestedCaseID := strings.TrimSpace(caseID)
	effectiveCaseID := requestedCaseID
	if effectiveCaseID == "" {
		effectiveCaseID = "urn:grad:case:" + protocol.NewUUID()
	}
	key := actionBizKey{actor: actor, taskID: taskID, action: action, idempotencyKey: idempotencyKey}

	r.mu.Lock()
	defer r.mu.Unlock()
	id, ok := r.byBizKey[key]
	if !ok {
		return nil, ErrNotFound
	}
	rec := r.actions[id]
	if !isRetryableActionStatus(rec.Status) {
		return nil, registry.NewError(protocol.ErrCodeStateChanged, fmt.Sprintf("client action already in terminal state %s", rec.Status))
	}
	if requestedCaseID != "" && rec.CaseID != "" && rec.CaseID != requestedCaseID {
		return nil, registry.NewError(protocol.ErrCodeIdempotencyConflict, fmt.Sprintf("client action already bound to caseId %s", rec.CaseID))
	}
	if rec.CaseID == "" {
		rec.SendRevision++
		rec.CaseID = effectiveCaseID
	}
	rec.Status = ActionStatusOutcomeUnknown
	if rec.RequestJSON == "" && requestJSON != "" {
		rec.RequestJSON = requestJSON
	}
	rec.UpdatedAt = nowSec
	return cloneClientAction(rec), nil
}

// UpdateClientAction updates references and monotonically advances status.
func (r *MemoryActionRepository) UpdateClientAction(
	_ context.Context,
	actionID, status, challengeID, quoteID, orderID, decisionID string,
) error {
	nowSec := r.now().UTC().Unix()

	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.actions[actionID]
	if !ok {
		return ErrNotFound
	}
	switch {
	case rec.Status == ActionStatusReconciled:
		// Never downgrade an already-reconciled intent.
	case rec.Status == ActionStatusCompleted && status != ActionStatusReconciled:
		// Never downgrade a completed intent to FAILED or OUTCOME_UNKNOWN.
	default:
		rec.Status = status
	}
	if challengeID != "" {
		rec.ChallengeID = challengeID
		if !slices.Contains(rec.ChallengeIDs, challengeID) {
			rec.ChallengeIDs = append(rec.ChallengeIDs, challengeID)
		}
	}
	if quoteID != "" {
		rec.QuoteID = quoteID
	}
	if orderID != "" {
		rec.OrderID = orderID
	}
	if decisionID != "" {
		rec.DecisionID = decisionID
	}
	rec.UpdatedAt = nowSec
	return nil
}

// SaveBoundQuote idempotently stores immutable quote terms in memory.
// Returns matched=false when an existing record has conflicting terms.
func (r *MemoryActionRepository) SaveBoundQuote(_ context.Context, q BoundQuote) (bool, error) {
	if err := validateBoundQuote(q); err != nil {
		return false, err
	}
	key := boundQuoteKey{
		deploymentID: q.DeploymentID,
		actor:        q.Actor,
		taskID:       q.TaskID,
		quoteKey:     q.QuoteKey,
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if existing, ok := r.boundQuotes[key]; ok {
		matched := existing.QuoteID == q.QuoteID &&
			existing.Currency == q.Currency &&
			existing.TotalAmountMinor == q.TotalAmountMinor
		return matched, nil
	}
	r.boundQuotes[key] = q
	return true, nil
}

// GetBoundQuote loads the stored bound quote from memory, or returns ErrNotFound.
func (r *MemoryActionRepository) GetBoundQuote(_ context.Context, deploymentID, actor, taskID, quoteKey string) (BoundQuote, error) {
	key := boundQuoteKey{
		deploymentID: deploymentID,
		actor:        actor,
		taskID:       taskID,
		quoteKey:     quoteKey,
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	q, ok := r.boundQuotes[key]
	if !ok {
		return BoundQuote{}, ErrNotFound
	}
	return q, nil
}

// ApplyOrderOutcomeReceipt atomically deduplicates rec, executes decide against any
// matching action, and commits both receipt storage and action mutation under one lock.
func (r *MemoryActionRepository) ApplyOrderOutcomeReceipt(
	_ context.Context,
	rec protocol.OrderOutcomeReceipt,
	decide func(matched *ClientAction) (ReceiptMutation, error),
) (ReceiptApplication, error) {
	if decide == nil {
		return ReceiptApplication{}, registry.NewError(protocol.ErrCodeInvalidSchema, "receipt transition callback is required")
	}
	nowSec := r.now().UTC().Unix()
	key := receiptKey{
		deploymentID: r.deploymentID,
		caseID:       rec.CaseID,
		sendRevision: rec.SendRevision,
		checkNo:      rec.CheckNo,
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if existing, ok := r.receipts[key]; ok {
		if !receiptsEqual(rec, existing) {
			return ReceiptApplication{}, registry.NewError(protocol.ErrCodeIdempotencyConflict, "conflicting receipt payload for (caseId, sendRevision, checkNo)")
		}
		var actStatus string
		if act := r.findActionForReceiptLocked(rec); act != nil {
			actStatus = act.Status
		}
		return ReceiptApplication{
			Status:             "IDEMPOTENT_REPLAY",
			ClientActionStatus: actStatus,
		}, nil
	}

	matched := r.findActionForReceiptLocked(rec)
	mut, err := decide(cloneClientAction(matched))
	if err != nil {
		return ReceiptApplication{}, err
	}

	r.receipts[key] = cloneReceipt(rec)

	finalActStatus := ""
	if matched != nil {
		finalActStatus = matched.Status
		if mut.UpdateAction {
			if mut.NewStatus != "" {
				matched.Status = mut.NewStatus
			}
			if mut.NewOutcome != "" {
				matched.Outcome = mut.NewOutcome
			}
			if mut.OrderID != "" {
				matched.OrderID = mut.OrderID
			}
			if mut.DecisionID != "" {
				matched.DecisionID = mut.DecisionID
			}
			if matched.CaseID == "" && mut.CaseID != "" {
				matched.CaseID = mut.CaseID
			}
			matched.UpdatedAt = nowSec
			finalActStatus = matched.Status
		}
	}

	return ReceiptApplication{
		Status:             mut.ResponseStatus,
		ClientActionStatus: finalActStatus,
	}, nil
}

func (r *MemoryActionRepository) findActionForReceiptLocked(rec protocol.OrderOutcomeReceipt) *ClientAction {
	var matched *ClientAction
	for _, act := range r.actions {
		if act.CaseID == rec.CaseID ||
			(act.Actor == rec.Actor && act.TaskID == rec.TaskID && act.Action == protocol.ActionOrderCreate && act.RequestHash == rec.RequestHash) {
			if matched == nil || act.UpdatedAt > matched.UpdatedAt || (act.UpdatedAt == matched.UpdatedAt && act.ActionID < matched.ActionID) {
				matched = act
			}
		}
	}
	return matched
}

func validateBeginClientAction(actor, taskID, action, idempotencyKey, requestHash string) error {
	if actor == "" || taskID == "" || action == "" || idempotencyKey == "" || !protocol.IsHexDigest(requestHash, false) {
		return registry.NewError(protocol.ErrCodeInvalidSchema, "actor, taskId, action, idempotencyKey, and 64-hex requestHash are required")
	}
	return nil
}

func validateBoundQuote(q BoundQuote) error {
	if q.DeploymentID == "" || q.Actor == "" || q.TaskID == "" || q.QuoteKey == "" ||
		q.QuoteID == "" || q.Currency == "" || q.TotalAmountMinor <= 0 {
		return registry.NewError(protocol.ErrCodeInvalidSchema, "bound quote requires non-empty keys, quoteId, currency, and positive totalAmountMinor")
	}
	return nil
}

func isRetryableActionStatus(status string) bool {
	return status == ActionStatusPending || status == ActionStatusOutcomeUnknown || status == ActionStatusFailed
}

func normalizeClientAction(a *ClientAction) {
	if a != nil && a.ChallengeIDs == nil {
		a.ChallengeIDs = []string{}
	}
}

func cloneClientAction(a *ClientAction) *ClientAction {
	if a == nil {
		return nil
	}
	cp := *a
	if a.ChallengeIDs == nil {
		cp.ChallengeIDs = []string{}
	} else {
		cp.ChallengeIDs = slices.Clone(a.ChallengeIDs)
	}
	return &cp
}

func cloneReceipt(r protocol.OrderOutcomeReceipt) protocol.OrderOutcomeReceipt {
	cp := r
	if r.OrderID != nil {
		v := *r.OrderID
		cp.OrderID = &v
	}
	if r.CreationDecisionID != nil {
		v := *r.CreationDecisionID
		cp.CreationDecisionID = &v
	}
	return cp
}

func equalStringPtr(a, b *string) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func receiptMatchesRow(rec protocol.OrderOutcomeReceipt, row storedReceiptRow) bool {
	return row.Actor == rec.Actor &&
		row.TaskID == rec.TaskID &&
		row.RequestHash == rec.RequestHash &&
		row.Outcome == rec.Outcome &&
		equalStringPtr(row.OrderID, rec.OrderID) &&
		equalStringPtr(row.CreationDecisionID, rec.CreationDecisionID) &&
		row.HistoricalStatus == rec.HistoricalStatus &&
		row.AuditAt == rec.AuditAt
}

func receiptsEqual(a, b protocol.OrderOutcomeReceipt) bool {
	return a.Actor == b.Actor &&
		a.TaskID == b.TaskID &&
		a.RequestHash == b.RequestHash &&
		a.Outcome == b.Outcome &&
		equalStringPtr(a.OrderID, b.OrderID) &&
		equalStringPtr(a.CreationDecisionID, b.CreationDecisionID) &&
		a.HistoricalStatus == b.HistoricalStatus &&
		a.AuditAt == b.AuditAt
}
