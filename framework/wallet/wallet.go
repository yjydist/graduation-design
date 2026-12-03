// Package wallet isolates signing keys and credential presentations from callers.
package wallet

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"grad/protocol"
	"grad/protocol/registry"
)

// GatewayPort sends over a host-configured authenticated transport.
type GatewayPort interface {
	CreateChallenge(context.Context, protocol.ChallengeRequest) (*protocol.ChallengeResponse, error)
	Execute(context.Context, protocol.AccessEvidencePackage) (*protocol.ExecuteResponse, error)
	RegisterReconciliationCase(context.Context, protocol.ReconciliationCaseRequest) (*protocol.ReconciliationCaseResponse, error)
}

// GatewayFailure distinguishes a definite rejection from an uncertain network
// result. A rejection code and decision ID are safe to expose to the caller.
type GatewayFailure struct {
	Code, DecisionID string
	Rejected         bool
}

func (e *GatewayFailure) Error() string { return e.Code }
func (e *GatewayFailure) Unwrap() error { return registry.NewError(e.Code, "gateway request failed") }

type Config struct {
	DeploymentID string
	Audience     string
	Store        IntentStore
	Gateway      GatewayPort
	Operators    *protocol.OperatorRegistry
	Now          func() time.Time
	// ValidateScope checks the application binding such as a current task lease.
	// requireActiveGrant is false only when inspecting or reconciling past actions.
	ValidateScope func(ctx context.Context, scope ScopeBinding, requireActiveGrant bool) error
	// ValidateActionResult checks a successful response against its immutable request.
	// A rejected result leaves the intent eligible for reconciliation.
	ValidateActionResult func(protocol.AccessRequest, *protocol.ExecuteResponse) error
	// RetryCommittedDenial identifies committed no-effect denials. The wallet
	// can reauthorize the same request or seal it and admit a new attempt.
	// Results that are unknown or completed cannot be replaced.
	RetryCommittedDenial func(protocol.AccessRequest, string) bool
	// ExemptConstraints returns the task constraint names that do not apply to
	// the given route. All other task constraints are checked locally.
	ExemptConstraints func(resource, action string) []string
	SubmitGrant       func(context.Context, string, protocol.DelegationEvidence, *registry.Mutation) error
	ResolveRecipient  func(context.Context, string) (Recipient, error)
}

// Signer is installed by trusted host code. Its private material is excluded
// from marshaling. The wallet takes its own copy of the key.
type Signer struct {
	DID          string            `json:"did"`
	KeyID        string            `json:"keyId"`
	KeyVersion   uint64            `json:"keyVersion"`
	CredentialID string            `json:"credentialId"`
	PrivateKey   *ecdsa.PrivateKey `json:"-"`
	Presentation string            `json:"-"`
}

// GrantBundle contains proof material already authenticated by the host's
// delegation receiver. The wallet verifies the immutable binding on import.
type GrantBundle = protocol.DelegationEvidence

type heldGrant struct {
	evidence GrantBundle
	chain    []*protocol.ParsedGrant
}

// AgentWallet stores installed signers and delivered grants behind execution
// scopes. Public methods return only metadata and authorized action responses.
type AgentWallet struct {
	cfg     Config
	mu      sync.RWMutex
	signers map[string]Signer
	grants  map[string]heldGrant
}

