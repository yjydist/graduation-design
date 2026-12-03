package wallet_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"grad/framework/wallet"
	"grad/protocol"
	"grad/protocol/registry"
)

const (
	recordResource = "urn:grad:resource:records:archive"
	recordAction   = "doc.archive"
	attemptDID     = "did:web:caller.example:agents:delegate"
	audience       = "https://resource.example"
)

type walletPort struct {
	t            *testing.T
	store        wallet.IntentStore
	now          time.Time
	reply        func(protocol.AccessEvidencePackage) (*protocol.ExecuteResponse, error)
	calls        int
	cases        []protocol.ReconciliationCaseRequest
	challengeIDs []string
}

func (p *walletPort) CreateChallenge(_ context.Context, _ protocol.ChallengeRequest) (*protocol.ChallengeResponse, error) {
	nonce, err := protocol.GenerateNonce()
	require.NoError(p.t, err)
	id := "challenge-" + protocol.NewUUID()
	if len(p.challengeIDs) > 0 {
		id = p.challengeIDs[0]
		p.challengeIDs = p.challengeIDs[1:]
	}
	return &protocol.ChallengeResponse{
		ChallengeID: id, Nonce: nonce, Audience: audience,
		IssuedAt: p.now.Unix(), ExpiresAt: p.now.Add(30 * time.Second).Unix(),
	}, nil
}

func (p *walletPort) Execute(ctx context.Context, pkg protocol.AccessEvidencePackage) (*protocol.ExecuteResponse, error) {
	req := pkg.Request
	intent, err := p.store.Get(ctx, wallet.IntentKey{Actor: req.Actor, TaskID: req.TaskID, Action: req.Action, IdempotencyKey: req.IdempotencyKey})
	require.NoError(p.t, err)
	assert.Equal(p.t, wallet.IntentOutcomeUnknown, intent.Status)
	require.Contains(p.t, intent.ChallengeIDs, pkg.ChallengeID)
	p.calls++
	return p.reply(pkg)
}
func (p *walletPort) RegisterReconciliationCase(_ context.Context, req protocol.ReconciliationCaseRequest) (*protocol.ReconciliationCaseResponse, error) {
	p.cases = append(p.cases, req)
	return &protocol.ReconciliationCaseResponse{
		CaseID: req.CaseID, DeploymentID: req.DeploymentID, SendRevision: req.SendRevision, RequestHash: req.RequestHash,
		Actor: req.Request.Actor, TaskID: req.Request.TaskID, Action: req.Request.Action, IdempotencyKey: req.Request.IdempotencyKey,
		ChallengeIDs: slices.Sorted(slices.Values(req.ChallengeIDs)), Status: "REGISTERED",
	}, nil
}

