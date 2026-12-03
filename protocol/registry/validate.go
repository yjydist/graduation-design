package registry

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// Digest computes the 64-character lowercase SHA-256 hex digest of data.
func Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// IsHexDigest reports whether s is 64 lowercase hex characters (optionally allowing all zeros).
func IsHexDigest(s string, allowZero bool) bool {
	if len(s) != 64 {
		return false
	}
	nonZero := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '1' && c <= '9', c >= 'a' && c <= 'f':
			nonZero = true
		case c == '0':
		default:
			return false
		}
	}
	return allowZero || nonZero
}

// IsDigest reports whether s is a non-zero 64-character lowercase hex SHA-256 digest.
func IsDigest(s string) bool {
	return IsHexDigest(s, false)
}

// IsOrdinaryEntityKind reports whether kind is one of USER, AGENT, or SERVICE.
func IsOrdinaryEntityKind(kind string) bool {
	return kind == EntityUser || kind == EntityAgent || kind == EntityService
}

// IsAuthorityEntityKind reports whether kind is DOMAIN or ISSUER.
func IsAuthorityEntityKind(kind string) bool {
	return kind == EntityDomain || kind == EntityIssuer
}

// IsPublicReadKey reports whether key belongs to a public ledger state namespace.
// Mode keys contain a validated mode identifier. Other object kinds use a digest.
func IsPublicReadKey(key string) bool {
	if key == BootstrapKey {
		return true
	}
	kind, digest, ok := strings.Cut(key, "/")
	if kind == KeyKindMode {
		return ValidModeID(digest)
	}
	if !ok || !IsDigest(digest) {
		return false
	}
	switch kind {
	case KeyKindDomain, KeyKindCertification, KeyKindIdentity,
		KeyKindCredential, KeyKindTask, KeyKindGrant,
		KeyKindLink, KeyKindProbe:
		return true
	default:
		return false
	}
}

// ParseAppPublicKey decodes and validates a 130-character lowercase hex SEC 1 uncompressed P-256 point.
func ParseAppPublicKey(publicHex string) (*ecdsa.PublicKey, error) {
	if len(publicHex) != 130 {
		return nil, NewError(ErrCodeInvalidSchema, "appPublicKey must be 130 lowercase hex characters")
	}
	for i := 0; i < len(publicHex); i++ {
		c := publicHex[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return nil, NewError(ErrCodeInvalidSchema, "appPublicKey must be lowercase hex")
		}
	}
	point, err := hex.DecodeString(publicHex)
	if err != nil {
		return nil, WrapError(ErrCodeInvalidSchema, "decode appPublicKey hex", err)
	}
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), point)
	if err != nil {
		return nil, WrapError(ErrCodeInvalidSchema, "parse uncompressed P-256 public key", err)
	}
	return pub, nil
}

// ValidAppPublicKey reports whether publicHex is a valid 130-char lowercase hex SEC 1 uncompressed P-256 public key.
func ValidAppPublicKey(publicHex string) bool {
	_, err := ParseAppPublicKey(publicHex)
	return err == nil
}

// ValidNextAppKey checks that an identity advances to a distinct application key.
func (i Identity) ValidNextAppKey(keyID, publicHex string) bool {
	return keyID != i.KeyID && publicHex != i.PublicKey && ValidAppKey(i.ID, keyID, publicHex, i.KeyVersion+1)
}

// ValidAppKey validates a did:web subject identifier, fragment key ID, uncompressed P-256 hex key, and positive version.
func ValidAppKey(id, keyID, publicHex string, version uint64) bool {
	return validDIDWebID(id) &&
		strings.HasPrefix(keyID, id+"#") &&
		len(keyID) > len(id)+1 &&
		version > 0 &&
		ValidAppPublicKey(publicHex)
}

