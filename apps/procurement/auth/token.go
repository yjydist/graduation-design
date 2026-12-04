package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"grad/protocol"
	"grad/protocol/registry"
)

type TokenKind string

const (
	TokenUser  TokenKind = "USER"
	TokenActor TokenKind = "ACTOR"

	AssistantTokenLifetime = 2 * time.Minute
	MaxTokenLifetime       = 30 * 24 * time.Hour
	tokenPrefix            = "mcp_"
)

var (
	ErrBearerRequired = registry.NewError("MCP_BEARER_REQUIRED", "a valid MCP bearer token is required")
	ErrScopeForbidden = registry.NewError("MCP_SCOPE_FORBIDDEN", "requested MCP capability is unavailable")
	ErrInvalidToken   = registry.NewError("INVALID_MCP_TOKEN", "invalid MCP token parameters")
)

var mcpBearerPattern = regexp.MustCompile(`mcp_[A-Za-z0-9_-]{43}`)

// RedactMCPBearers removes any well-formed MCP bearer from diagnostic text.
func RedactMCPBearers(text string) string {
	return mcpBearerPattern.ReplaceAllString(text, "[REDACTED]")
}

// MCPIdentity is the trusted actor bound to a token by the server.
type MCPIdentity struct {
	DeploymentID string          `json:"deploymentId"`
	DomainID     string          `json:"domainId"`
	SubjectDID   string          `json:"subjectDid"`
	Kind         TokenKind       `json:"kind"`
	Role         Role            `json:"role,omitempty"`
	TokenID      string          `json:"-"`
	Assistant    *AssistantGrant `json:"-"`
}

// AssistantGrant is present only for a short-lived USER token issued from an
// authenticated browser session. It is never projected into a tool response.
type AssistantGrant struct {
	Principal Principal
	Session   SessionBinding
}

// TokenAuthority verifies the current local identity and returns its permitted
// tool names. Actor task leases are validated separately by domain operations.
type TokenAuthority interface {
	AllowedScopes(context.Context, MCPIdentity) ([]string, error)
}

type TokenRequest struct {
	Kind       TokenKind     `json:"kind"`
	SubjectDID string        `json:"subjectDid,omitempty"`
	Scopes     []string      `json:"scopes,omitempty"`
	Lifetime   time.Duration `json:"-"`
}

type TokenInfo struct {
	ID         string     `json:"id"`
	Kind       TokenKind  `json:"kind"`
	SubjectDID string     `json:"subjectDid"`
	Scopes     []string   `json:"scopes"`
	CreatedAt  time.Time  `json:"createdAt"`
	ExpiresAt  time.Time  `json:"expiresAt"`
	RevokedAt  *time.Time `json:"revokedAt,omitempty"`
}

type IssuedToken struct {
	TokenInfo
	Bearer string `json:"token"`
}

// TokenRecord holds only persisted metadata. The bearer digest is supplied to
// the store at issuance or lookup and never returned to clients.
type TokenRecord struct {
	Info                   TokenInfo
	Issuer                 Principal
	AssistantSessionDigest []byte
}

// TokenStore enforces local deployment and domain isolation. ActiveToken only
// returns an unrevoked token whose expiry is strictly in the future.
type TokenStore interface {
	InsertToken(context.Context, TokenRecord, []byte, time.Duration) (TokenInfo, error)
	ActiveToken(context.Context, []byte) (TokenRecord, error)
	ListTokens(context.Context, Principal) ([]TokenInfo, error)
	RevokeToken(context.Context, Principal, string) error
	RetireAssistantToken(context.Context, Principal, string) error
}

type TokenService struct {
	store      TokenStore
	deployment string
	domain     string
	verifier   PrincipalVerifier
	authority  TokenAuthority
}

func NewTokenService(store TokenStore, deploymentID, domainID string, verifier PrincipalVerifier, authority TokenAuthority) (*TokenService, error) {
	if store == nil || verifier == nil || authority == nil || deploymentID == "" || domainID == "" {
		return nil, errors.New("token service requires a store, verifier, authority, and deployment/domain binding")
	}
	return &TokenService{store: store, deployment: deploymentID, domain: domainID, verifier: verifier, authority: authority}, nil
}

