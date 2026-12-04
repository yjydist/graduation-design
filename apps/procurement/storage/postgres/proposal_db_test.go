//go:build db

package postgres_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"grad/framework/testkit"
	"grad/procurement/auth"
	"grad/procurement/domain"
	"grad/procurement/storage/postgres"
	"grad/protocol/registry"
)

func proposalSession(t *testing.T, db *pgxpool.Pool) domain.ProposalScope {
	t.Helper()
	scope := domain.ProposalScope{
		Principal: auth.Principal{DomainID: "A", SubjectID: "owner", Role: auth.RoleBuyer},
		Session:   auth.BindSession("session"),
	}
	err := db.QueryRow(t.Context(), `INSERT INTO accounts(deployment_id,domain_id,username,subject_id,role,
		management_msp_id,management_fingerprint,password_hash) VALUES ('demo','A','buyer','owner','BUYER','AMsp','owner',decode('00','hex'))
		RETURNING auth_revision`).Scan(&scope.Principal.AccountRevision)
	require.NoError(t, err)
	for _, session := range []auth.SessionBinding{scope.Session, auth.BindSession("other session")} {
		_, err := db.Exec(t.Context(), `INSERT INTO sessions(deployment_id,domain_id,username,session_digest,expires_at)
			VALUES ('demo','A','buyer',$1,clock_timestamp()+interval '1 hour')`, session[:])
		require.NoError(t, err)
	}
	_, err = db.Exec(t.Context(), `INSERT INTO mcp_tokens(deployment_id,domain_id,token_id,token_digest,issuer_id,issuer_role,
		issuer_revision,subject_did,kind,scopes,assistant,assistant_session_digest,expires_at)
		VALUES ('demo','A','assistant-request',$1,'owner','BUYER',$2,'owner','USER',ARRAY['propose_purchase'],true,$3,clock_timestamp()+interval '2 minutes')`,
		make([]byte, 32), scope.Principal.AccountRevision, scope.Session[:])
	require.NoError(t, err)
	return scope
}

func TestProposalConfirmationIsolationAndConcurrentReplay(t *testing.T) {
	ctx := t.Context()
	db := testkit.OpenTestPool(t)
	require.NoError(t, postgres.ApplySchema(ctx, db))
	store := postgres.NewProposalStore(db, "demo", "A")
	scope := proposalSession(t, db)
	draft := domain.Draft{DraftID: "draft", Version: 3, ProductID: "P1", Quantity: 1}
	expectedTerms := draft
	original := domain.OperationReceipt{Status: "PENDING", RunID: "run-original"}
	var executions atomic.Int32
	started := make(chan struct{})
	proceed := make(chan struct{})
	service := domain.ProposalService{
		Repository: store,
		Apply: func(ctx context.Context, bound domain.ProposalScope, claim domain.ProposalClaim) (domain.OperationReceipt, error) {
			if executions.Add(1) == 1 {
				close(started)
			}
			select {
			case <-ctx.Done():
				return domain.OperationReceipt{}, ctx.Err()
			case <-proceed:
			}
			if bound != scope || claim.Key == "" || *claim.Proposal.Terms.Draft != expectedTerms {
				return domain.OperationReceipt{}, errors.New("confirmation did not use the stored draft and owner")
			}
			return original, nil
		},
	}
	terms := domain.ProposalTerms{Kind: domain.ProposePurchase, Draft: &draft}
	card, err := service.Prepare(ctx, scope, "assistant-request", terms)
	require.NoError(t, err)
	ref := domain.ProposalRef{ID: card.ID, Version: card.Version}
	_, err = service.Prepare(ctx, scope, "external-or-unrelated-token", terms)
	require.True(t, registry.HasCode(err, "NOT_FOUND"), "%v", err)
	_, err = service.Confirm(ctx, scope, ref)
	require.True(t, registry.HasCode(err, "NOT_FOUND"), "%v", err)
	_, err = store.ProposalsForRequest(ctx, scope, "assistant-request")
	require.NoError(t, err)
	for _, changeScope := range []func(*domain.ProposalScope){
		func(other *domain.ProposalScope) { other.Session = auth.BindSession("other session") },
		func(other *domain.ProposalScope) { other.Principal.SubjectID = "other owner" },
		func(other *domain.ProposalScope) { other.Principal.AccountRevision++ },
		func(other *domain.ProposalScope) { other.Principal.DomainID = "B" },
	} {
		other := scope
		changeScope(&other)
		_, err := service.Confirm(ctx, other, ref)
		require.True(t, registry.HasCode(err, "NOT_FOUND"), "%v", err)
	}
	otherDeployment := service
	otherDeployment.Repository = postgres.NewProposalStore(db, "other", "A")
	_, err = otherDeployment.Confirm(ctx, scope, ref)
	require.True(t, registry.HasCode(err, "NOT_FOUND"), "%v", err)
	_, err = service.Confirm(ctx, scope, domain.ProposalRef{ID: card.ID, Version: card.Version + 1})
	require.ErrorIs(t, err, domain.ErrProposalVersion)
	// A modified copy of the returned card cannot change the persisted terms.
	card.Terms.Draft.Quantity = 100

	var confirms sync.WaitGroup
	confirm := func() {
		defer confirms.Done()
		receipt, err := service.Confirm(ctx, scope, ref)
		if err != nil || receipt != original {
			t.Errorf("confirmation returned %+v, %v", receipt, err)
		}
	}
	confirms.Add(1)
	go confirm()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		close(proceed)
		confirms.Wait()
		t.Fatal("confirmation did not acquire the lease")
	}
	confirms.Add(2)
	go confirm()
	go confirm()
	close(proceed)
	confirms.Wait()
	require.EqualValues(t, 1, executions.Load())
	require.NoError(t, postgres.NewSessionStore(db, "demo", "A").RevokeSession(ctx, scope.Session[:]))
	_, err = service.Confirm(ctx, scope, ref)
	require.True(t, registry.HasCode(err, "NOT_FOUND"), "%v", err)
}

