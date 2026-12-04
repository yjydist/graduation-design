//go:build db

package node

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"grad/framework/identity"
	frameworkdb "grad/framework/storage/postgres"
	"grad/framework/testkit"
	"grad/procurement/auth"
	"grad/procurement/domain"
	"grad/procurement/seed"
	appdb "grad/procurement/storage/postgres"
	"grad/protocol"
	"grad/protocol/registry"
)

func TestAuthorityProposalRecoversOriginalManagementOperation(t *testing.T) {
	ctx := t.Context()
	db := testkit.OpenMigratedPool(t)
	deployment := registry.Digest([]byte(t.Name()))
	p := auth.Principal{DomainID: "B", Role: auth.RoleAdmin, SubjectID: "did:web:b.local",
		Management: registry.Management{MSPID: "BMsp", CertificateSHA256: registry.Digest([]byte("admin"))}}
	rt := runtime{
		cfg:    seed.Config{DomainID: "B", DeploymentID: deployment},
		writes: identity.NewService(frameworkdb.NewRegistryStore(db), deployment, registry.Management{}, nil),
	}
	claim := domain.ProposalClaim{Key: "proposal/authority", Proposal: domain.OperationProposal{Terms: domain.ProposalTerms{
		Kind: domain.ProposeAuthority, Authority: &domain.AuthorityProposalTarget{DomainID: "B", ExpectedRevision: 8},
	}}}
	// A node that already accepted the original operation can replay it
	// without consulting a changed authority snapshot or issuing a new key.
	admitted, err := rt.SetAuthority(ctx, p, claim.Key, 8, "")
	require.NoError(t, err)
	recovered, err := rt.applyProposal(ctx, domain.ProposalScope{Principal: p}, claim)
	require.NoError(t, err)
	require.Equal(t, admitted.OperationID, recovered.OperationID)
	require.Equal(t, "PENDING", recovered.Status)
	_, err = rt.SetAuthority(ctx, p, claim.Key, 9, "")
	require.True(t, registry.HasCode(err, protocol.ErrCodeIdempotencyConflict), "%v", err)
	p.DomainID = "C"
	_, err = rt.SetAuthority(ctx, p, claim.Key, 8, "")
	require.True(t, registry.HasCode(err, protocol.ErrCodePolicyDenied), "%v", err)
}

func TestRetryRunPreservesAcceptedRoundAndExistingTerminalRun(t *testing.T) {
	ctx := t.Context()
	db := testkit.OpenMigratedPool(t)
	require.NoError(t, appdb.ApplySchema(ctx, db))
	deployment := registry.Digest([]byte(t.Name()))
	store := appdb.NewWorkflowStore(db, deployment)
	const owner = "owner"
	p := auth.Principal{DomainID: "A", Role: auth.RoleBuyer, SubjectID: owner}
	rt := runtime{cfg: seed.Config{DeploymentID: deployment, DomainID: "A"}, workflow: store, fixtures: &seed.Fixtures{}}
	draft, err := store.SaveDraft(ctx, owner, domain.Draft{DraftID: "draft", ExpiresAt: time.Now().Add(time.Hour).Unix()})
	require.NoError(t, err)
	run, err := store.Confirm(ctx, owner, draft.DraftID, draft.Version, func(d domain.Draft) (domain.Run, error) {
		return domain.Run{RunID: "run", TaskID: "task", DraftID: d.DraftID, Task: d, Stage: "EXECUTE",
			Status: "WAITING_AGENT", GrantStatus: registry.Active, GrantRevision: 1}, nil
	})
	require.NoError(t, err)
	work := domain.Dispatch{Run: run, Actor: "A1", GrantID: run.GrantID("G1"), Phase: "DELEGATE"}
	require.NoError(t, store.Enqueue(ctx, work))
	target := work.RetryTarget()
	target.Round = 1
	claim := domain.ProposalClaim{Key: "proposal/accepted", Proposal: domain.OperationProposal{Terms: domain.ProposalTerms{
		Kind: domain.ProposeRetry, Run: &domain.RunProposalTarget{RunID: run.RunID, GrantRevision: 1, Retry: &target},
	}}}
	_, err = db.Exec(ctx, `UPDATE dispatches SET failed_attempts=3,available_at='infinity' WHERE deployment_id=$1`, deployment)
	require.NoError(t, err)
	// The first process accepted the retry and stopped before settling the card.
	require.NoError(t, store.RestartDispatch(ctx, target, claim.Key))
	run.Status, run.GrantStatus, run.GrantRevision = "DECIDED", registry.Revoked, 2
	_, err = db.Exec(ctx, `UPDATE runs SET details=$3 WHERE deployment_id=$1 AND run_id=$2`, deployment, run.RunID, run)
	require.NoError(t, err)

	replayed, err := rt.retryRun(ctx, p, claim)
	require.NoError(t, err)
	require.Equal(t, domain.OperationReceipt{Status: "ACCEPTED", RunID: run.RunID}, replayed)
	claim.Key = "proposal/new"
	terminal, err := rt.retryRun(ctx, p, claim)
	require.NoError(t, err)
	require.Equal(t, domain.OperationReceipt{Status: "DECIDED", RunID: run.RunID}, terminal)
	items, err := store.RunDispatches(ctx, run.RunID)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.EqualValues(t, 2, items[0].Attempts.Round)
}
