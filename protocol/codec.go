package protocol

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"slices"

	"grad/protocol/registry"
)

const (
	// MaxJSONBytes limits strict protocol JSON payloads to 256 KiB.
	MaxJSONBytes = registry.MaxJSONBytes
	// MaxJSONDepth limits JSON container nesting depth.
	MaxJSONDepth = registry.MaxJSONDepth

	// MaxSafeInt is 2^53 - 1 (IEEE-754 max safe integer).
	MaxSafeInt = registry.MaxSafeInt
	// MinSafeInt is -(2^53 - 1).
	MinSafeInt = registry.MinSafeInt
)

// DigestBytes computes the 64-character lowercase hex SHA-256 digest of data.
func DigestBytes(data []byte) string {
	return registry.Digest(data)
}

// CompareUTF16 compares two strings lexicographically by UTF-16 code units (RFC 8785).
func CompareUTF16(a, b string) int {
	return registry.CompareUTF16(a, b)
}

// IsHexDigest reports whether s is 64 lowercase hex digits (optionally allowing all zeros).
func IsHexDigest(s string, allowZero bool) bool {
	return registry.IsHexDigest(s, allowZero)
}

// ValidateStringSet checks non-emptiness, max cardinality, valid UTF-8, non-empty items,
// absence of '*' wildcards, uniqueness, and strict ascending UTF-16 code-unit order.
func ValidateStringSet(values []string, maxLen int) error {
	return registry.ValidateStringSet(values, maxLen, true)
}

// CanonicalStringSet validates values as a non-empty, wildcard-free, duplicate-free set
// within maxLen and returns a copy sorted in ascending UTF-16 code-unit order.
func CanonicalStringSet(values []string, maxLen int) ([]string, error) {
	if err := registry.ValidateStringSet(values, maxLen, false); err != nil {
		return nil, err
	}
	out := slices.Clone(values)
	slices.SortFunc(out, registry.CompareUTF16)
	return out, nil
}

// CanonicalizeJSON strictly validates raw JSON according to the protocol rules and emits RFC 8785 JCS bytes.
func CanonicalizeJSON(raw []byte) ([]byte, error) {
	if err := registry.ValidateStrictJSON(raw); err != nil {
		return nil, err
	}
	val := jsontext.Value(bytes.Clone(raw))
	if err := val.Canonicalize(); err != nil {
		return nil, registry.WrapError(ErrCodeInvalidSchema, "canonicalize JSON (RFC 8785)", err)
	}
	return []byte(val), nil
}

// DigestJCS strictly validates and canonicalizes raw JSON via RFC 8785 JCS and returns SHA-256 lowercase hex.
func DigestJCS(raw []byte) (string, error) {
	canon, err := CanonicalizeJSON(raw)
	if err != nil {
		return "", err
	}
	return registry.Digest(canon), nil
}

// MarshalJCS marshals v without HTML escaping and canonicalizes the result via RFC 8785 JCS.
func MarshalJCS(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, registry.WrapError(ErrCodeInvalidSchema, "marshal value for JCS", err)
	}
	raw := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	return CanonicalizeJSON(raw)
}

// DigestValueJCS marshals v via MarshalJCS and returns its SHA-256 lowercase hex digest.
func DigestValueJCS(v any) (string, error) {
	canon, err := MarshalJCS(v)
	if err != nil {
		return "", err
	}
	return registry.Digest(canon), nil
}

// DecodeStrictJSON validates raw JSON according to the protocol rules and decodes it strictly into dst.
// It delegates to registry.DecodeStrictJSON as the single zero-third-party implementation.
func DecodeStrictJSON(raw []byte, dst any) error {
	return registry.DecodeStrictJSON(raw, dst)
}
