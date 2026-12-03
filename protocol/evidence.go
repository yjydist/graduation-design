package protocol

import (
	"container/list"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"grad/protocol/registry"
)

// DefaultMaxSignatureCacheEntries is the default bounded LRU capacity for SignatureCache.
const DefaultMaxSignatureCacheEntries = 4096

// SignatureCacheKey uniquely indexes a statically verified JWS signature:
// (SHA256(rawMaterialBytes), alg, appKeyId, appKeyVersion).
type SignatureCacheKey struct {
	MaterialDigest string `json:"materialDigest"`
	Alg            string `json:"alg"`
	KeyID          string `json:"keyId"`
	KeyVersion     uint64 `json:"keyVersion"`
}

type sigCacheEntry struct {
	key    SignatureCacheKey
	pubHex string
}

// SignatureCache provides concurrency-safe, capacity-bounded LRU caching of static ECDSA JWS
// verifications. Dynamic state (Identity.Status, Identity.KeyVersion, Domain.Status,
// Domain.Certification, ClaimNames scope, Grant.Status, Task.Status, KB-JWT bindings)
// is NEVER cached or skipped.
type SignatureCache struct {
	mu         sync.Mutex
	maxEntries int
	entries    map[SignatureCacheKey]*list.Element
	order      *list.List
	hits       atomic.Int64
	misses     atomic.Int64
}

// NewSignatureCache constructs a concurrency-safe static JWS signature cache with
// DefaultMaxSignatureCacheEntries capacity.
func NewSignatureCache() *SignatureCache {
	return NewSignatureCacheWithCapacity(DefaultMaxSignatureCacheEntries)
}

// NewSignatureCacheWithCapacity constructs a bounded LRU static JWS signature cache.
// Non-positive maxEntries falls back to DefaultMaxSignatureCacheEntries.
func NewSignatureCacheWithCapacity(maxEntries int) *SignatureCache {
	if maxEntries <= 0 {
		maxEntries = DefaultMaxSignatureCacheEntries
	}
	return &SignatureCache{
		maxEntries: maxEntries,
		entries:    make(map[SignatureCacheKey]*list.Element, min(maxEntries, 256)),
		order:      list.New(),
	}
}

// Len returns the current number of cached signature entries.
func (c *SignatureCache) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	n := len(c.entries)
	c.mu.Unlock()
	return n
}

// Capacity returns the maximum number of entries retained before LRU eviction.
func (c *SignatureCache) Capacity() int {
	if c == nil {
		return 0
	}
	return c.maxEntries
}

// Hits returns the number of cache lookups that avoided static ECDSA signature math.
func (c *SignatureCache) Hits() int64 {
	if c == nil {
		return 0
	}
	return c.hits.Load()
}

// Misses returns the number of uncached static JWS signature verifications performed.
func (c *SignatureCache) Misses() int64 {
	if c == nil {
		return 0
	}
	return c.misses.Load()
}

// ResetStats clears hit and miss counters while retaining cached signature entries.
func (c *SignatureCache) ResetStats() {
	if c == nil {
		return
	}
	c.hits.Store(0)
	c.misses.Store(0)
}

func (c *SignatureCache) lookup(key SignatureCacheKey) (string, bool) {
	if c == nil {
		return "", false
	}
	c.mu.Lock()
	elem, ok := c.entries[key]
	var pubHex string
	if ok {
		c.order.MoveToFront(elem)
		pubHex = elem.Value.(*sigCacheEntry).pubHex
	}
	c.mu.Unlock()
	if ok {
		c.hits.Add(1)
	}
	return pubHex, ok
}

func (c *SignatureCache) verifyJWS(key SignatureCacheKey, parsed *ParsedJWS, pub *ecdsa.PublicKey, wantKid, pubHex string, recordMiss bool) error {
	if c != nil && recordMiss {
		c.misses.Add(1)
	}
	if err := verifyJWSWithKid(parsed, pub, wantKid); err != nil {
		return err
	}
	if c != nil && pubHex != "" {
		c.mu.Lock()
		if elem, ok := c.entries[key]; ok {
			elem.Value.(*sigCacheEntry).pubHex = pubHex
			c.order.MoveToFront(elem)
		} else {
			elem := c.order.PushFront(&sigCacheEntry{key: key, pubHex: pubHex})
			c.entries[key] = elem
			for c.order.Len() > c.maxEntries {
				oldest := c.order.Back()
				if oldest == nil {
					break
				}
				c.order.Remove(oldest)
				delete(c.entries, oldest.Value.(*sigCacheEntry).key)
			}
		}
		c.mu.Unlock()
	}
	return nil
}

// AncestorCredential pairs an ancestor credential identifier with its SD-JWT ending in '~' (no KB-JWT).
type AncestorCredential struct {
	CredentialID string `json:"credentialId"`
	Presentation string `json:"presentation"`
}

// TrustPathEntry pairs a distinct credential issuer DID with T's current DomainAuthorityCredential compact JWS.
type TrustPathEntry struct {
	Issuer              string `json:"issuer"`
	DomainCertification string `json:"domainCertification"`
}

// AccessEvidencePackage models the canonical 7-field verifier input bound to a challenge via KB-JWT.
type AccessEvidencePackage struct {
	Request             AccessRequest        `json:"request"`
	TaskSpec            TaskSpec             `json:"taskSpec"`
	ChallengeID         string               `json:"challengeId"`
	LeafPresentation    string               `json:"leafPresentation"`
	AncestorCredentials []AncestorCredential `json:"ancestorCredentials"`
	Grants              []string             `json:"grants"`
	TrustPaths          []TrustPathEntry     `json:"trustPaths"`
}

// PackageBindings captures all recomputed hashes binding AccessEvidencePackage to KB-JWT.
type PackageBindings struct {
	RequestHash  string `json:"requestHash"`
	ChainHash    string `json:"chainHash"`
	EvidenceHash string `json:"evidenceHash"`
	SDHash       string `json:"sd_hash"`
	LeafPrefix   string `json:"-"`
}

// GradBindingClaim models the `urn:grad:binding` extension object inside KB-JWT payload.
type GradBindingClaim struct {
	ChallengeID  string `json:"challengeId"`
	RequestHash  string `json:"requestHash"`
	ChainHash    string `json:"chainHash"`
	EvidenceHash string `json:"evidenceHash"`
}

// KBJWTClaims models the key-binding JWT payload signed by the leaf holder's authentication key.
type KBJWTClaims struct {
	Aud         string           `json:"aud"`
	Nonce       string           `json:"nonce"`
	IAT         int64            `json:"iat"`
	SDHash      string           `json:"sd_hash"`
	GradBinding GradBindingClaim `json:"urn:grad:binding"`
}

// ChallengeContext carries server-issued challenge bindings checked against KB-JWT.
type ChallengeContext struct {
	ChallengeID string
	Nonce       string
	Audience    string
	IssuedAt    int64
	ExpiresAt   int64
}

// SnapshotView represents an immutable fixed-height ledger state snapshot used for access evidence verification.
type SnapshotView struct {
	Height              uint64
	Now                 time.Time
	ClockError          time.Duration
	ExactIntervalBounds bool
	DeploymentID        string
	ResourceOwner       string
	AuthModeRules       map[string]registry.AuthModeRule
	Root                registry.RootRecord
	Domains             map[string]registry.Domain
	Certifications      map[string]registry.Certification
	Identities          map[string]registry.Identity
	Credentials         map[string]registry.Credential
	Tasks               map[string]registry.Task
	Grants              map[string]registry.Grant
	Links               map[string]registry.IdentityLink
}

