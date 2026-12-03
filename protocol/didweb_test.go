package protocol

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"grad/protocol/registry"
)

func mustGenKeyPair(t *testing.T) (*ecdsa.PrivateKey, string) {
	t.Helper()
	priv, err := GenerateP256Key()
	require.NoError(t, err)
	pubHex, err := FormatAppPublicKey(&priv.PublicKey)
	require.NoError(t, err)
	return priv, pubHex
}

// testMemDIDResolver is a concurrency-safe in-memory DIDResolver for pure protocol unit tests.
type testMemDIDResolver struct {
	mu          sync.RWMutex
	docs        map[string][]byte
	preseeded   map[string]RootPreseed
	offlineHost map[string]bool
	resolveHits map[string]*atomic.Int64
}

func newTestMemDIDResolver(docs map[string][]byte, root RootPreseed) (*testMemDIDResolver, error) {
	r := &testMemDIDResolver{
		docs:        make(map[string][]byte, len(docs)),
		preseeded:   make(map[string]RootPreseed),
		offlineHost: make(map[string]bool),
		resolveHits: make(map[string]*atomic.Int64),
	}
	for k, v := range docs {
		r.docs[k] = bytes.Clone(v)
	}
	if _, err := r.RegisterPreseed(root); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *testMemDIDResolver) RegisterPreseed(pre RootPreseed) (*DIDDocument, error) {
	cloned := pre
	cloned.RawDocument = bytes.Clone(pre.RawDocument)
	doc, _, err := VerifyPreseededRootDID(cloned)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.preseeded[cloned.DID] = cloned
	r.mu.Unlock()
	return doc, nil
}

func (r *testMemDIDResolver) SetDocument(did string, raw []byte) {
	r.mu.Lock()
	r.docs[did] = bytes.Clone(raw)
	r.mu.Unlock()
}

func (r *testMemDIDResolver) SetOffline(did string, offline bool) {
	r.mu.Lock()
	r.offlineHost[did] = offline
	r.mu.Unlock()
}

func (r *testMemDIDResolver) ResolveHits(did string) int64 {
	r.mu.RLock()
	counter := r.resolveHits[did]
	r.mu.RUnlock()
	if counter == nil {
		return 0
	}
	return counter.Load()
}

func (r *testMemDIDResolver) ResolvePreseededKey(did, keyID string, keyVersion uint64, purpose, expectedPubHex string) (*DIDDocument, *ecdsa.PublicKey, error) {
	r.mu.RLock()
	pre, ok := r.preseeded[did]
	r.mu.RUnlock()
	if !ok {
		return nil, nil, registry.NewError(ErrCodeDIDDocumentMismatch, fmt.Sprintf("no preseeded root document registered for %q", did))
	}
	return ResolvePreseededKey(pre, did, keyID, keyVersion, purpose, expectedPubHex)
}

func (r *testMemDIDResolver) ResolveDID(_ context.Context, did string, exp DIDResolutionExpectation) (*DIDDocument, *ecdsa.PublicKey, string, error) {
	if _, err := ParseDIDWebURL(did); err != nil {
		return nil, nil, "", err
	}
	r.mu.Lock()
	counter := r.resolveHits[did]
	if counter == nil {
		counter = new(atomic.Int64)
		r.resolveHits[did] = counter
	}
	counter.Add(1)
	offline := r.offlineHost[did]
	raw, ok := r.docs[did]
	pre, hasPre := r.preseeded[did]
	r.mu.Unlock()

	if offline {
		return nil, nil, "", registry.NewError(ErrCodeDIDDocumentMismatch, fmt.Sprintf("DID endpoint %q offline", did))
	}
	if !ok {
		return nil, nil, "", registry.NewError(ErrCodeDIDDocumentMismatch, fmt.Sprintf("DID document %q not found", did))
	}
	doc, pub, digest, err := VerifyResolvedDIDDocument(raw, did, exp)
	if err != nil {
		return nil, nil, "", err
	}
	if hasPre && pre.DIDDocumentDigest != "" && digest != pre.DIDDocumentDigest {
		return nil, nil, "", registry.NewError(ErrCodeDIDDocumentMismatch, "resolved DID doc digest disagrees with preseeded")
	}
	return doc, pub, digest, nil
}

