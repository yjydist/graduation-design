package protocol

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"grad/protocol/registry"
)

// DIDResolver abstracts DID document and pre-seeded trust-root key resolution so pure protocol
// verification depends only on this interface and never on HTTP, TLS, or CA implementations.
type DIDResolver interface {
	// ResolvePreseededKey verifies keyID against an offline pre-seeded trust root DID document.
	ResolvePreseededKey(did, keyID string, keyVersion uint64, purpose, expectedPubHex string) (*DIDDocument, *ecdsa.PublicKey, error)
	// ResolveDID fetches and validates the DID document for did against anchored registry expectations.
	ResolveDID(ctx context.Context, did string, exp DIDResolutionExpectation) (*DIDDocument, *ecdsa.PublicKey, string, error)
}

// ParseDIDWebURL maps a did:web identifier to its HTTPS resolution URL per the W3C did:web spec.
func ParseDIDWebURL(did string) (*url.URL, error) {
	if !strings.HasPrefix(did, "did:web:") {
		return nil, registry.NewError(ErrCodeInvalidSchema, fmt.Sprintf("DID %q does not use did:web method", did))
	}
	rest := strings.TrimPrefix(did, "did:web:")
	if rest == "" || strings.ContainsAny(rest, "?#/") {
		return nil, registry.NewError(ErrCodeInvalidSchema, fmt.Sprintf("malformed did:web identifier %q", did))
	}
	parts := strings.Split(rest, ":")
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return nil, registry.NewError(ErrCodeInvalidSchema, fmt.Sprintf("illegal path segment in did:web %q", did))
		}
	}
	host, err := url.PathUnescape(parts[0])
	if err != nil || host == "" || strings.ContainsAny(host, "/\\?#") {
		return nil, registry.NewError(ErrCodeInvalidSchema, fmt.Sprintf("invalid host segment in did:web %q", did))
	}
	var path string
	if len(parts) == 1 {
		path = "/.well-known/did.json"
	} else {
		path = "/" + strings.Join(parts[1:], "/") + "/did.json"
	}
	rawURL := "https://" + host + path
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Host != host {
		return nil, registry.NewError(ErrCodeInvalidSchema, fmt.Sprintf("invalid resolved did:web URL for %q", did))
	}
	return u, nil
}

// RootPreseed pins the local offline root DID document alongside its expected registry metadata.
type RootPreseed struct {
	DID               string
	KeyID             string
	KeyVersion        uint64
	PublicKeyHex      string
	DIDDocumentDigest string
	RawDocument       []byte
}

// VerifyPreseededRootDID validates a local offline root DID document against expected digest,
// keyID, key version (>0), assertionMethod purpose, and appPublicKey without network access.
func VerifyPreseededRootDID(pre RootPreseed) (*DIDDocument, *ecdsa.PublicKey, error) {
	if pre.KeyVersion == 0 {
		return nil, nil, registry.NewError(ErrCodeInvalidSchema, "root keyVersion must be >= 1")
	}
	doc, digest, err := ParseDIDDocument(pre.RawDocument)
	if err != nil {
		return nil, nil, err
	}
	if doc.ID != pre.DID {
		return nil, nil, registry.NewError(ErrCodeDIDDocumentMismatch, fmt.Sprintf("preseeded DID doc id %q != %q", doc.ID, pre.DID))
	}
	if pre.DIDDocumentDigest != "" && digest != pre.DIDDocumentDigest {
		return nil, nil, registry.NewError(ErrCodeDIDDocumentMismatch, fmt.Sprintf("preseeded DID digest %s != %s", digest, pre.DIDDocumentDigest))
	}
	pub, err := resolveKeyWithExpectedHex(doc, pre.KeyID, KeyPurposeAssertionMethod, pre.PublicKeyHex)
	if err != nil {
		return nil, nil, err
	}
	return doc, pub, nil
}

// DIDResolutionExpectation constrains DID document resolution against anchored registry facts.
type DIDResolutionExpectation struct {
	ExpectedDigest       string
	ExpectedKeyID        string
	ExpectedKeyVersion   uint64
	ExpectedPublicKeyHex string
	RequiredPurpose      string
}