func newWalletScope(t *testing.T, store wallet.IntentStore, configure ...func(*wallet.Config)) (*wallet.AgentWallet, *wallet.ExecutionScope, *walletPort, protocol.DelegationEvidence) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	deployment := strings.Repeat("1", 64)
	signerKey, err := protocol.GenerateP256Key()
	require.NoError(t, err)
	rootKey, err := protocol.GenerateP256Key()
	require.NoError(t, err)
	thumb, err := protocol.JWKFromPublicKey(&signerKey.PublicKey)
	require.NoError(t, err)
	credential, err := protocol.IssueEnterpriseIdentityCredential(rootKey, "did:web:caller.example:registrar#key-1", protocol.EnterpriseIdentityCredential{
		Type: []string{protocol.CredentialTypeVC, protocol.CredentialTypeEnterpriseIdentity}, ID: "credential:delegate",
		DeploymentID: deployment, Issuer: "did:web:caller.example:registrar", Iss: "did:web:caller.example:registrar",
		Sub: attemptDID, IssuerKeyVersion: 1, AppKeyVersion: 1, ValidFrom: now.Add(-time.Minute).Format(time.RFC3339),
		ValidUntil: now.Add(time.Hour).Format(time.RFC3339), NBF: now.Add(-time.Minute).Unix(), EXP: now.Add(time.Hour).Unix(),
		CredentialStatus: protocol.CredentialStatus{ID: "credential:delegate", Type: protocol.StatusTypeCredential},
		Cnf:              protocol.ConfirmationKey{JWK: thumb}, CredentialSubject: protocol.SDJWTCredentialSubject{ID: attemptDID},
	}, "actor-domain", "AGENT", nil)
	require.NoError(t, err)
	scope := protocol.TaskSpec{
		Resources: []string{recordResource}, Actions: []string{recordAction}, Description: "archive a bounded document",
		Constraints: protocol.Constraints{"collection": {Operator: protocol.OperatorEq, Value: json.RawMessage(`"records"`)}},
	}
	digest, err := scope.Digest()
	require.NoError(t, err)
	const rootDID = "did:web:resource.example:authority"
	claims := protocol.GrantClaims{
		ID: "grant:req", DeploymentID: deployment, RootID: "grant:req", TaskID: "task:req", TaskSpecDigest: digest,
		AuthorizationMode: protocol.ModeResourcePreauth, PrincipalDomain: "actor-domain", ResourceID: "resource:archive",
		Issuer: rootDID, Grantee: attemptDID, IssuerKeyVersion: 1, GranteeKeyVersion: 1,
		IssuerCredentialID: "credential:authority", GranteeCredentialID: "credential:delegate",
		Resources: scope.Resources, Actions: scope.Actions, Audiences: []string{audience}, Constraints: protocol.Constraints{}, RemainingDepth: 2,
		NBF: now.Add(-time.Minute).Unix(), EXP: now.Add(time.Hour).Unix(),
	}
	signed, _, err := protocol.SignGrant(rootKey, rootDID+"#key-1", &claims)
	require.NoError(t, err)
	bundle := protocol.DelegationEvidence{
		TaskID: claims.TaskID, TaskSpec: scope, Holder: attemptDID, HolderPresentation: credential.PresentationPrefix,
		Grants: []string{signed}, TrustPaths: []protocol.TrustPathEntry{{Issuer: "did:web:caller.example:registrar", DomainCertification: "fixture-cert"}},
	}
	port := &walletPort{t: t, store: store, now: now}
	cfg := wallet.Config{DeploymentID: deployment, Audience: audience, Store: store, Gateway: port, Now: func() time.Time { return now }}
	for _, apply := range configure {
		apply(&cfg)
	}
	w, err := wallet.New(cfg)
	require.NoError(t, err)
	require.NoError(t, w.RegisterSigner(wallet.Signer{
		DID: attemptDID, KeyID: attemptDID + "#key-1", KeyVersion: 1, CredentialID: "credential:delegate",
		PrivateKey: signerKey, Presentation: credential.PresentationPrefix,
	}))
	require.NoError(t, w.AddGrant(bundle))
	bound, err := w.Bind(wallet.ScopeBinding{
		Actor: attemptDID, TaskID: claims.TaskID, GrantID: claims.ID, AuthorizationMode: claims.AuthorizationMode, IdempotencyPrefix: "archive-run",
	})
	require.NoError(t, err)
	return w, bound, port, bundle
}

func checkWalletIntent(t *testing.T, store wallet.IntentStore) {
	t.Helper()
	w, scope, port, _ := newWalletScope(t, store)
	ctx := t.Context()
	input := wallet.ActionInput{Resource: recordResource, Action: recordAction, Payload: json.RawMessage(`{"collection":"records","paper":"001"}`)}
	port.reply = func(protocol.AccessEvidencePackage) (*protocol.ExecuteResponse, error) {
		return nil, errors.New("simulated network ambiguity")
	}
	_, err := scope.InvokeAction(ctx, input)
	require.Equal(t, wallet.IntentOutcomeUnknown, registry.CodeOf(err))
	assert.Equal(t, 1, port.calls)

	changed := input
	changed.Payload = json.RawMessage(`{"collection":"records","paper":"002"}`)
	_, err = scope.InvokeAction(ctx, changed)
	assert.Equal(t, protocol.ErrCodeIdempotencyConflict, registry.CodeOf(err))
	_, err = scope.InvokeAction(ctx, input)
	assert.Equal(t, wallet.IntentOutcomeUnknown, registry.CodeOf(err))
	assert.Equal(t, 1, port.calls)

	stopped, err := scope.ReconcileAction(ctx, recordAction)
	require.NoError(t, err)
	require.Equal(t, int64(2), stopped.SendRevision)
	require.NotEmpty(t, stopped.CaseID)
	_, err = scope.ReconcileAction(ctx, recordAction)
	require.NoError(t, err)
	require.Len(t, port.cases, 2)
	assert.Equal(t, port.cases[0], port.cases[1])

	_, err = scope.InvokeRetryableAction(ctx, input)
	require.Equal(t, wallet.IntentOutcomeUnknown, registry.CodeOf(err))
	require.Equal(t, 1, port.calls)

	c := port.cases[0]
	receipt := protocol.ReconciliationReceipt{
		CaseID: c.CaseID, CheckNo: 2, SendRevision: c.SendRevision, DeploymentID: c.DeploymentID,
		Actor: c.Request.Actor, TaskID: c.Request.TaskID, Action: c.Request.Action, IdempotencyKey: c.Request.IdempotencyKey,
		RequestHash: c.RequestHash, Outcome: "NOT_CREATED",
	}
	ack, err := w.ApplyReconciliationReceipt(ctx, receipt)
	require.NoError(t, err)
	assert.Equal(t, wallet.IntentReconciled, ack.ClientActionStatus)
	prior := receipt
	prior.CheckNo = 1
	prior.Outcome = "UNKNOWN"
	ack, err = w.ApplyReconciliationReceipt(ctx, prior)
	require.NoError(t, err)
	assert.Equal(t, wallet.IntentReconciled, ack.ClientActionStatus)
	receipt.Outcome = "UNKNOWN"
	_, err = w.ApplyReconciliationReceipt(ctx, receipt)
	assert.Equal(t, protocol.ErrCodeIdempotencyConflict, registry.CodeOf(err))
}

