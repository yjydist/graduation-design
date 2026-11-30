package protocol

import (
	"crypto/ecdsa"
	"fmt"
	"slices"
	"strings"

	"grad/protocol/registry"
)

const (
	// MaxGrantSetSize caps resources, actions, and suppliers sets per Grant.
	MaxGrantSetSize = 32
	// MaxGrantDepth caps remainingDepth per chaincode rule (Depth <= 32).
	MaxGrantDepth = registry.MaxGrantDepth
)

// GrantClaims models the signed payload of a grad-auth-v1 Grant JWS (typ="grad-delegation+jwt").
type GrantClaims struct {
	ID                  string   `json:"id"`
	SchemaVersion       string   `json:"schemaVersion"`
	DeploymentID        string   `json:"deploymentId"`
	ParentID            *string  `json:"parentId"`
	ParentDigest        *string  `json:"parentDigest"`
	RootID              string   `json:"rootId"`
	TaskID              string   `json:"taskId"`
	AuthorizationMode   string   `json:"authorizationMode"`
	PrincipalDomain     string   `json:"principalDomain"`
	ResourceID          string   `json:"resourceId"`
	Issuer              string   `json:"issuer"`
	Grantee             string   `json:"grantee"`
	IssuerKeyVersion    uint64   `json:"issuerKeyVersion"`
	GranteeKeyVersion   uint64   `json:"granteeKeyVersion"`
	IssuerCredentialID  string   `json:"issuerCredentialId"`
	GranteeCredentialID string   `json:"granteeCredentialId"`
	Resources           []string `json:"resources"`
	Actions             []string `json:"actions"`
	Suppliers           []string `json:"suppliers"`
	Aud                 string   `json:"aud"`
	Currency            string   `json:"currency"`
	MaxAmountMinor      int64    `json:"maxAmountMinor"`
	NBF                 int64    `json:"nbf"`
	EXP                 int64    `json:"exp"`
	RemainingDepth      uint8    `json:"remainingDepth"`
}

// ParsedGrant pairs verified GrantClaims with the exact compact JWS string, its key ID, and SHA256(ASCII(compactJws)).
type ParsedGrant struct {
	Raw    string
	Digest string
	KeyID  string
	Claims GrantClaims
}

// SignGrant validates, canonicalizes, and ES256-signs a Grant JWS (typ="grad-delegation+jwt").
func SignGrant(priv *ecdsa.PrivateKey, issuerKeyID string, claims *GrantClaims) (string, string, error) {
	if claims == nil {
		return "", "", registry.NewError(ErrCodeInvalidSchema, "nil GrantClaims")
	}
	if err := claims.ValidateStructure(); err != nil {
		return "", "", err
	}
	if !strings.HasPrefix(issuerKeyID, claims.Issuer+"#") {
		return "", "", registry.NewError(ErrCodeDIDDocumentMismatch, fmt.Sprintf("issuerKeyID %q must belong to issuer %q", issuerKeyID, claims.Issuer))
	}
	payload, err := MarshalJCS(claims)
	if err != nil {
		return "", "", err
	}
	compact, err := SignCompactJWS(priv, TypeGrantJWS, issuerKeyID, payload)
	if err != nil {
		return "", "", err
	}
	return compact, DigestBytes([]byte(compact)), nil
}

// ParseAndVerifyGrant parses a compact Grant JWS, verifies its ES256 signature under issuerPub/wantIssuerKeyID,
// and validates all structural constraints.
func ParseAndVerifyGrant(compact string, issuerPub *ecdsa.PublicKey, wantIssuerKeyID string) (*ParsedGrant, error) {
	parsed, err := ParseCompactJWS(compact, TypeGrantJWS)
	if err != nil {
		return nil, err
	}
	if err := verifyJWSWithKid(parsed, issuerPub, wantIssuerKeyID); err != nil {
		return nil, err
	}
	return decodeAndValidateGrantParsed(compact, parsed)
}

func decodeAndValidateGrantParsed(compact string, parsed *ParsedJWS) (*ParsedGrant, error) {
	var claims GrantClaims
	if err := DecodeStrictJSON(parsed.PayloadBytes, &claims); err != nil {
		return nil, err
	}
	if err := claims.ValidateStructure(); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(parsed.Header.Kid, claims.Issuer+"#") {
		return nil, registry.NewError(ErrCodeDIDDocumentMismatch, fmt.Sprintf("grant kid %q does not belong to issuer %q", parsed.Header.Kid, claims.Issuer))
	}
	return &ParsedGrant{
		Raw:    compact,
		Digest: parsed.Digest,
		KeyID:  parsed.Header.Kid,
		Claims: claims,
	}, nil
}

