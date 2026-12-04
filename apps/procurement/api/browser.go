// Package api connects the workbench session and domain operations to HTTP.
package api

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"grad/framework/identity"
	"grad/framework/transport/httpx"
	"grad/procurement/auth"
	"grad/procurement/domain"
	"grad/protocol"
	"grad/protocol/registry"
)

//go:embed openapi.json
var openAPI []byte

const sessionCookiePrefix = "__Host-grad-workbench-"

type AuthorityView = domain.AuthoritySummary

type ActorOption struct {
	SubjectDID string   `json:"subjectDid"`
	Scopes     []string `json:"scopes"`
}

type Management interface {
	Authority(context.Context) (AuthorityView, error)
	SetAuthority(context.Context, auth.Principal, string, uint64, string) (*identity.OperationView, error)
	Operation(context.Context, auth.Principal, string) (*identity.OperationView, error)
	Decision(context.Context, auth.Principal, string) (domain.DecisionDetails, error)
	AuditReconciliation(context.Context, auth.Principal, string) (*protocol.AuditReconciliationResponse, error)
	ReadReconciliationAudit(context.Context, auth.Principal, string, int64) (*protocol.AuditReconciliationResponse, error)
}

// BuildIdentity identifies the deployment and executable observed in each domain.
type BuildIdentity struct {
	DeploymentID string            `json:"deploymentId"`
	Backends     map[string]string `json:"backends"`
}

type Browser struct {
	Domain               string
	Session              *auth.SessionService
	Tokens               *auth.TokenService
	Workflow             domain.Workflow
	Management           Management
	LocalActors          []string
	ToolTraces           func(context.Context, string) ([]domain.ToolTrace, error)
	DispatchTraces       func(context.Context, []string) ([]domain.ToolTrace, error)
	MCP                  http.Handler
	Ready                func(context.Context) error
	Assistant            *Assistant
	BuildIdentity        func(context.Context) (BuildIdentity, error)
	ConfirmProposal      func(context.Context, domain.ProposalScope, domain.ProposalRef) (domain.OperationReceipt, error)
	EditPurchaseProposal func(context.Context, domain.ProposalScope, domain.ProposalRef, domain.Draft) (domain.OperationProposal, error)
	ChatProposals        func(context.Context, domain.ProposalScope, string) ([]domain.OperationProposal, error)
	PresentedProposals   func(context.Context, domain.ProposalScope) ([]domain.PresentedProposal, error)
}

func (b Browser) Handler() http.Handler {
	mux := http.NewServeMux()
	if b.MCP != nil {
		mux.Handle("/mcp", b.MCP)
	}
	mux.HandleFunc("GET /api/openapi.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(openAPI)
	})
	mux.HandleFunc("GET /api/health/ready", func(w http.ResponseWriter, r *http.Request) {
		var err error
		if b.Ready != nil {
			err = b.Ready(r.Context())
		}
		write(w, r, 200, map[string]any{"domainId": b.Domain, "ready": true}, err)
	})
	mux.HandleFunc("GET /api/build-identity", b.session(func(w http.ResponseWriter, r *http.Request, principal auth.Principal, _ string) {
		if b.Domain != "A" || principal.Role != auth.RoleBuyer || b.BuildIdentity == nil {
			write(w, r, 0, nil, forbidden())
			return
		}
		identity, err := b.BuildIdentity(r.Context())
		write(w, r, 200, identity, err)
	}))
	mux.HandleFunc("POST /api/session/login", b.login)
	b.mountSession(mux)
	b.mountManagement(mux)
	b.mountWorkflow(mux)
	b.mountTokens(mux)
	if b.ConfirmProposal != nil {
		mux.HandleFunc("POST /api/assistant/proposals/{proposalId}/confirm", b.session(b.confirmProposal))
	}
	if b.EditPurchaseProposal != nil {
		mux.HandleFunc("PUT /api/assistant/proposals/{proposalId}/draft", b.session(b.editPurchaseProposal))
	}
	if b.PresentedProposals != nil {
		mux.HandleFunc("GET /api/assistant/proposals", b.session(func(w http.ResponseWriter, r *http.Request, p auth.Principal, session string) {
			cards, err := b.PresentedProposals(r.Context(), domain.ProposalScope{Principal: p, Session: auth.BindSession(session)})
			write(w, r, http.StatusOK, append([]domain.PresentedProposal{}, cards...), err)
		}))
	}
	return httpx.JSONRoutes(mux)
}

