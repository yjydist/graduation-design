//go:build db

package document_test

import (
	"context"
	"crypto/ecdsa"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"grad/framework/gateway"
	"grad/framework/ledger"
	"grad/framework/testkit"
	"grad/framework/testkit/document"
	"grad/framework/wallet"
	"grad/protocol"
	"grad/protocol/registry"
)

func TestReconcileUsesOriginalDIDDocumentsAfterRevocation(t *testing.T) {
	ctx := t.Context()
	db := testkit.OpenMigratedPool(t)
	bootstrap, rootKey := offlineBootstrap(t)
	fixture := buildFixture(t, bootstrap, rootKey, syntheticRoles)
	resolver := &interruptibleDIDs{DIDResolver: fixture.dids}
	fixture.dids = resolver
	state := &historicalDocumentState{snapshot: fixture.state, rootGrantID: fixture.rootGrant.ID}
	rt := openRuntime(t, db, state, fixture, wallet.NewMemoryIntentStore(), nil)

	scope := boundScope(t, rt.wallet, fixture, "lost-creation")
	rt.transport.loseResponse.Store(true)
	_, err := scope.InvokeAction(ctx, readAction(t, "guide", 1))
	require.Equal(t, wallet.IntentOutcomeUnknown, registry.CodeOf(err))
	require.EqualValues(t, 1, rt.catalog.Executions())

	// Live DID resolutions are unavailable after the original execution;
	// historical replay must use only its stored public documents.
	resolver.offline = true
	state.revoked = true
	stopped, err := scope.ReconcileAction(ctx, document.Action)
	require.NoError(t, err)
	result, err := rt.gateway.AuditReconciliation(ctx, documentAuditor, protocol.AuditReconciliationRequest{CaseID: stopped.CaseID})
	require.NoError(t, err)
	require.Equal(t, gateway.OutcomeCreated, result.Outcome)
	require.Equal(t, "MATCHED", result.HistoricalStatus, result.HistoricalReason)
	require.NotNil(t, result.DecisionBlock)
	require.NotNil(t, result.RevocationBlock)
	require.Less(t, *result.DecisionBlock, *result.RevocationBlock)

	delivered, err := rt.gateway.DeliverPending(ctx, func(ctx context.Context, receipt protocol.ReconciliationReceipt) (protocol.ReconciliationReceipt, error) {
		ack, err := rt.wallet.ApplyReconciliationReceipt(ctx, receipt)
		if err != nil {
			return protocol.ReconciliationReceipt{}, err
		}
		return ack.Receipt, nil
	})
	require.NoError(t, err)
	require.Equal(t, 1, delivered)
	reconciled, err := scope.ReconcileAction(ctx, document.Action)
	require.NoError(t, err)
	require.Equal(t, wallet.IntentReconciled, reconciled.Status)
	require.Equal(t, "MATCHED", reconciled.HistoricalStatus)
	require.Equal(t, *result.CreationDecisionID, reconciled.DecisionID)
	require.Equal(t, *result.ResultID, reconciled.ResultID)
	require.EqualValues(t, 1, rt.catalog.Executions())
}

type interruptibleDIDs struct {
	protocol.DIDResolver
	offline bool
}

func (d *interruptibleDIDs) ResolveDID(ctx context.Context, did string, exp protocol.DIDResolutionExpectation) (*protocol.DIDDocument, *ecdsa.PublicKey, string, error) {
	if d.offline {
		return nil, nil, "", registry.Reject(protocol.ErrCodeMaterialNotSynced)
	}
	return d.DIDResolver.ResolveDID(ctx, did, exp)
}

// The fixture changes live state after the lost response and retains the
// original fixed-height snapshot for replay.
type historicalDocumentState struct {
	snapshot    *protocol.SnapshotView
	rootGrantID string
	revoked     bool
}

func (s *historicalDocumentState) AssembleSnapshot(_ context.Context, _ string, at time.Time) (*ledger.StateSnapshot, error) {
	if s.revoked {
		return nil, registry.Reject(protocol.ErrCodeAncestorInactive)
	}
	return s.snapshotAt(at), nil
}

func (s *historicalDocumentState) LockCheckpoint(context.Context, *ledger.StateSnapshot) (bool, error) {
	return !s.revoked, nil
}

func (s *historicalDocumentState) CheckFresh(context.Context, *ledger.StateSnapshot) (ledger.FreshnessCheck, error) {
	return ledger.FreshnessCheck{StateSource: ledger.SourceFabric, FabricProbe: &ledger.ProbeLease{
		TxID: "pinned-probe", ProbeBlock: 10, SentMonoNs: 1, CheckedMonoNs: 2, DeadlineMonoNs: 3,
	}}, nil
}

func (s *historicalDocumentState) AssembleHistoricalSnapshot(_ context.Context, _ string, _ int64, at time.Time) (*ledger.StateSnapshot, error) {
	return s.snapshotAt(at), nil
}

func (s *historicalDocumentState) FindInactiveBlock(_ context.Context, kind, id string, _ int64) (int64, string, bool, error) {
	if s.revoked && kind == registry.KeyKindGrant && id == s.rootGrantID {
		return 11, "later-root-revocation", true, nil
	}
	return 0, "", false, nil
}

func (s *historicalDocumentState) snapshotAt(at time.Time) *ledger.StateSnapshot {
	view := *s.snapshot
	view.Now, view.Height = at, 10
	return &ledger.StateSnapshot{
		DeploymentID: view.DeploymentID, StateSource: ledger.SourceFabric, Snapshot: &view,
		Fabric: &ledger.FabricCheckpoint{BlockNumber: 10, BlockHash: "original-block"},
	}
}
