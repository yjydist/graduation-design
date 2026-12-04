//go:build db

package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"

	"grad/framework/gateway"
	"grad/framework/testkit"
	"grad/procurement/api"
	"grad/procurement/auth"
	"grad/procurement/domain"
	"grad/procurement/storage/postgres"
	"grad/protocol"
	"grad/protocol/registry"
)

func TestMain(m *testing.M) { os.Exit(testkit.RunWithPostgres(m)) }

func TestBrowserReconciliationRequiresLocalAuditorAndCSRF(t *testing.T) {
	const auditPath = "/api/audit/reconciliations"
	const caseID = "urn:grad:reconciliation:546276fd-a332-4108-82af-cfeb877d5add"
	pool := browserDB(t)
	admin := browserAccount("C", "admin", "did:web:c.local", auth.RoleAdmin)
	auditor := browserAccount("C", "auditor", "did:web:c.local", auth.RoleAuditor)
	buyer := browserAccount("A", "u", "did:web:a.local:u", auth.RoleBuyer)
	management := &auditManagement{}
	nodeC := newBrowser(t, pool, "C", admin, auditor)
	nodeC.Management = management
	handlerC := nodeC.Handler()
	nodeA := newBrowser(t, pool, "A", buyer)
	nodeA.Management = management
	handlerA := nodeA.Handler()
	adminSession, auditorSession := login(t, handlerC, admin), login(t, handlerC, auditor)
	buyerSession := login(t, handlerA, buyer)
	input := map[string]string{"caseId": caseID}

	for _, attempt := range []struct {
		handler http.Handler
		session browserSession
		body    any
		status  int
		code    string
	}{
		{handlerC, browserSession{}, input, 401, "SESSION_REQUIRED"},
		{handlerC, adminSession, map[string]int{"caseId": 123}, 403, protocol.ErrCodeAuditForbidden},
		{handlerA, buyerSession, input, 403, protocol.ErrCodeAuditForbidden},
		{handlerC, browserSession{cookie: auditorSession.cookie}, input, 403, "CSRF_INVALID"},
		{handlerC, auditorSession, map[string]string{"caseId": " "}, 400, protocol.ErrCodeInvalidSchema},
	} {
		r := request(attempt.handler, http.MethodPost, auditPath, attempt.body, attempt.session.cookie, attempt.session.csrf, "")
		body := response[struct{ Code string }](t, r, attempt.status)
		if body.Code != attempt.code || management.calls != 0 {
			t.Fatalf("forbidden or invalid audit reached management: code=%q calls=%d", body.Code, management.calls)
		}
	}

	r := request(handlerC, http.MethodPost, auditPath, input, auditorSession.cookie, auditorSession.csrf, "")
	view := response[protocol.AuditReconciliationResponse](t, r, http.StatusOK)
	if view.CaseID != caseID || management.calls != 1 || management.caller.Role != auth.RoleAuditor ||
		management.caller.DomainID != "C" || management.caller.SubjectID != auditor.SubjectID {
		t.Fatalf("audit binding changed between session and gateway: %+v", view)
	}
}

type auditManagement struct {
	api.Management
	calls  int
	caller auth.Principal
}

func (m *auditManagement) AuditReconciliation(_ context.Context, caller auth.Principal, caseID string) (*protocol.AuditReconciliationResponse, error) {
	m.calls++
	m.caller = caller
	return &protocol.AuditReconciliationResponse{CaseID: caseID, Outcome: gateway.OutcomeUnknown}, nil
}