func New(cfg Config) (*AgentWallet, error) {
	if !protocol.IsHexDigest(cfg.DeploymentID, false) || cfg.Audience == "" || cfg.Store == nil || cfg.Gateway == nil {
		return nil, errors.New("wallet deployment, audience, intent store and gateway required")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &AgentWallet{cfg: cfg, signers: make(map[string]Signer), grants: make(map[string]heldGrant)}, nil
}

func (w *AgentWallet) RegisterSigner(signer Signer) error {
	if signer.PrivateKey == nil || signer.PrivateKey.Curve != elliptic.P256() || signer.KeyVersion == 0 ||
		signer.CredentialID == "" || !strings.HasPrefix(signer.KeyID, signer.DID+"#") {
		return invalid("signer key and credential binding required")
	}
	if _, err := protocol.ParseDIDWebURL(signer.DID); err != nil {
		return invalid("invalid signer DID")
	}
	jwt, _, ok := strings.Cut(signer.Presentation, "~")
	if !ok || !strings.HasSuffix(signer.Presentation, "~") {
		return invalid("signer must provide a credential presentation prefix")
	}
	parsed, err := protocol.ParseCompactJWS(jwt, protocol.TypeSDJWT)
	if err != nil {
		return invalid("invalid signer credential")
	}
	var claims protocol.EnterpriseIdentityCredential
	if err := protocol.DecodeStrictJSON(parsed.PayloadBytes, &claims); err != nil {
		return invalid("invalid signer credential")
	}
	thumb, err := protocol.JWKFromPublicKey(&signer.PrivateKey.PublicKey)
	if err != nil || claims.Cnf.JWK != thumb || claims.Sub != signer.DID || claims.ID != signer.CredentialID ||
		claims.DeploymentID != w.cfg.DeploymentID || claims.AppKeyVersion != signer.KeyVersion {
		return invalid("signer differs from its credential")
	}
	if _, err := protocol.ParseSDJWTDisclosures(signer.Presentation); err != nil {
		return invalid("invalid signer disclosures")
	}
	raw, err := signer.PrivateKey.Bytes()
	if err != nil {
		return invalid("invalid signer key")
	}
	key, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), raw)
	clear(raw)
	if err != nil {
		return invalid("invalid signer key")
	}
	signer.PrivateKey = key
	w.mu.Lock()
	defer w.mu.Unlock()
	if prior, exists := w.signers[signer.DID]; exists {
		if prior.KeyVersion > signer.KeyVersion || (prior.KeyVersion == signer.KeyVersion &&
			(prior.KeyID != signer.KeyID || !prior.PrivateKey.PublicKey.Equal(&signer.PrivateKey.PublicKey))) {
			return registry.NewError(protocol.ErrCodeKeyVersionStale, "signer rotation is not current")
		}
	}
	w.signers[signer.DID] = signer
	return nil
}

func (w *AgentWallet) AddGrant(bundle GrantBundle) error {
	specDigest, err := bundle.TaskSpec.Digest()
	if err != nil || len(bundle.Grants) == 0 || bundle.TaskID == "" {
		return invalid("grant bundle requires signed path and task specification")
	}
	chain := make([]*protocol.ParsedGrant, 0, len(bundle.Grants))
	for _, compact := range bundle.Grants {
		parsed, err := protocol.ParseCompactJWS(compact, protocol.TypeGrantJWS)
		if err != nil {
			return invalid("invalid signed grant material")
		}
		var claims protocol.GrantClaims
		if err := protocol.DecodeStrictJSON(parsed.PayloadBytes, &claims); err != nil {
			return invalid("invalid grant claims")
		}
		if claims.DeploymentID != w.cfg.DeploymentID || claims.TaskSpecDigest != specDigest || claims.TaskID != bundle.TaskID {
			return binding("grant differs from its bundle deployment or task")
		}
		chain = append(chain, &protocol.ParsedGrant{Raw: compact, Digest: parsed.Digest, KeyID: parsed.Header.Kid, Claims: claims})
	}
	if err := w.cfg.Operators.VerifyGrantChain(chain); err != nil {
		return safeError(err, "invalid grant chain")
	}
	leaf := chain[len(chain)-1]
	w.mu.Lock()
	defer w.mu.Unlock()
	signer, ok := w.signers[bundle.Holder]
	if !ok || leaf.Claims.Grantee != bundle.Holder || leaf.Claims.GranteeKeyVersion != signer.KeyVersion ||
		leaf.Claims.GranteeCredentialID != signer.CredentialID || bundle.HolderPresentation != signer.Presentation {
		return binding("grant holder differs from its installed signer")
	}
	if prior, exists := w.grants[leaf.Claims.ID]; exists && prior.chain[len(prior.chain)-1].Digest != leaf.Digest {
		return registry.NewError(protocol.ErrCodeDeliveryConflict, "grant already has a different digest")
	}
	w.grants[leaf.Claims.ID] = heldGrant{cloneBundle(bundle), chain}
	return nil
}

