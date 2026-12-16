package protocol

import (
	"bytes"
	"container/list"
	"crypto/ecdsa"
	"strings"
	"sync"

	"github.com/go-jose/go-jose/v4"
)

const (
	TypeCertification = "vc+jwt"
	TypeIdentity      = "vc+sd-jwt"
	TypeGrant         = "grad-delegation+jwt"
	TypeBinding       = "kb+jwt"
)

func Sign(key *ecdsa.PrivateKey, kid, typ string, claims any) (string, error) {
	payload, err := MarshalCanonical(claims)
	if err != nil {
		return "", err
	}
	if _, err := EncodePrivateKey(key); err != nil || kid == "" || typ == "" {
		return "", Reject(InvalidSchema, "")
	}
	options := (&jose.SignerOptions{}).WithType(jose.ContentType(typ)).WithHeader("kid", kid)
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, options)
	if err != nil {
		return "", err
	}
	signed, err := signer.Sign(payload)
	if err != nil {
		return "", err
	}
	compact, err := signed.CompactSerialize()
	if err != nil {
		return "", err
	}
	return boundedCompact(compact)
}

func boundedCompact(compact string) (string, error) {
	if len(compact) > MaxJSONBytes {
		return "", Reject(InvalidSchema, "")
	}
	return compact, nil
}

type signatureKey struct {
	Digest    string
	Algorithm string
	Type      string
	KeyID     string
	Version   uint64
	PublicKey string
}

// SignatureCache is a concurrent LRU of validated static JWS signatures.
type SignatureCache struct {
	mu       sync.Mutex
	capacity int
	entries  map[signatureKey]*list.Element
	recency  list.List
}

func NewSignatureCache(capacity int) *SignatureCache {
	return &SignatureCache{capacity: capacity, entries: make(map[signatureKey]*list.Element)}
}

func (c *SignatureCache) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.entries)
	c.recency.Init()
}

func (c *SignatureCache) hit(key signatureKey) bool {
	if c == nil || c.capacity < 1 {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry := c.entries[key]; entry != nil {
		c.recency.MoveToFront(entry)
		return true
	}
	return false
}

func (c *SignatureCache) add(key signatureKey) {
	if c == nil || c.capacity < 1 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry := c.entries[key]; entry != nil {
		c.recency.MoveToFront(entry)
		return
	}
	c.entries[key] = c.recency.PushFront(key)
	if c.recency.Len() > c.capacity {
		delete(c.entries, c.recency.Remove(c.recency.Back()).(signatureKey))
	}
}

// VerifySignature validates the JOSE envelope and decodes the claims on every
// call. The optional cache bypasses only the ES256 verification.
func VerifySignature(compact, typ string, record ApplicationKey, pub *ecdsa.PublicKey, cache *SignatureCache, claims any) error {
	if len(compact) > MaxJSONBytes {
		return Reject(InvalidSchema, "")
	}
	parts := strings.Split(compact, ".")
	if len(parts) != 3 {
		return Reject(InvalidSchema, "")
	}
	protected, err := decodeBase64URL(parts[0], 0)
	if err != nil {
		return err
	}
	var header struct {
		Algorithm string `json:"alg"`
		Type      string `json:"typ"`
		KeyID     string `json:"kid"`
	}
	if err := Decode(protected, &header); err != nil || header.Algorithm != "ES256" || header.Type != typ ||
		header.KeyID == "" || header.KeyID != record.KeyID {
		return Reject(Unauthorized, record.DID)
	}
	wire, err := decodeBase64URL(parts[1], 0)
	if err != nil {
		return err
	}
	if _, err := decodeBase64URL(parts[2], 64); err != nil {
		return err
	}
	public, err := EncodePublicKey(pub)
	if err != nil || public != record.PublicKey {
		return Reject(DIDDocumentMismatch, record.DID)
	}
	key := signatureKey{DigestBytes([]byte(compact)), header.Algorithm, typ, record.KeyID, record.KeyVersion, public}
	if !cache.hit(key) {
		token, err := jose.ParseSignedCompact(compact, []jose.SignatureAlgorithm{jose.ES256})
		if err != nil {
			return Reject(InvalidSchema, "")
		}
		verified, err := token.Verify(pub)
		if err != nil || !bytes.Equal(verified, wire) {
			return Reject(Unauthorized, record.DID)
		}
		cache.add(key)
	}
	return Decode(wire, claims)
}
