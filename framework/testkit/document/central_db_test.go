//go:build db

package document_test

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"grad/framework/gateway"
	"grad/framework/policy"
	"grad/framework/storage/central"
	"grad/framework/storage/postgres"
	"grad/framework/testkit"
	"grad/framework/testkit/document"
	"grad/framework/wallet"
	"grad/protocol"
	"grad/protocol/registry"
)

func TestMain(m *testing.M) {
	os.Exit(testkit.RunWithPostgres(m))
}

func TestDocumentAccessAndSecurityBoundaries(t *testing.T) {
	for _, store := range []struct {
		name string
		open func(*testing.T, *postgres.Database, string) wallet.IntentStore
	}{
		{"memory-intents", func(_ *testing.T, _ *postgres.Database, _ string) wallet.IntentStore {
			return wallet.NewMemoryIntentStore()
		}},
		{"persisted-intents", func(t *testing.T, db *postgres.Database, deploymentID string) wallet.IntentStore {
			intents, err := postgres.NewWalletIntentStore(db, deploymentID)
			require.NoError(t, err)
			return intents
		}},
	} {
		t.Run(store.name, func(t *testing.T) {
			ctx := t.Context()
			db := testkit.OpenMigratedPool(t)
			boot, rootKey := offlineBootstrap(t)
			f := buildFixture(t, boot, rootKey, syntheticRoles)
			src, err := central.Initialize(ctx, db, f.state)
			require.NoError(t, err)
			r := openRuntime(t, db, src, f, store.open(t, db, f.state.DeploymentID), nil)

			assertAccessAndBoundaries(t, r, f)
			before := r.catalog.Executions()
			require.NoError(t, src.Update(ctx, 1, func(snap *protocol.SnapshotView) error {
				grant := snap.Grants[f.rootGrant.ID]
				grant.Status, grant.Revision = registry.Revoked, grant.Revision+1
				snap.Grants[grant.ID] = grant
				return nil
			}))
			scope := boundScope(t, r.wallet, f, "ancestor-revoked")
			_, err = scope.InvokeAction(ctx, readAction(t, "guide", 1))
			require.Error(t, err)
			assert.True(t, registry.HasCode(err, protocol.ErrCodeAncestorInactive), "%v", err)
			assert.Equal(t, before, r.catalog.Executions())
			observed, err := r.gateway.ObservePrechecks(ctx, r.transport.requestID)
			require.NoError(t, err)
			require.Len(t, observed, 1)
			require.Equal(t, r.transport.challengeID, observed[0].ChallengeID)
			require.Equal(t, f.rootGrant.ID, observed[0].FailedGrantID)
			require.Equal(t, protocol.ErrCodeAncestorInactive, observed[0].Code)
			require.NotNil(t, observed[0].Centralized)
			challenge, err := r.gateway.ObserveChallenge(ctx, r.transport.challengeID)
			require.NoError(t, err)
			require.Nil(t, challenge.ConsumedAt)
			require.Nil(t, challenge.DecisionID)
			raw, err := json.Marshal(observed)
			require.NoError(t, err)
			noSigningMaterial(t, f, string(raw))
		})
	}
}