// IsIdentityLinkEffective returns true iff linkID exists and is effectively active at the snapshot height and time.
func (s *SnapshotView) IsIdentityLinkEffective(linkID string) bool {
	if s == nil || len(s.Links) == 0 {
		return false
	}
	l, ok := s.Links[linkID]
	if !ok || l.Status != registry.Active || !l.EffectiveActive {
		return false
	}
	now := s.Now.UTC().Unix()
	if now < l.ProposedAt || now >= l.ExpiresAt {
		return false
	}
	srcDom, ok := s.Domains[l.SourceDomain]
	if !ok || srcDom.Status != registry.Active {
		return false
	}
	dstDom, ok := s.Domains[l.TargetDomain]
	if !ok || dstDom.Status != registry.Active {
		return false
	}
	srcID, ok := s.Identities[l.SourceSubject]
	if !ok || srcID.Status != registry.Active || srcID.KeyVersion != l.SourceKeyVersion || srcID.AccountCommitment != l.SourceAccountCommitment {
		return false
	}
	dstID, ok := s.Identities[l.TargetSubject]
	if !ok || dstID.Status != registry.Active || dstID.KeyVersion != l.TargetKeyVersion || dstID.AccountCommitment != l.TargetAccountCommitment {
		return false
	}
	return true
}

// VerifiedEvidenceResult summarizes verified cryptographic bindings recovered from an AccessEvidencePackage.
type VerifiedEvidenceResult struct {
	DIDDocuments         map[string]json.RawMessage
	Bindings             PackageBindings
	LeafCredential       *VerifiedIdentityCredential
	AncestorCreds        map[string]*VerifiedIdentityCredential
	Grants               []*ParsedGrant
	TrustPathCerts       map[string]*DomainAuthorityCredential
	KBClaims             KBJWTClaims
	TaskSpecDigest       string
	EffectiveConstraints Constraints
	RootAuthorityRole    string
}

type evidenceAncEntry struct {
	CredentialID string `json:"credentialId"`
	Digest       string `json:"digest"`
}

type evidenceTrustPathEntry struct {
	Issuer              string `json:"issuer"`
	DomainCertification string `json:"domainCertification"`
}

type evidenceHashInput struct {
	Ancestors  []evidenceAncEntry       `json:"ancestors"`
	Leaf       string                   `json:"leaf"`
	TaskSpec   string                   `json:"taskSpec"`
	TrustPaths []evidenceTrustPathEntry `json:"trustPaths"`
}

// ParseAccessEvidencePackage strictly decodes an AccessEvidencePackage JSON payload, rejecting duplicate keys,
// unknown fields at any level, or oversized inputs.
func ParseAccessEvidencePackage(raw []byte) (*AccessEvidencePackage, error) {
	var pkg AccessEvidencePackage
	if err := DecodeStrictJSON(raw, &pkg); err != nil {
		return nil, err
	}
	return &pkg, nil
}

// ComputeBindings strictly validates structural pre-conditions of pkg and recomputes
// requestHash, chainHash, evidenceHash, and sd_hash.
func (p *AccessEvidencePackage) ComputeBindings(allowZeroDeploymentID bool) (*PackageBindings, error) {
	if p == nil {
		return nil, registry.NewError(ErrCodeInvalidSchema, "nil AccessEvidencePackage")
	}
	if p.LeafPresentation == "" {
		return nil, registry.NewError(ErrCodeInvalidSchema, "AccessEvidencePackage requires non-empty challengeId, leafPresentation, grants, and trustPaths")
	}
	lastTilde := strings.LastIndexByte(p.LeafPresentation, '~')
	if lastTilde <= 0 || lastTilde == len(p.LeafPresentation)-1 {
		return nil, registry.NewError(ErrCodeInvalidSchema, "leafPresentation must contain '~' separator and non-empty KB-JWT")
	}
	leafPrefix := p.LeafPresentation[:lastTilde+1]
	return computePackageBindings(
		&p.Request,
		&p.TaskSpec,
		p.ChallengeID,
		leafPrefix,
		p.Grants,
		p.AncestorCredentials,
		p.TrustPaths,
		allowZeroDeploymentID,
	)
}

func computePackageBindings(
	req *AccessRequest,
	spec *TaskSpec,
	challengeID string,
	leafPrefix string,
	grants []string,
	ancestors []AncestorCredential,
	trustPaths []TrustPathEntry,
	allowZeroDeploymentID bool,
) (*PackageBindings, error) {
	if challengeID == "" || leafPrefix == "" || !strings.HasSuffix(leafPrefix, "~") || len(grants) == 0 || len(trustPaths) == 0 {
		return nil, registry.NewError(ErrCodeInvalidSchema, "AccessEvidencePackage requires non-empty challengeId, leafPresentation, grants, and trustPaths")
	}
	reqHash, err := req.Hash(allowZeroDeploymentID)
	if err != nil {
		return nil, err
	}
	taskDigest, err := spec.Digest()
	if err != nil {
		return nil, err
	}

	grantDigests := make([]string, len(grants))
	for i, g := range grants {
		if g == "" {
			return nil, registry.NewError(ErrCodeInvalidSchema, fmt.Sprintf("grants[%d] empty", i))
		}
		grantDigests[i] = DigestBytes([]byte(g))
	}
	chainHash, err := DigestValueJCS(grantDigests)
	if err != nil {
		return nil, err
	}

	ancEntries := make([]evidenceAncEntry, len(ancestors))
	for i, anc := range ancestors {
		if anc.CredentialID == "" || !strings.HasSuffix(anc.Presentation, "~") {
			return nil, registry.NewError(ErrCodeInvalidSchema, fmt.Sprintf("ancestorCredentials[%d] invalid or missing trailing '~'", i))
		}
		if i > 0 && CompareUTF16(ancestors[i-1].CredentialID, anc.CredentialID) >= 0 {
			return nil, registry.NewError(ErrCodeInvalidSchema, "ancestorCredentials must be sorted ascending without duplicates")
		}
		ancEntries[i] = evidenceAncEntry{
			CredentialID: anc.CredentialID,
			Digest:       DigestBytes([]byte(anc.Presentation)),
		}
	}

	pathEntries := make([]evidenceTrustPathEntry, len(trustPaths))
	for i, tp := range trustPaths {
		if tp.Issuer == "" || tp.DomainCertification == "" {
			return nil, registry.NewError(ErrCodeInvalidSchema, fmt.Sprintf("trustPaths[%d] empty issuer or domainCertification", i))
		}
		if i > 0 && CompareUTF16(trustPaths[i-1].Issuer, tp.Issuer) >= 0 {
			return nil, registry.NewError(ErrCodeInvalidSchema, "trustPaths must be sorted ascending by issuer without duplicates")
		}
		pathEntries[i] = evidenceTrustPathEntry{
			Issuer:              tp.Issuer,
			DomainCertification: DigestBytes([]byte(tp.DomainCertification)),
		}
	}

	leafSum := sha256.Sum256([]byte(leafPrefix))
	sdHash := base64.RawURLEncoding.EncodeToString(leafSum[:])

	evHash, err := DigestValueJCS(evidenceHashInput{
		Ancestors:  ancEntries,
		Leaf:       DigestBytes([]byte(leafPrefix)),
		TaskSpec:   taskDigest,
		TrustPaths: pathEntries,
	})
	if err != nil {
		return nil, err
	}

	return &PackageBindings{
		RequestHash:  reqHash,
		ChainHash:    chainHash,
		EvidenceHash: evHash,
		SDHash:       sdHash,
		LeafPrefix:   leafPrefix,
	}, nil
}

