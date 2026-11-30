package ledger

import (
	"encoding/json"

	"grad/protocol/registry"
)

// Point identifies a committed block by height and header digest.
type Point struct {
	Number uint64 `json:"blockNumber"`
	Hash   string `json:"blockHash"`
}

// CommitEvidence records the original transaction's block, index, and validation code.
type CommitEvidence struct {
	ObservedPeer string `json:"observedPeer"`
	Point
	Index int    `json:"transactionIndex"`
	Code  string `json:"validationCode"`
}

// OperationReceipt describes an idempotent ledger submission without its signed transport envelopes.
type OperationReceipt struct {
	Key         string
	TxID        string
	Stage       string
	Status      string
	FailureCode *string
	Commit      *CommitEvidence
}

// Confirmed reports whether the original transaction was observed with a valid commit.
func (op *OperationReceipt) Confirmed() bool {
	return op != nil && op.Status == "CONFIRMED" && op.Commit != nil && op.Commit.Code == "VALID"
}

// RegistryReadback contains the canonical records and root at one consistent block checkpoint.
type RegistryReadback struct {
	Number  uint64
	Hash    string
	Root    registry.RootRecord
	Records map[string]json.RawMessage
}
