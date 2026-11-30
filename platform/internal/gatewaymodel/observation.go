package gatewaymodel

import "grad/protocol"

// ChallengeObservation exposes challenge lineage and consumption without its nonce.
type ChallengeObservation struct {
	ChallengeID string  `json:"challengeId"`
	Actor       string  `json:"actor"`
	TaskID      string  `json:"taskId"`
	RequestHash string  `json:"requestHash"`
	Audience    string  `json:"audience"`
	IssuedAt    int64   `json:"issuedAt"`
	ExpiresAt   int64   `json:"expiresAt"`
	ConsumedAt  *int64  `json:"consumedAt"`
	DecisionID  *string `json:"decisionId"`
}

// BusinessKeyObservation links an idempotent request to its committed outcome.
type BusinessKeyObservation struct {
	Actor          string  `json:"actor"`
	TaskID         string  `json:"taskId"`
	Action         string  `json:"action"`
	IdempotencyKey string  `json:"idempotencyKey"`
	RequestHash    string  `json:"requestHash"`
	Status         string  `json:"status"`
	ResourceID     *string `json:"resourceId"`
	DecisionID     *string `json:"decisionId"`
}

// CatalogPrice describes the current deployment price for a product.
type CatalogPrice struct {
	ProductID      string `json:"productId"`
	SupplierID     string `json:"supplierId"`
	Currency       string `json:"currency"`
	UnitPriceMinor int64  `json:"unitPriceMinor"`
}

// TrustedContext describes the latest committed risk observation for a task.
type TrustedContext struct {
	DeploymentID   string `json:"deploymentId"`
	TaskID         string `json:"taskId"`
	ContextVersion int64  `json:"contextVersion"`
	SourceID       string `json:"sourceId"`
	ObservedAt     int64  `json:"observedAt"`
	RiskLevel      string `json:"riskLevel"`
	AccessDeadline int64  `json:"accessDeadline"`
}

// CommittedOrder adds the order's creation decision to its public payload.
type CommittedOrder struct {
	protocol.OrderPayload
	CreationDecisionID string `json:"creationDecisionId"`
}

// TaskObservation is a consistent view of a task's committed gateway records.
type TaskObservation struct {
	Decisions    []DecisionRecord
	Challenges   []ChallengeObservation
	Quotes       []protocol.QuotePayload
	Orders       []CommittedOrder
	BusinessKeys []BusinessKeyObservation
}