func (b Browser) editPurchaseProposal(w http.ResponseWriter, r *http.Request, p auth.Principal, session string) {
	var input struct {
		Version        int64  `json:"version"`
		ProductID      string `json:"productId"`
		Quantity       int64  `json:"quantity"`
		Mode           string `json:"mode"`
		MaxAmountMinor int64  `json:"maxAmountMinor"`
		ExpiresAt      int64  `json:"expiresAt"`
		Description    string `json:"description"`
	}
	if !httpx.DecodeRequest(w, r, &input) {
		return
	}
	scope := domain.ProposalScope{Principal: p, Session: auth.BindSession(session)}
	ref := domain.ProposalRef{ID: r.PathValue("proposalId"), Version: input.Version}
	card, err := b.EditPurchaseProposal(r.Context(), scope, ref, domain.Draft{ProductID: input.ProductID,
		Quantity: input.Quantity, Mode: input.Mode, MaxAmountMinor: input.MaxAmountMinor, ExpiresAt: input.ExpiresAt,
		Description: input.Description})
	write(w, r, http.StatusOK, card, err)
}

func (b Browser) confirmProposal(w http.ResponseWriter, r *http.Request, p auth.Principal, session string) {
	var input struct {
		Version int64 `json:"version"`
	}
	if err := httpx.DecodeStrictJSON(r, &input); err != nil {
		write(w, r, 0, nil, err)
		return
	}
	scope := domain.ProposalScope{Principal: p, Session: auth.BindSession(session)}
	ref := domain.ProposalRef{ID: r.PathValue("proposalId"), Version: input.Version}
	receipt, err := b.ConfirmProposal(r.Context(), scope, ref)
	write(w, r, http.StatusOK, receipt, err)
}

type sessionRoute func(http.ResponseWriter, *http.Request, auth.Principal, string)

func (b Browser) session(route sessionRoute) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		token := b.browserToken(r)
		principal, err := b.Session.Authenticate(r.Context(), token)
		if err != nil {
			write(w, r, 0, nil, err)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !auth.VerifyCSRF(token, r.Header.Get("X-CSRF-Token")) {
			write(w, r, 0, nil, registry.NewError("CSRF_INVALID", "invalid CSRF token"))
			return
		}
		route(w, r, principal, token)
	}
}

