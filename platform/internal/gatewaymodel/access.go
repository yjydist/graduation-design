package gatewaymodel

import (
	"encoding/json"
	"errors"

	"grad/protocol"
)

// ErrNotFound identifies absent records at the repository boundary.
var ErrNotFound = errors.New("gateway record not found")

// Challenge holds verifier-side challenge data used for cryptographic binding.
type Challenge struct {
	protocol.ChallengeContext
	Actor       string
	TaskID      string
	RequestHash string
	ConsumedAt  *int64
	DecisionID  *string
}

// ActionKey identifies the idempotency record for one business action.
type ActionKey struct {
	Actor          string
	TaskID         string
	Action         string
	IdempotencyKey string
}

// BusinessKey holds the immutable digest and any completed decision binding.
type BusinessKey struct {
	RequestHash string
	Status      string
	ResourceID  *string
	DecisionID  *string
}

// DecisionEvidence retains the signed package and resolved documents for replay.
type DecisionEvidence struct {
	PackageJSON   json.RawMessage
	DIDDocuments  json.RawMessage
	CheckedMonoNs *int64
}