// AssembleAccessEvidencePackage computes package bindings for leafPrefix (ending with '~'),
// signs a KB-JWT with holderPriv/holderAuthKeyID, and only upon full success writes sorted
// slices, challengeId, and `leafPrefix + kbJwt` into pkg. Any failure leaves pkg unmodified.
func AssembleAccessEvidencePackage(
	pkg *AccessEvidencePackage,
	leafPrefix string,
	holderAuthKeyID string,
	holderPriv *ecdsa.PrivateKey,
	challenge ChallengeContext,
	iat int64,
	allowZeroDeploymentID bool,
) (*PackageBindings, string, error) {
	if pkg == nil {
		return nil, "", registry.NewError(ErrCodeInvalidSchema, "nil AccessEvidencePackage")
	}
	if !strings.HasSuffix(leafPrefix, "~") {
		return nil, "", registry.NewError(ErrCodeInvalidSchema, "leafPrefix must end with '~'")
	}
	if err := ValidateNonce(challenge.Nonce); err != nil {
		return nil, "", err
	}
	if challenge.ChallengeID == "" {
		return nil, "", registry.NewError(ErrCodeInvalidSchema, "challengeId required")
	}

	sortedAncestors := slices.Clone(pkg.AncestorCredentials)
	slices.SortFunc(sortedAncestors, func(a, b AncestorCredential) int {
		return CompareUTF16(a.CredentialID, b.CredentialID)
	})
	sortedTrustPaths := slices.Clone(pkg.TrustPaths)
	slices.SortFunc(sortedTrustPaths, func(a, b TrustPathEntry) int {
		return CompareUTF16(a.Issuer, b.Issuer)
	})

	bindings, err := computePackageBindings(
		&pkg.Request,
		&pkg.TaskSpec,
		challenge.ChallengeID,
		leafPrefix,
		pkg.Grants,
		sortedAncestors,
		sortedTrustPaths,
		allowZeroDeploymentID,
	)
	if err != nil {
		return nil, "", err
	}

	aud := challenge.Audience
	if aud == "" {
		aud = pkg.Request.Audience
	}
	kbClaims := KBJWTClaims{
		Aud:    aud,
		Nonce:  challenge.Nonce,
		IAT:    iat,
		SDHash: bindings.SDHash,
		GradBinding: GradBindingClaim{
			ChallengeID:  challenge.ChallengeID,
			RequestHash:  bindings.RequestHash,
			ChainHash:    bindings.ChainHash,
			EvidenceHash: bindings.EvidenceHash,
		},
	}
	kbPayload, err := MarshalJCS(kbClaims)
	if err != nil {
		return nil, "", err
	}
	kbJWT, err := SignCompactJWS(holderPriv, TypeKBJWT, holderAuthKeyID, kbPayload)
	if err != nil {
		return nil, "", err
	}

	// Commit mutations atomically only after all validation and cryptographic signing succeeded.
	pkg.AncestorCredentials = sortedAncestors
	pkg.TrustPaths = sortedTrustPaths
	pkg.ChallengeID = challenge.ChallengeID
	pkg.LeafPresentation = leafPrefix + kbJWT
	return bindings, kbJWT, nil
}

// VerifyAccessEvidencePackage verifies pkg end-to-end against an immutable fixed-height Ledger SnapshotView,
// DIDResolver (with pre-seeded T root), and active ChallengeContext.
func VerifyAccessEvidencePackage(
	ctx context.Context,
	pkg *AccessEvidencePackage,
	snap *SnapshotView,
	dids DIDResolver,
	challenge ChallengeContext,
) (*VerifiedEvidenceResult, error) {
	return VerifyAccessEvidencePackageWithCache(ctx, pkg, snap, dids, challenge, nil)
}

type evidenceVerifySession struct {
	ctx            context.Context
	pkg            *AccessEvidencePackage
	snap           *SnapshotView
	dids           DIDResolver
	challenge      ChallengeContext
	cache          *SignatureCache
	operators      *OperatorRegistry
	now            time.Time
	margin         time.Duration
	intervalMargin time.Duration

	documents        map[string]json.RawMessage
	bindings         *PackageBindings
	rootPub          *ecdsa.PublicKey
	task             registry.Task
	taskSpec         *TaskSpec
	taskDigest       string
	parsedGrants     []*ParsedGrant
	leafVerCred      *VerifiedIdentityCredential
	leafHolderID     *registry.Identity
	ancestorVerCreds map[string]*VerifiedIdentityCredential
	credByID         map[string]*VerifiedIdentityCredential
	credIssuerMap    map[string]*registry.Identity
	credHolderMap    map[string]*registry.Identity
	trustByIssuer    map[string]*DomainAuthorityCredential
	kbClaims         KBJWTClaims
}

// InactiveGrantError identifies the anchored grant that failed the state check.
type InactiveGrantError struct {
	GrantID string
	cause   error
}

func (e *InactiveGrantError) Error() string { return e.cause.Error() }
func (e *InactiveGrantError) Unwrap() error { return e.cause }

// VerifyAccessEvidencePackageWithCache verifies pkg end-to-end against an immutable fixed-height Ledger SnapshotView,
// using cache solely to avoid repeated static ECDSA JWS math while always enforcing dynamic ledger state.
func VerifyAccessEvidencePackageWithCache(
	ctx context.Context,
	pkg *AccessEvidencePackage,
	snap *SnapshotView,
	dids DIDResolver,
	challenge ChallengeContext,
	cache *SignatureCache,
) (*VerifiedEvidenceResult, error) {
	return (*OperatorRegistry)(nil).VerifyAccessEvidencePackage(ctx, pkg, snap, dids, challenge, cache)
}

// VerifyAccessEvidencePackage verifies access evidence using the standard and
// registered custom operators. The optional cache only skips static signature math.
func (r *OperatorRegistry) VerifyAccessEvidencePackage(
	ctx context.Context,
	pkg *AccessEvidencePackage,
	snap *SnapshotView,
	dids DIDResolver,
	challenge ChallengeContext,
	cache *SignatureCache,
) (*VerifiedEvidenceResult, error) {
	if pkg == nil || snap == nil || dids == nil {
		return nil, registry.NewError(ErrCodeInvalidSchema, "package, snapshot, and DID resolver are required")
	}
	if !IsHexDigest(snap.DeploymentID, false) {
		return nil, registry.NewError(ErrCodeInvalidSchema, "snapshot deploymentId must be non-zero 64-hex")
	}
	if err := ValidateNonce(challenge.Nonce); err != nil {
		return nil, err
	}
	if challenge.ChallengeID == "" || pkg.ChallengeID != challenge.ChallengeID {
		return nil, registry.NewError(ErrCodeChallengeMismatch, fmt.Sprintf("package challengeId %q != %q", pkg.ChallengeID, challenge.ChallengeID))
	}

	sess := r.newEvidenceSession(ctx, snap, dids, cache)
	sess.pkg, sess.challenge = pkg, challenge

	if err := sess.verifyRequestAndChallengeBinding(); err != nil {
		return nil, err
	}
	if err := sess.verifyGrantChainAndRoot(pkg.Grants); err != nil {
		return nil, err
	}
	if err := checkRequestInGrant(&pkg.Request, &sess.parsedGrants[len(sess.parsedGrants)-1].Claims); err != nil {
		return nil, err
	}
	if err := sess.verifyCredentialAndDisclosures(pkg.Request.Actor, pkg.LeafPresentation, pkg.AncestorCredentials, true); err != nil {
		return nil, err
	}
	if err := sess.verifyTrustPaths(pkg.TrustPaths); err != nil {
		return nil, err
	}
	if err := sess.verifyKBJWTBinding(); err != nil {
		return nil, err
	}

	rootAuthorityRole := ""
	if rc := sess.credByID[sess.parsedGrants[0].Claims.IssuerCredentialID]; rc != nil {
		rootAuthorityRole = rc.Role
	}

	return &VerifiedEvidenceResult{
		DIDDocuments:         sess.documents,
		Bindings:             *sess.bindings,
		LeafCredential:       sess.leafVerCred,
		AncestorCreds:        sess.ancestorVerCreds,
		Grants:               sess.parsedGrants,
		TrustPathCerts:       sess.trustByIssuer,
		KBClaims:             sess.kbClaims,
		TaskSpecDigest:       sess.taskDigest,
		EffectiveConstraints: cloneConstraints(sess.parsedGrants[len(sess.parsedGrants)-1].Claims.Constraints),
		RootAuthorityRole:    rootAuthorityRole,
	}, nil
}