func (b Browser) mountSession(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/session", b.session(func(w http.ResponseWriter, r *http.Request, p auth.Principal, token string) {
		write(w, r, 200, auth.BuildSessionView(p, token), nil)
	}))
	mux.HandleFunc("POST /api/session/logout", b.session(func(w http.ResponseWriter, r *http.Request, _ auth.Principal, token string) {
		err := b.Session.Logout(r.Context(), token)
		if err == nil {
			http.SetCookie(w, &http.Cookie{Name: b.sessionCookieName(), Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
		}
		write(w, r, 204, nil, err)
	}))
}

func (b Browser) sessionCookieName() string {
	return sessionCookiePrefix + strings.ToLower(b.Domain)
}

func (b Browser) browserToken(r *http.Request) string {
	cookie, err := r.Cookie(b.sessionCookieName())
	if err != nil {
		return ""
	}
	return cookie.Value
}

func (b Browser) login(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var input struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !httpx.DecodeRequest(w, r, &input) {
		return
	}
	token, principal, expires, err := b.Session.Login(r.Context(), input.Username, input.Password, b.browserToken(r))
	if err == nil {
		http.SetCookie(w, &http.Cookie{
			Name: b.sessionCookieName(), Value: token, Path: "/", Expires: expires, Secure: true,
			HttpOnly: true, SameSite: http.SameSiteStrictMode,
		})
	}
	write(w, r, 200, auth.BuildSessionView(principal, token), err)
}

func (b Browser) mountManagement(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/audit/reconciliations/{caseId}", b.session(func(w http.ResponseWriter, r *http.Request, p auth.Principal, _ string) {
		if p.DomainID != "C" || p.Role != auth.RoleAuditor {
			write(w, r, 0, nil, registry.Reject(registry.ErrCodeAuditForbidden))
			return
		}
		id := r.PathValue("caseId")
		rev := r.URL.Query().Get("checkNo")
		var number int64
		var err error
		if rev != "" {
			number, err = strconv.ParseInt(rev, 10, 64)
		}
		if id == "" || len(id) > 128 || strings.TrimSpace(id) != id || err != nil || number < 0 {
			write(w, r, 0, nil, registry.Reject(protocol.ErrCodeInvalidSchema))
			return
		}
		audit, err := b.Management.ReadReconciliationAudit(r.Context(), p, id, number)
		if err != nil {
			write(w, r, 0, nil, err)
			return
		}
		write(w, r, http.StatusOK, projectReconciliation(audit), nil)
	}))
	mux.HandleFunc("GET /api/management/purchasing-authority", b.session(func(w http.ResponseWriter, r *http.Request, p auth.Principal, _ string) {
		if p.Role != auth.RoleAdmin {
			write(w, r, 0, nil, forbidden())
			return
		}
		response, err := b.Management.Authority(r.Context())
		write(w, r, 200, response, err)
	}))
	mux.HandleFunc("POST /api/management/purchasing-authority", b.session(func(w http.ResponseWriter, r *http.Request, p auth.Principal, _ string) {
		if p.Role != auth.RoleAdmin {
			write(w, r, 0, nil, forbidden())
			return
		}
		var input struct {
			ExpectedRevision    uint64  `json:"expectedRevision"`
			PurchasingAuthority *string `json:"purchasingAuthority"`
		}
		if !httpx.DecodeRequest(w, r, &input) {
			return
		}
		key, err := httpx.RequireIdempotencyKey(r)
		if err != nil {
			write(w, r, 0, nil, err)
			return
		}
		subject := ""
		if input.PurchasingAuthority != nil {
			subject = *input.PurchasingAuthority
		}
		result, err := b.Management.SetAuthority(r.Context(), p, key, input.ExpectedRevision, subject)
		write(w, r, 202, result, err)
	}))
	mux.HandleFunc("GET /api/operations/{operationId}", b.session(func(w http.ResponseWriter, r *http.Request, p auth.Principal, _ string) {
		result, err := b.Management.Operation(r.Context(), p, r.PathValue("operationId"))
		write(w, r, 200, result, err)
	}))
	mux.HandleFunc("POST /api/audit/reconciliations", b.session(func(w http.ResponseWriter, r *http.Request, p auth.Principal, _ string) {
		if b.Domain != "C" || p.DomainID != "C" || p.Role != auth.RoleAuditor {
			write(w, r, 0, nil, registry.Reject(registry.ErrCodeAuditForbidden))
			return
		}
		var input struct {
			CaseID string `json:"caseId"`
		}
		if !httpx.DecodeRequest(w, r, &input) {
			return
		}
		if input.CaseID == "" || len(input.CaseID) > 128 || strings.TrimSpace(input.CaseID) != input.CaseID {
			write(w, r, 0, nil, registry.NewError(protocol.ErrCodeInvalidSchema, "a reconciliation case ID is required"))
			return
		}
		result, err := b.Management.AuditReconciliation(r.Context(), p, input.CaseID)
		if err != nil {
			write(w, r, 0, nil, err)
			return
		}
		write(w, r, 200, projectReconciliation(result), nil)
	}))
	mux.HandleFunc("GET /api/decisions/{decisionId}", b.session(func(w http.ResponseWriter, r *http.Request, p auth.Principal, _ string) {
		if !(p.Role == auth.RoleAuditor && b.Domain == "C") && !(p.Role == auth.RoleBuyer && b.Domain == "A") {
			write(w, r, 0, nil, registry.Reject(registry.ErrCodeAuditForbidden))
			return
		}
		ctx := r.Context()
		details, err := b.Management.Decision(ctx, p, r.PathValue("decisionId"))
		if err != nil {
			write(w, r, 0, nil, err)
			return
		}
		view := projectDecision(b.Workflow.Deployment, details.DecisionRecord)
		if details.Trust.DomainID == "" {
			details.Trust.DomainID = view.DomainID
		}
		view.DecisionTrust = details.Trust
		write(w, r, 200, view, nil)
	}))
}