func cloneBundle(bundle GrantBundle) GrantBundle {
	bundle.TaskSpec.Resources = slices.Clone(bundle.TaskSpec.Resources)
	bundle.TaskSpec.Actions = slices.Clone(bundle.TaskSpec.Actions)
	constraints := make(protocol.Constraints, len(bundle.TaskSpec.Constraints))
	for key, constraint := range bundle.TaskSpec.Constraints {
		constraint.Value = bytes.Clone(constraint.Value)
		constraints[key] = constraint
	}
	bundle.TaskSpec.Constraints = constraints
	bundle.Grants = slices.Clone(bundle.Grants)
	bundle.AncestorCredentials = slices.Clone(bundle.AncestorCredentials)
	bundle.TrustPaths = slices.Clone(bundle.TrustPaths)
	return bundle
}

type ScopeBinding struct {
	Actor             string
	GrantID           string
	TaskID            string
	AuthorizationMode string
	IdempotencyPrefix string
}

// ExecutionScope is minted by the host for a single actor, grant and task.
// Client input never supplies one of those identifiers or a retry key.
type ExecutionScope struct {
	wallet  *AgentWallet
	binding ScopeBinding
}

func (w *AgentWallet) Bind(b ScopeBinding) (*ExecutionScope, error) {
	if b.Actor == "" || b.GrantID == "" || b.TaskID == "" || b.IdempotencyPrefix == "" || !registry.ValidModeID(b.AuthorizationMode) {
		return nil, invalid("execution binding is incomplete")
	}
	return &ExecutionScope{wallet: w, binding: b}, nil
}

func (s *ExecutionScope) Binding() ScopeBinding { return s.binding }

// IdempotencyKey derives a stable key from the complete host binding.
func (s *ExecutionScope) IdempotencyKey(action string) string {
	b := s.binding
	// A slice of strings always has a JSON representation.
	key, _ := json.Marshal([]string{s.wallet.cfg.DeploymentID, b.Actor, b.GrantID, b.TaskID, b.AuthorizationMode, b.IdempotencyPrefix, action})
	return "act-" + protocol.DigestBytes(key)[:40]
}

func (s *ExecutionScope) verifyBinding(ctx context.Context, active bool) error {
	if s.wallet.cfg.ValidateScope != nil {
		return safeError(s.wallet.cfg.ValidateScope(ctx, s.binding, active), "execution binding no longer current")
	}
	return nil
}

func (s *ExecutionScope) currentGrant(ctx context.Context) (heldGrant, Signer, error) {
	if err := s.verifyBinding(ctx, true); err != nil {
		return heldGrant{}, Signer{}, err
	}
	w, b := s.wallet, s.binding
	w.mu.RLock()
	defer w.mu.RUnlock()
	grant, ok := w.grants[b.GrantID]
	signer, signerOK := w.signers[b.Actor]
	if !ok || !signerOK {
		return heldGrant{}, Signer{}, binding("execution grant or signer is not installed")
	}
	leaf := grant.chain[len(grant.chain)-1].Claims
	if leaf.TaskID != b.TaskID || leaf.AuthorizationMode != b.AuthorizationMode || leaf.Grantee != b.Actor ||
		leaf.GranteeKeyVersion != signer.KeyVersion || leaf.GranteeCredentialID != signer.CredentialID {
		return heldGrant{}, Signer{}, binding("grant does not match this execution scope")
	}
	now := w.cfg.Now().Unix()
	for _, link := range grant.chain {
		if now < link.Claims.NBF || now >= link.Claims.EXP {
			return heldGrant{}, Signer{}, registry.NewError(protocol.ErrCodeAncestorInactive, "grant path is not current")
		}
	}
	return grant, signer, nil
}