// AvailableScopes returns the current tool names a local issuer may grant.
func (s *TokenService) AvailableScopes(ctx context.Context, issuer Principal, kind TokenKind, subjectDID string) ([]string, error) {
	identity, err := s.verifyIssuer(ctx, issuer, kind, subjectDID)
	if err != nil {
		return nil, err
	}
	allowed, err := s.authority.AllowedScopes(ctx, identity)
	if err != nil {
		return nil, err
	}
	return scopeSet(allowed)
}

func (s *TokenService) Issue(ctx context.Context, issuer Principal, request TokenRequest) (IssuedToken, error) {
	if request.Lifetime < time.Second || request.Lifetime > MaxTokenLifetime {
		return IssuedToken{}, ErrInvalidToken
	}
	return s.issue(ctx, issuer, request, nil)
}

// IssueAssistant grants a short-lived USER token from the current session's
// tool scope. Its metadata stays outside the long-lived token management list.
func (s *TokenService) IssueAssistant(ctx context.Context, issuer Principal, session string) (IssuedToken, error) {
	if !ValidSessionToken(session) {
		return IssuedToken{}, ErrSessionRequired
	}
	digest := sessionDigest(session)
	return s.issue(ctx, issuer, TokenRequest{Kind: TokenUser, Lifetime: AssistantTokenLifetime}, digest[:])
}

// RetireAssistant revokes one request's token, including after its browser
// session or issuer becomes inactive. It cannot revoke managed MCP tokens.
func (s *TokenService) RetireAssistant(ctx context.Context, issuer Principal, id string) error {
	return s.store.RetireAssistantToken(ctx, issuer, id)
}

func (s *TokenService) issue(ctx context.Context, issuer Principal, request TokenRequest, assistantSessionDigest []byte) (IssuedToken, error) {
	identity, err := s.verifyIssuer(ctx, issuer, request.Kind, request.SubjectDID)
	if err != nil {
		return IssuedToken{}, err
	}
	if assistantSessionDigest != nil {
		identity.Assistant = &AssistantGrant{Principal: issuer, Session: SessionBinding(assistantSessionDigest)}
	}
	allowed, err := s.authority.AllowedScopes(ctx, identity)
	if err != nil {
		return IssuedToken{}, err
	}
	allowed, err = scopeSet(allowed)
	if err != nil {
		return IssuedToken{}, err
	}
	scopes, err := scopeSet(request.Scopes)
	if err != nil {
		return IssuedToken{}, err
	}
	if len(scopes) == 0 {
		scopes = allowed
	}
	if len(scopes) == 0 {
		return IssuedToken{}, ErrScopeForbidden
	}
	for _, scope := range scopes {
		if !slices.Contains(allowed, scope) {
			return IssuedToken{}, ErrScopeForbidden
		}
	}

	var idBytes [16]byte
	var bearerBytes [32]byte
	if _, err := rand.Read(idBytes[:]); err != nil {
		return IssuedToken{}, err
	}
	if _, err := rand.Read(bearerBytes[:]); err != nil {
		return IssuedToken{}, err
	}
	bearer := tokenPrefix + base64.RawURLEncoding.EncodeToString(bearerBytes[:])
	digest := sha256.Sum256([]byte(bearer))
	metadata := TokenInfo{
		ID: base64.RawURLEncoding.EncodeToString(idBytes[:]), Kind: identity.Kind, SubjectDID: identity.SubjectDID, Scopes: scopes,
	}
	info, err := s.store.InsertToken(ctx, TokenRecord{Info: metadata, Issuer: issuer, AssistantSessionDigest: assistantSessionDigest}, digest[:], request.Lifetime)
	if err != nil {
		return IssuedToken{}, err
	}
	return IssuedToken{TokenInfo: info, Bearer: bearer}, nil
}