func TestMemoryIntentFencesRepeatAndMonotonicReceipts(t *testing.T) {
	checkWalletIntent(t, wallet.NewMemoryIntentStore())
}

func TestScopeRejectsCrossTaskAndCredentialEcho(t *testing.T) {
	w, scope, port, bundle := newWalletScope(t, wallet.NewMemoryIntentStore())
	ctx := t.Context()
	forged := scope.Binding()
	forged.TaskID = "different-task"
	other, err := w.Bind(forged)
	require.NoError(t, err)
	_, err = other.Inspect(ctx)
	assert.Equal(t, protocol.ErrCodeBindingMismatch, registry.CodeOf(err))
	assert.Equal(t, 0, port.calls)
	disclosures, err := protocol.ParseSDJWTDisclosures(bundle.HolderPresentation)
	require.NoError(t, err)
	port.reply = func(protocol.AccessEvidencePackage) (*protocol.ExecuteResponse, error) {
		secret, _ := json.Marshal(disclosures[0].Salt)
		escaped := `"\u00` + fmtHex(secret[1]) + string(secret[2:])
		return &protocol.ExecuteResponse{DecisionID: "decision", Code: "ALLOW", Result: json.RawMessage(escaped)}, nil
	}
	_, err = scope.InvokeAction(ctx, wallet.ActionInput{Resource: recordResource, Action: recordAction, Payload: json.RawMessage(`{"collection":"records"}`)})
	assert.Equal(t, wallet.IntentOutcomeUnknown, registry.CodeOf(err))
	assert.NotContains(t, err.Error(), disclosures[0].Salt)
	assert.Equal(t, 1, port.calls)
}

func fmtHex(ch byte) string {
	const hex = "0123456789abcdef"
	return string([]byte{hex[ch>>4], hex[ch&15]})
}

func TestStoppingUnsentActionPreservesPossibleSends(t *testing.T) {
	ctx := t.Context()
	store := wallet.NewMemoryIntentStore()
	_, scope, port, _ := newWalletScope(t, store)
	bound := scope.Binding()
	key := wallet.IntentKey{Actor: bound.Actor, TaskID: bound.TaskID, Action: recordAction, IdempotencyKey: scope.IdempotencyKey(recordAction)}
	_, err := scope.InspectIntent(ctx, recordAction)
	require.ErrorIs(t, err, wallet.ErrNotFound)
	_, err = scope.StopUnsentAction(ctx, recordAction)
	require.ErrorIs(t, err, wallet.ErrNotFound)

	for _, state := range []string{wallet.IntentPending, wallet.IntentOutcomeUnknown} {
		_, err = store.Update(ctx, key, func(intent *wallet.Intent) error {
			*intent = wallet.Intent{
				IntentID: "intent", Status: state, SendRevision: 1,
				Request: protocol.AccessRequest{Action: recordAction},
			}
			return nil
		})
		require.NoError(t, err)
		stopped, err := scope.StopUnsentAction(ctx, recordAction)
		require.NoError(t, err)
		assert.Equal(t, int64(1), stopped.SendRevision)
		if state == wallet.IntentPending {
			assert.Equal(t, wallet.IntentFailed, stopped.Status)
			assert.Equal(t, protocol.ErrCodeGrantInactive, stopped.FailureCode)
		} else {
			assert.Equal(t, wallet.IntentOutcomeUnknown, stopped.Status)
			assert.Empty(t, stopped.FailureCode)
		}
	}
	assert.Zero(t, port.calls)
}

