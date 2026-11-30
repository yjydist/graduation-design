package protocol

// Wire protocol DTOs shared across supplier gateway, isolated wallet, DAO persistence,
// inter-domain transport, and workbench APIs so cross-boundary JSON contracts have a
// single authoritative definition.

// ChallengeRequest models POST /v1/auth/challenges.
type ChallengeRequest struct {
	Actor       string `json:"actor"`
	TaskID      string `json:"taskId"`
	RequestHash string `json:"requestHash"`
}

// ChallengeResponse models 201 Created from POST /v1/auth/challenges.
type ChallengeResponse struct {
	ChallengeID string `json:"challengeId"`
	Nonce       string `json:"nonce"`
	Audience    string `json:"audience"`
	IssuedAt    int64  `json:"issuedAt"`
	ExpiresAt   int64  `json:"expiresAt"`
}

// QuotePayload is the immutable quote response returned by quote.read.
type QuotePayload struct {
	QuoteID          string `json:"quoteId"`
	TaskID           string `json:"taskId"`
	Actor            string `json:"actor"`
	SupplierID       string `json:"supplierId"`
	ProductID        string `json:"productId"`
	Quantity         int64  `json:"quantity"`
	Currency         string `json:"currency"`
	UnitPriceMinor   int64  `json:"unitPriceMinor"`
	TotalAmountMinor int64  `json:"totalAmountMinor"`
	IssuedAt         int64  `json:"issuedAt"`
	ValidUntil       int64  `json:"validUntil"`
}

// OrderPayload is the immutable order response returned by order.create.
type OrderPayload struct {
	OrderID          string `json:"orderId"`
	QuoteID          string `json:"quoteId"`
	TaskID           string `json:"taskId"`
	Actor            string `json:"actor"`
	SupplierID       string `json:"supplierId"`
	ProductID        string `json:"productId"`
	Quantity         int64  `json:"quantity"`
	Currency         string `json:"currency"`
	TotalAmountMinor int64  `json:"totalAmountMinor"`
	IdempotencyKey   string `json:"idempotencyKey"`
	Status           string `json:"status"`
	CreatedAt        int64  `json:"createdAt"`
}

// ExecuteResponse models an ALLOW decision result returned by POST /v1/access/execute.
type ExecuteResponse struct {
	DecisionID string        `json:"decisionId"`
	Code       string        `json:"code"`
	Quote      *QuotePayload `json:"quote,omitempty"`
	Order      *OrderPayload `json:"order,omitempty"`
}

// OrderOutcomeCaseRequest models POST /v1/internal/order-outcome-cases.
type OrderOutcomeCaseRequest struct {
	CaseID       string        `json:"caseId"`
	SendRevision int64         `json:"sendRevision"`
	DeploymentID string        `json:"deploymentId"`
	Request      AccessRequest `json:"request"`
	RequestHash  string        `json:"requestHash"`
	ChallengeIDs []string      `json:"challengeIds"`
}

// OrderOutcomeCaseResponse models 202 Accepted from POST /v1/internal/order-outcome-cases.
type OrderOutcomeCaseResponse struct {
	CaseID         string   `json:"caseId"`
	SendRevision   int64    `json:"sendRevision"`
	DeploymentID   string   `json:"deploymentId"`
	Actor          string   `json:"actor"`
	TaskID         string   `json:"taskId"`
	IdempotencyKey string   `json:"idempotencyKey"`
	RequestHash    string   `json:"requestHash"`
	ChallengeIDs   []string `json:"challengeIds"`
	Status         string   `json:"status"`
}

// AuditOrderOutcomeRequest models POST /v1/audit/order-outcomes.
type AuditOrderOutcomeRequest struct {
	CaseID         string         `json:"caseId,omitempty"`
	DeploymentID   string         `json:"deploymentId,omitempty"`
	Request        *AccessRequest `json:"request,omitempty"`
	Actor          string         `json:"actor,omitempty"`
	TaskID         string         `json:"taskId,omitempty"`
	IdempotencyKey string         `json:"idempotencyKey,omitempty"`
	RequestHash    string         `json:"requestHash,omitempty"`
	ChallengeIDs   []string       `json:"challengeIds,omitempty"`
}

// OrderOutcomeReceipt models the minimal role-bound reconciliation receipt delivered to domain B.
type OrderOutcomeReceipt struct {
	CaseID             string  `json:"caseId"`
	CheckNo            int64   `json:"checkNo"`
	SendRevision       int64   `json:"sendRevision"`
	DeploymentID       string  `json:"deploymentId"`
	Actor              string  `json:"actor"`
	TaskID             string  `json:"taskId"`
	RequestHash        string  `json:"requestHash"`
	Outcome            string  `json:"outcome"`
	OrderID            *string `json:"orderId"`
	CreationDecisionID *string `json:"creationDecisionId,omitempty"`
	HistoricalStatus   string  `json:"historicalStatus,omitempty"`
	AuditAt            int64   `json:"auditAt,omitempty"`
}

// OrderOutcomeReceiptResponse models 200 OK from POST /v1/internal/order-outcome-receipts.
type OrderOutcomeReceiptResponse struct {
	Status             string              `json:"status"`
	ClientActionStatus string              `json:"clientActionStatus,omitempty"`
	Receipt            OrderOutcomeReceipt `json:"receipt"`
}

// AuditOrderOutcomeResponse models 200 OK from POST /v1/audit/order-outcomes.
type AuditOrderOutcomeResponse struct {
	CaseID             string              `json:"caseId"`
	CheckNo            int64               `json:"checkNo"`
	SendRevision       int64               `json:"sendRevision"`
	DeploymentID       string              `json:"deploymentId"`
	Actor              string              `json:"actor"`
	TaskID             string              `json:"taskId"`
	IdempotencyKey     string              `json:"idempotencyKey"`
	RequestHash        string              `json:"requestHash"`
	Outcome            string              `json:"outcome"`
	OrderID            *string             `json:"orderId"`
	CreationDecisionID *string             `json:"creationDecisionId"`
	DenialDecisionIDs  []string            `json:"denialDecisionIds,omitempty"`
	HistoricalStatus   string              `json:"historicalStatus"`
	HistoricalReason   string              `json:"historicalReason,omitempty"`
	DecisionBlock      *int64              `json:"decisionBlock,omitempty"`
	RevocationBlock    *int64              `json:"revocationBlock,omitempty"`
	LockedChallengeIDs []string            `json:"lockedChallengeIds"`
	VerifierID         string              `json:"verifierId,omitempty"`
	AuditAt            int64               `json:"auditAt"`
	Receipt            OrderOutcomeReceipt `json:"receipt"`
}