// Authenticate verifies expiry, revocation, current issuer authority, and
// current actor permissions. Every call intersects current permissions with
// the original grant, so new permissions never expand a persisted token.
func (s *TokenService) Authenticate(ctx context.Context, bearer string) (MCPIdentity, []string, error) {
	raw, ok := strings.CutPrefix(bearer, tokenPrefix)
	if !ok || !ValidSessionToken(raw) {
		return MCPIdentity{}, nil, ErrBearerRequired
	}
	digest := sha256.Sum256([]byte(bearer))
	record, err := s.store.ActiveToken(ctx, digest[:])
	if err != nil {
		return MCPIdentity{}, nil, err
	}
	if record.Info.ID == "" {
		return MCPIdentity{}, nil, ErrBearerRequired
	}
	identity, err := s.verifyIssuer(ctx, record.Issuer, record.Info.Kind, record.Info.SubjectDID)
	if err != nil {
		return MCPIdentity{}, nil, err
	}
	identity.TokenID = record.Info.ID
	if record.AssistantSessionDigest != nil {
		identity.Assistant = &AssistantGrant{Principal: record.Issuer, Session: SessionBinding(record.AssistantSessionDigest)}
	}
	allowed, err := s.authority.AllowedScopes(ctx, identity)
	if err != nil {
		return MCPIdentity{}, nil, err
	}
	scopes := make([]string, 0, len(record.Info.Scopes))
	for _, scope := range record.Info.Scopes {
		if slices.Contains(allowed, scope) {
			scopes = append(scopes, scope)
		}
	}
	if len(scopes) == 0 {
		return MCPIdentity{}, nil, ErrScopeForbidden
	}
	// Remote authority checks may take time. Recheck local expiry and
	// revocation just before handing the authorization to the caller.
	fresh, err := s.store.ActiveToken(ctx, digest[:])
	if err != nil {
		return MCPIdentity{}, nil, err
	}
	if fresh.Info.ID != record.Info.ID || fresh.Issuer != record.Issuer {
		return MCPIdentity{}, nil, ErrBearerRequired
	}
	return identity, scopes, nil
}

func (s *TokenService) List(ctx context.Context, issuer Principal) ([]TokenInfo, error) {
	if _, err := s.verifyIssuer(ctx, issuer, TokenUser, ""); err != nil {
		return nil, err
	}
	return s.store.ListTokens(ctx, issuer)
}

// Revoke is idempotent and never reveals a token owned by a different issuer.
func (s *TokenService) Revoke(ctx context.Context, issuer Principal, id string) error {
	if _, err := s.verifyIssuer(ctx, issuer, TokenUser, ""); err != nil {
		return err
	}
	if value, err := base64.RawURLEncoding.Strict().DecodeString(id); err != nil || len(value) != 16 {
		return ErrInvalidToken
	}
	return s.store.RevokeToken(ctx, issuer, id)
}

func (s *TokenService) verifyIssuer(ctx context.Context, issuer Principal, kind TokenKind, subjectDID string) (MCPIdentity, error) {
	if !ValidPrincipal(issuer, s.domain) {
		return MCPIdentity{}, ErrScopeForbidden
	}
	if err := s.verifier.VerifyPrincipal(ctx, issuer); err != nil {
		if errors.Is(err, ErrPrincipalInactive) {
			return MCPIdentity{}, ErrScopeForbidden
		}
		return MCPIdentity{}, err
	}
	identity := MCPIdentity{DeploymentID: s.deployment, DomainID: s.domain, Kind: kind}
	switch kind {
	case TokenUser:
		if subjectDID != "" && subjectDID != issuer.SubjectID {
			return MCPIdentity{}, ErrScopeForbidden
		}
		identity.SubjectDID, identity.Role = issuer.SubjectID, issuer.Role
	case TokenActor:
		if issuer.Role != RoleAdmin || len(subjectDID) > 256 {
			return MCPIdentity{}, ErrScopeForbidden
		}
		identity.SubjectDID = subjectDID
	default:
		return MCPIdentity{}, ErrInvalidToken
	}
	if _, err := protocol.ParseDIDWebURL(identity.SubjectDID); err != nil {
		return MCPIdentity{}, ErrScopeForbidden
	}
	return identity, nil
}

func scopeSet(scopes []string) ([]string, error) {
	clean := slices.Clone(scopes)
	slices.Sort(clean)
	for i, scope := range clean {
		if len(scope) == 0 || len(scope) > 128 || strings.TrimSpace(scope) != scope || (i > 0 && scope == clean[i-1]) {
			return nil, ErrInvalidToken
		}
	}
	return clean, nil
}