func (b Browser) mountWorkflow(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/drafts", b.session(b.saveDraft))
	mux.HandleFunc("PUT /api/drafts/{draftId}", b.session(b.saveDraft))
	mux.HandleFunc("GET /api/drafts/{draftId}", b.session(func(w http.ResponseWriter, r *http.Request, p auth.Principal, _ string) {
		item, err := b.Workflow.Draft(r.Context(), p, r.PathValue("draftId"))
		write(w, r, 200, item, err)
	}))
	mux.HandleFunc("POST /api/drafts/{draftId}/confirm", b.session(func(w http.ResponseWriter, r *http.Request, p auth.Principal, _ string) {
		var input struct {
			Version int64 `json:"version"`
		}
		if !httpx.DecodeRequest(w, r, &input) {
			return
		}
		run, err := b.Workflow.Confirm(r.Context(), p, r.PathValue("draftId"), input.Version)
		write(w, r, 202, run, err)
	}))
	mux.HandleFunc("GET /api/runs", b.session(b.listRuns))
	mux.HandleFunc("GET /api/runs/{runId}", b.session(func(w http.ResponseWriter, r *http.Request, p auth.Principal, _ string) {
		run, err := b.Workflow.Run(r.Context(), p, r.PathValue("runId"))
		if err != nil {
			write(w, r, 0, nil, err)
			return
		}
		traces, err := b.runTraces(r.Context(), run.RunID)
		write(w, r, 200, runView{Run: run, Traces: traces}, err)
	}))
	mux.HandleFunc("GET /api/runs/{runId}/evidence", b.session(func(w http.ResponseWriter, r *http.Request, p auth.Principal, _ string) {
		evidence, err := b.Workflow.Evidence(r.Context(), p, r.PathValue("runId"))
		write(w, r, 200, projectEvidence(b.Workflow.Deployment, evidence), err)
	}))
	mux.HandleFunc("GET /api/runs/{runId}/progress", b.session(func(w http.ResponseWriter, r *http.Request, p auth.Principal, _ string) {
		progress, err := b.Workflow.Progress(r.Context(), p, r.PathValue("runId"))
		write(w, r, 200, progress, err)
	}))
	mux.HandleFunc("POST /api/runs/{runId}/reassign", b.session(func(w http.ResponseWriter, r *http.Request, p auth.Principal, _ string) {
		key, err := httpx.RequireIdempotencyKey(r)
		if err != nil {
			write(w, r, 0, nil, err)
			return
		}
		run, err := b.Workflow.Reassign(r.Context(), p, r.PathValue("runId"), key)
		write(w, r, 202, run, err)
	}))
	for route, method := range map[string]string{"suspend": "SuspendGrant", "resume": "ResumeGrant", "revoke": "RevokeGrant"} {
		mux.HandleFunc("POST /api/runs/{runId}/"+route, b.session(func(w http.ResponseWriter, r *http.Request, p auth.Principal, _ string) {
			key, err := httpx.RequireIdempotencyKey(r)
			if err != nil {
				write(w, r, 0, nil, err)
				return
			}
			run, err := b.Workflow.Control(r.Context(), p, r.PathValue("runId"), method, key)
			write(w, r, 202, run, err)
		}))
	}
	mux.HandleFunc("GET /api/dispatches", b.session(func(w http.ResponseWriter, r *http.Request, p auth.Principal, _ string) {
		items, err := b.Workflow.Dispatches(r.Context(), p)
		traces := make(map[string][]domain.ToolTrace)
		if err == nil && len(items) > 0 && b.DispatchTraces != nil {
			runIDs := make([]string, 0, len(items))
			for _, item := range items {
				runIDs = append(runIDs, item.RunID)
			}
			var batch []domain.ToolTrace
			batch, err = b.DispatchTraces(r.Context(), runIDs)
			for _, trace := range batch {
				traces[trace.RunID] = append(traces[trace.RunID], trace)
			}
		}
		views := make([]dispatchView, 0, len(items))
		for _, item := range items {
			view := projectDispatch(item)
			view.Traces = projectToolTraces(traces[item.RunID])
			views = append(views, view)
		}
		write(w, r, 200, struct {
			Dispatches []dispatchView `json:"dispatches"`
		}{views}, err)
	}))
}