// Two gateway instances share the same challenge and transaction store.
func TestDocumentChallengeConsumptionAcrossGateways(t *testing.T) {
	ctx := t.Context()
	db := testkit.OpenMigratedPool(t)
	bootstrap, rootKey := offlineBootstrap(t)
	f := buildFixture(t, bootstrap, rootKey, syntheticRoles)
	src, err := central.Initialize(ctx, db, f.state)
	require.NoError(t, err)
	rt := openRuntime(t, db, src, f, wallet.NewMemoryIntentStore(), nil)
	other, err := gateway.New(rt.config)
	require.NoError(t, err)
	rt.transport.executeTest = func(ctx context.Context, request protocol.AccessEvidencePackage) (*protocol.ExecuteResponse, error) {
		type outcome struct {
			response *protocol.ExecuteResponse
			err      error
		}
		start := make(chan struct{})
		done := make(chan outcome, 2)
		for _, server := range []*gateway.AuthGateway{rt.gateway, other} {
			go func() {
				<-start
				response, err := server.Execute(ctx, "", request)
				done <- outcome{response, err}
			}()
		}
		close(start)
		var allowed *protocol.ExecuteResponse
		denied := 0
		for range 2 {
			result := <-done
			if result.err == nil {
				allowed = result.response
				continue
			}
			require.Equal(t, protocol.ErrCodeChallengeReplay, registry.CodeOf(result.err))
			denied++
		}
		require.Equal(t, 1, denied)
		require.NotNil(t, allowed)
		challenge, err := rt.gateway.ObserveChallenge(ctx, request.ChallengeID)
		require.NoError(t, err)
		require.NotNil(t, challenge.DecisionID)
		require.Equal(t, allowed.DecisionID, *challenge.DecisionID)
		return allowed, nil
	}
	scope := boundScope(t, rt.wallet, f, "one-challenge")
	_, err = scope.InvokeAction(ctx, readAction(t, "guide", 1))
	require.NoError(t, err)
	require.EqualValues(t, 1, rt.catalog.Executions())
	records, err := rt.gateway.DecisionRecords(ctx, agentDID, f.task.ID)
	require.NoError(t, err)
	require.Len(t, records, 1)
}

func TestExecuteRejectsInvalidChallengeAndEvidence(t *testing.T) {
	ctx := t.Context()
	db := testkit.OpenMigratedPool(t)
	bootstrap, rootKey := offlineBootstrap(t)
	f := buildFixture(t, bootstrap, rootKey, syntheticRoles)
	src, err := central.Initialize(ctx, db, f.state)
	require.NoError(t, err)
	rt := openRuntime(t, db, src, f, wallet.NewMemoryIntentStore(), nil)

	rt.transport.executeTest = func(ctx context.Context, original protocol.AccessEvidencePackage) (*protocol.ExecuteResponse, error) {
		wrongKey, err := protocol.GenerateP256Key()
		require.NoError(t, err)
		bindings, err := original.ComputeBindings(false)
		require.NoError(t, err)
		proof, err := protocol.ParseCompactJWS(strings.TrimPrefix(original.LeafPresentation, bindings.LeafPrefix), protocol.TypeKBJWT)
		require.NoError(t, err)
		wrongProof, err := protocol.SignCompactJWS(wrongKey, protocol.TypeKBJWT, proof.Header.Kid, proof.PayloadBytes)
		require.NoError(t, err)

		for _, scenario := range []struct {
			code   string
			mutate func(*protocol.AccessEvidencePackage)
		}{
			{protocol.ErrCodeChallengeUnknown, func(p *protocol.AccessEvidencePackage) { p.ChallengeID = protocol.NewUUID() }},
			{protocol.ErrCodeChallengeMismatch, func(p *protocol.AccessEvidencePackage) { p.Request.IdempotencyKey += "-changed" }},
			{protocol.ErrCodeSignatureInvalid, func(p *protocol.AccessEvidencePackage) { p.LeafPresentation = bindings.LeafPrefix + wrongProof }},
			{protocol.ErrCodeInvalidSchema, func(p *protocol.AccessEvidencePackage) { p.Request.Resource = "documents" }},
		} {
			t.Run(scenario.code, func(t *testing.T) {
				evidence := original
				scenario.mutate(&evidence)
				reply, err := rt.gateway.Execute(ctx, "", evidence)
				require.Nil(t, reply)
				require.Equal(t, scenario.code, registry.CodeOf(err), "%v", err)
				challenge, err := rt.gateway.ObserveChallenge(ctx, original.ChallengeID)
				require.NoError(t, err)
				require.Nil(t, challenge.ConsumedAt)
				require.Nil(t, challenge.DecisionID)
				require.Zero(t, rt.catalog.Executions())
			})
		}
		return rt.gateway.Execute(ctx, "", original)
	}
	scope := boundScope(t, rt.wallet, f, "malformed-evidence")
	reply, err := scope.InvokeAction(ctx, readAction(t, "guide", 1))
	require.NoError(t, err)
	require.Equal(t, gateway.DecisionAllow, reply.Code)
	require.EqualValues(t, 1, rt.catalog.Executions())
}

// gateActions pauses execution after preflight and before the transaction
// locks trusted context and samples decision time.
type gateActions struct {
	gateway.Store
	entered     chan struct{}
	resume      chan struct{}
	fastForward bool
}

