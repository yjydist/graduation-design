package protocol

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/json"
	"slices"
	"strings"
)

const (
	VCContext         = "https://www.w3.org/ns/credentials/v2"
	vcVocabulary      = "https://grad-auth.example.test/vocab#"
	vcType            = "VerifiableCredential"
	certificationType = "DomainAuthorityCredential"
	identityType      = "EnterpriseIdentityCredential"
)

type vcHeader struct {
	Context []json.RawMessage `json:"@context"`
	Type    []string          `json:"type"`
}

func fixedVCHeader(credentialType string) vcHeader {
	return vcHeader{
		Context: []json.RawMessage{json.RawMessage(`"` + VCContext + `"`), json.RawMessage(`{"@vocab":"` + vcVocabulary + `"}`)},
		Type:    []string{vcType, credentialType},
	}
}

func (h vcHeader) valid(typ string) bool {
	want := fixedVCHeader(typ)
	if !slices.Equal(h.Type, want.Type) || len(h.Context) != len(want.Context) {
		return false
	}
	for i, entry := range h.Context {
		canonical, err := CanonicalJSON(entry)
		if err != nil || string(canonical) != string(want.Context[i]) {
			return false
		}
	}
	return true
}

type certificationJWT struct {
	vcHeader
	CertificationClaims
}

func (c CertificationClaims) Valid() bool {
	if c.ID == "" || c.Domain == "" || c.Issuer == "" || !c.Window.Valid() || len(c.Scopes) == 0 {
		return false
	}
	issuers := make(map[string]bool, len(c.Scopes))
	for _, scope := range c.Scopes {
		if scope.Issuer == "" || scope.KeyVersion == 0 || issuers[scope.Issuer] || !validSet(scope.Claims) ||
			!slices.Contains(scope.Claims, "domain") || !slices.Contains(scope.Claims, "role") {
			return false
		}
		issuers[scope.Issuer] = true
	}
	return true
}

func (c CertificationClaims) Scope(issuer string, version uint64) (IssuerScope, bool) {
	for _, scope := range c.Scopes {
		if scope.Issuer == issuer && scope.KeyVersion == version {
			return scope, true
		}
	}
	return IssuerScope{}, false
}

func SignCertification(key *ecdsa.PrivateKey, keyID string, claims CertificationClaims) (string, error) {
	if !claims.Valid() {
		return "", Reject(InvalidSchema, claims.ID)
	}
	return Sign(key, keyID, TypeCertification, certificationJWT{fixedVCHeader(certificationType), claims})
}

func VerifyCertification(compact string, root ApplicationKey, pub *ecdsa.PublicKey, cache *SignatureCache) (CertificationClaims, error) {
	var parsed certificationJWT
	if err := VerifySignature(compact, TypeCertification, root, pub, cache, &parsed); err != nil {
		return CertificationClaims{}, err
	}
	if !parsed.vcHeader.valid(certificationType) || !parsed.CertificationClaims.Valid() || parsed.Issuer != root.DID {
		return CertificationClaims{}, Reject(Unauthorized, parsed.ID)
	}
	return parsed.CertificationClaims, nil
}

type Confirmation struct {
	JWK PublicJWK `json:"jwk"`
}

type IdentityClaims struct {
	ID             string `json:"jti"`
	Issuer         string `json:"iss"`
	Subject        string `json:"sub"`
	SubjectVersion uint64 `json:"subjectVersion"`
	IssuerVersion  uint64 `json:"issuerVersion"`
	Window
	Confirmation Confirmation `json:"cnf"`
}

func (c IdentityClaims) valid() bool {
	return c.ID != "" && c.Issuer != "" && c.Subject != "" && c.SubjectVersion > 0 &&
		c.IssuerVersion > 0 && c.Window.Valid()
}

type identityJWT struct {
	vcHeader
	IdentityClaims
	Algorithm         string   `json:"_sd_alg"`
	DisclosureDigests []string `json:"_sd"`
}