func TestParseDIDWebURLMapping(t *testing.T) {
	cases := []struct {
		did  string
		want string
	}{
		{"did:web:t.local", "https://t.local/.well-known/did.json"},
		{"did:web:a.local:u", "https://a.local/u/did.json"},
		{"did:web:b.local:brokers:b1", "https://b.local/brokers/b1/did.json"},
		{"did:web:example.test%3A8443:u", "https://example.test:8443/u/did.json"},
	}
	for _, tc := range cases {
		u, err := ParseDIDWebURL(tc.did)
		require.NoError(t, err, tc.did)
		assert.Equal(t, tc.want, u.String())
	}

	badDIDs := []string{
		"did:key:z123",
		"did:web:",
		"did:web:a.local::u",
		"did:web:a.local:..",
		"did:web:a.local:u?foo=bar",
		"did:web:a.local:u#key-1",
		"did:web:a.local:..:u",
		"did:web:a.local:%2E%2E",
		"did:web:a.local:bad%2Fpath",
		"did:web:a.local:bad user",
		"did:web:bad_host",
		"did:web:a.local%3A65536",
	}
	for _, did := range badDIDs {
		_, err := ParseDIDWebURL(did)
		assert.True(t, registry.HasCode(err, ErrCodeInvalidSchema), "did=%q err=%v", did, err)
	}
}

