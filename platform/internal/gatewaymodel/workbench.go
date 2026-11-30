package gatewaymodel

import "grad/protocol"

// IdentityEvidence records one verified identity node in a workbench decision proof.
type IdentityEvidence struct {
	DID               string `json:"did"`
	DomainID          string `json:"domainId,omitempty"`
	IssuerDID         string `json:"issuerDid,omitempty"`
	Kind              string `json:"kind"`
	Status            string `json:"status"`
	KeyVersion        uint64 `json:"keyVersion"`
	CertificationID   string `json:"certificationId,omitempty"`
	CertificationHash string `json:"certificationDigest,omitempty"`
	DecisionID        string `json:"decisionId"`
}

// DisclosureEvidence records minimal SD-JWT disclosure metadata for workbench display.
type DisclosureEvidence struct {
	SubjectDID        string            `json:"subjectDid"`
	IssuerDID         string            `json:"issuerDid"`
	CredentialID      string            `json:"credentialId"`
	SubjectKeyVersion uint64            `json:"subjectKeyVersion"`
	IssuerKeyVersion  uint64            `json:"issuerKeyVersion"`
	Disclosed         map[string]string `json:"disclosed"`
	Status            string            `json:"status"`
	DecisionID        string            `json:"decisionId"`
}

// DelegationEvidence records one delegation hop in a workbench decision proof.
type DelegationEvidence struct {
	GrantID        string `json:"grantId"`
	ParentID       string `json:"parentId,omitempty"`
	RootID         string `json:"rootId"`
	Mode           string `json:"mode"`
	IssuerDID      string `json:"issuerDid"`
	GranteeDID     string `json:"granteeDid"`
	Status         string `json:"status"`
	Revision       uint64 `json:"revision"`
	MaxAmountMinor int64  `json:"maxAmountMinor,omitempty"`
	RemainingDepth int64  `json:"remainingDepth"`
	NBF            int64  `json:"nbf"`
	EXP            int64  `json:"exp"`
	DecisionID     string `json:"decisionId,omitempty"`
}

// DecisionSummary projects shareable decision metadata for workbench views.
type DecisionSummary struct {
	DecisionID     string  `json:"decisionId,omitempty"`
	RequestID      string  `json:"requestId,omitempty"`
	ProbeTxID      string  `json:"probeTxId,omitempty"`
	Action         string  `json:"action"`
	Outcome        string  `json:"outcome"`
	Code           string  `json:"code"`
	QuoteID        *string `json:"quoteId,omitempty"`
	OrderID        *string `json:"orderId,omitempty"`
	FailedObjectID *string `json:"failedObjectId,omitempty"`
	BlockNumber    int64   `json:"blockNumber"`
	BlockHash      string  `json:"blockHash"`
	PolicyDigest   string  `json:"policyDigest"`
	ContextVersion int64   `json:"contextVersion"`
	ProbeDeadline  int64   `json:"probeDeadline"`
	DecisionAt     int64   `json:"decisionAt"`
}

// DecisionProof aggregates identity, disclosure, and delegation evidence for a decision.
type DecisionProof struct {
	Identity    []IdentityEvidence   `json:"identity"`
	Disclosures []DisclosureEvidence `json:"disclosures"`
	Delegations []DelegationEvidence `json:"delegations"`
}

// TaskEvidence aggregates shareable task-scoped decision, quote, and order evidence.
type TaskEvidence struct {
	DecisionProof
	Decisions []DecisionSummary       `json:"decisions"`
	Quotes    []protocol.QuotePayload `json:"quotes"`
	Orders    []protocol.OrderPayload `json:"orders"`
}
