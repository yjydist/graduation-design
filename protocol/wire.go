package protocol

import "encoding/json"

// Wire protocol DTOs shared across resource gateway, isolated wallet, persistence,
// inter-domain transport, and application APIs so cross-boundary JSON contracts have a
// single authoritative definition.

// ChallengeRequest models POST /auth/challenges.
type ChallengeRequest struct {
	Actor       string `json:"actor"`
	TaskID      string `json:"taskId"`
	RequestHash string `json:"requestHash"`
}

// ChallengeResponse models 201 Created from POST /auth/challenges.
type ChallengeResponse struct {
	ChallengeID string `json:"challengeId"`
	Nonce       string `json:"nonce"`
	Audience    string `json:"audience"`
	IssuedAt    int64  `json:"issuedAt"`
	ExpiresAt   int64  `json:"expiresAt"`
}

// ExecuteResponse is the allowed result returned by POST /access/execute.
type ExecuteResponse struct {
	DecisionID string          `json:"decisionId"`
	Code       string          `json:"code"`
	Result     json.RawMessage `json:"result"`
}

// ReconciliationCaseRequest models POST /internal/reconciliation-cases.
type ReconciliationCaseRequest struct {
	CaseID       string        `json:"caseId"`
	SendRevision int64         `json:"sendRevision"`
	DeploymentID string        `json:"deploymentId"`
	Request      AccessRequest `json:"request"`
	RequestHash  string        `json:"requestHash"`
	ChallengeIDs []string      `json:"challengeIds"`
}

// ReconciliationCaseResponse models 202 Accepted from POST /internal/reconciliation-cases.
type ReconciliationCaseResponse struct {
	CaseID         string   `json:"caseId"`
	SendRevision   int64    `json:"sendRevision"`
	DeploymentID   string   `json:"deploymentId"`
	Actor          string   `json:"actor"`
	TaskID         string   `json:"taskId"`
	Action         string   `json:"action"`
	IdempotencyKey string   `json:"idempotencyKey"`
	RequestHash    string   `json:"requestHash"`
	ChallengeIDs   []string `json:"challengeIds"`
	Status         string   `json:"status"`
}

// AuditReconciliationRequest models POST /audit/reconciliations.
type AuditReconciliationRequest struct {
	CaseID         string         `json:"caseId,omitempty"`
	DeploymentID   string         `json:"deploymentId,omitempty"`
	Request        *AccessRequest `json:"request,omitempty"`
	Actor          string         `json:"actor,omitempty"`
	TaskID         string         `json:"taskId,omitempty"`
	Action         string         `json:"action,omitempty"`
	IdempotencyKey string         `json:"idempotencyKey,omitempty"`
	RequestHash    string         `json:"requestHash,omitempty"`
	ChallengeIDs   []string       `json:"challengeIds,omitempty"`
}

// ReconciliationReceipt models the minimal role-bound reconciliation receipt delivered to the requesting domain.
type ReconciliationReceipt struct {
	CaseID             string  `json:"caseId"`
	CheckNo            int64   `json:"checkNo"`
	SendRevision       int64   `json:"sendRevision"`
	DeploymentID       string  `json:"deploymentId"`
	Actor              string  `json:"actor"`
	TaskID             string  `json:"taskId"`
	Action             string  `json:"action"`
	IdempotencyKey     string  `json:"idempotencyKey"`
	RequestHash        string  `json:"requestHash"`
	Outcome            string  `json:"outcome"`
	ResultID           *string `json:"resultId"`
	CreationDecisionID *string `json:"creationDecisionId,omitempty"`
	HistoricalStatus   string  `json:"historicalStatus,omitempty"`
	AuditAt            int64   `json:"auditAt,omitempty"`
}

// ReconciliationReceiptResponse models 200 OK from POST /internal/reconciliation-receipts.
type ReconciliationReceiptResponse struct {
	Status             string                `json:"status"`
	ClientActionStatus string                `json:"clientActionStatus,omitempty"`
	Receipt            ReconciliationReceipt `json:"receipt"`
}

// AuditReconciliationResponse models 200 OK from POST /audit/reconciliations.
type AuditReconciliationResponse struct {
	CaseID             string                `json:"caseId"`
	CheckNo            int64                 `json:"checkNo"`
	SendRevision       int64                 `json:"sendRevision"`
	DeploymentID       string                `json:"deploymentId"`
	Actor              string                `json:"actor"`
	TaskID             string                `json:"taskId"`
	Action             string                `json:"action"`
	IdempotencyKey     string                `json:"idempotencyKey"`
	RequestHash        string                `json:"requestHash"`
	Outcome            string                `json:"outcome"`
	ResultID           *string               `json:"resultId"`
	CreationDecisionID *string               `json:"creationDecisionId"`
	DenialDecisionIDs  []string              `json:"denialDecisionIds,omitempty"`
	HistoricalStatus   string                `json:"historicalStatus"`
	HistoricalReason   string                `json:"historicalReason,omitempty"`
	DecisionBlock      *int64                `json:"decisionBlock,omitempty"`
	RevocationBlock    *int64                `json:"revocationBlock,omitempty"`
	LockedChallengeIDs []string              `json:"lockedChallengeIds"`
	VerifierID         string                `json:"verifierId,omitempty"`
	AuditAt            int64                 `json:"auditAt"`
	Receipt            ReconciliationReceipt `json:"receipt"`
}
