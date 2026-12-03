//go:build db || fabriclive

package document_test

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"grad/framework/gateway"
	"grad/framework/ledger"
	"grad/framework/policy"
	"grad/framework/storage/postgres"
	"grad/framework/testkit/document"
	"grad/framework/wallet"
	"grad/protocol"
	"grad/protocol/registry"
)

// localTransport exposes exactly the transport contract a wallet receives.
// Only the test adapter is able to inspect the protected wire presentation.
type localTransport struct {
	gateway      *gateway.AuthGateway
	challenges   atomic.Int64
	executions   atomic.Int64
	loseResponse atomic.Bool
	executeTest  func(context.Context, protocol.AccessEvidencePackage) (*protocol.ExecuteResponse, error)
	requestID    string
	challengeID  string
}

func (r *localTransport) CreateChallenge(ctx context.Context, input protocol.ChallengeRequest) (*protocol.ChallengeResponse, error) {
	r.challenges.Add(1)
	return r.gateway.CreateChallenge(ctx, input)
}

func (r *localTransport) Execute(ctx context.Context, request protocol.AccessEvidencePackage) (*protocol.ExecuteResponse, error) {
	r.executions.Add(1)
	if r.executeTest != nil {
		return r.executeTest(ctx, request)
	}
	r.requestID, r.challengeID = "urn:grad:request:"+protocol.NewUUID(), request.ChallengeID
	reply, err := r.gateway.Execute(ctx, r.requestID, request)
	if err != nil {
		failure := &wallet.GatewayFailure{Code: registry.CodeOf(err), Rejected: true}
		var decision *gateway.DecisionError
		if errors.As(err, &decision) {
			failure.DecisionID = decision.RejectionDecisionID()
		}
		return nil, failure
	}
	if r.loseResponse.CompareAndSwap(true, false) {
		return nil, errors.New("transport disconnected with recorded presentation " + request.LeafPresentation)
	}
	return reply, nil
}

func (r *localTransport) RegisterReconciliationCase(ctx context.Context, request protocol.ReconciliationCaseRequest) (*protocol.ReconciliationCaseResponse, error) {
	return r.gateway.RegisterReconciliationCase(ctx, gateway.CallerIdentity{DID: agentDID, Role: "reader"}, request)
}

type runtimeFixture struct {
	config    gateway.Config
	catalog   *document.Collection
	gateway   *gateway.AuthGateway
	wallet    *wallet.AgentWallet
	transport *localTransport
}

var documentAuditor = gateway.CallerIdentity{DID: "did:web:registry.example:auditor", Role: "AUDITOR"}

func openRuntime(t *testing.T, db *postgres.Database, state ledger.StateSource, f *documentFixture, intents wallet.IntentStore, observeStore func(gateway.Store) gateway.Store) *runtimeFixture {
	t.Helper()
	ctx := t.Context()

	const rule = `package application
default allow := false
allow if {
	input.request.action == "doc.read"
	input.actorRole == "reader"
	input.context.riskLevel == "NORMAL"
	input.facts.rowCount > 0
}
`
	manifest := policy.Manifest{
		DeploymentID: f.state.DeploymentID, ServiceDID: serviceDID,
		PolicyID: "document-access", PolicyVersion: "current", Deadline: f.task.EXP,
	}
	files, digest, err := policy.BuildBundle(manifest, f.state.Root, map[string][]byte{"read.rego": []byte(rule)})
	require.NoError(t, err)
	engine, err := policy.Load(ctx, files, digest, f.state.DeploymentID, serviceDID, f.state.Root)
	require.NoError(t, err)
	pgStore, err := postgres.NewGatewayStore(db, f.state.DeploymentID)
	require.NoError(t, err)
	var store gateway.Store = pgStore
	if observeStore != nil {
		store = observeStore(store)
	}
	catalog := document.NewCollection(map[string][]string{
		"fieldnotes": {"unrelated"}, "guide": {"introduction", "setup", "appendix"}, "policy": {"staff only"},
	})
	cfg := gateway.Config{
		DeploymentID: f.state.DeploymentID, Audience: audience, ServiceDID: serviceDID,
		Store: store, State: state, DIDs: f.dids, Policy: engine,
		Actions: []gateway.ActionRegistration{catalog.Registration()}, Auditors: []gateway.CallerIdentity{documentAuditor},
		AuthorizeRecovery: func(caller gateway.CallerIdentity, actor string) bool {
			return caller.DID == actor && caller.Role == "reader"
		},
	}
	handler, err := gateway.New(cfg)
	require.NoError(t, err)
	require.NoError(t, handler.CheckReady(ctx))
	_, err = handler.UpdateContext(ctx, f.task.ID, gateway.ContextUpdateRequest{
		SourceID: serviceDID, ObservedAt: f.now.Unix(), RiskLevel: policy.RiskNormal, AccessDeadline: f.task.EXP,
	})
	require.NoError(t, err)

	transport := &localTransport{gateway: handler}
	w, err := wallet.New(wallet.Config{
		DeploymentID: f.state.DeploymentID, Audience: audience, Store: intents, Gateway: transport,
	})
	require.NoError(t, err)
	for _, identity := range []signingIdentity{f.principal, f.agent} {
		require.NoError(t, w.RegisterSigner(wallet.Signer{
			DID: identity.record.ID, KeyID: identity.record.KeyID, KeyVersion: identity.record.KeyVersion,
			CredentialID: identity.cred.Claims.ID, PrivateKey: identity.key, Presentation: identity.cred.PresentationPrefix,
		}))
	}
	require.NoError(t, w.AddGrant(f.leafProof))
	return &runtimeFixture{config: cfg, catalog: catalog, gateway: handler, wallet: w, transport: transport}
}