func (b Browser) listRuns(w http.ResponseWriter, r *http.Request, p auth.Principal, _ string) {
	if p.Role != auth.RoleBuyer {
		write(w, r, 0, nil, forbidden())
		return
	}
	query := r.URL.Query()
	filter := domain.RunFilter{
		Search: strings.TrimSpace(query.Get("search")), Status: query.Get("status"), Mode: query.Get("mode"),
	}
	if cursor := query.Get("before"); cursor != "" {
		at, id, found := strings.Cut(cursor, "/")
		confirmedAt, err := strconv.ParseInt(at, 10, 64)
		if !found || err != nil || confirmedAt < 0 || id == "" || len(id) > 128 || strings.Contains(id, "/") {
			write(w, r, 0, nil, registry.NewError(protocol.ErrCodeInvalidSchema, "invalid run cursor"))
			return
		}
		filter.Before = &domain.RunCursor{ConfirmedAt: confirmedAt, RunID: id}
	}
	page, err := b.Workflow.Repository.Runs(r.Context(), p.SubjectID, filter)
	reply := struct {
		Runs []domain.Run `json:"runs"`
		Next string       `json:"next,omitempty"`
	}{Runs: page.Runs}
	if page.Next != nil {
		reply.Next = strconv.FormatInt(page.Next.ConfirmedAt, 10) + "/" + page.Next.RunID
	}
	write(w, r, 200, reply, err)
}

func (b Browser) saveDraft(w http.ResponseWriter, r *http.Request, p auth.Principal, _ string) {
	var input struct {
		DraftID        string `json:"draftId,omitempty"`
		Version        *int64 `json:"version,omitempty"`
		ProductID      string `json:"productId"`
		Quantity       int64  `json:"quantity"`
		Mode           string `json:"mode"`
		MaxAmountMinor int64  `json:"maxAmountMinor"`
		ExpiresAt      int64  `json:"expiresAt"`
		DelegateDID    string `json:"delegateDid,omitempty"`
		Description    string `json:"description"`
	}
	if err := httpx.DecodeStrictJSON(r, &input); err != nil {
		write(w, r, 0, nil, err)
		return
	}
	id := r.PathValue("draftId")
	if (input.DraftID != "" && input.DraftID != id) ||
		(id == "" && input.Version != nil) ||
		(id != "" && (input.Version == nil || *input.Version < 1 || input.DelegateDID == "")) ||
		strings.TrimSpace(input.Description) == "" {
		write(w, r, 0, nil, registry.NewError(protocol.ErrCodeInvalidSchema, "draft terms, version or id do not match the operation"))
		return
	}
	draft := domain.Draft{
		DraftID: id, ProductID: input.ProductID, Quantity: input.Quantity, Mode: input.Mode,
		MaxAmountMinor: input.MaxAmountMinor, ExpiresAt: input.ExpiresAt, DelegateDID: input.DelegateDID,
		Description: input.Description,
	}
	if input.Version != nil {
		draft.Version = *input.Version
	}
	if draft.DelegateDID == "" {
		draft.DelegateDID = b.Workflow.Delegate
	}
	saved, err := b.Workflow.SaveDraft(r.Context(), p, draft)
	code := http.StatusOK
	if id == "" {
		code = http.StatusCreated
	}
	write(w, r, code, saved, err)
}

func (b Browser) mountTokens(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/mcp", b.session(func(w http.ResponseWriter, r *http.Request, p auth.Principal, _ string) {
		ctx := r.Context()
		user, err := b.Tokens.AvailableScopes(ctx, p, auth.TokenUser, "")
		if err != nil {
			write(w, r, 0, nil, err)
			return
		}
		actors := make([]ActorOption, 0)
		if p.Role == auth.RoleAdmin {
			for _, did := range b.LocalActors {
				scopes, err := b.Tokens.AvailableScopes(ctx, p, auth.TokenActor, did)
				if errors.Is(err, auth.ErrScopeForbidden) {
					continue
				}
				if err != nil {
					write(w, r, 0, nil, err)
					return
				}
				actors = append(actors, ActorOption{did, scopes})
			}
		}
		write(w, r, 200, struct {
			Endpoint            string        `json:"endpoint"`
			User                []string      `json:"userScopes"`
			Actors              []ActorOption `json:"actors"`
			AssistantConfigured bool          `json:"assistantConfigured"`
		}{"/mcp", user, actors, b.Assistant.configured(ctx)}, nil)
	}))
	mux.HandleFunc("GET /api/mcp/tokens", b.session(func(w http.ResponseWriter, r *http.Request, p auth.Principal, _ string) {
		items, err := b.Tokens.List(r.Context(), p)
		write(w, r, 200, struct {
			Tokens []auth.TokenInfo `json:"tokens"`
		}{append([]auth.TokenInfo{}, items...)}, err)
	}))
	mux.HandleFunc("POST /api/mcp/tokens", b.session(func(w http.ResponseWriter, r *http.Request, p auth.Principal, _ string) {
		var input struct {
			Kind     auth.TokenKind `json:"kind"`
			Subject  string         `json:"subjectDid,omitempty"`
			Scopes   []string       `json:"scopes"`
			Lifetime int64          `json:"lifetimeSeconds"`
		}
		if !httpx.DecodeRequest(w, r, &input) {
			return
		}
		if len(input.Scopes) == 0 || input.Lifetime <= 0 || input.Lifetime > int64(auth.MaxTokenLifetime/time.Second) {
			write(w, r, 0, nil, auth.ErrInvalidToken)
			return
		}
		token, err := b.Tokens.Issue(r.Context(), p, auth.TokenRequest{
			Kind: input.Kind, SubjectDID: input.Subject, Scopes: input.Scopes, Lifetime: time.Duration(input.Lifetime) * time.Second,
		})
		write(w, r, 201, token, err)
	}))
	mux.HandleFunc("DELETE /api/mcp/tokens/{id}", b.session(func(w http.ResponseWriter, r *http.Request, p auth.Principal, _ string) {
		write(w, r, 204, nil, b.Tokens.Revoke(r.Context(), p, r.PathValue("id")))
	}))
	mux.HandleFunc("POST /api/assistant/chat", b.session(b.chat))
}