// IdentityMaterial contains one issuer-signed JWT and its domain-local disclosures.
type IdentityMaterial struct {
	IssuerJWT   string            `json:"issuerJwt"`
	Disclosures map[string]string `json:"disclosures"`
}

func disclosureDigest(encoded string) string {
	digest := sha256.Sum256([]byte(encoded))
	return base64URL.EncodeToString(digest[:])
}

func validDisclosureName(name string) bool {
	switch name {
	case "", "_sd", "_sd_alg", "iss", "sub", "cnf", "jti", "nbf", "exp", "@context", "type", "subjectVersion", "issuerVersion":
		return false
	}
	return true
}

func SignIdentity(key *ecdsa.PrivateKey, kid string, claims IdentityClaims, attributes map[string]string) (IdentityMaterial, error) {
	if !claims.valid() || attributes["domain"] == "" || attributes["role"] == "" {
		return IdentityMaterial{}, Reject(InvalidSchema, claims.ID)
	}
	if _, err := claims.Confirmation.JWK.PublicKey(); err != nil {
		return IdentityMaterial{}, err
	}
	material := IdentityMaterial{Disclosures: make(map[string]string, len(attributes))}
	digests := make([]string, 0, len(attributes))
	for name, value := range attributes {
		if !validDisclosureName(name) || value == "" {
			return IdentityMaterial{}, Reject(InvalidSchema, claims.ID)
		}
		raw, err := MarshalCanonical([3]string{base64URL.EncodeToString(randomBytes(16)), name, value})
		if err != nil {
			return IdentityMaterial{}, err
		}
		disclosure := base64URL.EncodeToString(raw)
		material.Disclosures[name] = disclosure
		digests = append(digests, disclosureDigest(disclosure))
	}
	slices.Sort(digests)
	var err error
	material.IssuerJWT, err = Sign(key, kid, TypeIdentity, identityJWT{fixedVCHeader(identityType), claims, "sha-256", digests})
	if err == nil {
		_, err = MarshalCanonical(material)
	}
	if err != nil {
		return IdentityMaterial{}, err
	}
	return material, nil
}

// Present returns an SD-JWT ending in its separator, ready for an optional KB-JWT.
func (m IdentityMaterial) Present(names ...string) (string, error) {
	if !validSet(names) {
		return "", Reject(InvalidSchema, "")
	}
	var encoded strings.Builder
	encoded.WriteString(m.IssuerJWT)
	encoded.WriteByte('~')
	for _, name := range names {
		disclosure := m.Disclosures[name]
		if disclosure == "" || encoded.Len()+len(disclosure)+1 > MaxJSONBytes {
			return "", Reject(InvalidSchema, "")
		}
		encoded.WriteString(disclosure)
		encoded.WriteByte('~')
	}
	return encoded.String(), nil
}

// IssuerJWT returns the immutable digest input for a credential presentation.
func IssuerJWT(presentation string) string {
	jwt, _, _ := strings.Cut(presentation, "~")
	return jwt
}

type IdentityPresentation struct {
	Claims     IdentityClaims
	Disclosed  map[string]string
	BindingJWT string
	SDJWT      string
}