func (g gateActions) Clock(ctx context.Context) (time.Time, error) {
	now, err := g.Store.Clock(ctx)
	if g.fastForward {
		if _, transactional := postgres.Transaction(ctx); transactional {
			now = now.Add(30 * time.Second)
		}
	}
	return now, err
}

func (g gateActions) LockActionKey(ctx context.Context, key gateway.ActionKey) error {
	close(g.entered)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-g.resume:
	}
	return g.Store.LockActionKey(ctx, key)
}

func TestExecuteChecksCurrentRiskAndChallengeAfterPreflight(t *testing.T) {
	for _, fault := range []struct {
		name string
		code string
	}{
		{"risk", protocol.ErrCodePolicyDenied},
		{"expiry", protocol.ErrCodeChallengeExpired},
	} {
		t.Run(fault.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			db := testkit.OpenMigratedPool(t)
			boot, rootKey := offlineBootstrap(t)
			f := buildFixture(t, boot, rootKey, syntheticRoles)
			src, err := central.Initialize(ctx, db, f.state)
			require.NoError(t, err)
			entered, resume := make(chan struct{}), make(chan struct{})
			rt := openRuntime(t, db, src, f, wallet.NewMemoryIntentStore(), func(store gateway.Store) gateway.Store {
				return gateActions{Store: store, entered: entered, resume: resume, fastForward: fault.name == "expiry"}
			})
			scope := boundScope(t, rt.wallet, f, fault.name)
			input := readAction(t, "guide", 1)
			done := make(chan error, 1)
			go func() {
				_, err := scope.InvokeAction(ctx, input)
				done <- err
			}()
			select {
			case <-entered:
			case err := <-done:
				t.Fatalf("execute stopped before action lock: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if fault.name == "risk" {
				_, err = rt.gateway.UpdateContext(ctx, f.task.ID, gateway.ContextUpdateRequest{
					ExpectedContextVersion: 1, SourceID: serviceDID, ObservedAt: f.now.Unix(), RiskLevel: policy.RiskBlocked, AccessDeadline: f.task.EXP,
				})
			}
			close(resume)
			require.NoError(t, err)
			got := <-done
			require.True(t, registry.HasCode(got, fault.code), "%v", got)
			require.Zero(t, rt.catalog.Executions())
			intent, err := scope.InspectIntent(ctx, document.Action)
			require.NoError(t, err)
			if fault.name == "expiry" {
				require.Empty(t, intent.DecisionID)
				return
			}
			require.NotEmpty(t, intent.DecisionID)
			decision, err := rt.gateway.GetDecision(ctx, intent.DecisionID, gateway.CallerIdentity{DID: agentDID, Role: "reader"})
			require.NoError(t, err)
			require.Equal(t, policy.RiskBlocked, decision.Context.RiskLevel)
		})
	}
}