type Assistant struct {
	endpoint, callback, readiness string
	client                        *http.Client
}

// NewAssistant configures the callback. Readiness is optional for external
// implementations, and lets an optional sidecar disappear without restarting
// the backend or advertising it when it is absent.
func NewAssistant(endpoint, callback string, readiness ...string) (*Assistant, error) {
	if endpoint == "" {
		return nil, nil
	}
	readyURL := ""
	if len(readiness) > 1 {
		return nil, errors.New("at most one assistant readiness URL may be configured")
	}
	if len(readiness) == 1 {
		readyURL = readiness[0]
	}
	if callback == "" {
		return nil, errors.New("MCP callback configuration is required")
	}
	urls := []string{endpoint, callback}
	if readyURL != "" {
		urls = append(urls, readyURL)
	}
	for _, raw := range urls {
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
			return nil, errors.New("invalid assistant endpoint or MCP callback configuration")
		}
	}
	return &Assistant{endpoint: endpoint, callback: callback, readiness: readyURL, client: &http.Client{
		Timeout: 55 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (a *Assistant) configured(ctx context.Context) bool {
	if a == nil {
		return false
	}
	if a.readiness == "" {
		return true
	}
	probe, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(probe, http.MethodGet, a.readiness, nil)
	if err != nil {
		return false
	}
	response, err := a.client.Do(request)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	return response.StatusCode == http.StatusOK
}

const (
	maxAssistantHistory      = 8
	maxAssistantMessageRunes = 4000
)

type assistantHistoryMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type assistantChatInput struct {
	Message string                    `json:"message"`
	History []assistantHistoryMessage `json:"history,omitempty"`
}

func validAssistantText(text string) bool {
	return strings.TrimSpace(text) != "" && utf8.RuneCountInString(text) <= maxAssistantMessageRunes
}

func (b Browser) chat(w http.ResponseWriter, r *http.Request, p auth.Principal, session string) {
	var input assistantChatInput
	if !httpx.DecodeRequest(w, r, &input) {
		return
	}
	if !validAssistantText(input.Message) || len(input.History) > maxAssistantHistory {
		write(w, r, 0, nil, registry.NewError(protocol.ErrCodeInvalidSchema, "invalid assistant message or history length"))
		return
	}
	for _, message := range input.History {
		if (message.Role != "user" && message.Role != "assistant") || !validAssistantText(message.Content) {
			write(w, r, 0, nil, registry.NewError(protocol.ErrCodeInvalidSchema, "invalid assistant history message"))
			return
		}
	}
	input.Message = auth.RedactMCPBearers(input.Message)
	for i := range input.History {
		input.History[i].Content = auth.RedactMCPBearers(input.History[i].Content)
	}
	ctx := r.Context()
	if !b.Assistant.configured(ctx) {
		write(w, r, 0, nil, assistantUnavailable())
		return
	}
	token, err := b.Tokens.IssueAssistant(ctx, p, session)
	if err != nil {
		write(w, r, 0, nil, err)
		return
	}
	retired := false
	retire := func() error {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		err := b.Tokens.RetireAssistant(cleanup, p, token.ID)
		if err != nil {
			slog.WarnContext(cleanup, "assistant token retirement failed")
		}
		retired = err == nil
		return err
	}
	defer func() {
		if !retired {
			_ = retire()
		}
	}()
	payload, _ := json.Marshal(struct {
		assistantChatInput
		MCPURL string `json:"mcpUrl"`
	}{input, b.Assistant.callback})
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, b.Assistant.endpoint, bytes.NewReader(payload))
	if err != nil {
		write(w, r, 0, nil, assistantUnavailable())
		return
	}
	request.Header.Set("Authorization", "Bearer "+token.Bearer)
	request.Header.Set("Content-Type", "application/json")
	response, err := b.Assistant.client.Do(request)
	if err != nil {
		write(w, r, 0, nil, assistantUpstreamError(err))
		return
	}
	defer response.Body.Close()
	var reply struct {
		Reply string `json:"reply"`
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, protocol.MaxJSONBytes+1))
	if err != nil || len(raw) > protocol.MaxJSONBytes || response.StatusCode != http.StatusOK || protocol.DecodeStrictJSON(raw, &reply) != nil ||
		strings.TrimSpace(reply.Reply) == "" {
		write(w, r, 0, nil, assistantUpstreamError(err))
		return
	}
	reply.Reply = auth.RedactMCPBearers(reply.Reply)
	if err := retire(); err != nil {
		write(w, r, 0, nil, err)
		return
	}
	cards := []domain.OperationProposal{}
	if b.ChatProposals != nil {
		scope := domain.ProposalScope{Principal: p, Session: auth.BindSession(session)}
		proposals, err := b.ChatProposals(ctx, scope, token.ID)
		if err != nil {
			write(w, r, 0, nil, err)
			return
		}
		cards = append(cards, proposals...)
	}
	write(w, r, 200, struct {
		Reply     string                     `json:"reply"`
		Proposals []domain.OperationProposal `json:"proposals"`
	}{reply.Reply, cards}, nil)
}

