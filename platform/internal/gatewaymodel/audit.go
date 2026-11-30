package gatewaymodel

import "grad/protocol"

// OutcomeCase is the immutable stop-send binding for one reconciliation.
type OutcomeCase struct {
	CaseID         string
	SendRevision   int64
	Actor          string
	TaskID         string
	IdempotencyKey string
	RequestHash    string
	ChallengeIDs   []string
	RequestJSON    string
	CreatedAt      int64
}

// AuditedOrder pairs a committed order with the decision that created it.
type AuditedOrder struct {
	Order      protocol.OrderPayload
	DecisionID string
}