func TestRetryableActionRecoversOriginalResultAfterResponseLoss(t *testing.T) {
	ctx := t.Context()
	_, scope, port, _ := newWalletScope(t, wallet.NewMemoryIntentStore())
	input := wallet.ActionInput{Resource: recordResource, Action: recordAction, Payload: json.RawMessage(`{"collection":"records"}`)}
	want := &protocol.ExecuteResponse{DecisionID: "original-decision", Code: "ALLOW", Result: json.RawMessage(`{"id":"original-id"}`)}
	var original protocol.AccessEvidencePackage
	port.reply = func(pkg protocol.AccessEvidencePackage) (*protocol.ExecuteResponse, error) {
		if port.calls == 1 {
			original = pkg
			return nil, errors.New("response lost after commit")
		}
		require.NotEqual(t, original.ChallengeID, pkg.ChallengeID)
		require.Equal(t, original.Request, pkg.Request)
		if port.calls == 2 {
			return nil, &wallet.GatewayFailure{Code: protocol.ErrCodePolicyDenied, DecisionID: "retry-denied", Rejected: true}
		}
		if port.calls == 3 {
			return nil, &wallet.GatewayFailure{Code: protocol.ErrCodeChallengeExpired, Rejected: true}
		}
		return want, nil
	}
	_, err := scope.InvokeRetryableAction(ctx, input)
	require.Equal(t, wallet.IntentOutcomeUnknown, registry.CodeOf(err))
	_, err = scope.InvokeRetryableAction(ctx, input)
	var rejected *wallet.GatewayFailure
	require.ErrorAs(t, err, &rejected)
	require.Equal(t, protocol.ErrCodePolicyDenied, rejected.Code)
	uncertain, err := scope.InspectIntent(ctx, recordAction)
	require.NoError(t, err)
	require.Equal(t, wallet.IntentOutcomeUnknown, uncertain.Status)
	_, err = scope.InvokeRetryableAction(ctx, input)
	require.Equal(t, protocol.ErrCodeChallengeExpired, registry.CodeOf(err))
	uncertain, err = scope.InspectIntent(ctx, recordAction)
	require.NoError(t, err)
	require.Equal(t, wallet.IntentOutcomeUnknown, uncertain.Status)
	replay, err := scope.InvokeRetryableAction(ctx, input)
	require.NoError(t, err)
	require.Equal(t, want, replay)
	again, err := scope.InvokeRetryableAction(ctx, input)
	require.NoError(t, err)
	require.Equal(t, want, again)
	require.Equal(t, 5, port.calls)
}

func TestActionRetriesAfterConfirmedPreDecisionRejection(t *testing.T) {
	for _, code := range []string{protocol.ErrCodeAncestorInactive, protocol.ErrCodeChallengeExpired} {
		t.Run(code, func(t *testing.T) {
			checkRetryAfterPreDecisionRejection(t, wallet.NewMemoryIntentStore(), code)
		})
	}
}

func TestCompletedRetryableActionRechecksWithFreshChallenge(t *testing.T) {
	ctx := t.Context()
	_, scope, port, _ := newWalletScope(t, wallet.NewMemoryIntentStore())
	input := wallet.ActionInput{Resource: recordResource, Action: recordAction, Payload: json.RawMessage(`{"collection":"records"}`)}
	var original protocol.AccessEvidencePackage
	port.reply = func(pkg protocol.AccessEvidencePackage) (*protocol.ExecuteResponse, error) {
		switch port.calls {
		case 1:
			original = pkg
		case 2:
			require.Equal(t, original.Request, pkg.Request)
			require.NotEqual(t, original.ChallengeID, pkg.ChallengeID)
			return nil, &wallet.GatewayFailure{Code: protocol.ErrCodePolicyDenied, DecisionID: "replay-denial", Rejected: true}
		}
		return &protocol.ExecuteResponse{DecisionID: "original-decision", Code: "ALLOW", Result: json.RawMessage(`{}`)}, nil
	}
	first, err := scope.InvokeRetryableAction(ctx, input)
	require.NoError(t, err)
	replay, err := scope.InvokeRetryableAction(ctx, input)
	require.Nil(t, replay)
	var denial *wallet.GatewayFailure
	require.ErrorAs(t, err, &denial)
	require.Equal(t, "replay-denial", denial.DecisionID)
	replay, err = scope.InvokeRetryableAction(ctx, input)
	require.NoError(t, err)
	require.Equal(t, first, replay)
	require.Equal(t, 3, port.calls)
}