// VerifyResolvedDIDDocument parses raw DID JSON and validates its subject ID, digest,
// versioned key ID, key purpose, and expected P-256 public key hex.
func VerifyResolvedDIDDocument(raw []byte, did string, exp DIDResolutionExpectation) (*DIDDocument, *ecdsa.PublicKey, string, error) {
	if exp.ExpectedKeyVersion == 0 && exp.ExpectedKeyID != "" {
		return nil, nil, "", registry.NewError(ErrCodeInvalidSchema, "expected key version must be >= 1")
	}
	doc, digest, err := ParseDIDDocument(raw)
	if err != nil {
		return nil, nil, "", err
	}
	if doc.ID != did {
		return nil, nil, "", registry.NewError(ErrCodeDIDDocumentMismatch, fmt.Sprintf("DID document id %q != %q", doc.ID, did))
	}
	if exp.ExpectedDigest != "" && digest != exp.ExpectedDigest {
		return nil, nil, "", registry.NewError(ErrCodeDIDDocumentMismatch, fmt.Sprintf("didDocumentDigest %s mismatches expected %s", digest, exp.ExpectedDigest))
	}
	var pub *ecdsa.PublicKey
	if exp.ExpectedKeyID != "" {
		if err := CheckVersionedKeyID(did, exp.ExpectedKeyID, exp.ExpectedKeyVersion); err != nil {
			return nil, nil, "", err
		}
		pub, err = resolveKeyWithExpectedHex(doc, exp.ExpectedKeyID, exp.RequiredPurpose, exp.ExpectedPublicKeyHex)
		if err != nil {
			return nil, nil, "", err
		}
	}
	return doc, pub, digest, nil
}

// ResolvePreseededKey checks did, keyID, keyVersion, purpose, and expectedPubHex against pre.
func ResolvePreseededKey(pre RootPreseed, did, keyID string, keyVersion uint64, purpose, expectedPubHex string) (*DIDDocument, *ecdsa.PublicKey, error) {
	if pre.DID != did {
		return nil, nil, registry.NewError(ErrCodeDIDDocumentMismatch, fmt.Sprintf("no preseeded root document registered for %q", did))
	}
	if pre.KeyVersion != keyVersion || keyVersion == 0 {
		return nil, nil, registry.NewError(ErrCodeDIDDocumentMismatch, fmt.Sprintf("root keyVersion %d mismatches registered %d", keyVersion, pre.KeyVersion))
	}
	if keyID == "" || (pre.KeyID != "" && keyID != pre.KeyID) {
		return nil, nil, registry.NewError(ErrCodeDIDDocumentMismatch, fmt.Sprintf("root keyID %q mismatches preseeded %q", keyID, pre.KeyID))
	}
	if err := CheckVersionedKeyID(did, keyID, keyVersion); err != nil {
		return nil, nil, err
	}
	if expectedPubHex != "" && pre.PublicKeyHex != "" && expectedPubHex != pre.PublicKeyHex {
		return nil, nil, registry.NewError(ErrCodeDIDDocumentMismatch, fmt.Sprintf("root appPublicKey %s mismatches preseeded %s", expectedPubHex, pre.PublicKeyHex))
	}
	doc, _, err := VerifyPreseededRootDID(pre)
	if err != nil {
		return nil, nil, err
	}
	pub, err := resolveKeyWithExpectedHex(doc, keyID, purpose, expectedPubHex)
	if err != nil {
		return nil, nil, err
	}
	return doc, pub, nil
}

// CheckVersionedKeyID checks that keyID is an absolute DID URL belonging to did and, if it carries
// a `-<number>` or `-v<number>` suffix (e.g. `#key-2`), confirms the suffix does not contradict keyVersion.
func CheckVersionedKeyID(did, keyID string, keyVersion uint64) error {
	if !strings.HasPrefix(keyID, did+"#") || len(keyID) <= len(did)+1 {
		return registry.NewError(ErrCodeDIDDocumentMismatch, fmt.Sprintf("keyID %q does not reference DID %q", keyID, did))
	}
	if keyVersion == 0 {
		return registry.NewError(ErrCodeInvalidSchema, "appKeyVersion must be >= 1")
	}
	frag := strings.TrimPrefix(keyID, did+"#")
	if idx := strings.LastIndexByte(frag, '-'); idx >= 0 && idx+1 < len(frag) {
		tail := strings.TrimPrefix(frag[idx+1:], "v")
		if n, err := strconv.ParseUint(tail, 10, 64); err == nil && n != keyVersion {
			return registry.NewError(ErrCodeDIDDocumentMismatch, fmt.Sprintf("keyID %q embedded version %d mismatches registered appKeyVersion %d", keyID, n, keyVersion))
		}
	}
	return nil
}

// ArchivedDIDResolver is a concurrency-safe offline DIDResolver backed by deep-copied
// archived DID documents and pre-seeded trust roots. It never initiates network I/O and
// deterministically rejects missing DIDs even when initialized with a nil document map.
type ArchivedDIDResolver struct {
	mu        sync.RWMutex
	preseeded map[string]RootPreseed
	archived  map[string][]byte
}

