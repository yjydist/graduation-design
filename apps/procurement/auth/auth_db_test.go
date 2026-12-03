//go:build db

package auth_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"grad/framework/testkit"
	"grad/procurement/auth"
	"grad/procurement/storage/postgres"
	"grad/protocol/registry"
)

func TestMain(m *testing.M) { os.Exit(testkit.RunWithPostgres(m)) }

func TestSessionRotationTokenScopesAndRevocation(t *testing.T) {
	ctx := t.Context()
	pool := testkit.OpenTestPool(t)
	if err := postgres.ApplySchema(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := postgres.ApplySchema(ctx, pool); err != nil {
		t.Fatal(err)
	}
	source := &authority{active: true, allowed: []string{"list_tasks", "list_evidence"}}
	sessions, err := auth.NewSessionService(postgres.NewSessionStore(pool, "deploy", "A"), "A", source, passwords{})
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := auth.NewTokenService(postgres.NewTokenStore(pool, "deploy", "A"), "deploy", "A", source, source)
	if err != nil {
		t.Fatal(err)
	}

	admin := account("admin", "did:web:a.example", auth.RoleAdmin)
	buyer := account("buyer", "did:web:a.example:buyer", auth.RoleBuyer)
	if err := sessions.SeedAccounts(ctx, []auth.AccountSeed{admin, buyer}); err != nil {
		t.Fatal(err)
	}
	cookie, principal, _, err := sessions.Login(ctx, buyer.Username, buyer.Password, "")
	if err != nil {
		t.Fatal(err)
	}
	if principal.AccountRevision <= 0 || !auth.VerifyCSRF(cookie, auth.CSRFToken(cookie)) || auth.VerifyCSRF(cookie, "different") {
		t.Fatal("browser session lacks its bound revision or CSRF validation")
	}
	if _, err := sessions.Authenticate(ctx, cookie); err != nil {
		t.Fatal(err)
	}
	session, _, _, err := sessions.Login(ctx, buyer.Username, buyer.Password, cookie)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sessions.Authenticate(ctx, cookie); !errors.Is(err, auth.ErrSessionRequired) {
		t.Fatalf("rotated browser session still valid: %v", err)
	}

	if _, err := tokens.Issue(ctx, principal, auth.TokenRequest{Kind: auth.TokenActor, SubjectDID: "did:web:a.example:actor", Lifetime: time.Hour}); !errors.Is(err, auth.ErrScopeForbidden) {
		t.Fatalf("buyer issued actor token: %v", err)
	}
	if _, err := tokens.Issue(ctx, principal, auth.TokenRequest{Kind: auth.TokenUser, Scopes: []string{"admin_only"}, Lifetime: time.Hour}); !errors.Is(err, auth.ErrScopeForbidden) {
		t.Fatalf("issuer expanded current permission: %v", err)
	}
	issued, err := tokens.Issue(ctx, principal, auth.TokenRequest{Kind: auth.TokenUser, Scopes: []string{"list_tasks"}, Lifetime: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	var persisted []byte
	if err := pool.QueryRow(ctx, "SELECT token_digest FROM mcp_tokens WHERE token_id=$1", issued.ID).Scan(&persisted); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(issued.Bearer))
	if !slices.Equal(persisted, digest[:]) {
		t.Fatal("MCP bearer was not stored as a SHA-256 digest")
	}
	identity, scopes, err := tokens.Authenticate(ctx, issued.Bearer)
	if err != nil || identity.SubjectDID != principal.SubjectID || identity.TokenID != issued.ID || !slices.Equal(scopes, []string{"list_tasks"}) {
		t.Fatalf("unexpected bearer binding or scopes: %v", err)
	}
	source.allowed = []string{"list_evidence"}
	if _, _, err := tokens.Authenticate(ctx, issued.Bearer); !errors.Is(err, auth.ErrScopeForbidden) {
		t.Fatalf("bearer retained deauthorized scope: %v", err)
	}
	source.allowed = []string{"list_tasks", "list_evidence"}

	assistant, err := tokens.IssueAssistant(ctx, principal, session)
	if err != nil || assistant.Kind != auth.TokenUser || assistant.ExpiresAt.Sub(assistant.CreatedAt) > auth.AssistantTokenLifetime+time.Second {
		t.Fatalf("unexpected assistant token kind or lifetime: %v", err)
	}
	list, err := tokens.List(ctx, principal)
	if err != nil || len(list) != 1 || list[0].ID != issued.ID {
		t.Fatalf("assistant token should be ephemeral: %v", err)
	}
	if err := tokens.Revoke(ctx, principal, issued.ID); err != nil {
		t.Fatal(err)
	}
	if err := tokens.Revoke(ctx, principal, issued.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := tokens.Authenticate(ctx, issued.Bearer); !errors.Is(err, auth.ErrBearerRequired) {
		t.Fatalf("revoked token still authenticates: %v", err)
	}
	if _, err := pool.Exec(ctx, "UPDATE mcp_tokens SET expires_at=clock_timestamp() WHERE token_id=$1", assistant.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := tokens.Authenticate(ctx, assistant.Bearer); !errors.Is(err, auth.ErrBearerRequired) {
		t.Fatalf("expired token still authenticates: %v", err)
	}
	assistantSession, _, _, err := sessions.Login(ctx, buyer.Username, buyer.Password, "")
	if err != nil {
		t.Fatal(err)
	}
	assistant, err = tokens.IssueAssistant(ctx, principal, assistantSession)
	if err != nil {
		t.Fatal(err)
	}
	if err := sessions.Logout(ctx, assistantSession); err != nil {
		t.Fatal(err)
	}
	if _, _, err := tokens.Authenticate(ctx, assistant.Bearer); !errors.Is(err, auth.ErrBearerRequired) {
		t.Fatalf("assistant token survived its session: %v", err)
	}
	if _, err := tokens.IssueAssistant(ctx, principal, assistantSession); !errors.Is(err, auth.ErrSessionRequired) {
		t.Fatalf("assistant token issued from revoked session: %v", err)
	}

	_, adminPrincipal, _, err := sessions.Login(ctx, admin.Username, admin.Password, "")
	if err != nil {
		t.Fatal(err)
	}
	actorDID := "did:web:a.example:actor"
	actor, err := tokens.Issue(ctx, adminPrincipal, auth.TokenRequest{Kind: auth.TokenActor, SubjectDID: actorDID, Lifetime: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if got, _, err := tokens.Authenticate(ctx, actor.Bearer); err != nil || got.SubjectDID != actorDID || got.Kind != auth.TokenActor || got.Role != "" {
		t.Fatalf("actor token inherited administrative identity: %v", err)
	}
	if err := tokens.Revoke(ctx, principal, actor.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := tokens.Authenticate(ctx, actor.Bearer); err != nil {
		t.Fatal("another issuer revoked the actor token")
	}
	source.active = false
	if _, err := sessions.Authenticate(ctx, session); !registry.HasCode(err, registry.ErrCodeIdentityInactive) {
		t.Fatalf("browser account bypassed current registry identity: %v", err)
	}
	if _, _, err := tokens.Authenticate(ctx, actor.Bearer); !registry.HasCode(err, registry.ErrCodeIdentityInactive) {
		t.Fatalf("token issuer bypassed current registry identity: %v", err)
	}
	source.active = true

	admin.Password = "rotated-credential"
	if err := sessions.SeedAccounts(ctx, []auth.AccountSeed{admin, buyer}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := tokens.Authenticate(ctx, actor.Bearer); !errors.Is(err, auth.ErrBearerRequired) {
		t.Fatalf("prior issuer account revision still valid: %v", err)
	}
	if _, err := tokens.Issue(ctx, adminPrincipal, auth.TokenRequest{Kind: auth.TokenActor, SubjectDID: actorDID, Lifetime: time.Hour}); !errors.Is(err, auth.ErrSessionRequired) {
		t.Fatalf("old account revision issued a new token: %v", err)
	}
}

func account(name, did string, role auth.Role) auth.AccountSeed {
	return auth.AccountSeed{
		Username: name, Password: "test-credential",
		Principal: auth.Principal{DomainID: "A", SubjectID: did, Role: role, Management: registry.Management{
			MSPID: "AMsp", CertificateSHA256: strings.Repeat("a", 64),
		}},
	}
}

type authority struct {
	active  bool
	allowed []string
}

func (a *authority) VerifyPrincipal(context.Context, auth.Principal) error {
	if !a.active {
		return registry.Reject(registry.ErrCodeIdentityInactive)
	}
	return nil
}

func (a *authority) AllowedScopes(context.Context, auth.MCPIdentity) ([]string, error) {
	return a.allowed, nil
}

type passwords struct{}

func (passwords) Hash(password string) ([]byte, error) {
	return bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
}

func (passwords) Matches(hash []byte, password string) bool {
	return bcrypt.CompareHashAndPassword(hash, []byte(password)) == nil
}