func (r *OperatorRegistry) newEvidenceSession(ctx context.Context, snap *SnapshotView, dids DIDResolver, cache *SignatureCache) *evidenceVerifySession {
	margin := snap.ClockError
	if margin <= 0 {
		margin = registry.ClockError
	}
	intervalMargin := margin
	if snap.ExactIntervalBounds {
		intervalMargin = 0
	}
	now := snap.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return &evidenceVerifySession{
		ctx: ctx, snap: snap, dids: dids, cache: cache, operators: r,
		now: now, margin: margin, intervalMargin: intervalMargin,
		documents: make(map[string]json.RawMessage),
	}
}

// DelegationEvidence carries material for the recipient of an anchored grant.
type DelegationEvidence struct {
	TaskID              string               `json:"taskId"`
	TaskSpec            TaskSpec             `json:"taskSpec"`
	Holder              string               `json:"holder"`
	HolderPresentation  string               `json:"holderPresentation"`
	AncestorCredentials []AncestorCredential `json:"ancestorCredentials"`
	Grants              []string             `json:"grants"`
	TrustPaths          []TrustPathEntry     `json:"trustPaths"`
}

// VerifyDelegation verifies received delegation material at the supplied fixed
// height. The caller authenticates the recipient through a controlled delivery
// channel. Proof of possession remains required for a subsequent access request.
func (r *OperatorRegistry) VerifyDelegation(ctx context.Context, evidence DelegationEvidence, snap *SnapshotView, dids DIDResolver) ([]*ParsedGrant, error) {
	if snap == nil || dids == nil || !IsHexDigest(snap.DeploymentID, false) {
		return nil, registry.NewError(ErrCodeInvalidSchema, "snapshot and DID resolver are required")
	}
	session := r.newEvidenceSession(ctx, snap, dids, nil)
	if err := session.verifyTask(evidence.TaskID, &evidence.TaskSpec); err != nil {
		return nil, err
	}
	if err := session.verifyGrantChainAndRoot(evidence.Grants); err != nil {
		return nil, err
	}
	if err := session.verifyCredentialAndDisclosures(evidence.Holder, evidence.HolderPresentation, evidence.AncestorCredentials, false); err != nil {
		return nil, err
	}
	if err := session.verifyTrustPaths(evidence.TrustPaths); err != nil {
		return nil, err
	}
	return session.parsedGrants, nil
}

// Stage 1: Recompute package bindings, verify offline T root, and check Task/TaskSpec containment.
func (v *evidenceVerifySession) verifyRequestAndChallengeBinding() error {
	bindings, err := v.pkg.ComputeBindings(false)
	if err != nil {
		return err
	}
	if v.pkg.Request.DeploymentID != v.snap.DeploymentID {
		return registry.NewError(ErrCodeBindingMismatch, fmt.Sprintf("request deploymentId %q != snapshot %q", v.pkg.Request.DeploymentID, v.snap.DeploymentID))
	}
	v.bindings = bindings

	if err := v.verifyTask(v.pkg.Request.TaskID, &v.pkg.TaskSpec); err != nil {
		return err
	}

	if v.task.Mode != v.pkg.Request.AuthorizationMode {
		msg := fmt.Sprintf("request authorizationMode %q mismatches anchored task mode %q", v.pkg.Request.AuthorizationMode, v.task.Mode)
		return registry.NewErrorWithAliases(ErrCodeAuthorizationModeMismatch, msg, ErrCodeGrantChainInvalid)
	}
	if v.task.Domain != v.pkg.Request.PrincipalDomain {
		return registry.NewError(ErrCodeGrantChainInvalid, "request principalDomain mismatches anchored task")
	}
	if err := v.checkRequestInTaskSpec(); err != nil {
		return err
	}
	return nil
}

func (v *evidenceVerifySession) verifyTask(taskID string, spec *TaskSpec) error {

	rootDoc, rootPub, err := v.dids.ResolvePreseededKey(v.snap.Root.DID, v.snap.Root.KeyID, v.snap.Root.KeyVersion, KeyPurposeAssertionMethod, v.snap.Root.PublicKey)
	if err != nil {
		return err
	}
	v.rootPub = rootPub
	v.documents[v.snap.Root.DID], _ = json.Marshal(rootDoc)

	task, ok := v.snap.Tasks[taskID]
	if !ok {
		return registry.NewError(ErrCodeGrantChainInvalid, fmt.Sprintf("task %q not found at snapshot height %d", taskID, v.snap.Height))
	}
	if task.Status != registry.Active {
		msg := fmt.Sprintf("task %q status %q != ACTIVE at height %d", task.ID, task.Status, v.snap.Height)
		return registry.NewErrorWithAliases(ErrCodeTaskInactive, msg, ErrCodeGrantChainInvalid)
	}
	if task.DeploymentID != v.snap.DeploymentID || !task.Interval.Current(v.now, v.intervalMargin) {
		return registry.NewError(ErrCodeGrantChainInvalid, fmt.Sprintf("task %q inactive or expired at height %d", task.ID, v.snap.Height))
	}
	taskDigest, err := spec.Digest()
	if err != nil {
		return err
	}
	if task.Digest != taskDigest {
		return registry.NewError(ErrCodeBindingMismatch, fmt.Sprintf("taskSpecDigest %s mismatches anchored %s", taskDigest, task.Digest))
	}
	creator, registered := v.snap.Identities[task.Creator]
	if !registered || creator.KeyVersion != task.CreatorKeyVersion {
		return registry.NewError(ErrCodeGrantChainInvalid, "task creator key version is no longer current")
	}
	if creatorCred, ok := v.snap.Credentials[task.CreatorCredential]; !ok ||
		creatorCred.DeploymentID != v.snap.DeploymentID || creatorCred.Type != CredentialTypeEnterpriseIdentity ||
		creatorCred.Status != registry.Active || !creatorCred.Interval.Current(v.now, v.intervalMargin) ||
		creatorCred.Subject != task.Creator || creatorCred.SubjectKeyVersion != task.CreatorKeyVersion {
		return registry.NewError(ErrCodeGrantChainInvalid, fmt.Sprintf("task creator credential %q invalid or inactive", task.CreatorCredential))
	}

	v.task, v.taskSpec = task, spec
	v.taskDigest = taskDigest
	return nil
}