// ValidateStructure verifies single-grant structural invariants without inspecting parent chain or signatures.
func (c *GrantClaims) ValidateStructure() error {
	if c == nil {
		return registry.NewError(ErrCodeInvalidSchema, "nil GrantClaims")
	}
	if c.ID == "" || c.RootID == "" || c.TaskID == "" || c.ResourceID == "" {
		return registry.NewError(ErrCodeInvalidSchema, "grant id, rootId, taskId, and resourceId required")
	}
	if c.SchemaVersion != SchemaVersion {
		return registry.NewError(ErrCodeInvalidSchema, fmt.Sprintf("grant schemaVersion %q != %q", c.SchemaVersion, SchemaVersion))
	}
	if !IsHexDigest(c.DeploymentID, false) {
		return registry.NewError(ErrCodeInvalidSchema, fmt.Sprintf("grant deploymentId invalid %q", c.DeploymentID))
	}
	if c.AuthorizationMode != ModeResourcePreauthorized && c.AuthorizationMode != ModeBuyerMandate {
		return registry.NewError(ErrCodeInvalidSchema, fmt.Sprintf("grant authorizationMode %q invalid", c.AuthorizationMode))
	}
	if c.PrincipalDomain == "" || !strings.HasPrefix(c.Issuer, "did:") || !strings.HasPrefix(c.Grantee, "did:") {
		return registry.NewError(ErrCodeInvalidSchema, "grant principalDomain, issuer, and grantee DIDs required")
	}
	if c.Issuer == c.Grantee {
		return registry.NewError(ErrCodeGrantChainInvalid, "grant issuer and grantee must be distinct")
	}
	if c.IssuerKeyVersion == 0 || c.GranteeKeyVersion == 0 {
		return registry.NewError(ErrCodeInvalidSchema, "grant key versions must be >= 1")
	}
	if c.IssuerCredentialID == "" || c.GranteeCredentialID == "" {
		return registry.NewError(ErrCodeInvalidSchema, "grant issuerCredentialId and granteeCredentialId required")
	}
	if (c.ParentID == nil) != (c.ParentDigest == nil) {
		return registry.NewError(ErrCodeGrantChainInvalid, "parentId and parentDigest must both be null (root) or both present (child)")
	}
	if c.ParentID == nil {
		if c.RootID != c.ID {
			return registry.NewError(ErrCodeGrantChainInvalid, fmt.Sprintf("root grant rootId %q must equal id %q", c.RootID, c.ID))
		}
	} else {
		if *c.ParentID == "" || !IsHexDigest(*c.ParentDigest, false) {
			return registry.NewError(ErrCodeGrantChainInvalid, "child grant requires non-empty parentId and 64-hex parentDigest")
		}
		if c.RootID == c.ID {
			return registry.NewError(ErrCodeGrantChainInvalid, "child grant rootId cannot equal own id")
		}
	}
	if err := ValidateStringSet(c.Resources, MaxGrantSetSize); err != nil {
		return err
	}
	for _, res := range c.Resources {
		if !IsCanonicalResource(res) {
			return registry.NewError(ErrCodeInvalidSchema, fmt.Sprintf("grant.resources contains non-canonical resource URI %q", res))
		}
	}
	if err := ValidateStringSet(c.Actions, MaxGrantSetSize); err != nil {
		return err
	}
	if err := ValidateStringSet(c.Suppliers, MaxGrantSetSize); err != nil {
		return err
	}
	if c.Aud == "" || c.Currency == "" {
		return registry.NewError(ErrCodeInvalidSchema, "grant aud and currency required")
	}
	if c.MaxAmountMinor <= 0 || c.MaxAmountMinor > MaxSafeInt {
		return registry.NewError(ErrCodeInvalidSchema, fmt.Sprintf("grant maxAmountMinor %d out of range", c.MaxAmountMinor))
	}
	if c.NBF <= 0 || c.EXP <= c.NBF || c.EXP > registry.MaxUnixTimestamp {
		return registry.NewError(ErrCodeInvalidSchema, fmt.Sprintf("invalid grant validity window nbf=%d exp=%d", c.NBF, c.EXP))
	}
	if c.RemainingDepth > MaxGrantDepth {
		return registry.NewError(ErrCodeInvalidSchema, fmt.Sprintf("grant remainingDepth %d out of range [0,%d]", c.RemainingDepth, MaxGrantDepth))
	}
	return nil
}

// NBFWithin reports whether grant [nbf, exp) stays within interval i.
func (c GrantClaims) NBFWithin(i registry.Interval) bool {
	return c.NBF >= i.NBF && c.EXP <= i.EXP
}

