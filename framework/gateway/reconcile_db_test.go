//go:build db

package gateway_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"grad/framework/gateway"
	"grad/framework/ledger"
	"grad/framework/policy"
	"grad/framework/storage/postgres"
	"grad/framework/testkit"
	"grad/protocol"
	"grad/protocol/registry"
)

func TestMain(m *testing.M) { os.Exit(testkit.RunWithPostgres(m)) }

func TestReceiptClaimRecoversAfterDeliveryWorkerStops(t *testing.T) {
	pool := testkit.OpenMigratedPool(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	deployment := protocol.DigestBytes([]byte(t.Name()))
	first, err := postgres.NewGatewayStore(pool, deployment)
	require.NoError(t, err)
	second, err := postgres.NewGatewayStore(pool, deployment)
	require.NoError(t, err)

	receipt := protocol.ReconciliationReceipt{CaseID: "case", SendRevision: 2, CheckNo: 3}
	key := gateway.ReceiptKey{CaseID: receipt.CaseID, CheckNo: receipt.CheckNo}
	require.NoError(t, first.Write(ctx, func(txCtx context.Context) error {
		return first.InsertAudit(txCtx, protocol.AuditReconciliationResponse{
			CaseID: receipt.CaseID, SendRevision: receipt.SendRevision, CheckNo: receipt.CheckNo, Receipt: receipt,
		})
	}))
	pending, err := first.PendingReceipts(ctx)
	require.NoError(t, err)
	require.Equal(t, []gateway.ReceiptKey{key}, pending)

	type claimAttempt struct {
		claim gateway.ReceiptClaim
		err   error
	}
	start, attempts := make(chan struct{}), make(chan claimAttempt, 2)
	for _, worker := range []*postgres.GatewayStore{first, second} {
		go func() {
			<-start
			claim, err := worker.ClaimReceipt(ctx, key, time.Minute)
			attempts <- claimAttempt{claim: claim, err: err}
		}()
	}
	close(start)
	var claimed []gateway.ReceiptClaim
	for range 2 {
		attempt := <-attempts
		require.NoError(t, attempt.err)
		if attempt.claim.Token != "" {
			claimed = append(claimed, attempt.claim)
		}
	}
	require.Len(t, claimed, 1)
	original := claimed[0]
	require.Equal(t, receipt, original.Receipt)
	pending, err = second.PendingReceipts(ctx)
	require.NoError(t, err)
	require.Empty(t, pending)

	// Expire the lease without waiting, as if the owner exited during delivery.
	_, err = pool.Exec(ctx, `UPDATE reconciliation_outbox SET lease_deadline=clock_timestamp()
		WHERE deployment_id=$1 AND case_id=$2 AND check_no=$3`, deployment, key.CaseID, key.CheckNo)
	require.NoError(t, err)
	finished, err := first.FinishReceipt(ctx, key, original.Token, true)
	require.NoError(t, err)
	require.False(t, finished, "an expired lease cannot finish even before another worker claims it")

	pending, err = second.PendingReceipts(ctx)
	require.NoError(t, err)
	require.Equal(t, []gateway.ReceiptKey{key}, pending)
	recovered, err := second.ClaimReceipt(ctx, key, time.Minute)
	require.NoError(t, err)
	require.NotEmpty(t, recovered.Token)
	require.NotEqual(t, original.Token, recovered.Token)
	require.Equal(t, receipt, recovered.Receipt)
	finished, err = first.FinishReceipt(ctx, key, original.Token, true)
	require.NoError(t, err)
	require.False(t, finished)
	finished, err = second.FinishReceipt(ctx, key, recovered.Token, true)
	require.NoError(t, err)
	require.True(t, finished)
	pending, err = first.PendingReceipts(ctx)
	require.NoError(t, err)
	require.Empty(t, pending)
}

type unusedState struct{ ledger.StateSource }
type unusedDIDs struct{ protocol.DIDResolver }
type unusedPolicy struct{ gateway.Policy }

func (unusedPolicy) Digest() string { return strings.Repeat("a", 64) }
func (unusedPolicy) Evaluate(context.Context, policy.Input) (policy.Decision, error) {
	return policy.Decision{}, errors.New("unexpected policy call")
}

func TestGatewayDurableReconciliationAndRoleBinding(t *testing.T) {
	ctx := t.Context()
	const actor = "did:web:caller.example:agents:one"
	const origin = "https://resource.example"
	const serviceDID = "did:web:resource.example:records"
	const resource = "urn:grad:resource:records:archive"
	const action = "doc.archive"
	recorder := gateway.CallerIdentity{DID: "did:web:caller.example:receipt", Role: "RECOVERY"}
	auditor := gateway.CallerIdentity{DID: "did:web:resource.example:auditor", Role: "AUDITOR"}
	deployment := strings.Repeat("b", 64)
	pool := testkit.OpenMigratedPool(t)
	store, err := postgres.NewGatewayStore(pool, deployment)
	require.NoError(t, err)
	gw, err := gateway.New(gateway.Config{
		DeploymentID: deployment, Audience: origin, ServiceDID: serviceDID, Store: store,
		State: unusedState{}, DIDs: unusedDIDs{}, Policy: unusedPolicy{},
		Actions: []gateway.ActionRegistration{{
			Resource: resource, Action: action,
			Handler: gateway.ActionHandlerFunc(func(context.Context, gateway.ActionRequest) (gateway.PreparedAction, error) {
				return gateway.PreparedAction{}, errors.New("unexpected handler call")
			}),
		}},
		Auditors: []gateway.CallerIdentity{auditor},
		AuthorizeRecovery: func(caller gateway.CallerIdentity, subject string) bool {
			return caller == recorder && subject == actor
		},
	})
	require.NoError(t, err)
	input := protocol.AccessRequest{
		DeploymentID: deployment, Actor: actor, PrincipalDomain: "records", AuthorizationMode: protocol.ModeResourcePreauth,
		TaskID: "task:archive", Audience: origin, Resource: resource, Action: action, IdempotencyKey: "archive-op",
		Payload: json.RawMessage(`{"collection":"records"}`),
	}
	hash, err := input.Hash(false)
	require.NoError(t, err)
	first, err := gw.CreateChallenge(ctx, protocol.ChallengeRequest{Actor: actor, TaskID: input.TaskID, RequestHash: hash})
	require.NoError(t, err)
	require.Equal(t, int64(30), first.ExpiresAt-first.IssuedAt)
	nonce := first.Nonce
	require.NoError(t, protocol.ValidateNonce(nonce))

	req := protocol.ReconciliationCaseRequest{
		CaseID: "case:archive", SendRevision: 2, DeploymentID: deployment, Request: input,
		RequestHash: hash, ChallengeIDs: []string{first.ChallengeID},
	}
	_, err = gw.RegisterReconciliationCase(ctx, auditor, req)
	require.Equal(t, protocol.ErrCodeAuditForbidden, registry.CodeOf(err))
	_, err = gw.RegisterReconciliationCase(ctx, recorder, req)
	require.NoError(t, err)
	_, err = gw.RegisterReconciliationCase(ctx, recorder, req)
	require.NoError(t, err)
	altered := req
	altered.ChallengeIDs = []string{"different"}
	_, err = gw.RegisterReconciliationCase(ctx, recorder, altered)
	assert.Equal(t, protocol.ErrCodeIdempotencyConflict, registry.CodeOf(err))

	_, err = gw.AuditReconciliation(ctx, recorder, protocol.AuditReconciliationRequest{CaseID: "absent"})
	assert.Equal(t, protocol.ErrCodeAuditForbidden, registry.CodeOf(err))
	claimed, err := store.ClaimReconciliationAudit(ctx, time.Minute)
	require.NoError(t, err)
	require.Equal(t, req.CaseID, claimed)
	claimed, err = store.ClaimReconciliationAudit(ctx, time.Minute)
	require.NoError(t, err)
	require.Empty(t, claimed, "an active scheduler claim must defer other workers")
	firstAudit, err := gw.AuditReconciliation(ctx, auditor, protocol.AuditReconciliationRequest{CaseID: req.CaseID})
	require.NoError(t, err)
	assert.Equal(t, gateway.OutcomeUnknown, firstAudit.Outcome)
	assert.Equal(t, []string{first.ChallengeID}, firstAudit.LockedChallengeIDs)

	now, err := store.Clock(ctx)
	require.NoError(t, err)
	// Keep the test deterministic without waiting for the first lease window.
	_, err = pool.Exec(ctx, `UPDATE challenges SET expires_at=$3 WHERE deployment_id=$1 AND challenge_id=$2`,
		deployment, first.ChallengeID, now.Unix())
	require.NoError(t, err)
	makeAuditDue := func() {
		_, err := pool.Exec(ctx, `UPDATE reconciliation_cases SET next_audit_at=clock_timestamp() WHERE deployment_id=$1 AND case_id=$2`,
			deployment, req.CaseID)
		require.NoError(t, err)
	}
	makeAuditDue()
	claimed, err = store.ClaimReconciliationAudit(ctx, time.Minute)
	require.NoError(t, err)
	require.Equal(t, req.CaseID, claimed, "an inconclusive audit must be retried")
	expired, err := gw.AuditReconciliation(ctx, auditor, protocol.AuditReconciliationRequest{CaseID: req.CaseID})
	require.NoError(t, err)
	assert.Equal(t, gateway.OutcomeNotCreated, expired.Outcome)
	assert.Equal(t, int64(2), expired.CheckNo)
	assert.Equal(t, action, expired.Receipt.Action)
	assert.Equal(t, input.IdempotencyKey, expired.Receipt.IdempotencyKey)
	makeAuditDue()
	claimed, err = store.ClaimReconciliationAudit(ctx, time.Minute)
	require.NoError(t, err)
	require.Empty(t, claimed, "a terminal audit ends automatic checks")

	published := make([]protocol.ReconciliationReceipt, 0, 2)
	seq, err := gw.DeliverPending(ctx, func(ctx context.Context, receipt protocol.ReconciliationReceipt) (protocol.ReconciliationReceipt, error) {
		published = append(published, receipt)
		if receipt.CheckNo == firstAudit.CheckNo {
			return protocol.ReconciliationReceipt{}, errors.New("first delivery lost")
		}
		// Receipt claims cannot retain a row lock during remote delivery.
		work, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		_, err := pool.Exec(work, `UPDATE reconciliation_outbox SET receipt=receipt WHERE deployment_id=$1 AND case_id=$2 AND check_no=$3`,
			deployment, receipt.CaseID, receipt.CheckNo)
		return receipt, err
	})
	require.ErrorContains(t, err, "first delivery lost")
	assert.Equal(t, 1, seq)
	assert.Equal(t, []protocol.ReconciliationReceipt{firstAudit.Receipt, expired.Receipt}, published)
	seq, err = gw.DeliverPending(ctx, func(_ context.Context, receipt protocol.ReconciliationReceipt) (protocol.ReconciliationReceipt, error) {
		assert.Equal(t, firstAudit.Receipt, receipt)
		return receipt, nil
	})
	require.NoError(t, err)
	assert.Equal(t, 1, seq)

	decision := gateway.DecisionRecord{
		DecisionID: "decision:denied", ChallengeID: first.ChallengeID, Actor: actor, TaskID: input.TaskID,
		Action: input.Action, Outcome: gateway.DecisionDeny, Code: protocol.ErrCodePolicyDenied, DecisionAt: now,
	}
	require.NoError(t, store.Write(ctx, func(txCtx context.Context) error {
		return store.InsertDecision(txCtx, decision, nil)
	}))
	allParticipants, err := gw.DecisionRecords(ctx, "", input.TaskID)
	require.NoError(t, err)
	require.Len(t, allParticipants, 1)
	assert.Equal(t, decision.DecisionID, allParticipants[0].DecisionID)
	anotherParticipant, err := gw.DecisionRecords(ctx, "did:web:caller.example:agents:other", input.TaskID)
	require.NoError(t, err)
	assert.Empty(t, anotherParticipant)
	anotherTask, err := gw.DecisionRecords(ctx, "", "task:other")
	require.NoError(t, err)
	assert.Empty(t, anotherTask)
}

type historyGap struct{ unusedState }

func (historyGap) AssembleHistoricalSnapshot(context.Context, string, int64, time.Time) (*ledger.StateSnapshot, error) {
	return nil, registry.WrapError(protocol.ErrCodeStateUnavailable, "missing historical block", ledger.ErrHistoryUnavailable)
}

func (historyGap) FindInactiveBlock(context.Context, string, string, int64) (int64, string, bool, error) {
	return 0, "", false, errors.New("unexpected dependency query")
}

func TestCreatedAuditSurvivesPermanentHistoryGap(t *testing.T) {
	ctx := t.Context()
	deployment := strings.Repeat("c", 64)
	store, err := postgres.NewGatewayStore(testkit.OpenMigratedPool(t), deployment)
	require.NoError(t, err)
	auditor := gateway.CallerIdentity{DID: "did:web:resource.example:auditor", Role: "AUDITOR"}
	gw, err := gateway.New(gateway.Config{
		DeploymentID: deployment, Audience: "https://resource.example", ServiceDID: "did:web:resource.example",
		Store: store, State: historyGap{}, DIDs: unusedDIDs{}, Policy: unusedPolicy{}, Auditors: []gateway.CallerIdentity{auditor},
	})
	require.NoError(t, err)
	key := gateway.ActionKey{Actor: "actor", TaskID: "task", Action: "doc.archive", IdempotencyKey: "action-key"}
	hash := protocol.DigestBytes([]byte("original-request"))
	ch, err := gw.CreateChallenge(ctx, protocol.ChallengeRequest{Actor: key.Actor, TaskID: key.TaskID, RequestHash: hash})
	require.NoError(t, err)
	record := gateway.DecisionRecord{
		Actor: key.Actor, TaskID: key.TaskID, Action: key.Action, IdempotencyKey: key.IdempotencyKey,
		DecisionID: "original", ChallengeID: ch.ChallengeID, RequestHash: hash, ResultID: "document",
		DecisionAt: time.Now().UTC(), Outcome: gateway.DecisionAllow, Code: gateway.DecisionAllow,
		StateSource: ledger.SourceFabric, GrantPath: []string{"grant"},
		Fabric: &ledger.FabricCheckpoint{BlockNumber: 3, Probe: &ledger.ProbeLease{TxID: "probe", ProbeBlock: 3, DeadlineMonoNs: 1}},
	}
	require.NoError(t, store.Write(ctx, func(ctx context.Context) error {
		if err := store.InsertDecision(ctx, record, nil); err != nil {
			return err
		}
		if err := store.ConsumeChallenge(ctx, ch.ChallengeID, record.DecisionID, record.DecisionAt.Unix()); err != nil {
			return err
		}
		if err := store.BeginBusinessKey(ctx, key, hash); err != nil {
			return err
		}
		if err := store.CompleteBusinessKey(ctx, gateway.BusinessKey{
			ActionKey: key, RequestHash: hash, DecisionID: record.DecisionID,
			Result: gateway.ActionResult{ID: record.ResultID, Payload: json.RawMessage(`{"id":"document"}`)},
		}); err != nil {
			return err
		}
		return store.InsertCase(ctx, protocol.ReconciliationCaseRequest{
			CaseID: "case", DeploymentID: deployment, SendRevision: 2, RequestHash: hash, ChallengeIDs: []string{ch.ChallengeID},
			Request: protocol.AccessRequest{Actor: key.Actor, TaskID: key.TaskID, Action: key.Action, IdempotencyKey: key.IdempotencyKey},
		})
	}))
	audit, err := gw.AuditReconciliation(ctx, auditor, protocol.AuditReconciliationRequest{CaseID: "case"})
	require.NoError(t, err)
	require.Equal(t, gateway.OutcomeCreated, audit.Outcome)
	require.Equal(t, "INCOMPLETE", audit.HistoricalStatus)
	require.Equal(t, record.DecisionID, *audit.CreationDecisionID)
	count, err := gw.DeliverPending(ctx, func(_ context.Context, receipt protocol.ReconciliationReceipt) (protocol.ReconciliationReceipt, error) {
		require.Equal(t, audit.Receipt, receipt)
		return receipt, nil
	})
	require.NoError(t, err)
	require.Equal(t, 1, count)
}
