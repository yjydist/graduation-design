package registrymodel

import (
	"encoding/json"

	preg "grad/protocol/registry"
)

// OperationView is the original transaction status returned by management admission and queries.
type OperationView struct {
	OperationID      string  `json:"operationId" db:"operation_id"`
	OperationKey     string  `json:"operationKey" db:"operation_key"`
	Method           string  `json:"method" db:"method"`
	TxID             string  `json:"txId" db:"tx_id"`
	Stage            string  `json:"stage" db:"stage"`
	Status           string  `json:"status" db:"status"`
	FailureCode      *string `json:"failureCode" db:"failure_code"`
	ValidationCode   *string `json:"validationCode" db:"validation_code"`
	BlockNumber      int64   `json:"blockNumber" db:"block_no"`
	BlockHash        string  `json:"blockHash,omitempty" db:"block_hash"`
	TransactionIndex *int    `json:"transactionIndex" db:"transaction_index"`
	ObservedPeer     *string `json:"observedPeer" db:"observed_peer"`
	Delivered        bool    `json:"delivered" db:"delivered"`
}

// OperationScope identifies an admission idempotency key.
type OperationScope struct {
	DeploymentID string
	Caller       preg.Management
	Method       string
	Key          string
}

type AcceptedOperation struct {
	OperationView
	PayloadHash string `db:"payload_hash"`
}

type OperationRequest struct {
	OperationScope
	ID          string
	PayloadHash string
	Input       json.RawMessage
}

type PendingOperation struct {
	ID                string          `db:"operation_id"`
	Key               string          `db:"operation_key"`
	CallerMSPID       string          `db:"caller_msp_id"`
	CallerFingerprint string          `db:"caller_fingerprint"`
	Method            string          `db:"method"`
	Input             json.RawMessage `db:"request_json"`
}

type RecoveryChallenge struct {
	JSON     []byte `db:"challenge_json"`
	Digest   string `db:"challenge_sha256"`
	Consumed bool   `db:"consumed"`
	IssuedAt int64  `db:"issued_at"`
	Expires  int64  `db:"expires_at"`
	Now      int64  `db:"now_epoch"`
}

type RegistrationChallenge struct {
	DeploymentID      string
	ChallengeSHA256   string
	MSPID             string
	CertificateSHA256 string
	DomainID          string
	SubjectID         string
	AppKeyID          string
	Nonce             string
	IssuedAt          int64
	ExpiresAt         int64
	Consumed          bool
	OperationID       string
	PayloadHash       string
}

// GrantIssuance binds an immutable signed grant to its original operation key.
type GrantIssuance struct {
	ID            string
	Issuer        string
	Key           string
	RequestDigest string
	JWS           string
}
