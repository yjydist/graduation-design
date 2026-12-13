package protocol

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"net/url"
	"slices"
	"strings"
	"sync"
)

const (
	Authentication  = "authentication"
	AssertionMethod = "assertionMethod"
)

// DIDResolver supplies public DID documents. Transport policy belongs to the caller.
type DIDResolver interface {
	ResolveDID(context.Context, string) ([]byte, error)
}

type PublicJWK struct {
	Type  string `json:"kty"`
	Curve string `json:"crv"`
	X     string `json:"x"`
	Y     string `json:"y"`
}

func JWK(pub *ecdsa.PublicKey) (PublicJWK, error) {
	if pub == nil || pub.Curve != elliptic.P256() {
		return PublicJWK{}, Reject(InvalidSchema, "")
	}
	raw, err := pub.Bytes()
	if err != nil {
		return PublicJWK{}, Reject(InvalidSchema, "")
	}
	return PublicJWK{
		Type: "EC", Curve: "P-256",
		X: base64URL.EncodeToString(raw[1:33]), Y: base64URL.EncodeToString(raw[33:]),
	}, nil
}

func (j PublicJWK) PublicKey() (*ecdsa.PublicKey, error) {
	x, xErr := decodeBase64URL(j.X, 32)
	y, yErr := decodeBase64URL(j.Y, 32)
	if j.Type != "EC" || j.Curve != "P-256" || xErr != nil || yErr != nil {
		return nil, Reject(InvalidSchema, "")
	}
	raw := make([]byte, 65)
	raw[0] = 4
	copy(raw[1:33], x)
	copy(raw[33:], y)
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), raw)
	if err != nil {
		return nil, Reject(InvalidSchema, "")
	}
	return pub, nil
}

type DIDDocument struct {
	ID              string               `json:"id"`
	Methods         []VerificationMethod `json:"verificationMethod"`
	Authentication  []string             `json:"authentication,omitempty"`
	AssertionMethod []string             `json:"assertionMethod,omitempty"`
}

type VerificationMethod struct {
	ID         string    `json:"id"`
	Controller string    `json:"controller"`
	Type       string    `json:"type"`
	Key        PublicJWK `json:"publicKeyJwk"`
}

func NewDIDDocument(did, kid string, pub *ecdsa.PublicKey) (DIDDocument, error) {
	jwk, err := JWK(pub)
	if err != nil {
		return DIDDocument{}, err
	}
	return DIDDocument{
		ID: did, Methods: []VerificationMethod{{ID: kid, Controller: did, Type: "JsonWebKey2020", Key: jwk}},
		Authentication: []string{kid}, AssertionMethod: []string{kid},
	}, nil
}

func DIDWebURL(did string) (*url.URL, error) {
	identifier, ok := strings.CutPrefix(did, "did:web:")
	if !ok || identifier == "" {
		return nil, Reject(InvalidSchema, did)
	}
	components := strings.Split(identifier, ":")
	host, err := url.PathUnescape(components[0])
	if err != nil || host == "" || strings.ContainsAny(host, "@/?#%\\") {
		return nil, Reject(InvalidSchema, did)
	}
	endpoint, err := url.Parse("https://" + host)
	if err != nil || endpoint.Hostname() == "" || endpoint.Host != host {
		return nil, Reject(InvalidSchema, did)
	}
	parts := components[1:]
	if len(parts) == 0 {
		parts = []string{".well-known"}
	}
	for i, part := range parts {
		unescaped, err := url.PathUnescape(part)
		if err != nil || unescaped == "" || unescaped == "." || unescaped == ".." ||
			strings.ContainsAny(unescaped, "/\\?#%") {
			return nil, Reject(InvalidSchema, did)
		}
		parts[i] = unescaped
	}
	endpoint.Path = "/" + strings.Join(parts, "/") + "/did.json"
	return endpoint, nil
}

func VerifyDIDDocument(raw []byte, record ApplicationKey, purpose string) (*ecdsa.PublicKey, error) {
	doc, err := verifiedDocument(raw, record)
	if err != nil {
		return nil, err
	}
	return doc.publicKey(record, purpose)
}

// A digest fixes the methods and their permitted uses. Only successfully matched keys are retained.
type resolvedDocument struct {
	DIDDocument
	mu   sync.Mutex
	keys map[string]verifiedKey
}