// Inspect returns nonsecret metadata and a detached copy of the effective
// constraints so the host can project only the values its callers need.
func (s *ExecutionScope) Inspect(ctx context.Context) (GrantView, error) {
	grant, _, err := s.currentGrant(ctx)
	if err != nil {
		return GrantView{}, err
	}
	claims := grant.chain[len(grant.chain)-1].Claims
	view := grantMetadata(claims)
	view.EffectiveConstraints = make(protocol.Constraints, len(claims.Constraints))
	for name, constraint := range claims.Constraints {
		constraint.Value = slices.Clone(constraint.Value)
		view.EffectiveConstraints[name] = constraint
	}
	return view, nil
}

type GrantView struct {
	ID                   string               `json:"grantId"`
	TaskID               string               `json:"taskId"`
	Mode                 string               `json:"authorizationMode"`
	Issuer               string               `json:"issuer"`
	Grantee              string               `json:"grantee"`
	RemainingDepth       uint8                `json:"remainingDepth"`
	ExpiresAt            int64                `json:"expiresAt"`
	EffectiveConstraints protocol.Constraints `json:"-"`
}

func grantMetadata(claims protocol.GrantClaims) GrantView {
	return GrantView{
		ID: claims.ID, TaskID: claims.TaskID, Mode: claims.AuthorizationMode, Issuer: claims.Issuer,
		Grantee: claims.Grantee, RemainingDepth: claims.RemainingDepth, ExpiresAt: claims.EXP,
	}
}

func verifyNoSecrets(response *protocol.ExecuteResponse, signer Signer, pkg protocol.AccessEvidencePackage) bool {
	if response == nil || response.Code != "ALLOW" || response.DecisionID == "" ||
		registry.ValidateStrictJSON(response.Result) != nil || strings.TrimSpace(string(response.Result)) == "null" {
		return false
	}
	output := string(response.Result) + response.DecisionID
	// Reject verbatim or decoded text echoes of proof material and the scalar.
	// JSON escaping must not turn a forbidden value into a valid response.
	var decoded any
	if err := json.Unmarshal(response.Result, &decoded); err != nil {
		return false
	}
	reencoded, err := json.Marshal(decoded)
	if err != nil {
		return false
	}
	return !echoesSecret(output+string(reencoded), signer, pkg)
}

func echoesSecret(output string, signer Signer, pkg protocol.AccessEvidencePackage) bool {
	if strings.Contains(output, "PRIVATE KEY-----") {
		return true
	}
	key, err := signer.PrivateKey.Bytes()
	if err != nil {
		return true
	}
	defer clear(key)
	for _, candidate := range []string{hex.EncodeToString(key), base64.RawURLEncoding.EncodeToString(key), base64.StdEncoding.EncodeToString(key)} {
		if strings.Contains(output, candidate) {
			return true
		}
	}
	presentations := []string{pkg.LeafPresentation}
	for _, ancestor := range pkg.AncestorCredentials {
		presentations = append(presentations, ancestor.Presentation)
	}
	for _, presentation := range presentations {
		for _, part := range strings.Split(presentation, "~") {
			if len(part) >= 8 && strings.Contains(output, part) {
				return true
			}
		}
		disclosures, err := protocol.ParseSDJWTDisclosures(presentation)
		if err != nil {
			return true
		}
		for _, disclosed := range disclosures {
			if disclosed.Salt != "" && strings.Contains(output, disclosed.Salt) {
				return true
			}
		}
	}
	for _, grant := range pkg.Grants {
		if strings.Contains(output, grant) {
			return true
		}
	}
	for _, trust := range pkg.TrustPaths {
		if strings.Contains(output, trust.DomainCertification) {
			return true
		}
	}
	return false
}

func invalid(message string) error { return registry.NewError(protocol.ErrCodeInvalidSchema, message) }
func binding(message string) error {
	return registry.NewError(protocol.ErrCodeBindingMismatch, message)
}

func safeError(err error, message string) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	code := registry.CodeOf(err)
	if code == "" {
		code = protocol.ErrCodeStateUnavailable
	}
	return registry.NewError(code, message)
}