// Stage 2: Verify grant JWS signatures, on-chain anchors, monotonic chain attenuation, and root authority.
func (v *evidenceVerifySession) verifyGrantChainAndRoot(grants []string) error {
	if len(grants) == 0 || len(grants) > MaxGrantDepth+1 {
		return registry.NewError(ErrCodeGrantChainInvalid, "invalid delegation path length")
	}
	parsedGrants := make([]*ParsedGrant, len(grants))
	for i, gRaw := range grants {
		prelim, err := ParseCompactJWS(gRaw, TypeGrantJWS)
		if err != nil {
			return err
		}
		var claims GrantClaims
		if err := DecodeStrictJSON(prelim.PayloadBytes, &claims); err != nil {
			return err
		}
		grantCacheKey := SignatureCacheKey{
			MaterialDigest: prelim.Digest,
			Alg:            prelim.Header.Alg,
			KeyID:          prelim.Header.Kid,
			KeyVersion:     claims.IssuerKeyVersion,
		}
		cachedGrantPub, grantCached := v.cache.lookup(grantCacheKey)

		issuerID, ok := v.snap.Identities[claims.Issuer]
		if !ok || issuerID.DeploymentID != v.snap.DeploymentID {
			return registry.NewError(ErrCodeGrantChainInvalid, fmt.Sprintf("grant[%d] issuer identity %q missing", i, claims.Issuer))
		}
		if issuerID.Status != registry.Active {
			msg := fmt.Sprintf("grant[%d] issuer identity %q status %q != ACTIVE", i, claims.Issuer, issuerID.Status)
			return registry.NewErrorWithAliases(ErrCodeIdentityInactive, msg, ErrCodeGrantChainInvalid)
		}
		if issuerID.KeyVersion != claims.IssuerKeyVersion {
			msg := fmt.Sprintf("grant[%d] issuerKeyVersion %d != registered %d", i, claims.IssuerKeyVersion, issuerID.KeyVersion)
			return registry.NewErrorWithAliases(ErrCodeKeyVersionStale, msg, ErrCodeGrantChainInvalid)
		}
		issuerDom, ok := v.snap.Domains[issuerID.Domain]
		if !ok {
			return registry.NewError(ErrCodeDomainCertificationInvalid, fmt.Sprintf("grant[%d] issuer domain %q missing", i, issuerID.Domain))
		}
		if issuerDom.Status != registry.Active {
			msg := fmt.Sprintf("grant[%d] issuer domain %q status %q != ACTIVE", i, issuerID.Domain, issuerDom.Status)
			return registry.NewErrorWithAliases(ErrCodeDomainInactive, msg, ErrCodeDomainCertificationInvalid)
		}
		if issuerID.KeyID != "" && prelim.Header.Kid != issuerID.KeyID {
			return registry.NewError(ErrCodeDIDDocumentMismatch, fmt.Sprintf("grant[%d] kid %q mismatches registered %q", i, prelim.Header.Kid, issuerID.KeyID))
		}
		issuerDoc, issuerPub, _, err := v.dids.ResolveDID(v.ctx, issuerID.ID, DIDResolutionExpectation{
			ExpectedDigest:       issuerID.DocumentDigest,
			ExpectedKeyID:        prelim.Header.Kid,
			ExpectedKeyVersion:   issuerID.KeyVersion,
			ExpectedPublicKeyHex: issuerID.PublicKey,
			RequiredPurpose:      KeyPurposeAssertionMethod,
		})
		if err != nil {
			return err
		}
		v.documents[issuerID.ID], _ = json.Marshal(issuerDoc)
		if !grantCached || cachedGrantPub != issuerID.PublicKey {
			if err := v.cache.verifyJWS(grantCacheKey, prelim, issuerPub, prelim.Header.Kid, issuerID.PublicKey, !grantCached); err != nil {
				return err
			}
		}
		if err := v.operators.ValidateGrant(&claims); err != nil {
			return err
		}
		if !strings.HasPrefix(prelim.Header.Kid, claims.Issuer+"#") {
			return registry.NewError(ErrCodeDIDDocumentMismatch, fmt.Sprintf("grant kid %q does not belong to issuer %q", prelim.Header.Kid, claims.Issuer))
		}
		pg := &ParsedGrant{
			Raw:    gRaw,
			Digest: prelim.Digest,
			KeyID:  prelim.Header.Kid,
			Claims: claims,
		}
		onChainGrant, ok := v.snap.Grants[pg.Claims.ID]
		if !ok || onChainGrant.DeploymentID != v.snap.DeploymentID || !onChainGrant.Interval.Current(v.now, v.intervalMargin) {
			return registry.NewError(ErrCodeGrantChainInvalid, fmt.Sprintf("grant %q missing or expired at snapshot height %d", pg.Claims.ID, v.snap.Height))
		}
		if onChainGrant.Status != registry.Active {
			if i < len(grants)-1 {
				msg := fmt.Sprintf("ancestor grant %q status %q != ACTIVE at snapshot height %d", pg.Claims.ID, onChainGrant.Status, v.snap.Height)
				return &InactiveGrantError{pg.Claims.ID, registry.NewErrorWithAliases(ErrCodeAncestorInactive, msg, ErrCodeGrantChainInvalid)}
			}
			msg := fmt.Sprintf("grant %q status %q != ACTIVE at snapshot height %d", pg.Claims.ID, onChainGrant.Status, v.snap.Height)
			return &InactiveGrantError{pg.Claims.ID, registry.NewErrorWithAliases(ErrCodeGrantInactive, msg, ErrCodeGrantChainInvalid)}
		}
		if err := matchGrantAnchor(&pg.Claims, pg.Digest, onChainGrant); err != nil {
			return err
		}
		parsedGrants[i] = pg
	}
	if err := v.operators.VerifyGrantChain(parsedGrants); err != nil {
		return err
	}

	rootGrant := parsedGrants[0]
	rule, registered := v.snap.AuthModeRules[rootGrant.Claims.AuthorizationMode]
	if !registered || rule.ModeID != rootGrant.Claims.AuthorizationMode {
		return registry.NewError(ErrCodeAuthorizationModeMismatch, "root authorization mode is not registered")
	}
	if rootGrant.Claims.TaskID != v.task.ID || rootGrant.Claims.ResourceID != v.task.Resource ||
		rootGrant.Claims.PrincipalDomain != v.task.Domain || rootGrant.Claims.TaskSpecDigest != v.task.Digest {
		return registry.NewError(ErrCodeGrantChainInvalid, "root grant task, task digest, resource or domain mismatches anchored task")
	}
	if rootGrant.Claims.AuthorizationMode != v.task.Mode {
		msg := fmt.Sprintf("root grant authorizationMode %q mismatches anchored task mode %q", rootGrant.Claims.AuthorizationMode, v.task.Mode)
		return registry.NewErrorWithAliases(ErrCodeAuthorizationModeMismatch, msg, ErrCodeGrantChainInvalid)
	}
	issuer := v.snap.Identities[rootGrant.Claims.Issuer]
	grantee := v.snap.Identities[rootGrant.Claims.Grantee]
	principal := v.snap.Domains[rootGrant.Claims.PrincipalDomain]
	if !rule.AllowsRoot(v.task, issuer, grantee, principal, v.snap.ResourceOwner) {
		return registry.NewError(ErrCodeRootAuthorityInvalid, "root grant issuer or grantee is not eligible under the registered rule")
	}
	if !isSubset(rootGrant.Claims.Resources, v.taskSpec.Resources) || !isSubset(rootGrant.Claims.Actions, v.taskSpec.Actions) {
		return registry.NewError(ErrCodeGrantChainInvalid, "root grant resources or actions exceed the task spec")
	}
	if !rootGrant.Claims.NBFWithin(v.task.Interval) {
		return registry.NewError(ErrCodeGrantChainInvalid, "root grant validity window exceeds anchored task interval")
	}
	v.parsedGrants = parsedGrants
	return nil
}

