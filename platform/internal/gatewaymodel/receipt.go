// Package gatewaymodel holds values shared by the gateway and its repositories.
package gatewaymodel

import "grad/protocol"

// ReceiptKey identifies one immutable reconciliation receipt in a deployment.
type ReceiptKey struct {
	DeploymentID string `json:"deploymentId"`
	CaseID       string `json:"caseId"`
	SendRevision int64  `json:"sendRevision"`
	CheckNo      int64  `json:"checkNo"`
}

// ReceiptClaim describes a completed receipt, a new claim, or a busy receipt.
// Only a new claim contains a token and a receipt body.
type ReceiptClaim struct {
	Token     string
	Receipt   protocol.OrderOutcomeReceipt
	Delivered bool
}
