package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"time"
)

var usernamePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// SessionStore owns atomic session changes and optimistic account replacement.
type SessionStore interface {
	Account(context.Context, string) (*Account, error)
	Accounts(context.Context) ([]Account, error)
	ReplaceAccounts(context.Context, []Account, []Account) (bool, error)
	CreateSession(context.Context, Account, []byte, []byte, time.Duration) (time.Time, error)
	SessionPrincipal(context.Context, []byte) (Principal, error)
	RevokeSession(context.Context, []byte) error
}

// PasswordHasher hashes new credentials and checks persisted ones. A missing
// hash follows the verification cost for a registered username.
type PasswordHasher interface {
	Hash(string) ([]byte, error)
	Matches([]byte, string) bool
}

// PrincipalVerifier checks the active registry identity for a local account.
type PrincipalVerifier interface {
	VerifyPrincipal(context.Context, Principal) error
}

// SessionService validates and rotates local browser credentials.
type SessionService struct {
	store     SessionStore
	domainID  string
	verifier  PrincipalVerifier
	passwords PasswordHasher
}

func NewSessionService(store SessionStore, domainID string, verifier PrincipalVerifier, passwords PasswordHasher) (*SessionService, error) {
	if store == nil || verifier == nil || passwords == nil || (domainID != "A" && domainID != "B" && domainID != "C") {
		return nil, errors.New("session service requires an account store, identity verifier, password hasher, and domainId (A/B/C)")
	}
	return &SessionService{store: store, domainID: domainID, verifier: verifier, passwords: passwords}, nil
}

// ValidUsername reports whether username matches the workbench account naming rule.
func ValidUsername(u string) bool {
	return usernamePattern.MatchString(u)
}

// ValidPassword reports whether password fits bcrypt's non-empty 72-byte limit.
func ValidPassword(p string) bool {
	return p != "" && len(p) <= 72
}

// ValidPrincipal checks that principal is bound to domain and holds a permitted role for that domain.
func ValidPrincipal(p Principal, domain string) bool {
	if domain != p.DomainID || p.SubjectID == "" || !p.Management.Valid() || p.Management.MSPID != domain+"Msp" {
		return false
	}
	return p.Role == RoleAdmin || (p.Role == RoleBuyer && domain == "A") || (p.Role == RoleAuditor && domain == "C")
}