// Stage 3: Verify exact referenced SD-JWT credentials, disclosures, ledger anchors, and grant bindings.
func (v *evidenceVerifySession) verifyCredentialAndDisclosures(holder, leaf string, ancestors []AncestorCredential, requireKB bool) error {
	leafGrant := v.parsedGrants[len(v.parsedGrants)-1]
	leafCredID := leafGrant.Claims.GranteeCredentialID
	expectedAncSet := make(map[string]struct{})
	for _, g := range v.parsedGrants {
		if g.Claims.IssuerCredentialID != leafCredID {
			expectedAncSet[g.Claims.IssuerCredentialID] = struct{}{}
		}
		if g.Claims.GranteeCredentialID != leafCredID {
			expectedAncSet[g.Claims.GranteeCredentialID] = struct{}{}
		}
	}
	expectedAncIDs := make([]string, 0, len(expectedAncSet))
	for id := range expectedAncSet {
		expectedAncIDs = append(expectedAncIDs, id)
	}
	slices.SortFunc(expectedAncIDs, CompareUTF16)

	actualAncIDs := make([]string, len(ancestors))
	for i, anc := range ancestors {
		actualAncIDs[i] = anc.CredentialID
	}
	if !slices.Equal(actualAncIDs, expectedAncIDs) {
		return registry.NewError(ErrCodeGrantChainInvalid, fmt.Sprintf("ancestorCredentials %v mismatch required referenced set %v", actualAncIDs, expectedAncIDs))
	}

	leafVerCred, leafIssuerID, leafHolderID, err := v.verifyOneSDJWT(leaf, requireKB)
	if err != nil {
		return err
	}
	if leafVerCred.Claims.ID != leafCredID || leafVerCred.Claims.Sub != holder || leafVerCred.Claims.AppKeyVersion != leafGrant.Claims.GranteeKeyVersion {
		return registry.NewError(ErrCodeHolderMismatch, "leafPresentation subject/credentialId mismatches actor or leaf grant grantee")
	}

	credByID := map[string]*VerifiedIdentityCredential{leafVerCred.Claims.ID: leafVerCred}
	credIssuerMap := map[string]*registry.Identity{leafVerCred.Claims.ID: leafIssuerID}
	credHolderMap := map[string]*registry.Identity{leafVerCred.Claims.ID: leafHolderID}
	ancestorVerCreds := make(map[string]*VerifiedIdentityCredential, len(ancestors))

	for _, anc := range ancestors {
		vc, issID, holdID, err := v.verifyOneSDJWT(anc.Presentation, false)
		if err != nil {
			return err
		}
		if vc.Claims.ID != anc.CredentialID {
			return registry.NewError(ErrCodeBindingMismatch, fmt.Sprintf("ancestorCredentials label %q mismatches signed id %q", anc.CredentialID, vc.Claims.ID))
		}
		ancestorVerCreds[anc.CredentialID] = vc
		credByID[vc.Claims.ID] = vc
		credIssuerMap[vc.Claims.ID] = issID
		credHolderMap[vc.Claims.ID] = holdID
	}

	for i, g := range v.parsedGrants {
		ic, okIC := credByID[g.Claims.IssuerCredentialID]
		gc, okGC := credByID[g.Claims.GranteeCredentialID]
		if !okIC || !okGC {
			return registry.NewError(ErrCodeGrantChainInvalid, fmt.Sprintf("grant[%d] credential reference missing from package", i))
		}
		if ic.Claims.Sub != g.Claims.Issuer || ic.Claims.AppKeyVersion != g.Claims.IssuerKeyVersion {
			return registry.NewError(ErrCodeGrantChainInvalid, fmt.Sprintf("grant[%d] issuer mismatches %q", i, ic.Claims.ID))
		}
		if gc.Claims.Sub != g.Claims.Grantee || gc.Claims.AppKeyVersion != g.Claims.GranteeKeyVersion {
			return registry.NewError(ErrCodeGrantChainInvalid, fmt.Sprintf("grant[%d] grantee mismatches %q", i, gc.Claims.ID))
		}
		if g.Claims.NBF < ic.Claims.NBF || g.Claims.EXP > ic.Claims.EXP || g.Claims.NBF < gc.Claims.NBF || g.Claims.EXP > gc.Claims.EXP {
			return registry.NewError(ErrCodeGrantChainInvalid, fmt.Sprintf("grant[%d] interval exceeds credential validity window", i))
		}
	}

	v.leafVerCred = leafVerCred
	v.leafHolderID = leafHolderID
	v.ancestorVerCreds = ancestorVerCreds
	v.credByID = credByID
	v.credIssuerMap = credIssuerMap
	v.credHolderMap = credHolderMap
	return nil
}

func (v *evidenceVerifySession) verifyOneSDJWT(sdJWT string, requireKB bool) (*VerifiedIdentityCredential, *registry.Identity, *registry.Identity, error) {
	issuerPart, disclosures, kbJWT, err := splitAndCheckSDJWT(sdJWT, requireKB)
	if err != nil {
		return nil, nil, nil, err
	}
	prelim, err := ParseCompactJWS(issuerPart, TypeSDJWT)
	if err != nil {
		return nil, nil, nil, err
	}
	var prelimClaims EnterpriseIdentityCredential
	if err := DecodeStrictJSON(prelim.PayloadBytes, &prelimClaims); err != nil {
		return nil, nil, nil, err
	}
	vcCacheKey := SignatureCacheKey{
		MaterialDigest: prelim.Digest,
		Alg:            prelim.Header.Alg,
		KeyID:          prelim.Header.Kid,
		KeyVersion:     prelimClaims.IssuerKeyVersion,
	}
	cachedVCPub, vcCached := v.cache.lookup(vcCacheKey)

	issuerID, ok := v.snap.Identities[prelimClaims.Issuer]
	if !ok || issuerID.DeploymentID != v.snap.DeploymentID {
		return nil, nil, nil, registry.NewError(ErrCodeIssuerScopeInvalid, fmt.Sprintf("credential issuer %q missing", prelimClaims.Issuer))
	}
	if issuerID.Status != registry.Active {
		msg := fmt.Sprintf("credential issuer %q status %q != ACTIVE", prelimClaims.Issuer, issuerID.Status)
		return nil, nil, nil, registry.NewErrorWithAliases(ErrCodeIdentityInactive, msg, ErrCodeIssuerScopeInvalid)
	}
	if issuerID.KeyVersion != prelimClaims.IssuerKeyVersion {
		msg := fmt.Sprintf("credential issuer %q keyVersion %d != registered %d", prelimClaims.Issuer, prelimClaims.IssuerKeyVersion, issuerID.KeyVersion)
		return nil, nil, nil, registry.NewErrorWithAliases(ErrCodeKeyVersionStale, msg, ErrCodeIssuerScopeInvalid)
	}
	holderID, ok := v.snap.Identities[prelimClaims.Sub]
	if !ok || holderID.DeploymentID != v.snap.DeploymentID {
		return nil, nil, nil, registry.NewError(ErrCodeHolderMismatch, fmt.Sprintf("credential holder %q missing", prelimClaims.Sub))
	}
	if holderID.Status != registry.Active {
		msg := fmt.Sprintf("credential holder %q status %q != ACTIVE", prelimClaims.Sub, holderID.Status)
		return nil, nil, nil, registry.NewErrorWithAliases(ErrCodeIdentityInactive, msg, ErrCodeHolderMismatch)
	}
	if holderID.KeyVersion != prelimClaims.AppKeyVersion {
		msg := fmt.Sprintf("credential holder %q appKeyVersion %d != registered %d", prelimClaims.Sub, prelimClaims.AppKeyVersion, holderID.KeyVersion)
		return nil, nil, nil, registry.NewErrorWithAliases(ErrCodeKeyVersionStale, msg, ErrCodeHolderMismatch)
	}
	if issuerID.KeyID != "" && prelim.Header.Kid != issuerID.KeyID {
		return nil, nil, nil, registry.NewError(ErrCodeDIDDocumentMismatch, fmt.Sprintf("credential issuer kid %q mismatches registered %q", prelim.Header.Kid, issuerID.KeyID))
	}
	issuerDoc, issuerPub, _, err := v.dids.ResolveDID(v.ctx, issuerID.ID, DIDResolutionExpectation{
		ExpectedDigest:       issuerID.DocumentDigest,
		ExpectedKeyID:        prelim.Header.Kid,
		ExpectedKeyVersion:   issuerID.KeyVersion,
		ExpectedPublicKeyHex: issuerID.PublicKey,
		RequiredPurpose:      KeyPurposeAssertionMethod,
	})
	if err != nil {
		return nil, nil, nil, err
	}
	v.documents[issuerID.ID], _ = json.Marshal(issuerDoc)
	if !vcCached || cachedVCPub != issuerID.PublicKey {
		if err := v.cache.verifyJWS(vcCacheKey, prelim, issuerPub, prelim.Header.Kid, issuerID.PublicKey, !vcCached); err != nil {
			return nil, nil, nil, err
		}
	}
	verCred, err := verifyDecodedSDJWTPayloadAndDisclosures(sdJWT, prelim, prelimClaims, disclosures, kbJWT, holderID.PublicKey)
	if err != nil {
		return nil, nil, nil, err
	}
	chainCred, ok := v.snap.Credentials[verCred.Claims.ID]
	if !ok || verCred.Claims.DeploymentID != v.snap.DeploymentID || chainCred.DeploymentID != v.snap.DeploymentID ||
		chainCred.Type != CredentialTypeEnterpriseIdentity || chainCred.Status != registry.Active || !chainCred.Interval.Current(v.now, v.intervalMargin) {
		return nil, nil, nil, registry.NewError(ErrCodeCredentialStatusInvalid, fmt.Sprintf("credential %q missing, inactive, or expired on ledger", verCred.Claims.ID))
	}
	if chainCred.Digest != verCred.AnchorDigest {
		return nil, nil, nil, registry.NewError(ErrCodeBindingMismatch, fmt.Sprintf("credential %q issuer-signed JWT digest mismatches ledger anchor", verCred.Claims.ID))
	}
	if chainCred.Issuer != verCred.Claims.Issuer || chainCred.Subject != verCred.Claims.Sub ||
		chainCred.IssuerKeyVersion != verCred.Claims.IssuerKeyVersion || chainCred.SubjectKeyVersion != verCred.Claims.AppKeyVersion ||
		chainCred.NBF != verCred.Claims.NBF || chainCred.EXP != verCred.Claims.EXP {
		return nil, nil, nil, registry.NewError(ErrCodeBindingMismatch, fmt.Sprintf("credential %q claims mismatch anchored metadata", verCred.Claims.ID))
	}
	if verCred.Domain != holderID.Domain {
		return nil, nil, nil, registry.NewError(ErrCodeHolderMismatch, fmt.Sprintf("credential %q disclosed domain %q mismatches registered %q", verCred.Claims.ID, verCred.Domain, holderID.Domain))
	}
	for name := range verCred.Disclosed {
		if !slices.Contains(chainCred.ClaimNames, name) {
			return nil, nil, nil, registry.NewError(ErrCodeIssuerScopeInvalid, fmt.Sprintf("credential %q disclosed unauthorized claim %q", verCred.Claims.ID, name))
		}
	}
	return verCred, &issuerID, &holderID, nil
}