func TestBrowserSessionsDraftsAndRevocation(t *testing.T) {
	pool := browserDB(t)
	buyer := browserAccount("A", "u", "did:web:a.local:u", auth.RoleBuyer)
	admin := browserAccount("A", "admin", "did:web:a.local", auth.RoleAdmin)
	workbench := newBrowser(t, pool, "A", buyer, admin)
	const delegate = "did:web:a.local:a1"
	const nowUnix = int64(1796100000)
	workflow := workbench.Workflow
	workflow.Delegate = delegate
	workflow.Now = func() time.Time { return time.Unix(nowUnix, 0) }
	control := &runOperations{}
	workflow.Operations = control
	workbench.Workflow = workflow

	handler := workbench.Handler()
	if r := request(handler, http.MethodGet, "/api/session", nil, nil, "", ""); r.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated session lookup status = %d", r.Code)
	}
	session := login(t, handler, buyer)
	draft := map[string]any{
		"productId": domain.ProductP1, "quantity": 1, "mode": registry.ModeResourcePreauth,
		"maxAmountMinor": 100000, "expiresAt": nowUnix + 3600, "description": "role-bound draft",
	}
	if r := request(handler, http.MethodPost, "/api/drafts", draft, session.cookie, "", ""); r.Code != http.StatusForbidden {
		t.Fatalf("request without CSRF reached the operation: %d", r.Code)
	}
	r := request(handler, http.MethodPost, "/api/drafts", draft, session.cookie, session.csrf, "")
	saved := response[domain.Draft](t, r, http.StatusCreated)
	if saved.DraftID == "" || saved.Version != 1 || saved.DelegateDID != delegate {
		t.Fatalf("draft omitted generated server values: %+v", saved)
	}
	draft["version"] = saved.Version
	if r := request(handler, http.MethodPut, "/api/drafts/"+saved.DraftID, draft, session.cookie, session.csrf, ""); r.Code != http.StatusBadRequest {
		t.Fatalf("draft update without delegate status = %d", r.Code)
	}
	draft["delegateDid"] = saved.DelegateDID
	r = request(handler, http.MethodPut, "/api/drafts/"+saved.DraftID, draft, session.cookie, session.csrf, "")
	saved = response[domain.Draft](t, r, http.StatusOK)
	if saved.Version != 2 {
		t.Fatalf("draft update version = %d", saved.Version)
	}
	confirm := map[string]any{"version": saved.Version}
	run := response[domain.Run](t, request(handler, http.MethodPost, "/api/drafts/"+saved.DraftID+"/confirm", confirm, session.cookie, session.csrf, ""), http.StatusAccepted)
	repeated := response[domain.Run](t, request(handler, http.MethodPost, "/api/drafts/"+saved.DraftID+"/confirm", confirm, session.cookie, session.csrf, ""), http.StatusAccepted)
	if run.RunID == "" || run.RunID != repeated.RunID {
		t.Fatal("draft confirmation did not reuse its confirmed run")
	}
	revoke := "/api/runs/" + run.RunID + "/revoke"
	if r := request(handler, http.MethodPost, revoke, nil, session.cookie, session.csrf, ""); r.Code != http.StatusBadRequest {
		t.Fatalf("revoke without idempotency key = %d", r.Code)
	}
	adminSession := login(t, handler, admin)
	if r := request(handler, http.MethodPost, revoke, nil, adminSession.cookie, adminSession.csrf, "admin-key"); r.Code != http.StatusForbidden {
		t.Fatalf("administrator reached buyer-owned revoke route = %d", r.Code)
	}
	reassign := "/api/runs/" + run.RunID + "/reassign"
	if r := request(handler, http.MethodPost, reassign, nil, session.cookie, "", "test-key"); r.Code != http.StatusForbidden {
		t.Fatalf("reassignment without CSRF = %d", r.Code)
	}
	if r := request(handler, http.MethodPost, reassign, nil, session.cookie, session.csrf, ""); r.Code != http.StatusBadRequest {
		t.Fatalf("reassignment without idempotency key = %d", r.Code)
	}
	if r := request(handler, http.MethodPost, reassign, nil, adminSession.cookie, adminSession.csrf, "admin-key"); r.Code != http.StatusForbidden {
		t.Fatalf("administrator reached buyer-owned reassignment route = %d", r.Code)
	}
	approved := response[domain.Run](t, request(handler, http.MethodPost, reassign, nil, session.cookie, session.csrf, "buyer-reassignment"), http.StatusAccepted)
	if approved.RunID != run.RunID || control.reassignmentOwner != buyer.SubjectID || control.reassignmentKey != "buyer-reassignment" {
		t.Fatal("reassignment omitted the authenticated buyer, run, or request key")
	}
	r = request(handler, http.MethodPost, revoke, nil, session.cookie, session.csrf, "run-revoke")
	revoked := response[domain.Run](t, r, http.StatusAccepted)
	if revoked.GrantStatus != registry.Revoked || control.method != "RevokeGrant" || control.key != "run-revoke" || control.called != 1 {
		t.Fatal("revoke did not delegate exactly one owner-scoped operation")
	}

	for _, scenario := range []struct {
		domain string
		role   auth.Role
	}{
		{"B", auth.RoleAdmin},
		{"C", auth.RoleAuditor},
	} {
		t.Run(scenario.domain, func(t *testing.T) {
			account := browserAccount(scenario.domain, "member", "did:web:"+strings.ToLower(scenario.domain)+".local:member", scenario.role)
			domainHandler := newBrowser(t, pool, scenario.domain, account).Handler()
			bound := login(t, domainHandler, account)
			view := response[auth.SessionView](t, request(domainHandler, http.MethodGet, "/api/session", nil, bound.cookie, "", ""), http.StatusOK)
			if view.DomainID != scenario.domain || view.Role != scenario.role {
				t.Fatal("browser session was not bound to its role and domain")
			}
			foreign := *session.cookie
			foreign.Name = bound.cookie.Name
			if r := request(domainHandler, http.MethodGet, "/api/session", nil, &foreign, "", ""); r.Code != http.StatusUnauthorized {
				t.Fatalf("foreign session digest accepted: %d", r.Code)
			}
		})
	}

	if r := request(handler, http.MethodPost, "/api/session/logout", nil, session.cookie, session.csrf, ""); r.Code != http.StatusNoContent {
		t.Fatalf("logout status = %d", r.Code)
	}
	if r := request(handler, http.MethodGet, "/api/session", nil, session.cookie, "", ""); r.Code != http.StatusUnauthorized {
		t.Fatalf("revoked cookie accepted: %d", r.Code)
	}
}