type verifiedKey struct {
	encoded string
	public  *ecdsa.PublicKey
}

func verifiedDocument(raw []byte, record ApplicationKey) (*resolvedDocument, error) {
	canonical, err := CanonicalJSON(raw)
	if err != nil || DigestBytes(canonical) != record.DocumentDigest {
		return nil, Reject(DIDDocumentMismatch, record.DID)
	}
	var doc DIDDocument
	if err = Decode(canonical, &doc); err != nil || doc.ID != record.DID {
		return nil, Reject(DIDDocumentMismatch, record.DID)
	}
	return &resolvedDocument{DIDDocument: doc}, nil
}

func (doc *resolvedDocument) publicKey(record ApplicationKey, purpose string) (*ecdsa.PublicKey, error) {
	var permitted []string
	switch purpose {
	case Authentication:
		permitted = doc.Authentication
	case AssertionMethod:
		permitted = doc.AssertionMethod
	}
	if !slices.Contains(permitted, record.KeyID) {
		return nil, Reject(DIDKeyPurposeInvalid, record.DID)
	}
	doc.mu.Lock()
	defer doc.mu.Unlock()
	if cached, ok := doc.keys[record.KeyID]; ok {
		if cached.encoded != record.PublicKey {
			return nil, Reject(DIDDocumentMismatch, record.DID)
		}
		return cached.public, nil
	}
	var key *ecdsa.PublicKey
	var err error
	for _, method := range doc.Methods {
		if method.ID != record.KeyID {
			continue
		}
		if key != nil || method.Controller != doc.ID || method.Type != "JsonWebKey2020" {
			return nil, Reject(DIDKeyPurposeInvalid, record.DID)
		}
		key, err = method.Key.PublicKey()
		if err != nil {
			return nil, Reject(DIDKeyPurposeInvalid, record.DID)
		}
	}
	public, err := EncodePublicKey(key)
	if err != nil || public != record.PublicKey {
		return nil, Reject(DIDDocumentMismatch, record.DID)
	}
	if doc.keys == nil {
		doc.keys = make(map[string]verifiedKey)
	}
	doc.keys[record.KeyID] = verifiedKey{encoded: public, public: key}
	return key, nil
}

func ResolveKey(ctx context.Context, resolver DIDResolver, record ApplicationKey, purpose string) (*ecdsa.PublicKey, error) {
	return (*DIDCache)(nil).resolve(ctx, resolver, record, purpose)
}

// DIDCache retains only digest-verified documents. Key and purpose checks run on every use.
type DIDCache struct {
	mu         sync.Mutex
	documents  map[documentKey]*resolvedDocument
	slots      []documentKey
	next       int
	generation uint64
}

type documentKey struct{ did, digest string }

func NewDIDCache(capacity int) *DIDCache {
	return &DIDCache{documents: make(map[documentKey]*resolvedDocument), slots: make([]documentKey, max(0, capacity))}
}

// Clear also invalidates insertions from outstanding resolutions.
func (c *DIDCache) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.documents)
	clear(c.slots)
	c.next = 0
	c.generation++
}

func (c *DIDCache) resolve(ctx context.Context, resolver DIDResolver, record ApplicationKey, purpose string) (*ecdsa.PublicKey, error) {
	id := documentKey{record.DID, record.DocumentDigest}
	var generation uint64
	if c != nil {
		c.mu.Lock()
		doc := c.documents[id]
		generation = c.generation
		c.mu.Unlock()
		if doc != nil {
			return doc.publicKey(record, purpose)
		}
	}
	if resolver == nil {
		return nil, Reject(StateUnavailable, record.DID)
	}
	raw, err := resolver.ResolveDID(ctx, record.DID)
	if err != nil {
		if CodeOf(err) == Unauthorized {
			return nil, err
		}
		return nil, Reject(StateUnavailable, record.DID)
	}
	doc, err := verifiedDocument(raw, record)
	if err != nil {
		return nil, err
	}
	key, err := doc.publicKey(record, purpose)
	if err != nil {
		return nil, err
	}
	if c != nil && len(c.slots) > 0 {
		c.mu.Lock()
		if generation == c.generation && c.documents[id] == nil {
			delete(c.documents, c.slots[c.next])
			c.slots[c.next] = id
			c.next = (c.next + 1) % len(c.slots)
			c.documents[id] = doc
		}
		c.mu.Unlock()
	}
	return key, nil
}