var _ DIDResolver = (*ArchivedDIDResolver)(nil)

// NewArchivedDIDResolver builds an offline concurrency-safe resolver that deep-copies
// all archived DID documents and validates the pre-seeded trust root document.
func NewArchivedDIDResolver(documents map[string]json.RawMessage, root RootPreseed) (*ArchivedDIDResolver, error) {
	if len(root.RawDocument) == 0 {
		return nil, registry.NewError(ErrCodeMaterialNotSynced, "historical T root document missing")
	}
	copiedDocs := make(map[string][]byte, len(documents))
	for did, raw := range documents {
		copiedDocs[did] = bytes.Clone(raw)
	}
	r := &ArchivedDIDResolver{
		preseeded: make(map[string]RootPreseed),
		archived:  copiedDocs,
	}
	if _, err := r.RegisterPreseed(root); err != nil {
		return nil, err
	}
	return r, nil
}

// RegisterPreseed validates and stores a deep copy of an offline pre-seeded trust root DID document.
func (r *ArchivedDIDResolver) RegisterPreseed(pre RootPreseed) (*DIDDocument, error) {
	if r == nil {
		return nil, registry.NewError(ErrCodeInvalidSchema, "nil ArchivedDIDResolver")
	}
	cloned := pre
	cloned.RawDocument = bytes.Clone(pre.RawDocument)
	doc, _, err := VerifyPreseededRootDID(cloned)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	if r.preseeded == nil {
		r.preseeded = make(map[string]RootPreseed)
	}
	r.preseeded[cloned.DID] = cloned
	r.mu.Unlock()
	return doc, nil
}

// ResolvePreseededKey verifies keyID against the offline pre-seeded trust root document.
func (r *ArchivedDIDResolver) ResolvePreseededKey(did, keyID string, keyVersion uint64, purpose, expectedPubHex string) (*DIDDocument, *ecdsa.PublicKey, error) {
	if r == nil {
		return nil, nil, registry.NewError(ErrCodeInvalidSchema, "nil ArchivedDIDResolver")
	}
	r.mu.RLock()
	pre, ok := r.preseeded[did]
	r.mu.RUnlock()
	if !ok {
		return nil, nil, registry.NewError(ErrCodeDIDDocumentMismatch, fmt.Sprintf("no preseeded root document registered for %q", did))
	}
	return ResolvePreseededKey(pre, did, keyID, keyVersion, purpose, expectedPubHex)
}

// ResolveDID resolves did solely from the deep-copied archived document map without network access.
func (r *ArchivedDIDResolver) ResolveDID(_ context.Context, did string, exp DIDResolutionExpectation) (*DIDDocument, *ecdsa.PublicKey, string, error) {
	if r == nil {
		return nil, nil, "", registry.NewError(ErrCodeInvalidSchema, "nil ArchivedDIDResolver")
	}
	if _, err := ParseDIDWebURL(did); err != nil {
		return nil, nil, "", err
	}
	if exp.ExpectedKeyVersion == 0 && exp.ExpectedKeyID != "" {
		return nil, nil, "", registry.NewError(ErrCodeInvalidSchema, "expected key version must be >= 1")
	}
	r.mu.RLock()
	raw, ok := r.archived[did]
	pre, hasPreseed := r.preseeded[did]
	r.mu.RUnlock()
	if !ok {
		return nil, nil, "", registry.NewError(ErrCodeMaterialNotSynced, "historical DID document unavailable")
	}
	doc, pub, digest, err := VerifyResolvedDIDDocument(raw, did, exp)
	if err != nil {
		return nil, nil, "", err
	}
	if hasPreseed && pre.DIDDocumentDigest != "" && digest != pre.DIDDocumentDigest {
		return nil, nil, "", registry.NewError(ErrCodeDIDDocumentMismatch, fmt.Sprintf("archived DID doc digest %s disagrees with preseeded %s", digest, pre.DIDDocumentDigest))
	}
	return doc, pub, digest, nil
}

func resolveKeyWithExpectedHex(doc *DIDDocument, kid, purpose, expectedPubHex string) (*ecdsa.PublicKey, error) {
	pub, err := doc.ResolveKey(kid, purpose)
	if err != nil {
		return nil, err
	}
	if expectedPubHex != "" {
		gotHex, err := FormatAppPublicKey(pub)
		if err != nil {
			return nil, err
		}
		if gotHex != expectedPubHex {
			return nil, registry.NewError(ErrCodeDIDDocumentMismatch, fmt.Sprintf("DID document public key %s mismatches registered appPublicKey", gotHex))
		}
	}
	return pub, nil
}