func TestFirstPolicyDenialCanBeReauthorizedOnlyForRetryableAction(t *testing.T) {
	ctx := t.Context()
	_, scope, port, _ := newWalletScope(t, wallet.NewMemoryIntentStore())
	input := wallet.ActionInput{Resource: recordResource, Action: recordAction, Payload: json.RawMessage(`{"collection":"records"}`)}
	want := &protocol.ExecuteResponse{DecisionID: "allowed", Code: "ALLOW", Result: json.RawMessage(`{}`)}
	var denied protocol.AccessEvidencePackage
	port.reply = func(pkg protocol.AccessEvidencePackage) (*protocol.ExecuteResponse, error) {
		if port.calls == 1 {
			denied = pkg
			return nil, &wallet.GatewayFailure{Code: protocol.ErrCodePolicyDenied, DecisionID: "denied", Rejected: true}
		}
		require.Equal(t, denied.Request, pkg.Request)
		require.NotEqual(t, denied.ChallengeID, pkg.ChallengeID)
		return want, nil
	}
	_, err := scope.InvokeRetryableAction(ctx, input)
	var refusal *wallet.GatewayFailure
	require.ErrorAs(t, err, &refusal)
	require.Equal(t, "denied", refusal.DecisionID)

	_, err = scope.InvokeAction(ctx, input)
	require.Equal(t, protocol.ErrCodePolicyDenied, registry.CodeOf(err))
	require.Equal(t, 1, port.calls)

	changed := input
	changed.Payload = json.RawMessage(`{"collection":"records","paper":"002"}`)
	_, err = scope.InvokeRetryableAction(ctx, changed)
	require.Equal(t, protocol.ErrCodeIdempotencyConflict, registry.CodeOf(err))

	replayed, err := scope.InvokeRetryableAction(ctx, input)
	require.NoError(t, err)
	require.Equal(t, want, replayed)
	intent, err := scope.InspectIntent(ctx, recordAction)
	require.NoError(t, err)
	require.Equal(t, wallet.IntentCompleted, intent.Status)
	require.Empty(t, intent.FailureCode)
	require.Len(t, intent.ChallengeIDs, 2)
}

func checkRetryAfterPreDecisionRejection(t *testing.T, store wallet.IntentStore, code string) {
	t.Helper()
	ctx := t.Context()
	_, scope, port, _ := newWalletScope(t, store)
	input := wallet.ActionInput{Resource: recordResource, Action: recordAction, Payload: json.RawMessage(`{"collection":"records"}`)}
	var original protocol.AccessEvidencePackage
	port.reply = func(pkg protocol.AccessEvidencePackage) (*protocol.ExecuteResponse, error) {
		if port.calls == 1 {
			original = pkg
			return nil, &wallet.GatewayFailure{Code: code, Rejected: true}
		}
		require.Equal(t, original.Request, pkg.Request)
		require.NotEqual(t, original.ChallengeID, pkg.ChallengeID)
		return &protocol.ExecuteResponse{DecisionID: "decision", Code: "ALLOW", Result: json.RawMessage(`{}`)}, nil
	}
	_, err := scope.InvokeAction(ctx, input)
	require.Equal(t, code, registry.CodeOf(err))
	pending, err := scope.InspectIntent(ctx, recordAction)
	require.NoError(t, err)
	require.Equal(t, wallet.IntentPending, pending.Status)

	// Simulate a persisted refusal written before the wallet could resume it.
	bound := scope.Binding()
	key := wallet.IntentKey{Actor: bound.Actor, TaskID: bound.TaskID, Action: recordAction, IdempotencyKey: scope.IdempotencyKey(recordAction)}
	_, err = store.Update(ctx, key, func(intent *wallet.Intent) error {
		intent.Status = wallet.IntentFailed
		intent.FailureCode = code
		return nil
	})
	require.NoError(t, err)

	_, err = scope.InvokeAction(ctx, input)
	require.NoError(t, err)
	completed, err := scope.InspectIntent(ctx, recordAction)
	require.NoError(t, err)
	require.Equal(t, pending.IntentID, completed.IntentID)
	require.Equal(t, pending.SendRevision+1, completed.SendRevision)
	require.Equal(t, wallet.IntentCompleted, completed.Status)
	require.Equal(t, 2, port.calls)
}