// Stage 4: Verify TrustPaths cover the exact set of distinct issuers and their active domain certifications.
func (v *evidenceVerifySession) verifyTrustPaths(paths []TrustPathEntry) error {
	distinctIssuersSet := make(map[string]struct{})
	for _, vc := range v.credByID {
		distinctIssuersSet[vc.Claims.Issuer] = struct{}{}
	}
	wantIssuers := make([]string, 0, len(distinctIssuersSet))
	for iss := range distinctIssuersSet {
		wantIssuers = append(wantIssuers, iss)
	}
	slices.SortFunc(wantIssuers, CompareUTF16)

	gotIssuers := make([]string, len(paths))
	for i, tp := range paths {
		gotIssuers[i] = tp.Issuer
	}
	if !slices.Equal(gotIssuers, wantIssuers) {
		return registry.NewError(ErrCodeIssuerScopeInvalid, fmt.Sprintf("trustPaths issuers %v mismatch credential issuers %v", gotIssuers, wantIssuers))
	}

	trustByIssuer := make(map[string]*DomainAuthorityCredential, len(paths))
	certDigestCache := make(map[string]string)

	for _, tp := range paths {
		prelimCert, err := ParseCompactJWS(tp.DomainCertification, TypeDomainAuthorityJWS)
		if err != nil {
			return err
		}
		var parsedCert DomainAuthorityCredential
		if err := DecodeStrictJSON(prelimCert.PayloadBytes, &parsedCert); err != nil {
			return err
		}
		if v.snap.Root.KeyID != "" && prelimCert.Header.Kid != v.snap.Root.KeyID {
			return registry.NewError(ErrCodeDIDDocumentMismatch, fmt.Sprintf("domain certification kid %q mismatches pinned root %q", prelimCert.Header.Kid, v.snap.Root.KeyID))
		}
		certCacheKey := SignatureCacheKey{
			MaterialDigest: prelimCert.Digest,
			Alg:            prelimCert.Header.Alg,
			KeyID:          prelimCert.Header.Kid,
			KeyVersion:     parsedCert.IssuerKeyVersion,
		}
		cachedCertPub, certCached := v.cache.lookup(certCacheKey)
		if !certCached || cachedCertPub != v.snap.Root.PublicKey {
			if err := v.cache.verifyJWS(certCacheKey, prelimCert, v.rootPub, v.snap.Root.KeyID, v.snap.Root.PublicKey, !certCached); err != nil {
				return err
			}
		}
		if err := parsedCert.ValidateStructure(); err != nil {
			return err
		}
		if parsedCert.Issuer != "" && !strings.HasPrefix(prelimCert.Header.Kid, parsedCert.Issuer+"#") {
			return registry.NewError(ErrCodeDIDDocumentMismatch, fmt.Sprintf("JWS kid %q does not belong to issuer %q", prelimCert.Header.Kid, parsedCert.Issuer))
		}
		certDigest := prelimCert.Digest
		if prevDigest, seen := certDigestCache[parsedCert.ID]; seen && prevDigest != certDigest {
			return registry.NewError(ErrCodeDomainCertificationInvalid, fmt.Sprintf("conflicting certification bytes for %q", parsedCert.ID))
		}
		certDigestCache[parsedCert.ID] = certDigest

		dom, ok := v.snap.Domains[parsedCert.CredentialSubject.DomainID]
		if !ok || dom.DeploymentID != v.snap.DeploymentID {
			return registry.NewError(ErrCodeDomainCertificationInvalid, fmt.Sprintf("domain %q missing or deployment mismatch", parsedCert.CredentialSubject.DomainID))
		}
		if dom.Status != registry.Active {
			msg := fmt.Sprintf("domain %q status %q != ACTIVE", dom.ID, dom.Status)
			return registry.NewErrorWithAliases(ErrCodeDomainInactive, msg, ErrCodeDomainCertificationInvalid)
		}
		if dom.Certification != parsedCert.ID {
			return registry.NewError(ErrCodeDomainCertificationInvalid, fmt.Sprintf("domain %q certification %q mismatches %q", dom.ID, dom.Certification, parsedCert.ID))
		}
		certAnchor, ok := v.snap.Certifications[parsedCert.ID]
		if !ok || certAnchor.DeploymentID != v.snap.DeploymentID || certAnchor.Status != registry.Active || !certAnchor.Interval.Current(v.now, v.intervalMargin) {
			return registry.NewError(ErrCodeDomainCertificationInvalid, fmt.Sprintf("on-chain certification %q missing, inactive, or expired", parsedCert.ID))
		}
		if err := parsedCert.VerifyAgainstChain(certDigest, DomainAnchorState{
			DeploymentID:       v.snap.DeploymentID,
			RootDID:            v.snap.Root.DID,
			RootKeyVersion:     v.snap.Root.KeyVersion,
			DomainID:           dom.ID,
			DomainDID:          dom.DID,
			DomainIssuers:      dom.Issuers,
			CertificationID:    certAnchor.ID,
			CertificationNBF:   certAnchor.NBF,
			CertificationEXP:   certAnchor.EXP,
			CertificationDig:   certAnchor.Digest,
			CertificationScope: certAnchor.Scopes,
		}); err != nil {
			return err
		}
		certCopy := parsedCert
		trustByIssuer[tp.Issuer] = &certCopy
	}

	for credID, vc := range v.credByID {
		domCert, ok := trustByIssuer[vc.Claims.Issuer]
		if !ok {
			return registry.NewError(ErrCodeIssuerScopeInvalid, fmt.Sprintf("missing trustPath for issuer %q", vc.Claims.Issuer))
		}
		issuerID := v.credIssuerMap[credID]
		holderID := v.credHolderMap[credID]
		if issuerID.Domain != domCert.CredentialSubject.DomainID || holderID.Domain != domCert.CredentialSubject.DomainID {
			return registry.NewError(ErrCodeIssuerScopeInvalid, fmt.Sprintf("credential %q issuer/holder domains must belong to certified domain %q", credID, domCert.CredentialSubject.DomainID))
		}
		disclosedNames := make([]string, 0, len(vc.Disclosed))
		for name := range vc.Disclosed {
			disclosedNames = append(disclosedNames, name)
		}
		if _, err := domCert.FindIssuerScope(vc.Claims.Issuer, vc.Claims.IssuerKeyVersion, CredentialTypeEnterpriseIdentity, disclosedNames); err != nil {
			return err
		}
	}

	v.trustByIssuer = trustByIssuer
	return nil
}

