package gateway

import (
	"context"

	"grad/platform/internal/gatewaymodel"
)

// UnitOfWork preserves a consistent repository view or atomic write boundary.
// The callback context must be used for every operation in that transaction.
type UnitOfWork interface {
	Write(ctx context.Context, fn func(context.Context) error) error
	Read(ctx context.Context, fn func(context.Context) error) error
}

type Challenge = gatewaymodel.Challenge
type ActionKey = gatewaymodel.ActionKey

// GatewayStore persists one deployment's access decisions and supporting records.
type GatewayStore interface {
	UnitOfWork
	Observer
	Ping(context.Context) error
	ClockEpochSeconds(context.Context) (int64, error)
	InsertChallenge(context.Context, Challenge) error
	GetChallenge(ctx context.Context, id string, lock bool) (gatewaymodel.Challenge, error)
	ConsumeChallenge(ctx context.Context, id, decision string, consumedAt int64) error
	LockBusinessKey(context.Context, gatewaymodel.ActionKey) (gatewaymodel.BusinessKey, error)
	BeginBusinessKey(context.Context, gatewaymodel.ActionKey, string) (bool, error)
	DiscardBusinessKey(context.Context, gatewaymodel.ActionKey) error
	CompleteBusinessKey(ctx context.Context, key ActionKey, resource, decision string) error
	AdvanceTrustedContext(context.Context, TrustedContext) (bool, error)
	LockTrustedContext(context.Context, string) (TrustedContext, error)
	LockCatalogPrice(context.Context, string) (CatalogPrice, error)
	GetQuote(ctx context.Context, quoteID string, lock bool) (QuotePayload, error)
	GetOrder(context.Context, string) (OrderPayload, error)
	InsertQuote(ctx context.Context, quote QuotePayload, decisionID string) error
	InsertOrder(ctx context.Context, order OrderPayload, decisionID string) error
	GetDecision(ctx context.Context, id, actor string, auditor bool) (DecisionRecord, error)
	InsertDecision(context.Context, DecisionRecord) error
	InsertDecisionEvidence(context.Context, string, gatewaymodel.DecisionEvidence) error
	GetDecisionEvidence(context.Context, string) (gatewaymodel.DecisionEvidence, error)
	HasOutcomeCase(ctx context.Context, caseID, actor, taskID, hash string) (bool, error)
	InsertWorkbenchProof(context.Context, string, DecisionProof) error
	InsertWorkbenchRejection(ctx context.Context, actor, taskID string, item DecisionSummary) error
	ReadTaskEvidence(ctx context.Context, actor, taskID string) (*TaskEvidence, error)
	LockOutcomeCase(context.Context, string) (gatewaymodel.OutcomeCase, error)
	LockOutcomeCaseForOrder(context.Context, gatewaymodel.ActionKey) (gatewaymodel.OutcomeCase, error)
	InsertOutcomeCase(context.Context, gatewaymodel.OutcomeCase) (bool, error)
	ListBoundChallengeIDs(ctx context.Context, actor, taskID, hash string) ([]string, error)
	LockBoundChallenges(context.Context, []string) ([]gatewaymodel.Challenge, error)
	ReadLockedBusinessKey(context.Context, gatewaymodel.ActionKey) (gatewaymodel.BusinessKey, error)
	LockOrderForAudit(context.Context, gatewaymodel.ActionKey) (gatewaymodel.AuditedOrder, error)
	HasAllowedDecision(context.Context, gatewaymodel.ActionKey) (bool, error)
	GetDecisionOutcome(context.Context, string) (string, error)
	NextAuditCheck(context.Context, string) (int64, error)
	InsertAudit(context.Context, AuditOrderOutcomeResponse) error
}