// VerifyGrantChain enforces root->leaf linkage, monotonic attenuation of budget/interval/depth,
// and subset containment across resources, actions, and suppliers.
func VerifyGrantChain(grants []*ParsedGrant) error {
	if len(grants) == 0 {
		return registry.NewError(ErrCodeGrantChainInvalid, "empty grant chain")
	}
	root := grants[0]
	if root == nil {
		return registry.NewError(ErrCodeGrantChainInvalid, "nil root grant")
	}
	if err := root.Claims.ValidateStructure(); err != nil {
		return err
	}
	if root.Claims.ParentID != nil || root.Claims.ParentDigest != nil {
		return registry.NewErrorWithAliases(ErrCodePathInvalid, "first grant in chain must be root grant (null parentId/parentDigest)", ErrCodeGrantChainInvalid)
	}
	for i := 1; i < len(grants); i++ {
		parent := grants[i-1]
		child := grants[i]
		if child == nil {
			return registry.NewError(ErrCodeGrantChainInvalid, fmt.Sprintf("nil grant at index %d", i))
		}
		if err := child.Claims.ValidateStructure(); err != nil {
			return err
		}
		if child.Claims.ParentID == nil || *child.Claims.ParentID != parent.Claims.ID {
			return registry.NewErrorWithAliases(ErrCodePathInvalid, fmt.Sprintf("grant[%d] parentId mismatches parent %q", i, parent.Claims.ID), ErrCodeGrantChainInvalid)
		}
		if child.Claims.ParentDigest == nil || *child.Claims.ParentDigest != parent.Digest {
			return registry.NewErrorWithAliases(ErrCodePathInvalid, fmt.Sprintf("grant[%d] parentDigest mismatches parent digest", i), ErrCodeGrantChainInvalid)
		}
		if child.Claims.RootID != root.Claims.ID {
			return registry.NewErrorWithAliases(ErrCodePathInvalid, fmt.Sprintf("grant[%d] rootId mismatches %q", i, root.Claims.ID), ErrCodeGrantChainInvalid)
		}
		if child.Claims.AuthorizationMode != parent.Claims.AuthorizationMode {
			return registry.NewErrorWithAliases(ErrCodeAuthorizationModeMismatch, fmt.Sprintf("grant[%d] authorizationMode %q mismatches parent %q", i, child.Claims.AuthorizationMode, parent.Claims.AuthorizationMode), ErrCodeGrantChainInvalid)
		}
		if child.Claims.DeploymentID != parent.Claims.DeploymentID ||
			child.Claims.TaskID != parent.Claims.TaskID ||
			child.Claims.PrincipalDomain != parent.Claims.PrincipalDomain ||
			child.Claims.ResourceID != parent.Claims.ResourceID ||
			child.Claims.Aud != parent.Claims.Aud ||
			child.Claims.Currency != parent.Claims.Currency {
			return registry.NewErrorWithAliases(ErrCodePathInvalid, fmt.Sprintf("grant[%d] core task/scope bindings mismatch parent", i), ErrCodeGrantChainInvalid)
		}
		if child.Claims.Issuer != parent.Claims.Grantee ||
			child.Claims.IssuerKeyVersion != parent.Claims.GranteeKeyVersion ||
			child.Claims.IssuerCredentialID != parent.Claims.GranteeCredentialID {
			return registry.NewErrorWithAliases(ErrCodePathInvalid, fmt.Sprintf("grant[%d] issuer binding mismatches parent grantee", i), ErrCodeGrantChainInvalid)
		}
		if child.Claims.MaxAmountMinor > parent.Claims.MaxAmountMinor {
			return registry.NewErrorWithAliases(ErrCodeDelegationExpansion, fmt.Sprintf("grant[%d] maxAmountMinor %d exceeds parent %d", i, child.Claims.MaxAmountMinor, parent.Claims.MaxAmountMinor), ErrCodeGrantChainInvalid)
		}
		if child.Claims.NBF < parent.Claims.NBF || child.Claims.EXP > parent.Claims.EXP {
			return registry.NewErrorWithAliases(ErrCodeDelegationExpansion, fmt.Sprintf("grant[%d] interval exceeds parent validity window", i), ErrCodeGrantChainInvalid)
		}
		if child.Claims.RemainingDepth >= parent.Claims.RemainingDepth {
			return registry.NewErrorWithAliases(ErrCodeDelegationExpansion, fmt.Sprintf("grant[%d] remainingDepth %d must be < parent %d", i, child.Claims.RemainingDepth, parent.Claims.RemainingDepth), ErrCodeGrantChainInvalid)
		}
		if !isSubset(child.Claims.Resources, parent.Claims.Resources) {
			return registry.NewErrorWithAliases(ErrCodeDelegationExpansion, fmt.Sprintf("grant[%d] resources expand parent scope", i), ErrCodeGrantChainInvalid)
		}
		if !isSubset(child.Claims.Actions, parent.Claims.Actions) {
			return registry.NewErrorWithAliases(ErrCodeDelegationExpansion, fmt.Sprintf("grant[%d] actions expand parent scope", i), ErrCodeGrantChainInvalid)
		}
		if !isSubset(child.Claims.Suppliers, parent.Claims.Suppliers) {
			return registry.NewErrorWithAliases(ErrCodeDelegationExpansion, fmt.Sprintf("grant[%d] suppliers expand parent scope", i), ErrCodeGrantChainInvalid)
		}
	}
	return nil
}

func isSubset(child, parent []string) bool {
	for _, item := range child {
		if !slices.Contains(parent, item) {
			return false
		}
	}
	return true
}