func TestActionResultRequiresHostConfirmationBeforeIntentCompletes(t *testing.T) {
	input := wallet.ActionInput{Resource: recordResource, Action: recordAction, Payload: json.RawMessage(`{"collection":"records"}`)}
	_, scope, port, _ := newWalletScope(t, wallet.NewMemoryIntentStore(), func(cfg *wallet.Config) {
		cfg.ValidateActionResult = func(req protocol.AccessRequest, reply *protocol.ExecuteResponse) error {
			require.Equal(t, input.Payload, req.Payload)
			if string(reply.Result) != `{"recordId":"record-1"}` {
				return errors.New("result is missing the expected record")
			}
			return nil
		}
	})
	port.reply = func(protocol.AccessEvidencePackage) (*protocol.ExecuteResponse, error) {
		return &protocol.ExecuteResponse{DecisionID: "decision", Code: "ALLOW", Result: json.RawMessage(`{}`)}, nil
	}
	_, err := scope.InvokeAction(t.Context(), input)
	require.Equal(t, wallet.IntentOutcomeUnknown, registry.CodeOf(err))
	view, err := scope.ReconcileAction(t.Context(), input.Action)
	require.NoError(t, err)
	require.Equal(t, wallet.IntentOutcomeUnknown, view.Status)
	require.NotEmpty(t, view.CaseID)
	require.Len(t, port.cases, 1)
}

func TestRenewableActionKeepsUnconfirmedKeyUntilDefiniteExpiry(t *testing.T) {
	_, scope, port, _ := newWalletScope(t, wallet.NewMemoryIntentStore())
	input := wallet.ActionInput{Resource: recordResource, Action: recordAction, Payload: json.RawMessage(`{"collection":"records"}`)}
	const expiry = "RESULT_EXPIRED"
	original := scope.IdempotencyKey(input.Action)
	var keys []string
	port.reply = func(pkg protocol.AccessEvidencePackage) (*protocol.ExecuteResponse, error) {
		keys = append(keys, pkg.Request.IdempotencyKey)
		switch len(keys) {
		case 1:
			return nil, errors.New("response lost")
		case 2:
			return nil, &wallet.GatewayFailure{Code: expiry, DecisionID: "confirmed-expiry", Rejected: true}
		default:
			return &protocol.ExecuteResponse{DecisionID: "renewed", Code: "ALLOW", Result: json.RawMessage(`{"recordId":"record-2"}`)}, nil
		}
	}
	_, err := scope.InvokeRenewableAction(t.Context(), input, expiry)
	require.Equal(t, wallet.IntentOutcomeUnknown, registry.CodeOf(err))
	_, err = scope.InvokeRenewableAction(t.Context(), input, expiry)
	require.NoError(t, err)
	_, err = scope.InvokeRenewableAction(t.Context(), input, expiry)
	require.NoError(t, err)
	require.Len(t, keys, 4)
	require.Equal(t, []string{original, original, keys[2], keys[2]}, keys)
	require.NotEqual(t, original, keys[2])
}