// CompareUTF16 compares two strings lexicographically by UTF-16 code units (RFC 8785 JCS ordering).
func CompareUTF16(a, b string) int {
	ua := utf16.Encode([]rune(a))
	ub := utf16.Encode([]rune(b))
	n := len(ua)
	if len(ub) < n {
		n = len(ub)
	}
	for i := 0; i < n; i++ {
		if ua[i] < ub[i] {
			return -1
		}
		if ua[i] > ub[i] {
			return 1
		}
	}
	if len(ua) < len(ub) {
		return -1
	}
	if len(ua) > len(ub) {
		return 1
	}
	return 0
}

// ValidateStringSet checks non-emptiness, optional maxLen cardinality, valid UTF-8, non-empty
// wildcard-free elements, uniqueness, and optional strict ascending UTF-16 code-unit order.
func ValidateStringSet(values []string, maxLen int, requireSorted bool) error {
	if len(values) == 0 {
		return NewError(ErrCodeInvalidSchema, "string set must not be empty")
	}
	if maxLen > 0 && len(values) > maxLen {
		return NewError(ErrCodeInvalidSchema, fmt.Sprintf("string set size %d exceeds maximum %d", len(values), maxLen))
	}
	seen := make(map[string]struct{}, len(values))
	for i, v := range values {
		if v == "" || !utf8.ValidString(v) {
			return NewError(ErrCodeInvalidSchema, fmt.Sprintf("string set contains empty or invalid UTF-8 item at index %d", i))
		}
		if strings.ContainsRune(v, '*') {
			return NewError(ErrCodeInvalidSchema, fmt.Sprintf("string set contains forbidden wildcard %q", v))
		}
		if _, dup := seen[v]; dup {
			return NewError(ErrCodeInvalidSchema, fmt.Sprintf("string set contains duplicate value %q", v))
		}
		seen[v] = struct{}{}
		if requireSorted && i > 0 && CompareUTF16(values[i-1], v) >= 0 {
			return NewError(ErrCodeInvalidSchema, fmt.Sprintf("string set is not sorted ascending at index %d (%q >= %q)", i, values[i-1], v))
		}
	}
	return nil
}

// ValidStringSet reports whether s is a non-empty, wildcard-free set of at most MaxIssuerTypesOrClaims
// valid UTF-8 strings strictly sorted in ascending UTF-16 code unit order.
func ValidStringSet(s []string) bool {
	return ValidateStringSet(s, MaxIssuerTypesOrClaims, true) == nil
}

// Valid reports whether m has a non-empty MSPID and valid non-zero SHA-256 DER certificate digest.
func (m Management) Valid() bool {
	return m.MSPID != "" && IsDigest(m.CertificateSHA256)
}

var channelIdentifier = regexp.MustCompile(`^[a-z][a-z0-9.-]{0,248}$`)

// Valid reports whether d identifies a named channel, registry and the unique deployment material.
func (d DeploymentFields) Valid() bool {
	return (d.Purpose == "" || d.Purpose == DeploymentPurpose) &&
		channelIdentifier.MatchString(d.ChannelID) &&
		d.RegistryName == Registry &&
		IsDigest(d.GenesisHash) &&
		IsDigest(d.InstanceID)
}