func VerifyIdentity(presentation string, issuer ApplicationKey, pub *ecdsa.PublicKey, scope IssuerScope, cache *SignatureCache) (IdentityPresentation, error) {
	if len(presentation) > MaxJSONBytes {
		return IdentityPresentation{}, Reject(InvalidSchema, "")
	}
	fields := strings.Split(presentation, "~")
	if len(fields) < 2 {
		return IdentityPresentation{}, Reject(InvalidSchema, "")
	}
	var parsed identityJWT
	if err := VerifySignature(fields[0], TypeIdentity, issuer, pub, cache, &parsed); err != nil {
		return IdentityPresentation{}, err
	}
	if !parsed.vcHeader.valid(identityType) || !parsed.IdentityClaims.valid() || parsed.Issuer != issuer.DID ||
		parsed.IssuerVersion != issuer.KeyVersion || parsed.Algorithm != "sha-256" || !validSet(parsed.DisclosureDigests) {
		return IdentityPresentation{}, Reject(Unauthorized, parsed.ID)
	}
	if scope.Issuer != issuer.DID || scope.KeyVersion != issuer.KeyVersion {
		return IdentityPresentation{}, Reject(IssuerScopeInvalid, issuer.DID)
	}
	disclosed := make(map[string]string, len(fields)-2)
	for _, encoded := range fields[1 : len(fields)-1] {
		if !slices.Contains(parsed.DisclosureDigests, disclosureDigest(encoded)) {
			return IdentityPresentation{}, Reject(Unauthorized, parsed.ID)
		}
		raw, err := decodeBase64URL(encoded, 0)
		if err != nil {
			return IdentityPresentation{}, err
		}
		var disclosure [3]string
		if err := Decode(raw, &disclosure); err != nil || !validDisclosureName(disclosure[1]) || disclosure[2] == "" {
			return IdentityPresentation{}, Reject(InvalidSchema, parsed.ID)
		}
		if salt, err := decodeBase64URL(disclosure[0], 0); err != nil || len(salt) < 16 {
			return IdentityPresentation{}, Reject(InvalidSchema, parsed.ID)
		}
		if _, seen := disclosed[disclosure[1]]; seen {
			return IdentityPresentation{}, Reject(InvalidSchema, parsed.ID)
		}
		if !slices.Contains(scope.Claims, disclosure[1]) {
			return IdentityPresentation{}, Reject(IssuerScopeInvalid, parsed.ID)
		}
		disclosed[disclosure[1]] = disclosure[2]
	}
	if disclosed["domain"] == "" || disclosed["role"] == "" {
		return IdentityPresentation{}, Reject(Unauthorized, parsed.ID)
	}
	binding := fields[len(fields)-1]
	return IdentityPresentation{
		Claims: parsed.IdentityClaims, Disclosed: disclosed, BindingJWT: binding,
		SDJWT: presentation[:len(presentation)-len(binding)],
	}, nil
}

type BindingClaims struct {
	Nonce       string `json:"nonce"`
	Audience    string `json:"aud"`
	IssuedAt    int64  `json:"iat"`
	ChallengeID string `json:"challengeId"`
	RequestHash string `json:"requestHash"`
	ChainHash   string `json:"chainHash"`
	SDHash      string `json:"sd_hash"`
}

func BindPresentation(sdjwt string, key *ecdsa.PrivateKey, kid string, binding BindingClaims) (string, error) {
	if !strings.HasSuffix(sdjwt, "~") || ValidateNonce(binding.Nonce) != nil {
		return "", Reject(InvalidSchema, "")
	}
	binding.SDHash = disclosureDigest(sdjwt)
	signed, err := Sign(key, kid, TypeBinding, binding)
	if err != nil {
		return "", err
	}
	return boundedCompact(sdjwt + signed)
}

func (p IdentityPresentation) VerifyBinding(holder ApplicationKey, pub *ecdsa.PublicKey, expected BindingClaims, challengeWindow Window, now int64) error {
	confirmed, err := p.Claims.Confirmation.JWK.PublicKey()
	if err != nil || !confirmed.Equal(pub) || p.Claims.Subject != holder.DID {
		return Reject(Unauthorized, holder.DID)
	}
	var candidate BindingClaims
	if err := VerifySignature(p.BindingJWT, TypeBinding, holder, pub, nil, &candidate); err != nil {
		return err
	}
	expected.SDHash = disclosureDigest(p.SDJWT)
	expected.IssuedAt = candidate.IssuedAt
	if expected != candidate || ValidateNonce(candidate.Nonce) != nil ||
		!challengeWindow.Current(candidate.IssuedAt) || candidate.IssuedAt > now {
		return Reject(Unauthorized, holder.DID)
	}
	return nil
}
