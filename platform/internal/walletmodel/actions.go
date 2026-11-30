// Package walletmodel contains the wallet state shared with its storage adapters.
package walletmodel

import (
	"context"
	"errors"

	"grad/protocol"
)

// ErrNotFound indicates a requested persisted record does not exist.
// The repository uses this sentinel for missing lookups.
var ErrNotFound = errors.New("wallet record not found")

const (
	// ActionStatusPending marks an action row prior to network dispatch.
	ActionStatusPending = "PENDING"
	// ActionStatusOutcomeUnknown marks a persisted order intent whose gateway outcome is not yet known.
	ActionStatusOutcomeUnknown = "OUTCOME_UNKNOWN"
	// ActionStatusSubmitted marks an action explicitly recorded as submitted.
	ActionStatusSubmitted = "SUBMITTED"
	// ActionStatusCompleted marks an order intent confirmed by the gateway.
	ActionStatusCompleted = "COMPLETED"
	// ActionStatusReconciled marks an order intent finalized via C audit receipt (CREATED or NOT_CREATED).
	ActionStatusReconciled = "RECONCILED"
	// ActionStatusFailed marks an order intent definitively rejected by the gateway.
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
	FailureCode    string   `db:"failure_code" json:"errorCode,omitempty"`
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
	UpdateClientAction(ctx context.Context, actionID string, update ActionUpdate) error
	SaveBoundQuote(ctx context.Context, q BoundQuote) (bool, error)
	GetBoundQuote(ctx context.Context, deploymentID, actor, taskID, quoteKey string) (BoundQuote, error)
	ApplyOrderOutcomeReceipt(ctx context.Context, rec protocol.OrderOutcomeReceipt, decide func(matched *ClientAction) (ReceiptMutation, error)) (ReceiptApplication, error)
}

// ActionUpdate records the authoritative gateway disposition of a sent intent.
type ActionUpdate struct {
	Status      string
	ChallengeID string
	QuoteID     string
	OrderID     string
	DecisionID  string
	FailureCode string
}