func TestDocumentDecisionRecordsLockedContext(t *testing.T) {
	for _, risk := range []string{policy.RiskNormal, policy.RiskElevated, policy.RiskBlocked} {
		t.Run(risk, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			db := testkit.OpenMigratedPool(t)
			boot, rootKey := offlineBootstrap(t)
			f := buildFixture(t, boot, rootKey, syntheticRoles)
			src, err := central.Initialize(ctx, db, f.state)
			require.NoError(t, err)
			entered, resume := make(chan struct{}), make(chan struct{})
			rt := openRuntime(t, db, src, f, wallet.NewMemoryIntentStore(), func(store gateway.Store) gateway.Store {
				return gateActions{Store: store, entered: entered, resume: resume}
			})
			scope := boundScope(t, rt.wallet, f, "final-context")
			input := readAction(t, "guide", 1)
			done := make(chan error, 1)
			go func() {
				_, err := scope.InvokeAction(ctx, input)
				done <- err
			}()
			select {
			case <-entered:
			case err := <-done:
				t.Fatalf("access did not reach the transaction: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			updated, err := rt.gateway.UpdateContext(ctx, f.task.ID, gateway.ContextUpdateRequest{
				ExpectedContextVersion: 1, SourceID: serviceDID, ObservedAt: f.now.Unix(),
				RiskLevel: risk, AccessDeadline: f.task.EXP,
			})
			close(resume)
			require.NoError(t, err)
			executionErr := <-done
			if risk == policy.RiskNormal {
				require.NoError(t, executionErr)
				require.EqualValues(t, 1, rt.catalog.Executions())
			} else {
				require.Equal(t, protocol.ErrCodePolicyDenied, registry.CodeOf(executionErr))
				require.Zero(t, rt.catalog.Executions())
			}
			records, err := rt.gateway.DecisionRecords(ctx, agentDID, f.task.ID)
			require.NoError(t, err)
			require.Len(t, records, 1)
			require.EqualValues(t, 2, updated.ContextVersion)
			require.Equal(t, *updated, records[0].Context)
			require.Equal(t, rt.config.Policy.Digest(), records[0].PolicyDigest)
			require.Equal(t, []string{f.rootGrant.ID, f.leafGrant.ID}, records[0].GrantPath)
			require.NotNil(t, records[0].Centralized)
			require.Equal(t, risk == policy.RiskNormal, records[0].Outcome == gateway.DecisionAllow)
		})
	}

	t.Run("context_row_lock", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		db := testkit.OpenMigratedPool(t)
		boot, rootKey := offlineBootstrap(t)
		f := buildFixture(t, boot, rootKey, syntheticRoles)
		src, err := central.Initialize(ctx, db, f.state)
		require.NoError(t, err)
		locked, resume := make(chan struct{}), make(chan struct{})
		rt := openRuntime(t, db, src, f, wallet.NewMemoryIntentStore(), func(store gateway.Store) gateway.Store {
			return contextRowGate{Store: store, locked: locked, resume: resume}
		})
		scope := boundScope(t, rt.wallet, f, "shared-context-lock")
		input := readAction(t, "guide", 1)
		done := make(chan error, 1)
		go func() {
			_, err := scope.InvokeAction(ctx, input)
			done <- err
		}()
		select {
		case <-locked:
		case err := <-done:
			t.Fatalf("access did not lock the trusted context: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		update := gateway.ContextUpdateRequest{
			ExpectedContextVersion: 1, SourceID: serviceDID, ObservedAt: f.now.Unix(),
			RiskLevel: policy.RiskBlocked, AccessDeadline: f.task.EXP,
		}
		// PostgreSQL itself confirms the update is blocked by the row lock.
		err = postgres.RunInTx(ctx, db, func(tx postgres.Tx) error {
			if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout = '150ms'"); err != nil {
				return err
			}
			_, err := rt.config.Store.AdvanceContext(postgres.TransactionContext(ctx, tx), gateway.TrustedContext{
				TaskID: f.task.ID, ContextVersion: 2, SourceID: update.SourceID, ObservedAt: update.ObservedAt,
				RiskLevel: update.RiskLevel, AccessDeadline: update.AccessDeadline,
			})
			return err
		})
		close(resume)
		var lockErr *pgconn.PgError
		require.ErrorAs(t, err, &lockErr)
		require.Equal(t, "55P03", lockErr.Code)
		require.NoError(t, <-done)
		after, err := rt.gateway.UpdateContext(ctx, f.task.ID, update)
		require.NoError(t, err)
		require.EqualValues(t, 2, after.ContextVersion)
		records, err := rt.gateway.DecisionRecords(ctx, agentDID, f.task.ID)
		require.NoError(t, err)
		require.Len(t, records, 1)
		require.EqualValues(t, 1, records[0].Context.ContextVersion)
		require.Equal(t, policy.RiskNormal, records[0].Context.RiskLevel)
		require.EqualValues(t, 1, rt.catalog.Executions())
	})
}

type contextRowGate struct {
	gateway.Store
	locked, resume chan struct{}
}

func (g contextRowGate) Context(ctx context.Context, taskID string, lock bool) (gateway.TrustedContext, error) {
	trusted, err := g.Store.Context(ctx, taskID, lock)
	if err != nil || !lock {
		return trusted, err
	}
	close(g.locked)
	select {
	case <-g.resume:
		return trusted, nil
	case <-ctx.Done():
		return gateway.TrustedContext{}, ctx.Err()
	}
}