func TestProposalConfirmationRecoversAdmittedKeyAfterInterruption(t *testing.T) {
	ctx := t.Context()
	db := testkit.OpenTestPool(t)
	require.NoError(t, postgres.ApplySchema(ctx, db))
	store := postgres.NewProposalStore(db, "demo", "A")
	scope := proposalSession(t, db)
	terms := domain.ProposalTerms{Kind: domain.ProposeSuspend, Run: &domain.RunProposalTarget{RunID: "run", GrantRevision: 3}}
	expired, err := store.CreateProposal(ctx, scope, "assistant-request", terms, -time.Second)
	require.NoError(t, err)
	_, err = store.ProposalsForRequest(ctx, scope, "assistant-request")
	require.NoError(t, err)
	service := domain.ProposalService{Repository: store}
	_, err = service.Confirm(ctx, scope, domain.ProposalRef{ID: expired.ID, Version: expired.Version})
	require.ErrorIs(t, err, domain.ErrProposalExpired)

	card, err := service.Prepare(ctx, scope, "assistant-request", terms)
	require.NoError(t, err)
	_, err = store.ProposalsForRequest(ctx, scope, "assistant-request")
	require.NoError(t, err)
	ref := domain.ProposalRef{ID: card.ID, Version: card.Version}
	staleClaim, err := store.ClaimProposal(ctx, scope, ref, time.Minute)
	require.NoError(t, err)
	require.NotEmpty(t, staleClaim.LeaseID)

	// The original business service committed just before the first process
	// stopped. A restarted process sees an expired lease and an admission
	// from a deployment that had no presentation requirement.
	receipt := domain.OperationReceipt{Status: "CONFIRMED", RunID: "run", TxID: "ledger-original"}
	businessJournal := map[string]domain.OperationReceipt{staleClaim.Key: receipt}
	_, err = db.Exec(ctx, `UPDATE operation_proposals
		SET leased_until=clock_timestamp(), expires_at=clock_timestamp(), presented_at=NULL WHERE proposal_id=$1`, card.ID)
	require.NoError(t, err)
	restarted := domain.ProposalService{
		Repository: postgres.NewProposalStore(db, "demo", "A"),
		Apply: func(_ context.Context, _ domain.ProposalScope, claim domain.ProposalClaim) (domain.OperationReceipt, error) {
			require.Equal(t, staleClaim.Key, claim.Key)
			require.NotEqual(t, staleClaim.LeaseID, claim.LeaseID)
			require.Error(t, store.FinishProposal(ctx, scope, staleClaim, &domain.OperationReceipt{Status: "FAILED"}))
			return businessJournal[claim.Key], nil
		},
	}
	recovered, err := restarted.Confirm(ctx, scope, ref)
	require.NoError(t, err)
	require.Equal(t, receipt, recovered)
	replayed, err := service.Confirm(ctx, scope, ref)
	require.NoError(t, err)
	require.Equal(t, receipt, replayed)
}
