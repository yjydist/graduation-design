package protocol

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"strings"
)

const (
	InvalidSchema        = "INVALID_SCHEMA"
	Unauthorized         = "UNAUTHORIZED"
	StateConflict        = "STATE_CONFLICT"
	StateUnavailable     = "STATE_UNAVAILABLE"
	DomainInactive       = "DOMAIN_INACTIVE"
	KeyVersionStale      = "KEY_VERSION_STALE"
	AncestorInactive     = "ANCESTOR_INACTIVE"
	PathInvalid          = "PATH_INVALID"
	DelegationExpansion  = "DELEGATION_EXPANSION"
	GrantExpired         = "GRANT_EXPIRED"
	DIDDocumentMismatch  = "DID_DOCUMENT_MISMATCH"
	DIDKeyPurposeInvalid = "DID_KEY_PURPOSE_INVALID"
	IssuerScopeInvalid   = "ISSUER_SCOPE_INVALID"
	ChallengeReplay      = "CHALLENGE_REPLAY"
	PolicyDenied         = "POLICY_DENIED"
	TaskCancelled        = "TASK_CANCELLED"
	IdempotencyConflict  = "IDEMPOTENCY_CONFLICT"
	DeliveryPending      = "DELIVERY_PENDING"

	MaxJSONBytes = 256 * 1024
	NonceBytes   = 32
)

// Error carries a stable rejection code and an optional public object identifier.
type Error struct {
	Code   string `json:"code"`
	Object string `json:"failedObject,omitempty"`
	Reason string `json:"reason,omitempty"`
}

func (e *Error) Error() string {
	if e.Object != "" {
		return e.Code + ": " + e.Object
	}
	return e.Code
}

func Reject(code, object string) error { return &Error{Code: code, Object: object} }

// IsRejectionCode recognizes rejection codes shared across protocol transports.
func IsRejectionCode(code string) bool {
	switch code {
	case InvalidSchema, Unauthorized, StateConflict, StateUnavailable, DomainInactive, KeyVersionStale, AncestorInactive, PathInvalid, DelegationExpansion, GrantExpired, DIDDocumentMismatch, DIDKeyPurposeInvalid, IssuerScopeInvalid, ChallengeReplay, PolicyDenied, TaskCancelled, IdempotencyConflict, DeliveryPending:
		return true
	}
	return false
}

// Deny records a business reason under the shared policy rejection code.
func Deny(reason, object string) error {
	return &Error{Code: PolicyDenied, Object: object, Reason: reason}
}

// CodeOf maps failed operations to their protocol code.
func CodeOf(err error) string {
	if err == nil {
		return "ALLOW"
	}
	var rejection *Error
	if errors.As(err, &rejection) {
		return rejection.Code
	}
	return StateUnavailable
}

func DigestBytes(raw []byte) string {
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

func ValidDigest(value string) bool {
	raw, err := hex.DecodeString(value)
	return err == nil && len(raw) == sha256.Size && hex.EncodeToString(raw) == value
}

// CanonicalJSON emits compact, consistently ordered JSON and preserves exact integer values.
func CanonicalJSON(raw []byte) ([]byte, error) {
	if len(raw) == 0 || len(raw) > MaxJSONBytes {
		return nil, Reject(InvalidSchema, "")
	}
	value := jsontext.Value(bytes.Clone(raw))
	if err := value.Format(jsontext.ReorderRawObjects(true)); err != nil {
		return nil, Reject(InvalidSchema, "")
	}
	return []byte(value), nil
}

// MarshalCanonical encodes protocol values for digests and compact JWS payloads.
func MarshalCanonical(value any) ([]byte, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, Reject(InvalidSchema, "")
	}
	return CanonicalJSON(raw)
}

func Digest(value any) (string, error) {
	raw, err := MarshalCanonical(value)
	if err != nil {
		return "", err
	}
	return DigestBytes(raw), nil
}

// Decode bounds the input and uses the standard JSON decoder's exact field names,
// duplicate name checks, and UTF-8 validation.
func Decode(raw []byte, target any) error {
	if len(raw) == 0 || len(raw) > MaxJSONBytes {
		return Reject(InvalidSchema, "")
	}
	if err := jsonv2.Unmarshal(raw, target, jsonv2.RejectUnknownMembers(true)); err != nil {
		return Reject(InvalidSchema, "")
	}
	return nil
}

var base64URL = base64.RawURLEncoding.Strict()

func decodeBase64URL(encoded string, size int) ([]byte, error) {
	if encoded == "" || strings.ContainsAny(encoded, "\r\n") {
		return nil, Reject(InvalidSchema, "")
	}
	raw, err := base64URL.DecodeString(encoded)
	if err != nil || (size > 0 && len(raw) != size) {
		return nil, Reject(InvalidSchema, "")
	}
	return raw, nil
}

func GenerateNonce() string {
	return base64URL.EncodeToString(randomBytes(NonceBytes))
}

func ValidateNonce(nonce string) error {
	_, err := decodeBase64URL(nonce, NonceBytes)
	return err
}

func randomBytes(n int) []byte {
	raw := make([]byte, n)
	rand.Read(raw)
	return raw
}

// AccountCommitment binds an account to its domain with a domain-local salt of at least 128 bits.
func AccountCommitment(domain, account string, salt []byte) (string, error) {
	if domain == "" || account == "" || len(salt) < 16 {
		return "", Reject(InvalidSchema, "")
	}
	return Digest(map[string]string{
		"purpose":        "account-commitment",
		"domainId":       domain,
		"localAccountId": account,
		"salt":           base64URL.EncodeToString(salt),
	})
}

func GenerateKey() (*ecdsa.PrivateKey, error) {
	return ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
}

// EncodePublicKey uses lowercase hex of the uncompressed SEC 1 point.
func EncodePublicKey(key *ecdsa.PublicKey) (string, error) {
	if key == nil || key.Curve != elliptic.P256() {
		return "", Reject(InvalidSchema, "")
	}
	raw, err := key.Bytes()
	if err != nil {
		return "", Reject(InvalidSchema, "")
	}
	return hex.EncodeToString(raw), nil
}

func ParsePublicKey(encoded string) (*ecdsa.PublicKey, error) {
	raw, err := hex.DecodeString(encoded)
	if err != nil || hex.EncodeToString(raw) != encoded {
		return nil, Reject(InvalidSchema, "")
	}
	key, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), raw)
	if err != nil {
		return nil, Reject(InvalidSchema, "")
	}
	return key, nil
}

// EncodePrivateKey uses the fixed-width P-256 scalar for local wallet storage.
func EncodePrivateKey(key *ecdsa.PrivateKey) ([]byte, error) {
	if key == nil || key.Curve != elliptic.P256() {
		return nil, Reject(InvalidSchema, "")
	}
	raw, err := key.Bytes()
	if err != nil {
		return nil, Reject(InvalidSchema, "")
	}
	return raw, nil
}

func ParsePrivateKey(raw []byte) (*ecdsa.PrivateKey, error) {
	key, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), raw)
	if err != nil {
		return nil, Reject(InvalidSchema, "")
	}
	return key, nil
}
