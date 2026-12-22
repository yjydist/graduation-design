package framework

import (
	"context"
	"encoding/json"
	"time"

	"grad/internal/protocol"
)

type Decision struct {
	ID                  string              `json:"decisionId"`
	Actor               string              `json:"actor"`
	TaskID              string              `json:"taskId"`
	Action              string              `json:"action"`
	GrantID             string              `json:"grantId,omitempty"`
	RequestHash         string              `json:"requestHash,omitempty"`
	ChainHash           string              `json:"chainHash,omitempty"`
	VerifiedDisclosures []string            `json:"verifiedDisclosures"`
	Risk                string              `json:"risk,omitempty"`
	Business            protocol.Attributes `json:"business,omitempty"`
	Allow               bool                `json:"allow"`
	Code                string              `json:"code"`
	Reason              string              `json:"reason,omitempty"`
	FailedObject        string              `json:"failedObject,omitempty"`
	BlockNumber         uint64              `json:"blockNumber,omitempty"`
	StateRead           *bool               `json:"stateRead,omitempty"` // Absent on audit records predating this observation.
	CacheHit            bool                `json:"cacheHit"`
	StateMillis         float64             `json:"stateMillis"`
	CryptoMillis        float64             `json:"cryptoMillis"`
	TransactionMillis   float64             `json:"transactionMillis"` // Elapsed before the audit write.
	CreatedAt           int64               `json:"createdAt"`
}

// BoundAuditFields omits oversized identifiers and reasons from public audit records.
func (d *Decision) BoundAuditFields() {
	// Failed objects can include a registry key prefix in addition to the record ID.
	const maxFieldBytes = protocol.MaxRecordIDBytes + len("certification/")
	for _, field := range []*string{&d.ID, &d.Actor, &d.TaskID, &d.Action, &d.GrantID, &d.RequestHash, &d.ChainHash, &d.Risk, &d.Code, &d.Reason, &d.FailedObject} {
		if len(*field) > maxFieldBytes {
			*field = ""
		}
	}
}

// WalletStore persists a domain's private wallet materials.
type WalletStore interface {
	AccountCommitment(context.Context, string, string) (string, error)
	PutMaterial(context.Context, string, json.RawMessage) error
	Material(context.Context, string) (json.RawMessage, error)
	GrantKeys(ctx context.Context, task string) ([]string, error)
}

// Store commits a verified access and its decision under one write lock.
// CommitAccess supplies the transaction's current risk to the authorized write.
// A protocol refusal consumes the challenge and records the denial. Other errors roll back.
type Store interface {
	PutChallenge(context.Context, protocol.Challenge) error
	Challenge(context.Context, string) (protocol.Challenge, error)
	CommitAccess(ctx context.Context, challenge protocol.Challenge, expires int64, decision Decision, clock func() time.Time, idempotencyKey string, execute AuthorizedWrite) (Outcome, error)
	RecordDecision(context.Context, Decision) error
}

// Outcome carries the audited decision and the receipt from the committed transaction.
type Outcome struct {
	Decision `json:"decision"`
	Receipt  json.RawMessage `json:"receipt,omitempty"`
	// CommittedTransactionMillis includes the audit write and transaction commit.
	CommittedTransactionMillis float64 `json:"-"`
}

// HasDecision distinguishes audited refusals from failures to commit an audit.
func (d Decision) HasDecision() bool { return d.ID != "" }

// AuthorizedWrite receives the business handler bound to the current transaction.
type AuthorizedWrite func(BusinessHandler, *Decision) (json.RawMessage, error)

// BusinessHandler reads trusted facts and prepares a write valid only inside its transaction.
type BusinessHandler func(context.Context, protocol.AccessRequest, Decision) (Operation, error)

type Operation struct {
	Facts protocol.Attributes
	// Apply returns an optional JSON value. A refusal discards all writes and the receipt.
	Apply func() (json.RawMessage, error)
}

// PolicyEvaluator applies configured policy to the gateway's verified input.
type PolicyEvaluator interface {
	Authorize(context.Context, map[string]any) error
}