func TestCommittedTransientDenialCanReauthorizeWithoutResendingUnknownAction(t *testing.T) {
	ctx := t.Context()
	_, scope, port, _ := newWalletScope(t, wallet.NewMemoryIntentStore(), func(cfg *wallet.Config) {
		cfg.RetryCommittedDenial = func(_ protocol.AccessRequest, code string) bool {
			return code == protocol.ErrCodeAncestorInactive
		}
	})
	input := wallet.ActionInput{Resource: recordResource, Action: recordAction, Payload: json.RawMessage(`{"collection":"records"}`)}
	port.reply = func(pkg protocol.AccessEvidencePackage) (*protocol.ExecuteResponse, error) {
		require.Equal(t, scope.IdempotencyKey(input.Action), pkg.Request.IdempotencyKey)
		switch port.calls {
		case 1:
			return nil, &wallet.GatewayFailure{Code: protocol.ErrCodeAncestorInactive, DecisionID: "denied", Rejected: true}
		case 2:
			return nil, errors.New("response lost")
		default:
			t.Fatal("uncertain action was resent")
			return nil, nil
		}
	}
	_, err := scope.InvokeAction(ctx, input)
	require.Equal(t, protocol.ErrCodeAncestorInactive, registry.CodeOf(err))
	_, err = scope.InvokeAction(ctx, input)
	require.Equal(t, wallet.IntentOutcomeUnknown, registry.CodeOf(err))
	_, err = scope.InvokeAction(ctx, input)
	require.Equal(t, wallet.IntentOutcomeUnknown, registry.CodeOf(err))
	require.Equal(t, 2, port.calls)
}

func TestNewAttemptAfterDefiniteDenialPreservesAnUncertainSend(t *testing.T) {
	ctx := t.Context()
	store := wallet.NewMemoryIntentStore()
	var retired bool
	w, scope, port, _ := newWalletScope(t, store, func(cfg *wallet.Config) {
		cfg.RetryCommittedDenial = func(_ protocol.AccessRequest, code string) bool {
			return code == protocol.ErrCodePolicyDenied
		}
		cfg.ValidateScope = func(context.Context, wallet.ScopeBinding, bool) error {
			if retired {
				return registry.Reject(protocol.ErrCodeTaskScopeMismatch)
			}
			return nil
		}
	})
	port.challengeIDs = []string{"original-challenge", "z-prior-challenge", "a-current-challenge"}
	original := scope.IdempotencyKey(recordAction)
	port.reply = func(pkg protocol.AccessEvidencePackage) (*protocol.ExecuteResponse, error) {
		switch port.calls {
		case 1:
			require.Equal(t, original, pkg.Request.IdempotencyKey)
			return nil, &wallet.GatewayFailure{Code: protocol.ErrCodePolicyDenied, DecisionID: "denied", Rejected: true}
		case 2:
			require.NotEqual(t, original, pkg.Request.IdempotencyKey)
			return nil, &wallet.GatewayFailure{Code: protocol.ErrCodeChallengeExpired, Rejected: true}
		case 3:
			return nil, errors.New("response lost")
		default:
			t.Fatal("uncertain action resent under a new key")
			return nil, nil
		}
	}
	input := wallet.ActionInput{Resource: recordResource, Action: recordAction, Payload: json.RawMessage(`{"collection":"records","documentId":"old"}`)}
	_, err := scope.InvokeAction(ctx, input)
	require.Equal(t, protocol.ErrCodePolicyDenied, registry.CodeOf(err))
	input.Payload = json.RawMessage(`{"collection":"records","documentId":"fresh"}`)
	_, err = scope.InvokeAction(ctx, input)
	require.Equal(t, protocol.ErrCodeChallengeExpired, registry.CodeOf(err))
	_, err = scope.InvokeAction(ctx, input)
	require.Equal(t, wallet.IntentOutcomeUnknown, registry.CodeOf(err))
	input.Payload = json.RawMessage(`{"collection":"records","documentId":"another"}`)
	_, err = scope.InvokeAction(ctx, input)
	require.Equal(t, protocol.ErrCodeIdempotencyConflict, registry.CodeOf(err))

	retired = true
	_, err = scope.ReconcileAction(ctx, recordAction)
	require.Error(t, err)
	binding := scope.Binding()
	key := wallet.IntentKey{Actor: binding.Actor, TaskID: binding.TaskID, Action: recordAction, IdempotencyKey: original}
	view, err := w.ReconcileStoredIntent(ctx, key)
	require.NoError(t, err)
	require.NotEqual(t, original, view.IdempotencyKey)
	require.Equal(t, []string{"z-prior-challenge", "a-current-challenge"}, view.ChallengeIDs)
	require.Equal(t, []string{"a-current-challenge", "z-prior-challenge"}, port.cases[0].ChallengeIDs)
	prior, err := store.Get(ctx, key)
	require.NoError(t, err)
	require.True(t, prior.Superseded)
	require.Equal(t, "denied", prior.DecisionID)
}