func TestArchivedDIDResolverDeepCopyNilMapAndConcurrency(t *testing.T) {
	privT, pubTHex := mustGenKeyPair(t)
	privU, pubUHex := mustGenKeyPair(t)

	docT, err := NewDIDDocument("did:web:t.local", "did:web:t.local#key-1", &privT.PublicKey, KeyPurposeAssertionMethod)
	require.NoError(t, err)
	rawT, err := MarshalJCS(docT)
	require.NoError(t, err)
	digestT, err := docT.Digest()
	require.NoError(t, err)

	docU, err := NewDIDDocument("did:web:a.local:u", "did:web:a.local:u#key-1", &privU.PublicKey, KeyPurposeAuthentication)
	require.NoError(t, err)
	rawU, err := MarshalJCS(docU)
	require.NoError(t, err)
	digestU, err := docU.Digest()
	require.NoError(t, err)

	preT := RootPreseed{
		DID:               "did:web:t.local",
		KeyID:             "did:web:t.local#key-1",
		KeyVersion:        1,
		PublicKeyHex:      pubTHex,
		DIDDocumentDigest: digestT,
		RawDocument:       bytes.Clone(rawT),
	}

	// Negative: preseeded offline tamper rejected.
	badPre := preT
	badPre.DIDDocumentDigest = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	_, _, err = VerifyPreseededRootDID(badPre)
	assert.True(t, registry.HasCode(err, ErrCodeDIDDocumentMismatch), "got %v", err)

	// Nil map must NOT panic or fall back to network; missing DIDs fail with MATERIAL_NOT_SYNCED.
	nilArchived, err := NewArchivedDIDResolver(nil, preT)
	require.NoError(t, err)
	_, _, err = nilArchived.ResolvePreseededKey("did:web:t.local", "did:web:t.local#key-1", 1, KeyPurposeAssertionMethod, pubTHex)
	require.NoError(t, err)
	_, _, _, err = nilArchived.ResolveDID(context.Background(), "did:web:a.local:u", DIDResolutionExpectation{})
	assert.True(t, registry.HasCode(err, ErrCodeMaterialNotSynced), "got %v", err)

	// Deep copy: mutating caller map or underlying slice after construction must not affect resolver.
	callerRawU := bytes.Clone(rawU)
	callerDocs := map[string]json.RawMessage{"did:web:a.local:u": callerRawU}
	callerPre := preT
	callerPre.RawDocument = bytes.Clone(rawT)

	archived, err := NewArchivedDIDResolver(callerDocs, callerPre)
	require.NoError(t, err)

	callerRawU[0] = 'X'
	delete(callerDocs, "did:web:a.local:u")
	callerPre.RawDocument[0] = 'X'

	ctx := context.Background()
	_, _, gotDig, err := archived.ResolveDID(ctx, "did:web:a.local:u", DIDResolutionExpectation{
		ExpectedDigest:       digestU,
		ExpectedKeyID:        "did:web:a.local:u#key-1",
		ExpectedKeyVersion:   1,
		ExpectedPublicKeyHex: pubUHex,
		RequiredPurpose:      KeyPurposeAuthentication,
	})
	require.NoError(t, err)
	assert.Equal(t, digestU, gotDig)

	// Missing DID rejected with MATERIAL_NOT_SYNCED.
	_, _, _, err = archived.ResolveDID(ctx, "did:web:b.local:b1", DIDResolutionExpectation{})
	assert.True(t, registry.HasCode(err, ErrCodeMaterialNotSynced), "got %v", err)

	// Purpose mismatch & version mismatch rejected.
	_, _, _, err = archived.ResolveDID(ctx, "did:web:a.local:u", DIDResolutionExpectation{
		ExpectedDigest:       digestU,
		ExpectedKeyID:        "did:web:a.local:u#key-1",
		ExpectedKeyVersion:   1,
		ExpectedPublicKeyHex: pubUHex,
		RequiredPurpose:      KeyPurposeAssertionMethod,
	})
	assert.True(t, registry.HasCode(err, ErrCodeDIDKeyPurposeInvalid), "got %v", err)

	_, _, _, err = archived.ResolveDID(ctx, "did:web:a.local:u", DIDResolutionExpectation{
		ExpectedDigest:       digestU,
		ExpectedKeyID:        "did:web:a.local:u#key-1",
		ExpectedKeyVersion:   2,
		ExpectedPublicKeyHex: pubUHex,
		RequiredPurpose:      KeyPurposeAuthentication,
	})
	assert.True(t, registry.HasCode(err, ErrCodeDIDDocumentMismatch), "got %v", err)

	// Concurrent RegisterPreseed + ResolvePreseededKey + ResolveDID under -race.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := archived.RegisterPreseed(preT)
			assert.NoError(t, err)
			_, _, err = archived.ResolvePreseededKey("did:web:t.local", "did:web:t.local#key-1", 1, KeyPurposeAssertionMethod, pubTHex)
			assert.NoError(t, err)
			_, _, _, err = archived.ResolveDID(ctx, "did:web:a.local:u", DIDResolutionExpectation{
				ExpectedDigest:       digestU,
				ExpectedKeyID:        "did:web:a.local:u#key-1",
				ExpectedKeyVersion:   1,
				ExpectedPublicKeyHex: pubUHex,
				RequiredPurpose:      KeyPurposeAuthentication,
			})
			assert.NoError(t, err)
		}()
	}
	wg.Wait()

	// Nil receiver and zero-value resolver must never panic on RegisterPreseed.
	var nilPtr *ArchivedDIDResolver
	_, err = nilPtr.RegisterPreseed(preT)
	assert.True(t, registry.HasCode(err, ErrCodeInvalidSchema), "got %v", err)

	zeroResolver := &ArchivedDIDResolver{}
	_, err = zeroResolver.RegisterPreseed(preT)
	require.NoError(t, err)
	_, _, err = zeroResolver.ResolvePreseededKey("did:web:t.local", "did:web:t.local#key-1", 1, KeyPurposeAssertionMethod, pubTHex)
	require.NoError(t, err)

	// Multi-key root DID doc: ResolvePreseededKey must reject unpinned #key-2 and mismatched pubkey.
	privT2, pubT2Hex := mustGenKeyPair(t)
	jwk1, err := JWKFromPublicKey(&privT.PublicKey)
	require.NoError(t, err)
	jwk2, err := JWKFromPublicKey(&privT2.PublicKey)
	require.NoError(t, err)
	multiDoc := &DIDDocument{
		ID: "did:web:t.local",
		VerificationMethod: []VerificationMethod{
			{ID: "did:web:t.local#key-1", Type: "JsonWebKey", Controller: "did:web:t.local", PublicKeyJWK: jwk1},
			{ID: "did:web:t.local#key-2", Type: "JsonWebKey", Controller: "did:web:t.local", PublicKeyJWK: jwk2},
		},
		AssertionMethod: []string{"did:web:t.local#key-1", "did:web:t.local#key-2"},
	}
	multiRaw, err := MarshalJCS(multiDoc)
	require.NoError(t, err)
	multiDig, err := multiDoc.Digest()
	require.NoError(t, err)
	multiPre := RootPreseed{
		DID:               "did:web:t.local",
		KeyID:             "did:web:t.local#key-1",
		KeyVersion:        1,
		PublicKeyHex:      pubTHex,
		DIDDocumentDigest: multiDig,
		RawDocument:       multiRaw,
	}
	_, _, err = ResolvePreseededKey(multiPre, "did:web:t.local", "did:web:t.local#key-2", 1, KeyPurposeAssertionMethod, pubT2Hex)
	assert.True(t, registry.HasCode(err, ErrCodeDIDDocumentMismatch), "unpinned root key must be rejected, got %v", err)
	_, _, err = ResolvePreseededKey(multiPre, "did:web:t.local", "did:web:t.local#key-1", 1, KeyPurposeAssertionMethod, pubT2Hex)
	assert.True(t, registry.HasCode(err, ErrCodeDIDDocumentMismatch), "mismatched root pubkey must be rejected, got %v", err)
}