func assistantUnavailable() error {
	return registry.NewError("ASSISTANT_NOT_CONFIGURED", "assistant is unavailable")
}

func assistantUpstreamError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return registry.NewError("ASSISTANT_TIMEOUT", "assistant request timed out")
	}
	return registry.NewError("ASSISTANT_UPSTREAM_FAILED", "assistant request failed")
}

func forbidden() error {
	return registry.NewError(protocol.ErrCodePolicyDenied, "operation is not available to the current account")
}

func write(w http.ResponseWriter, r *http.Request, code int, body any, err error) {
	if err != nil {
		if status := applicationStatus(registry.CodeOf(err)); status > 0 {
			httpx.WriteError(w, status, httpx.RequestID(r), registry.CodeOf(err), nil, http.StatusText(status))
		} else {
			httpx.WriteDomainError(w, r, err)
		}
	} else if code == http.StatusNoContent {
		w.WriteHeader(code)
	} else {
		httpx.WriteJSON(w, code, body)
	}
}

func applicationStatus(code string) int {
	switch code {
	case "LOGIN_FAILED", "SESSION_REQUIRED":
		return 401
	case "CSRF_INVALID", "MCP_SCOPE_FORBIDDEN":
		return 403
	case "INVALID_MCP_TOKEN":
		return 400
	case "DRAFT_VERSION_CONFLICT", "PROPOSAL_VERSION_CONFLICT":
		return 409
	case "PROPOSAL_EXPIRED":
		return 410
	case "ASSISTANT_NOT_CONFIGURED":
		return 503
	case "ASSISTANT_UPSTREAM_FAILED":
		return 502
	case "ASSISTANT_TIMEOUT":
		return 504
	}
	return 0
}

// SupplierActionStatus maps procurement decisions onto the direct gateway HTTP contract.
func SupplierActionStatus(code string) int {
	switch code {
	case domain.CodeAmountLimit, domain.CodeQuoteScope:
		return http.StatusForbidden
	case domain.CodeQuoteExpiry, domain.CodeAmount:
		return http.StatusConflict
	case domain.CodePrice:
		return http.StatusServiceUnavailable
	}
	return 0
}
