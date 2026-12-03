package gateway

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"grad/framework/delegation"
	"grad/framework/ledger"
	"grad/framework/policy"
	"grad/protocol"
	"grad/protocol/registry"
)

type lockedCommitStore struct {
	Store
	now       time.Time
	challenge Challenge
	trusted   TrustedContext
	reserved  bool
	decision  DecisionRecord
	key       BusinessKey
	evidence  DecisionEvidence
}

func (s *lockedCommitStore) Write(ctx context.Context, write func(context.Context) error) error {
	before := *s
	err := write(ctx)
	if err != nil {
		*s = before
	}
	return err
}

func (s *lockedCommitStore) Clock(context.Context) (time.Time, error) { return s.now, nil }
func (s *lockedCommitStore) Challenge(context.Context, string, bool) (Challenge, error) {
	return s.challenge, nil
}
func (*lockedCommitStore) LockActionKey(context.Context, ActionKey) error { return nil }
func (*lockedCommitStore) CaseForAction(context.Context, ActionKey) (protocol.ReconciliationCaseRequest, error) {
	return protocol.ReconciliationCaseRequest{}, ErrNotFound
}
func (s *lockedCommitStore) BusinessKey(context.Context, ActionKey) (BusinessKey, error) {
	if s.key.Result.ID == "" {
		return BusinessKey{}, ErrNotFound
	}
	return s.key, nil
}
func (s *lockedCommitStore) DecisionEvidence(context.Context, string) (DecisionEvidence, error) {
	return s.evidence, nil
}
func (s *lockedCommitStore) BeginBusinessKey(context.Context, ActionKey, string) error {
	s.reserved = true
	return nil
}
func (*lockedCommitStore) CompleteBusinessKey(context.Context, BusinessKey) error { return nil }
func (*lockedCommitStore) DiscardBusinessKey(context.Context, ActionKey) error    { return nil }
func (s *lockedCommitStore) Context(context.Context, string, bool) (TrustedContext, error) {
	return s.trusted, nil
}
func (s *lockedCommitStore) InsertDecision(_ context.Context, record DecisionRecord, _ *DecisionEvidence) error {
	s.decision = record
	return nil
}
func (s *lockedCommitStore) ConsumeChallenge(_ context.Context, _, _ string, at int64) error {
	s.challenge.ConsumedAt = &at
	return nil
}

type unchangedState struct{ ledger.StateSource }

func (unchangedState) LockCheckpoint(context.Context, *ledger.StateSnapshot) (bool, error) {
	return true, nil
}
func (unchangedState) CheckFresh(context.Context, *ledger.StateSnapshot) (ledger.FreshnessCheck, error) {
	return ledger.FreshnessCheck{}, nil
}

type allowingPolicy struct{ Policy }

func (allowingPolicy) Deadline() int64 { return 110 }
func (allowingPolicy) Digest() string  { return "policy" }
func (allowingPolicy) Evaluate(context.Context, policy.Input) (policy.Decision, error) {
	return policy.Decision{Allow: true}, nil
}