func TestBrowserMCPMetadataSkipsIneligibleActors(t *testing.T) {
	pool := browserDB(t)
	const b1, b2 = "did:web:b.local:b1", "did:web:b.local:b2"
	principal := browserAccount("B", "admin", "did:web:b.local:admin", auth.RoleAdmin)
	browser := newBrowser(t, pool, "B", principal)
	authority := &browserAuthority{actorErrors: map[string]error{b1: auth.ErrScopeForbidden}}
	tokens, err := auth.NewTokenService(postgres.NewTokenStore(pool, "fixture-deployment", "B"), "fixture-deployment", "B", authority, authority)
	if err != nil {
		t.Fatal(err)
	}
	browser.Tokens, browser.LocalActors = tokens, []string{b1, b2}
	handler := browser.Handler()
	session := login(t, handler, principal)
	info := func() *httptest.ResponseRecorder {
		return request(handler, http.MethodGet, "/api/mcp", nil, session.cookie, "", "")
	}
	view := response[struct {
		UserScopes []string          `json:"userScopes"`
		Actors     []api.ActorOption `json:"actors"`
	}](t, info(), http.StatusOK)
	if len(view.UserScopes) != 1 || len(view.Actors) != 1 || view.Actors[0].SubjectDID != b2 || len(view.Actors[0].Scopes) != 1 {
		t.Fatalf("incorrect eligible actors or user scopes: %+v", view)
	}
	for _, token := range []struct {
		Kind     auth.TokenKind `json:"kind"`
		Subject  string         `json:"subjectDid,omitempty"`
		Lifetime int64          `json:"lifetimeSeconds"`
		Scopes   []string       `json:"scopes"`
	}{{auth.TokenUser, "", 60, view.UserScopes}, {auth.TokenActor, b2, 60, view.Actors[0].Scopes}} {
		r := request(handler, http.MethodPost, "/api/mcp/tokens", token, session.cookie, session.csrf, "")
		if r.Code != http.StatusCreated {
			t.Fatalf("eligible %s token issuance returned %d", token.Kind, r.Code)
		}
	}
	authority.actorErrors[b1] = errors.New("actor state unavailable")
	if r := info(); r.Code != http.StatusInternalServerError {
		t.Fatalf("state read failure returned %d", r.Code)
	}
}