// Stage 5: Verify KB-JWT signature against actor authentication key and recomputed package bindings.
func (v *evidenceVerifySession) verifyKBJWTBinding() error {
	parsedKB, err := ParseCompactJWS(v.leafVerCred.KBJWT, TypeKBJWT)
	if err != nil {
		return err
	}
	if v.leafHolderID.KeyID != "" && parsedKB.Header.Kid != v.leafHolderID.KeyID {
		return registry.NewError(ErrCodeDIDDocumentMismatch, fmt.Sprintf("KB-JWT kid %q mismatches registered %q", parsedKB.Header.Kid, v.leafHolderID.KeyID))
	}
	actorDoc, actorAuthPub, _, err := v.dids.ResolveDID(v.ctx, v.leafHolderID.ID, DIDResolutionExpectation{
		ExpectedDigest:       v.leafHolderID.DocumentDigest,
		ExpectedKeyID:        parsedKB.Header.Kid,
		ExpectedKeyVersion:   v.leafHolderID.KeyVersion,
		ExpectedPublicKeyHex: v.leafHolderID.PublicKey,
		RequiredPurpose:      KeyPurposeAuthentication,
	})
	if err != nil {
		return err
	}
	v.documents[v.leafHolderID.ID], _ = json.Marshal(actorDoc)
	if err := verifyJWSWithKid(parsedKB, actorAuthPub, parsedKB.Header.Kid); err != nil {
		return err
	}
	var kbClaims KBJWTClaims
	if err := DecodeStrictJSON(parsedKB.PayloadBytes, &kbClaims); err != nil {
		return err
	}
	if err := ValidateNonce(kbClaims.Nonce); err != nil {
		return err
	}
	if kbClaims.Nonce != v.challenge.Nonce {
		return registry.NewError(ErrCodeChallengeMismatch, "KB-JWT nonce mismatches issued challenge nonce")
	}
	if kbClaims.Aud != v.pkg.Request.Audience || (v.challenge.Audience != "" && kbClaims.Aud != v.challenge.Audience) {
		return registry.NewError(ErrCodeBindingMismatch, fmt.Sprintf("KB-JWT aud %q mismatches request audience %q", kbClaims.Aud, v.pkg.Request.Audience))
	}
	marginSec := int64(v.margin / time.Second)
	nowSec := v.now.Unix()
	if v.challenge.IssuedAt <= 0 || v.challenge.ExpiresAt <= v.challenge.IssuedAt ||
		kbClaims.IAT < v.challenge.IssuedAt-marginSec || kbClaims.IAT > nowSec+marginSec || kbClaims.IAT >= v.challenge.ExpiresAt {
		return registry.NewError(ErrCodeChallengeMismatch, fmt.Sprintf("KB-JWT iat %d outside challenge window [%d, %d)", kbClaims.IAT, v.challenge.IssuedAt, v.challenge.ExpiresAt))
	}
	if !v.now.Before(time.Unix(v.challenge.ExpiresAt, 0)) {
		return registry.NewErrorWithAliases(ErrCodeChallengeExpired, "challenge expired at verification time", ErrCodeChallengeMismatch)
	}
	if kbClaims.SDHash != v.bindings.SDHash {
		return registry.NewError(ErrCodeBindingMismatch, fmt.Sprintf("KB-JWT sd_hash %q mismatches recomputed %q", kbClaims.SDHash, v.bindings.SDHash))
	}
	wantBinding := GradBindingClaim{
		ChallengeID:  v.pkg.ChallengeID,
		RequestHash:  v.bindings.RequestHash,
		ChainHash:    v.bindings.ChainHash,
		EvidenceHash: v.bindings.EvidenceHash,
	}
	if kbClaims.GradBinding != wantBinding {
		return registry.NewError(ErrCodeBindingMismatch, "KB-JWT urn:grad:binding digests mismatch recomputed evidence bindings")
	}
	v.kbClaims = kbClaims
	return nil
}

func (v *evidenceVerifySession) checkRequestInTaskSpec() error {
	req, spec := &v.pkg.Request, &v.pkg.TaskSpec
	if !slices.Contains(spec.Resources, req.Resource) || !slices.Contains(spec.Actions, req.Action) {
		return registry.NewError(ErrCodeBindingMismatch, "request resource/action outside taskSpec")
	}
	if len(spec.Constraints) == 0 {
		return nil
	}
	var values map[string]json.RawMessage
	if err := DecodeStrictJSON(req.Payload, &values); err != nil {
		return registry.WrapError(ErrCodeBindingMismatch, "request payload must provide task constraint values", err)
	}
	return v.operators.VerifyValues(spec.Constraints, values)
}

func checkRequestInGrant(req *AccessRequest, g *GrantClaims) error {
	if req.DeploymentID != g.DeploymentID || req.AuthorizationMode != g.AuthorizationMode ||
		req.PrincipalDomain != g.PrincipalDomain || req.TaskID != g.TaskID {
		return registry.NewError(ErrCodeGrantChainInvalid, "request deployment/mode/domain/task mismatches leaf grant")
	}
	if req.Actor != g.Grantee {
		return registry.NewError(ErrCodeHolderMismatch, fmt.Sprintf("request actor %q != leaf grant grantee %q", req.Actor, g.Grantee))
	}
	if !slices.Contains(g.Audiences, req.Audience) {
		return registry.NewError(ErrCodeBindingMismatch, "request audience outside leaf grant scope")
	}
	if !slices.Contains(g.Resources, req.Resource) || !slices.Contains(g.Actions, req.Action) {
		return registry.NewError(ErrCodeGrantChainInvalid, "request resource/action outside leaf grant scope")
	}
	return nil
}

func matchGrantAnchor(c *GrantClaims, digest string, onChain registry.Grant) error {
	if onChain.Digest != digest {
		return registry.NewError(ErrCodeBindingMismatch, fmt.Sprintf("grant %q JWS digest %s mismatches anchored %s", c.ID, digest, onChain.Digest))
	}
	if c.ParentID == nil {
		if onChain.Parent != "" || onChain.ParentDigest != "" {
			return registry.NewError(ErrCodeBindingMismatch, "root grant parent fields mismatch on-chain grant")
		}
	} else {
		if onChain.Parent != *c.ParentID || onChain.ParentDigest != *c.ParentDigest {
			return registry.NewError(ErrCodeBindingMismatch, "child grant parentId/parentDigest mismatch on-chain grant")
		}
	}
	if onChain.Root != c.RootID || onChain.Task != c.TaskID ||
		onChain.Mode != c.AuthorizationMode || onChain.Domain != c.PrincipalDomain || onChain.Resource != c.ResourceID ||
		onChain.Issuer != c.Issuer || onChain.Grantee != c.Grantee ||
		onChain.IssuerKeyVersion != c.IssuerKeyVersion || onChain.GranteeKeyVersion != c.GranteeKeyVersion ||
		onChain.IssuerCredential != c.IssuerCredentialID || onChain.GranteeCredential != c.GranteeCredentialID ||
		onChain.Depth != c.RemainingDepth || onChain.NBF != c.NBF || onChain.EXP != c.EXP {
		return registry.NewError(ErrCodeBindingMismatch, fmt.Sprintf("grant %q signed claims mismatch on-chain record", c.ID))
	}
	return nil
}