func TestLockedCommitRollsBackStaleContextAndPersistsEffectiveDeadline(t *testing.T) {
	store := &lockedCommitStore{
		now: time.Unix(100, 0),
		challenge: Challenge{
			ChallengeContext: protocol.ChallengeContext{ChallengeID: "challenge", ExpiresAt: 130},
			TaskID:           "task",
		},
		trusted: TrustedContext{ObservedAt: 90, AccessDeadline: 100},
	}
	var observed []DecisionRecord
	gateway := AuthGateway{cfg: Config{
		Store: store, State: unchangedState{}, Policy: allowingPolicy{},
		ObserveDecision: func(record DecisionRecord) { observed = append(observed, record) },
	}}
	action := checkedAction{
		pkg: protocol.AccessEvidencePackage{ChallengeID: "challenge", Request: protocol.AccessRequest{TaskID: "task"}},
		view: &ledger.StateSnapshot{Snapshot: &protocol.SnapshotView{
			Tasks: map[string]registry.Task{"task": {Interval: registry.Interval{EXP: 120}}},
		}},
		verified: &protocol.VerifiedEvidenceResult{LeafCredential: &protocol.VerifiedIdentityCredential{
			Claims: protocol.EnterpriseIdentityCredential{EXP: 115},
		}},
		handler: ActionRegistration{Handler: ActionHandlerFunc(func(context.Context, ActionRequest) (PreparedAction, error) {
			return PreparedAction{Deadline: 125, Execute: func(context.Context, ActionExecution) (ActionResult, error) {
				return ActionResult{ID: "order", Payload: json.RawMessage(`{}`)}, nil
			}}, nil
		})},
	}

	response, retry, err := gateway.commit(t.Context(), action)
	require.True(t, registry.HasCode(err, protocol.ErrCodeContextStale))
	require.NotErrorAs(t, err, new(*DecisionError))
	require.Nil(t, response)
	require.False(t, retry)
	require.False(t, store.reserved)
	require.Nil(t, store.challenge.ConsumedAt)
	require.Empty(t, observed)

	store.trusted.AccessDeadline = 105
	response, retry, err = gateway.commit(t.Context(), action)
	require.NoError(t, err)
	require.False(t, retry)
	require.Equal(t, response.DecisionID, store.decision.DecisionID)
	require.EqualValues(t, 105, store.decision.EffectiveDeadline)
	require.NotNil(t, store.challenge.ConsumedAt)
	require.Equal(t, []DecisionRecord{store.decision}, observed)
}

func TestIdempotentResultRetainsOriginalActionDeadline(t *testing.T) {
	store := &lockedCommitStore{
		now:       time.Unix(100, 0),
		challenge: Challenge{ChallengeContext: protocol.ChallengeContext{ChallengeID: "challenge", ExpiresAt: 130}},
		trusted:   TrustedContext{ObservedAt: 90, AccessDeadline: 120},
		key:       BusinessKey{DecisionID: "original", RequestHash: "hash", Result: ActionResult{ID: "original-result"}},
		evidence:  DecisionEvidence{Deadline: 100, DeadlineCode: "INPUT_EXPIRED"},
	}
	g := &AuthGateway{cfg: Config{Store: store, State: unchangedState{}, Policy: allowingPolicy{}}}
	action := checkedAction{
		hash: "hash",
		pkg:  protocol.AccessEvidencePackage{ChallengeID: "challenge", Request: protocol.AccessRequest{TaskID: "task"}},
		view: &ledger.StateSnapshot{Snapshot: &protocol.SnapshotView{
			Tasks: map[string]registry.Task{"task": {Interval: registry.Interval{EXP: 120}}},
		}},
		verified: &protocol.VerifiedEvidenceResult{LeafCredential: &protocol.VerifiedIdentityCredential{
			Claims: protocol.EnterpriseIdentityCredential{EXP: 115},
		}},
	}
	store.challenge.TaskID, store.challenge.RequestHash = "task", "hash"
	result, _, err := g.commit(t.Context(), action)
	require.Nil(t, result)
	require.Equal(t, "INPUT_EXPIRED", registry.CodeOf(err))
	require.Equal(t, DecisionDeny, store.decision.Outcome)
	require.EqualValues(t, 100, store.decision.EffectiveDeadline)
}

type noDIDs struct{ protocol.DIDResolver }

func TestGatewayRejectsUnsealedCustomMode(t *testing.T) {
	modes := delegation.NewAuthModeRegistry()
	require.NoError(t, modes.Register("CUSTOM", delegation.Mode{
		Validate: func(context.Context, delegation.ModeInput) error { return nil },
		Rego:     "package mode.custom",
	}))
	_, err := New(Config{
		DeploymentID: strings.Repeat("1", 64), Audience: "https://resource.example", ServiceDID: "did:web:resource.example",
		State: unchangedState{}, Store: &lockedCommitStore{}, Policy: allowingPolicy{}, DIDs: noDIDs{}, Modes: modes,
	})
	require.ErrorContains(t, err, "custom mode modules")
}
