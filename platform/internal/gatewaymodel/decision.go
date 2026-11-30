package gatewaymodel

import (
	"encoding/json"
	"time"
)

// DecisionRecord models rows in the decisions audit ledger.
type DecisionRecord struct {
	*FabricCheckpoint
	*CentralCheckpoint
	StateSource           string   `json:"stateSource"`
	StateRechecks         int      `json:"stateRechecks"`
	DeploymentID          string   `json:"deploymentId"`
	DecisionID            string   `json:"decisionId"`
	RequestID             string   `json:"requestId"`
	ChallengeID           string   `json:"challengeId"`
	Actor                 string   `json:"actor"`
	TaskID                string   `json:"taskId"`
	Action                string   `json:"action"`
	IdempotencyKey        string   `json:"idempotencyKey"`
	Outcome               string   `json:"outcome"`
	Code                  string   `json:"code"`
	Reason                string   `json:"reason,omitempty"`
	QuoteID               *string  `json:"quoteId,omitempty"`
	OrderID               *string  `json:"orderId,omitempty"`
	ProbeCheckedMonoNs    *int64   `json:"probeCheckedMonoNs"`
	DecisionAt            int64    `json:"decisionAt"`
	DecisionAtNs          *int64   `json:"decisionAtNs,omitempty"`
	RootDID               string   `json:"rootDid"`
	RootKeyVersion        int64    `json:"rootKeyVersion"`
	DomainID              string   `json:"domainId,omitempty"`
	CertificationID       string   `json:"certificationId,omitempty"`
	CertificationDigest   string   `json:"certificationDigest,omitempty"`
	DomainRevision        int64    `json:"domainRevision"`
	IdentityIssuer        string   `json:"identityIssuer,omitempty"`
	PolicyDigest          string   `json:"policyDigest"`
	ContextVersion        int64    `json:"contextVersion"`
	ContextRiskLevel      string   `json:"contextRiskLevel"`
	ContextObservedAt     int64    `json:"contextObservedAt"`
	ContextAccessDeadline int64    `json:"contextAccessDeadline"`
	EffectiveDeadline     int64    `json:"effectiveDeadline"`
	GrantPath             []string `json:"grantPath"`
	FailedObjectID        *string  `json:"failedObjectId,omitempty"`
}

type CentralCheckpoint struct {
	Revision    *int64     `json:"revision"`
	StateReadAt *time.Time `json:"stateReadAt"`
}

type FabricCheckpoint struct {
	BlockNumber         int64  `json:"blockNumber"`
	BlockHash           string `json:"blockHash"`
	RevocationEpoch     int64  `json:"revocationEpoch"`
	ProbeTxID           string `json:"probeTxId"`
	ProbeBlock          int64  `json:"probeBlock"`
	ProbeSentAt         int64  `json:"probeSentAt"`
	ProbeDeadline       int64  `json:"probeDeadline"`
	ProbeSentAtNs       *int64 `json:"probeSentAtNs,omitempty"`
	ProbeDeadlineNs     *int64 `json:"probeDeadlineNs,omitempty"`
	ProbeSentMonoNs     int64  `json:"probeSentMonoNs"`
	ProbeDeadlineMonoNs int64  `json:"probeDeadlineMonoNs"`
}

// MarshalJSON presents absent Fabric coordinates as null for centralized decisions.
func (d DecisionRecord) MarshalJSON() ([]byte, error) {
	type fields DecisionRecord
	if d.CentralCheckpoint == nil {
		d.CentralCheckpoint = &CentralCheckpoint{}
	}
	if d.StateSource != "centralized" {
		if d.FabricCheckpoint == nil {
			d.FabricCheckpoint = &FabricCheckpoint{}
		}
		return json.Marshal(fields(d))
	}
	return json.Marshal(struct {
		fields
		BlockNumber         *int64  `json:"blockNumber"`
		BlockHash           *string `json:"blockHash"`
		RevocationEpoch     *int64  `json:"revocationEpoch"`
		ProbeTxID           *string `json:"probeTxId"`
		ProbeBlock          *int64  `json:"probeBlock"`
		ProbeSentAt         *int64  `json:"probeSentAt"`
		ProbeDeadline       *int64  `json:"probeDeadline"`
		ProbeSentAtNs       *int64  `json:"probeSentAtNs"`
		ProbeDeadlineNs     *int64  `json:"probeDeadlineNs"`
		ProbeSentMonoNs     *int64  `json:"probeSentMonoNs"`
		ProbeDeadlineMonoNs *int64  `json:"probeDeadlineMonoNs"`
	}{fields: fields(d)})
}

// UnmarshalJSON restores the checkpoint corresponding to the recorded source.
func (d *DecisionRecord) UnmarshalJSON(raw []byte) error {
	type fields DecisionRecord
	var input fields
	if err := json.Unmarshal(raw, &input); err != nil {
		return err
	}
	if input.StateSource == "centralized" {
		input.FabricCheckpoint = nil
	} else {
		input.CentralCheckpoint = nil
	}
	*d = DecisionRecord(input)
	return nil
}