// Valid checks the complete approved initialization manifest before any state
// writes. Each task-creator enrollment and mode identifier is unique.
func (b Bootstrap) Valid() bool {
	root := b.Root
	if !b.DeploymentFields.Valid() || !b.Initializer.Valid() || !root.Management.Valid() ||
		root.Management == b.Initializer || !IsDigest(root.DocumentDigest) ||
		!ValidAppKey(root.DID, root.KeyID, root.PublicKey, root.KeyVersion) ||
		!IsDigest(b.ResourceID) || !validDIDWebID(b.ResourceOwner) || b.ResourceOwner == root.DID ||
		!b.ResourceManagement.Valid() || b.ResourceManagement == root.Management || b.ResourceManagement == b.Initializer ||
		len(b.TaskCreators) == 0 || len(b.AuthModeRules) == 0 {
		return false
	}
	subjects := map[string]bool{root.DID: true, b.ResourceOwner: true}
	bindings := map[Management]bool{root.Management: true, b.Initializer: true, b.ResourceManagement: true}
	for _, creator := range b.TaskCreators {
		if creator.Domain == "" || !validDIDWebID(creator.Subject) || !creator.Management.Valid() ||
			subjects[creator.Subject] || bindings[creator.Management] {
			return false
		}
		subjects[creator.Subject] = true
		bindings[creator.Management] = true
	}
	modes := make(map[string]bool, len(b.AuthModeRules))
	for _, rule := range b.AuthModeRules {
		if !rule.Valid() || modes[rule.ModeID] {
			return false
		}
		modes[rule.ModeID] = true
	}
	return true
}

func validDIDWebID(id string) bool {
	_, err := DIDWebURL(id)
	return err == nil
}

// DIDWebURL validates the shared did:web syntax and returns its HTTPS document
// URL without making network calls. Encoded delimiters cannot alter routing.
func DIDWebURL(id string) (*url.URL, error) {
	invalid := func() (*url.URL, error) {
		return nil, Reject(ErrCodeInvalidSchema)
	}
	rest, ok := strings.CutPrefix(id, "did:web:")
	if !ok || strings.ContainsAny(rest, "/\\?#") || strings.ContainsFunc(rest, unicode.IsSpace) {
		return invalid()
	}
	hostSegment, path, _ := strings.Cut(rest, ":")
	host, err := url.PathUnescape(hostSegment)
	if err != nil {
		return invalid()
	}
	u, err := url.Parse("https://" + host)
	if err != nil || u.Host != host || u.User != nil || !didHostname.MatchString(u.Hostname()) ||
		hostSegment != strings.ReplaceAll(host, ":", "%3A") {
		return invalid()
	}
	if strings.Contains(host, ":") {
		port, err := strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || port == 0 || strconv.FormatUint(port, 10) != u.Port() {
			return invalid()
		}
	}
	if rest == hostSegment {
		u.Path = "/.well-known/did.json"
		return u, nil
	}
	var resolved strings.Builder
	for segment := range strings.SplitSeq(path, ":") {
		decoded, err := url.PathUnescape(segment)
		if err != nil || !didPathSegment.MatchString(decoded) || decoded == "." || decoded == ".." || decoded != segment {
			return invalid()
		}
		resolved.WriteByte('/')
		resolved.WriteString(decoded)
	}
	u.Path = resolved.String() + "/did.json"
	return u, nil
}

var didHostname = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$`)
var didPathSegment = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// Valid reports whether b carries a valid non-zero deploymentId digest.
func (b Bound) Valid() bool {
	return IsDigest(b.DeploymentID)
}

// Valid reports whether i is a non-empty left-closed right-open Unix second interval within [1, MaxUnixTimestamp].
func (i Interval) Valid() bool {
	return i.NBF > 0 && i.NBF < i.EXP && i.EXP <= MaxUnixTimestamp
}

// Within reports whether interval i is wholly contained within parent.
func (i Interval) Within(parent Interval) bool {
	return i.NBF >= parent.NBF && i.EXP <= parent.EXP
}

// Current reports whether time t satisfies [nbf, exp) with safety margin on both ends.
func (i Interval) Current(t time.Time, margin time.Duration) bool {
	return i.Valid() && !t.Add(-margin).Before(time.Unix(i.NBF, 0)) && t.Add(margin).Before(time.Unix(i.EXP, 0))
}

// Valid reports whether s has a valid did:web issuer ID, positive key version, and valid credential/claim sets.
func (s IssuerScope) Valid() bool {
	return validDIDWebID(s.ID) &&
		s.AppKeyVersion > 0 &&
		ValidStringSet(s.CredentialTypes) &&
		ValidStringSet(s.ClaimNames)
}