// ValidSessionToken validates the canonical 43-char base64url encoding of a 32-byte session token.
func ValidSessionToken(token string) bool {
	if len(token) != 43 {
		return false
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(token)
	return err == nil && len(decoded) == 32
}

// CSRFToken derives the deterministic CSRF token bound to a browser session token.
func CSRFToken(token string) string {
	digest := sha256.Sum256([]byte("grad-workbench-csrf/" + token))
	return base64.RawURLEncoding.EncodeToString(digest[:])
}

// VerifyCSRF compares candidate against CSRFToken(token) in constant time.
func VerifyCSRF(token, candidate string) bool {
	return subtle.ConstantTimeCompare([]byte(CSRFToken(token)), []byte(candidate)) == 1
}

// BuildSessionView constructs the browser SessionView for principal and token.
func BuildSessionView(principal Principal, token string) SessionView {
	var actions []string
	switch principal.Role {
	case RoleAdmin:
		actions = []string{"managePurchasingAuthority"}
	case RoleBuyer:
		actions = []string{"procure"}
	case RoleAuditor:
		actions = []string{"auditDecisions"}
	}
	return SessionView{
		DomainID:  principal.DomainID,
		SubjectID: principal.SubjectID,
		Role:      principal.Role,
		Actions:   actions,
		CSRFToken: CSRFToken(token),
	}
}

// VerifyPrincipal delegates principal authority validation to the configured AuthorityVerifier.
func (s *SessionService) VerifyPrincipal(ctx context.Context, principal Principal) error {
	return s.verifier.VerifyPrincipal(ctx, principal)
}

func sessionDigest(token string) [sha256.Size]byte {
	return sha256.Sum256([]byte(token))
}

// SessionBinding identifies one authenticated browser session for storage.
// Callers must authenticate the session before using its binding.
type SessionBinding [sha256.Size]byte

func BindSession(token string) SessionBinding { return SessionBinding(sessionDigest(token)) }

// SeedAccounts reconciles the host-supplied local account list and revokes superseded sessions.
func (s *SessionService) SeedAccounts(ctx context.Context, accounts []AccountSeed) error {
	seen := make(map[string]bool, len(accounts))
	for _, account := range accounts {
		if !ValidUsername(account.Username) || !ValidPassword(account.Password) ||
			!ValidPrincipal(account.Principal, s.domainID) || seen[account.Username] {
			return errors.New("invalid or repeated workbench account configuration")
		}
		if err := s.VerifyPrincipal(ctx, account.Principal); err != nil {
			return fmt.Errorf("verify account %q: %w", account.Username, err)
		}
		seen[account.Username] = true
	}

	for ctx.Err() == nil {
		prior, err := s.store.Accounts(ctx)
		if err != nil {
			return err
		}
		desired, err := s.accountCredentials(prior, accounts)
		if err != nil {
			return err
		}
		applied, err := s.store.ReplaceAccounts(ctx, prior, desired)
		if applied || err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (s *SessionService) accountCredentials(prior []Account, seeds []AccountSeed) ([]Account, error) {
	byUsername := make(map[string]Account, len(prior))
	for _, account := range prior {
		byUsername[account.Username] = account
	}
	accounts := make([]Account, 0, len(seeds))
	for _, seed := range seeds {
		account := byUsername[seed.Username]
		if !account.Principal.SameBinding(seed.Principal) || !s.passwords.Matches(account.PasswordHash, seed.Password) {
			hash, err := s.passwords.Hash(seed.Password)
			if err != nil {
				return nil, err
			}
			account = Account{Username: seed.Username, Principal: seed.Principal, PasswordHash: hash}
		}
		accounts = append(accounts, account)
	}
	return accounts, nil
}

// Login verifies credentials and registry state without holding a database
// connection, then commits the session only if the inspected account is current.
func (s *SessionService) Login(ctx context.Context, username, password, prevToken string) (string, Principal, time.Time, error) {
	if !ValidUsername(username) || !ValidPassword(password) {
		return "", Principal{}, time.Time{}, ErrLoginFailed
	}
	account, err := s.store.Account(ctx, username)
	if err != nil {
		return "", Principal{}, time.Time{}, err
	}
	if account == nil {
		s.passwords.Matches(nil, password)
		return "", Principal{}, time.Time{}, ErrLoginFailed
	}
	if !s.passwords.Matches(account.PasswordHash, password) || !ValidPrincipal(account.Principal, s.domainID) {
		return "", Principal{}, time.Time{}, ErrLoginFailed
	}
	if err := s.VerifyPrincipal(ctx, account.Principal); err != nil {
		return "", Principal{}, time.Time{}, err
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", Principal{}, time.Time{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(raw[:])
	digest := sessionDigest(token)
	var previous []byte
	if prevToken != "" {
		old := sessionDigest(prevToken)
		previous = old[:]
	}
	expires, err := s.store.CreateSession(ctx, *account, digest[:], previous, SessionLifetime)
	if err != nil {
		return "", Principal{}, time.Time{}, err
	}
	if expires.IsZero() {
		return "", Principal{}, time.Time{}, ErrLoginFailed
	}
	return token, account.Principal, expires, nil
}

// Authenticate resolves a session token into its bound local principal.
func (s *SessionService) Authenticate(ctx context.Context, token string) (Principal, error) {
	if !ValidSessionToken(token) {
		return Principal{}, ErrSessionRequired
	}
	digest := sessionDigest(token)
	principal, err := s.store.SessionPrincipal(ctx, digest[:])
	if err != nil {
		return Principal{}, err
	}
	if !ValidPrincipal(principal, s.domainID) {
		return Principal{}, ErrSessionRequired
	}
	if err := s.VerifyPrincipal(ctx, principal); err != nil {
		return Principal{}, err
	}
	// The trusted identity check runs outside the store transaction. A
	// concurrent logout or credential rotation still invalidates the session.
	fresh, err := s.store.SessionPrincipal(ctx, digest[:])
	if err != nil {
		return Principal{}, err
	}
	if fresh != principal {
		return Principal{}, ErrSessionRequired
	}
	return principal, nil
}

func (s *SessionService) Logout(ctx context.Context, token string) error {
	if token == "" {
		return nil
	}
	digest := sessionDigest(token)
	return s.store.RevokeSession(ctx, digest[:])
}
