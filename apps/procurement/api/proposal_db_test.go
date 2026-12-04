//go:build db

package api_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"grad/procurement/auth"
	"grad/procurement/domain"
	"grad/procurement/storage/postgres"
	"grad/protocol/registry"
)

func TestBrowserProposalConfirmationUsesSessionAndOriginalDraft(t *testing.T) {
	db := browserDB(t)
	buyer := browserAccount("A", "u", "did:web:a.local:u", auth.RoleBuyer)
	admin := browserAccount("A", "admin", "did:web:a.local", auth.RoleAdmin)
	workbench := newBrowser(t, db, "A", buyer, admin)
	workbench.Workflow.Delegate = "did:web:a.local:a1"
	workbench.Workflow.Operations = &runOperations{}
	store := postgres.NewProposalStore(db, workbench.Workflow.Deployment, "A")
	service := domain.ProposalService{
		Repository: store,
		Apply: func(ctx context.Context, scope domain.ProposalScope, claim domain.ProposalClaim) (domain.OperationReceipt, error) {
			draft := claim.Proposal.Terms.Draft
			run, err := workbench.Workflow.Confirm(ctx, scope.Principal, draft.DraftID, draft.Version)
			return domain.OperationReceipt{Status: run.Status, RunID: run.RunID}, err
		},
	}
	workbench.ConfirmProposal = service.Confirm
	workbench.PresentedProposals = store.PresentedProposals
	workbench.EditPurchaseProposal = func(ctx context.Context, scope domain.ProposalScope, ref domain.ProposalRef, updated domain.Draft) (domain.OperationProposal, error) {
		return store.EditPurchaseProposal(ctx, scope, ref, func(ctx context.Context, before domain.Draft) (domain.Draft, error) {
			updated.DraftID, updated.Version, updated.DelegateDID = before.DraftID, before.Version, before.DelegateDID
			return workbench.Workflow.SaveDraft(ctx, scope.Principal, updated)
		})
	}
	handler := workbench.Handler()
	original := login(t, handler, buyer)
	sameBuyer := login(t, handler, buyer)
	domainAdmin := login(t, handler, admin)
	ctx := t.Context()
	p, err := workbench.Session.Authenticate(ctx, original.cookie.Value)
	require.NoError(t, err)
	draft, err := workbench.Workflow.SaveDraft(ctx, p, domain.Draft{
		ProductID: domain.ProductP1, Quantity: 1, Mode: registry.ModeResourcePreauth, MaxAmountMinor: 80000,
		ExpiresAt: time.Now().Add(time.Hour).Unix(), Description: "card fixture", DelegateDID: workbench.Workflow.Delegate,
	})
	require.NoError(t, err)
	scope := domain.ProposalScope{Principal: p, Session: auth.BindSession(original.cookie.Value)}
	assistant, err := workbench.Tokens.IssueAssistant(ctx, p, original.cookie.Value)
	require.NoError(t, err)
	card, err := service.Prepare(ctx, scope, assistant.ID, domain.ProposalTerms{Kind: domain.ProposePurchase, Draft: &draft})
	require.NoError(t, err)
	ready, err := store.ProposalsForRequest(ctx, scope, assistant.ID)
	require.NoError(t, err)
	require.Len(t, ready, 1)
	path := "/api/assistant/proposals/" + card.ID + "/confirm"

	for _, attempt := range []struct {
		session browserSession
		body    any
		status  int
		code    string
	}{
		{body: map[string]int64{"version": card.Version}, status: 401, code: "SESSION_REQUIRED"},
		{session: browserSession{cookie: original.cookie}, body: map[string]int64{"version": card.Version}, status: 403, code: "CSRF_INVALID"},
		{session: sameBuyer, body: map[string]int64{"version": card.Version}, status: 404, code: "NOT_FOUND"},
		{session: domainAdmin, body: map[string]int64{"version": card.Version}, status: 404, code: "NOT_FOUND"},
		{session: original, body: map[string]int64{"version": card.Version + 1}, status: 409, code: "PROPOSAL_VERSION_CONFLICT"},
		{session: original, body: map[string]int64{"version": card.Version, "quantity": 2}, status: 400, code: "INVALID_SCHEMA"},
	} {
		reply := request(handler, http.MethodPost, path, attempt.body, attempt.session.cookie, attempt.session.csrf, "")
		body := response[struct{ Code string }](t, reply, attempt.status)
		require.Equal(t, attempt.code, body.Code)
	}

	edit := map[string]any{"version": card.Version, "productId": draft.ProductID, "quantity": 2, "mode": draft.Mode,
		"maxAmountMinor": draft.MaxAmountMinor, "expiresAt": draft.ExpiresAt, "description": draft.Description}
	editPath := "/api/assistant/proposals/" + card.ID + "/draft"
	updated := response[domain.OperationProposal](t, request(handler, http.MethodPut, editPath, edit, original.cookie, original.csrf, ""), 200)
	require.EqualValues(t, card.Version+1, updated.Version)
	require.EqualValues(t, 2, updated.Terms.Draft.Quantity)
	response[struct{ Code string }](t, request(handler, http.MethodPost, path, map[string]int64{"version": card.Version}, original.cookie, original.csrf, ""), 409)
	draft = *updated.Terms.Draft
	input := map[string]int64{"version": updated.Version}
	first := response[domain.OperationReceipt](t, request(handler, http.MethodPost, path, input, original.cookie, original.csrf, ""), 200)
	repeated := response[domain.OperationReceipt](t, request(handler, http.MethodPost, path, input, original.cookie, original.csrf, "untrusted-key"), 200)
	legacy := response[domain.Run](t, request(handler, http.MethodPost, "/api/drafts/"+draft.DraftID+"/confirm",
		map[string]int64{"version": draft.Version}, original.cookie, original.csrf, ""), 202)
	require.NotEmpty(t, first.RunID)
	require.Equal(t, first, repeated)
	require.Equal(t, first.RunID, legacy.RunID)
	require.Equal(t, draft, legacy.Task)
	presented := response[[]domain.PresentedProposal](t, request(handler, http.MethodGet, "/api/assistant/proposals", nil, original.cookie, "", ""), 200)
	require.Len(t, presented, 1)
	require.Equal(t, first, *presented[0].Receipt)
	require.Empty(t, response[[]domain.PresentedProposal](t, request(handler, http.MethodGet, "/api/assistant/proposals", nil, sameBuyer.cookie, "", ""), 200))
	progressPath := "/api/runs/" + first.RunID + "/progress"
	progress := response[domain.RunProgress](t, request(handler, http.MethodGet, progressPath, nil, original.cookie, "", ""), 200)
	require.Equal(t, first.RunID, progress.RunID)
	require.Equal(t, domain.PhaseRegistering, progress.Phase)
	response[struct{ Code string }](t, request(handler, http.MethodGet, progressPath, nil, domainAdmin.cookie, "", ""), 403)
	response[struct{ Code string }](t, request(handler, http.MethodGet, "/api/runs/foreign/progress", nil, original.cookie, "", ""), 404)
}