func boundScope(t *testing.T, w *wallet.AgentWallet, f *documentFixture, prefix string) *wallet.ExecutionScope {
	t.Helper()
	s, err := w.Bind(wallet.ScopeBinding{
		Actor: agentDID, GrantID: f.leafGrant.ID, TaskID: f.task.ID, AuthorizationMode: f.task.Mode, IdempotencyPrefix: prefix,
	})
	require.NoError(t, err)
	return s
}

func readAction(t *testing.T, id string, count int) wallet.ActionInput {
	t.Helper()
	payload, err := json.Marshal(document.Read{DocumentID: id, RowCount: count})
	require.NoError(t, err)
	return wallet.ActionInput{Resource: document.Resource, Action: document.Action, Payload: payload}
}

func noSigningMaterial(t *testing.T, f *documentFixture, text string) {
	t.Helper()
	private, err := f.agent.key.Bytes()
	require.NoError(t, err)
	disclosures, err := protocol.ParseSDJWTDisclosures(f.agent.cred.PresentationPrefix)
	require.NoError(t, err)
	assert.NotContains(t, text, hex.EncodeToString(private))
	assert.NotContains(t, text, base64.RawURLEncoding.EncodeToString(private))
	assert.NotContains(t, text, f.agent.cred.PresentationPrefix)
	for _, disclosure := range f.agent.cred.Disclosures {
		assert.NotContains(t, text, disclosure)
	}
	for _, disclosure := range disclosures {
		assert.NotContains(t, text, disclosure.Salt)
	}
}

func assertAccessAndBoundaries(t *testing.T, rt *runtimeFixture, f *documentFixture) {
	t.Helper()
	ctx := t.Context()
	scope := boundScope(t, rt.wallet, f, "read")
	reply, err := scope.InvokeAction(ctx, readAction(t, "guide", 2))
	require.NoError(t, err)
	assert.JSONEq(t, `["introduction","setup"]`, string(reply.Result))
	assert.Equal(t, "ALLOW", reply.Code)
	encoded, err := json.Marshal(reply)
	require.NoError(t, err)
	noSigningMaterial(t, f, string(encoded))
	record, err := rt.gateway.GetDecision(ctx, reply.DecisionID, gateway.CallerIdentity{DID: agentDID, Role: "reader"})
	require.NoError(t, err)
	assert.Equal(t, "ALLOW", record.Code)
	assert.EqualValues(t, 1, rt.catalog.Executions())

	for _, input := range []wallet.ActionInput{readAction(t, "policy", 2), readAction(t, "guide", 3)} {
		scope := boundScope(t, rt.wallet, f, "reject-"+string(input.Payload))
		_, err := scope.InvokeAction(ctx, input)
		require.Error(t, err)
		assert.True(t, registry.HasCode(err, protocol.ErrCodePolicyDenied), "%v", err)
		noSigningMaterial(t, f, err.Error())
	}
	assert.EqualValues(t, 1, rt.catalog.Executions())

	for _, cross := range []struct{ actor, task string }{
		{agentDID, registry.Digest([]byte("unrelated task"))},
		{principalDID, f.task.ID},
	} {
		before := rt.transport.challenges.Load()
		scope, err := rt.wallet.Bind(wallet.ScopeBinding{
			Actor: cross.actor, GrantID: f.leafGrant.ID, TaskID: cross.task, AuthorizationMode: f.task.Mode, IdempotencyPrefix: "cross-boundary",
		})
		require.NoError(t, err)
		_, err = scope.InvokeAction(ctx, readAction(t, "guide", 1))
		require.Error(t, err)
		assert.True(t, registry.HasCode(err, protocol.ErrCodeBindingMismatch), "%v", err)
		assert.Equal(t, before, rt.transport.challenges.Load(), "cross-boundary request reached the service")
		noSigningMaterial(t, f, err.Error())
	}

	scope = boundScope(t, rt.wallet, f, "ambiguous-delivery")
	rt.transport.loseResponse.Store(true)
	_, err = scope.InvokeAction(ctx, readAction(t, "guide", 1))
	require.Error(t, err)
	noSigningMaterial(t, f, err.Error())
	intent, err := scope.InspectIntent(ctx, document.Action)
	require.NoError(t, err)
	assert.Equal(t, wallet.IntentOutcomeUnknown, intent.Status)
	assert.EqualValues(t, 1, intent.SendRevision)
	before := rt.transport.executions.Load()
	_, err = scope.InvokeAction(ctx, readAction(t, "guide", 2))
	require.Error(t, err)
	assert.True(t, registry.HasCode(err, protocol.ErrCodeIdempotencyConflict), "%v", err)
	_, err = scope.InvokeAction(ctx, readAction(t, "guide", 1))
	require.Error(t, err)
	assert.Equal(t, before, rt.transport.executions.Load(), "uncertain action was sent a second time")
	assert.EqualValues(t, 2, rt.catalog.Executions(), "only the two original successful reads executed")
	stopped, err := scope.ReconcileAction(ctx, document.Action)
	require.NoError(t, err)
	assert.NotEmpty(t, stopped.CaseID)
	assert.EqualValues(t, 2, stopped.SendRevision)
	unchanged, err := scope.ReconcileAction(ctx, document.Action)
	require.NoError(t, err)
	assert.Equal(t, stopped, unchanged)
	encoded, err = json.Marshal(stopped)
	require.NoError(t, err)
	noSigningMaterial(t, f, string(encoded))
}