func TestBrowserAssistantUsesOnlyCurrentUserScope(t *testing.T) {
	pool := browserDB(t)
	principal := browserAccount("A", "u", "did:web:a.local:u", auth.RoleBuyer)
	browser := newBrowser(t, pool, "A", principal)
	store := postgres.NewProposalStore(pool, browser.Workflow.Deployment, "A")
	browser.ChatProposals = store.ProposalsForRequest
	proposals := domain.ProposalService{Repository: store, Apply: func(context.Context, domain.ProposalScope, domain.ProposalClaim) (domain.OperationReceipt, error) {
		t.Error("unpublished proposal reached the business operation")
		return domain.OperationReceipt{}, nil
	}}
	browser.ConfirmProposal = proposals.Confirm
	browser.EditPurchaseProposal = func(ctx context.Context, scope domain.ProposalScope, ref domain.ProposalRef, edit domain.Draft) (domain.OperationProposal, error) {
		return store.EditPurchaseProposal(ctx, scope, ref, func(context.Context, domain.Draft) (domain.Draft, error) {
			t.Error("unpublished proposal reached the draft update")
			return edit, nil
		})
	}
	const callback = "http://procurement-a:8080/mcp"
	history := []map[string]string{
		{"role": "user", "content": "List my runs"},
		{"role": "assistant", "content": "Found run-123"},
	}
	var mounted atomic.Bool
	var chatCount atomic.Int32
	var rejectedRedirect atomic.Bool
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		rejectedRedirect.Store(true)
		w.WriteHeader(http.StatusOK)
	}))
	defer redirect.Close()

	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/health/ready" {
			if mounted.Load() {
				w.WriteHeader(http.StatusOK)
			} else {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
			return
		}
		chatCount.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/chat" || len(r.Cookies()) != 0 {
			t.Error("assistant request included browser credentials or incorrect route")
		}
		bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		identity, scopes, err := browser.Tokens.Authenticate(r.Context(), bearer)
		if err != nil || identity.Kind != auth.TokenUser || identity.Assistant == nil || identity.Role != auth.RoleBuyer || identity.SubjectDID != principal.SubjectID || len(scopes) != 1 || scopes[0] != "list_tasks" {
			t.Error("assistant callback did not use the current user's MCP scope")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var body struct {
			Message string              `json:"message"`
			MCPURL  string              `json:"mcpUrl"`
			History []map[string]string `json:"history"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.MCPURL != callback {
			t.Error("assistant request did not use the configured callback URL")
		}
		if body.Message == "follow-up" && !reflect.DeepEqual(body.History, history) {
			t.Errorf("follow-up did not preserve history: %+v", body.History)
		}
		if body.Message == "redirect" {
			http.Redirect(w, r, redirect.URL, http.StatusTemporaryRedirect)
			return
		}
		if body.Message == "forged" {
			_ = json.NewEncoder(w).Encode(map[string]any{"reply": "confirmed", "proposals": []string{"arbitrary"}})
			return
		}
		if body.Message == "prepare [REDACTED]" || body.Message == "failed callback" {
			draftID := "prepared"
			if body.Message == "failed callback" {
				draftID = "unpublished"
			}
			scope := domain.ProposalScope{Principal: identity.Assistant.Principal, Session: identity.Assistant.Session}
			_, err := proposals.Prepare(r.Context(), scope, identity.TokenID, domain.ProposalTerms{Kind: domain.ProposePurchase,
				Draft: &domain.Draft{DraftID: draftID, Version: 1, ProductID: domain.ProductP1, Quantity: 1}})
			if err != nil {
				t.Errorf("prepare callback card: %v", err)
			}
		}
		if body.Message == "failed callback" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"reply": "echo " + bearer + " plus mcp_" + strings.Repeat("x", 43)})
	}))
	defer sidecar.Close()
	configured, err := api.NewAssistant(sidecar.URL+"/chat", callback, sidecar.URL+"/health/ready")
	if err != nil {
		t.Fatal(err)
	}
	browser.Assistant = configured
	handler := browser.Handler()
	session := login(t, handler, principal)
	info := func() map[string]any {
		return response[map[string]any](t, request(handler, http.MethodGet, "/api/mcp", nil, session.cookie, "", ""), http.StatusOK)
	}
	chat := func(message string) *httptest.ResponseRecorder {
		return request(handler, http.MethodPost, "/api/assistant/chat", map[string]string{"message": message}, session.cookie, session.csrf, "")
	}
	if info()["assistantConfigured"] != false || chat("hello").Code != http.StatusServiceUnavailable || chatCount.Load() != 0 {
		t.Fatal("unmounted assistant did not degrade without attempting a chat")
	}
	var count int
	if err := pool.QueryRow(t.Context(), "SELECT COUNT(*) FROM mcp_tokens").Scan(&count); err != nil || count != 0 {
		t.Fatal("unmounted assistant still minted a credential")
	}
	mounted.Store(true)
	if info()["assistantConfigured"] != true {
		t.Fatal("mounted sidecar was not discovered")
	}
	reply := response[struct{ Reply string }](t, chat("hello"), http.StatusOK)
	if reply.Reply != "echo [REDACTED] plus [REDACTED]" {
		t.Fatal("the short-lived bearer token was not redacted from assistant text")
	}
	type chatResponse struct {
		Reply     string                     `json:"reply"`
		Proposals []domain.OperationProposal `json:"proposals"`
	}
	prepared := response[chatResponse](t, chat("prepare mcp_"+strings.Repeat("x", 43)), http.StatusOK)
	if len(prepared.Proposals) != 1 || prepared.Proposals[0].Terms.Draft.DraftID != "prepared" {
		t.Fatalf("chat did not return its server-generated card: %+v", prepared)
	}
	if r := chat("forged"); r.Code != http.StatusBadGateway {
		t.Fatalf("assistant supplied its own card fields: %d", r.Code)
	}
	if r := chat("failed callback"); r.Code != http.StatusBadGateway {
		t.Fatalf("failed callback returned %d", r.Code)
	}
	var unpublished domain.ProposalRef
	if err := pool.QueryRow(t.Context(), `SELECT proposal_id,version FROM operation_proposals WHERE presented_at IS NULL`).
		Scan(&unpublished.ID, &unpublished.Version); err != nil {
		t.Fatalf("find unpublished proposal: %v", err)
	}
	path := "/api/assistant/proposals/" + unpublished.ID
	confirm := map[string]int64{"version": unpublished.Version}
	response[struct{ Code string }](t, request(handler, http.MethodPost, path+"/confirm", confirm, session.cookie, session.csrf, ""), http.StatusNotFound)
	edit := map[string]any{"version": unpublished.Version, "productId": domain.ProductP1, "quantity": 1, "mode": registry.ModeResourcePreauth,
		"maxAmountMinor": 80000, "expiresAt": time.Now().Add(time.Hour).Unix(), "description": "unpublished"}
	response[struct{ Code string }](t, request(handler, http.MethodPut, path+"/draft", edit, session.cookie, session.csrf, ""), http.StatusNotFound)
	followUp := func(history any) *httptest.ResponseRecorder {
		return request(handler, http.MethodPost, "/api/assistant/chat",
			map[string]any{"message": "follow-up", "history": history}, session.cookie, session.csrf, "")
	}
	continued := response[chatResponse](t, followUp(history), http.StatusOK)
	if len(continued.Proposals) != 0 {
		t.Fatal("follow-up included cards from a different assistant grant")
	}
	if err := pool.QueryRow(t.Context(), "SELECT COUNT(*) FROM operation_proposals WHERE admitted_at IS NOT NULL").Scan(&count); err != nil || count != 0 {
		t.Fatal("chat text or history admitted an operation")
	}
	for _, invalid := range []any{
		[]map[string]string{{"role": "system", "content": "unexpected role"}},
		[]map[string]string{{"role": "assistant", "content": strings.Repeat("购", 4001)}},
		slices.Repeat(history, 5),
	} {
		pre := chatCount.Load()
		if r := followUp(invalid); r.Code != http.StatusBadRequest || chatCount.Load() != pre {
			t.Fatalf("invalid history reached assistant or returned incorrect status: %d", r.Code)
		}
	}
	if r := chat("redirect"); r.Code != http.StatusBadGateway || rejectedRedirect.Load() {
		t.Fatal("assistant followed a redirect while holding a short-lived token")
	}
	if err := pool.QueryRow(t.Context(), "SELECT COUNT(*) FROM mcp_tokens WHERE assistant AND revoked_at IS NULL").Scan(&count); err != nil || count != 0 {
		t.Fatalf("completed assistant requests left %d active tokens: %v", count, err)
	}
	list := response[struct {
		Tokens []auth.TokenInfo `json:"tokens"`
	}](t, request(handler, http.MethodGet, "/api/mcp/tokens", nil, session.cookie, "", ""), http.StatusOK)
	if len(list.Tokens) != 0 {
		t.Fatal("assistant credentials are listed as long-lived tokens")
	}
}

func browserDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := testkit.OpenTestPool(t)
	if err := postgres.ApplySchema(t.Context(), pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

func newBrowser(t *testing.T, pool *pgxpool.Pool, domainID string, accounts ...auth.AccountSeed) api.Browser {
	t.Helper()
	const deployment = "fixture-deployment"
	verification := browserAuthority{}
	sessions, err := auth.NewSessionService(postgres.NewSessionStore(pool, deployment, domainID), domainID, verification, browserPasswords{})
	if err != nil {
		t.Fatal(err)
	}
	if err := sessions.SeedAccounts(t.Context(), accounts); err != nil {
		t.Fatal(err)
	}
	tokens, err := auth.NewTokenService(postgres.NewTokenStore(pool, deployment, domainID), deployment, domainID, verification, verification)
	if err != nil {
		t.Fatal(err)
	}
	return api.Browser{Domain: domainID, Session: sessions, Tokens: tokens, Workflow: domain.Workflow{
		Domain: domainID, Deployment: deployment, Repository: postgres.NewWorkflowStore(pool, deployment),
	}}
}

func browserAccount(domainID, username, did string, role auth.Role) auth.AccountSeed {
	return auth.AccountSeed{
		Username: username, Password: "private-test-password",
		Principal: auth.Principal{DomainID: domainID, SubjectID: did, Role: role, Management: registry.Management{
			MSPID: domainID + "Msp", CertificateSHA256: strings.Repeat("a", 64),
		}},
	}
}

type browserSession struct {
	cookie *http.Cookie
	csrf   string
}

func login(t *testing.T, handler http.Handler, account auth.AccountSeed) browserSession {
	t.Helper()
	r := request(handler, http.MethodPost, "/api/session/login", map[string]string{"username": account.Username, "password": account.Password}, nil, "", "")
	view := response[auth.SessionView](t, r, http.StatusOK)
	cookies := r.Result().Cookies()
	want := "__Host-grad-workbench-" + strings.ToLower(account.DomainID)
	if len(cookies) != 1 || cookies[0].Name != want || !cookies[0].Secure || !cookies[0].HttpOnly ||
		cookies[0].SameSite != http.SameSiteStrictMode || cookies[0].Path != "/" || cookies[0].Domain != "" || view.CSRFToken == "" {
		t.Fatal("browser response lacks a scoped secure session cookie or CSRF token")
	}
	if r.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("session response can be cached")
	}
	return browserSession{cookie: cookies[0], csrf: view.CSRFToken}
}

func request(handler http.Handler, method, path string, body any, cookie *http.Cookie, csrf, key string) *httptest.ResponseRecorder {
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(raw))
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func response[T any](t *testing.T, rec *httptest.ResponseRecorder, status int) T {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("response status = %d, want %d: %s", rec.Code, status, rec.Body)
	}
	var value T
	if err := json.Unmarshal(rec.Body.Bytes(), &value); err != nil {
		t.Fatal(err)
	}
	return value
}

type browserAuthority struct{ actorErrors map[string]error }

func (browserAuthority) VerifyPrincipal(context.Context, auth.Principal) error { return nil }

func (a browserAuthority) AllowedScopes(_ context.Context, identity auth.MCPIdentity) ([]string, error) {
	if err := a.actorErrors[identity.SubjectDID]; err != nil {
		return nil, err
	}
	return []string{"list_tasks"}, nil
}

type browserPasswords struct{}

func (browserPasswords) Hash(password string) ([]byte, error) {
	return bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
}

func (browserPasswords) Matches(hash []byte, password string) bool {
	return bcrypt.CompareHashAndPassword(hash, []byte(password)) == nil
}

type runOperations struct {
	called                             int
	method, key                        string
	reassignmentOwner, reassignmentKey string
}

func (o *runOperations) Control(_ context.Context, _ auth.Principal, run domain.Run, method, key string) (domain.Run, error) {
	o.called++
	o.method, o.key = method, key
	run.GrantStatus = registry.Revoked
	return run, nil
}

func (o *runOperations) ApproveReassignment(_ context.Context, principal auth.Principal, _ domain.Run, key string) error {
	o.reassignmentOwner, o.reassignmentKey = principal.SubjectID, key
	return nil
}

func (*runOperations) Check(context.Context, domain.Dispatch, bool) error { return nil }
func (*runOperations) Invoke(context.Context, domain.Dispatch, domain.ToolCommand) (any, error) {
	return nil, nil
}
func (*runOperations) Completed(context.Context, domain.Dispatch) (bool, error) { return false, nil }
func (*runOperations) RunProgress(_ context.Context, run domain.Run) (domain.RunProgress, error) {
	return domain.RunProgress{RunID: run.RunID, Phase: domain.PhaseRegistering, BusinessStatus: run.Status}, nil
}
func (*runOperations) Evidence(context.Context, string) (domain.Evidence, error) {
	return domain.Evidence{Decisions: []gateway.DecisionRecord{}}, nil
}
