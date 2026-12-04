//go:build db

package node

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"grad/framework/gateway"
	"grad/framework/ledger"
	"grad/framework/storage/fabric"
	frameworkdb "grad/framework/storage/postgres"
	"grad/framework/testkit"
	"grad/framework/wallet"
	"grad/procurement/auth"
	"grad/procurement/domain"
	"grad/procurement/seed"
	"grad/procurement/storage/postgres"
	"grad/protocol"
	"grad/protocol/registry"
)

func TestTaskOutcomeDefersTemporaryDenialUntilExpiry(t *testing.T) {
	ctx := t.Context()
	db := testkit.OpenMigratedPool(t)
	require.NoError(t, postgres.ApplySchema(ctx, db))
	deployment := protocol.DigestBytes([]byte(t.Name()))
	decisions, err := frameworkdb.NewGatewayStore(db, deployment)
	require.NoError(t, err)
	rt := &runtime{actions: postgres.NewActionStore(db, deployment), gatewayStore: decisions}

	for _, scenario := range []struct {
		name, action, code, beforeExpiry string
	}{
		{"temporary-order-denial", domain.OrderCreate, protocol.ErrCodePolicyDenied, ""},
		{"temporary-quote-denial", domain.QuoteRead, "PRICE_UNAVAILABLE", ""},
		{"amount-limit-denial", domain.OrderCreate, domain.CodeAmountLimit, domain.CodeAmountLimit},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			task := "task-" + scenario.name
			ordered, err := rt.actions.BindInteractiveTask(ctx, task)
			require.NoError(t, err)
			require.False(t, ordered)

			now := time.Now().UTC()
			challengeID := "challenge-" + task
			require.NoError(t, decisions.Write(ctx, func(txCtx context.Context) error {
				if err := decisions.InsertChallenge(txCtx, gateway.Challenge{
					ChallengeContext: protocol.ChallengeContext{ChallengeID: challengeID, IssuedAt: now.Unix(), ExpiresAt: now.Add(30 * time.Second).Unix()},
					Actor:            seed.SubjectB1, TaskID: task,
				}); err != nil {
					return err
				}
				decisionID := "decision-" + task
				if err := decisions.InsertDecision(txCtx, gateway.DecisionRecord{
					DecisionID: decisionID, ChallengeID: challengeID,
					TaskID: task, Actor: seed.SubjectB1, Action: scenario.action,
					Outcome: gateway.DecisionDeny, Code: scenario.code, DecisionAt: now,
				}, nil); err != nil {
					return err
				}
				return decisions.ConsumeChallenge(txCtx, challengeID, decisionID, now.Unix())
			}))

			request := taskOutcomeRequest{TaskID: task, Actor: seed.SubjectB1}
			outcome, err := rt.taskOutcome(ctx, request)
			require.NoError(t, err)
			require.Equal(t, scenario.beforeExpiry, outcome.DenialCode)
			if scenario.beforeExpiry != "" {
				require.Equal(t, "decision-"+task, outcome.DecisionID)
			}

			request.Expired = true
			outcome, err = rt.taskOutcome(ctx, request)
			require.NoError(t, err)
			require.Equal(t, taskOutcome{DenialCode: scenario.code, DecisionID: "decision-" + task}, outcome)
		})
	}
}

func TestCoordinatorExpiresUnsentWorkAndKeepsUnknownOrder(t *testing.T) {
	ctx := t.Context()
	db := testkit.OpenMigratedPool(t)
	require.NoError(t, postgres.ApplySchema(ctx, db))
	deployment := protocol.DigestBytes([]byte(t.Name()))
	workflow := postgres.NewWorkflowStore(db, deployment)
	var pending, committed, quoteDenied atomic.Bool
	pending.Store(true)
	buyerAgent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/order-progress/run-execute" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(orderProgress{Unknown: pending.Load()})
	}))
	defer buyerAgent.Close()
	supplier := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/task-outcome" {
			http.NotFound(w, r)
			return
		}
		outcome := taskOutcome{Ordered: committed.Load()}
		if quoteDenied.Load() {
			outcome.DenialCode = "PRICE_UNAVAILABLE"
		}
		_ = json.NewEncoder(w).Encode(outcome)
	}))
	defer supplier.Close()
	rt := &runtime{
		workflow: workflow,
		journal:  fabric.Journal{DB: db, DeploymentID: deployment},
		cfg: seed.Config{DomainID: "A", DeploymentID: deployment, Peers: map[string]seed.PeerBinding{
			"B": {URL: buyerAgent.URL},
			"C": {URL: supplier.URL},
		}},
		clients:  map[string]*http.Client{"B": buyerAgent.Client(), "C": supplier.Client()},
		fixtures: &seed.Fixtures{},
	}
	const owner = "owner"
	for _, scenario := range []struct{ id, stage, status string }{
		{"register", "REGISTER_TASK", "PENDING"},
		{"execute", "DELIVER_G1", "PENDING"},
	} {
		draft, err := workflow.SaveDraft(ctx, owner, domain.Draft{
			DraftID: "draft-" + scenario.id, ExpiresAt: time.Now().Add(-time.Minute).Unix(),
		})
		require.NoError(t, err)
		_, err = workflow.Confirm(ctx, owner, draft.DraftID, draft.Version, func(draft domain.Draft) (domain.Run, error) {
			return domain.Run{
				RunID: "run-" + scenario.id, TaskID: "task-" + scenario.id, DraftID: draft.DraftID,
				Task: draft, Stage: scenario.stage, Status: scenario.status,
			}, nil
		})
		require.NoError(t, err)
	}

	require.NoError(t, rt.advanceRun(ctx, "REGISTER_TASK"))
	expired, err := workflow.Run(ctx, owner, "run-register")
	require.NoError(t, err)
	require.Equal(t, "EXPIRED", expired.Status)
	_, found, err := workflow.ClaimRun(ctx, "REGISTER_TASK", time.Minute)
	require.NoError(t, err)
	require.False(t, found)

	// Simulate an older coordinator that queued A1 and crashed before saving EXECUTE.
	legacy, err := workflow.Run(ctx, owner, "run-execute")
	require.NoError(t, err)
	require.NoError(t, workflow.Enqueue(ctx, domain.Dispatch{
		Run: legacy, Actor: seed.SubjectA1, GrantID: legacy.GrantID("G1"), Phase: "DELEGATE",
	}))
	quoteDenied.Store(true)
	require.NoError(t, rt.advanceRun(ctx, "DELIVER_G1"))
	require.NoError(t, rt.advanceRun(ctx, "EXECUTE"))
	unknown, err := workflow.Run(ctx, owner, "run-execute")
	require.NoError(t, err)
	require.Equal(t, "OUTCOME_UNKNOWN", unknown.Status)

	committed.Store(true)
	require.NoError(t, rt.advanceRun(ctx, "EXECUTE"))
	ordered, err := workflow.Run(ctx, owner, "run-execute")
	require.NoError(t, err)
	require.Equal(t, "DECIDED", ordered.Status)
	_, found, err = workflow.ClaimRun(ctx, "EXECUTE", time.Minute)
	require.NoError(t, err)
	require.False(t, found)

	committed.Store(false)
	pending.Store(false)
	_, err = db.Exec(ctx, `UPDATE runs SET details=$1 WHERE deployment_id=$2 AND run_id=$3`, unknown, deployment, unknown.RunID)
	require.NoError(t, err)
	require.NoError(t, rt.advanceRun(ctx, "EXECUTE"))
	stopped, err := workflow.Run(ctx, owner, "run-execute")
	require.NoError(t, err)
	require.Equal(t, "GATEWAY_DENIED", stopped.Status)
	require.Equal(t, "PRICE_UNAVAILABLE", stopped.Steps[len(stopped.Steps)-1].Code)

	quoteDenied.Store(false)
	_, err = db.Exec(ctx, `UPDATE runs SET details=$1 WHERE deployment_id=$2 AND run_id=$3`, unknown, deployment, unknown.RunID)
	require.NoError(t, err)
	require.NoError(t, rt.advanceRun(ctx, "EXECUTE"))
	expiredExecution, err := workflow.Run(ctx, owner, "run-execute")
	require.NoError(t, err)
	require.Equal(t, "EXPIRED", expiredExecution.Status)
}

func TestCoordinatorRetainsJournaledTaskFailureAfterExpiry(t *testing.T) {
	ctx := t.Context()
	db := testkit.OpenMigratedPool(t)
	require.NoError(t, postgres.ApplySchema(ctx, db))
	deployment := protocol.DigestBytes([]byte(t.Name()))
	workflow := postgres.NewWorkflowStore(db, deployment)
	rt := runtime{workflow: workflow, journal: fabric.Journal{DB: db, DeploymentID: deployment}}
	const owner = "owner"
	draft, err := workflow.SaveDraft(ctx, owner, domain.Draft{DraftID: "draft", ExpiresAt: time.Now().Add(-time.Minute).Unix()})
	require.NoError(t, err)
	run, err := workflow.Confirm(ctx, owner, draft.DraftID, draft.Version, func(draft domain.Draft) (domain.Run, error) {
		return domain.Run{
			RunID: "run", TaskID: "task", DraftID: draft.DraftID, Task: draft, Stage: "REGISTER_TASK", Status: "PENDING",
		}, nil
	})
	require.NoError(t, err)

	code := registry.ErrCodeStateChanged
	operation := fabric.Operation{
		Key: taskRegistrationKey(run), DeploymentID: deployment, Channel: registry.DefaultChannel, Chaincode: registry.Registry,
		TxID: "original-tx", Stage: "COMMIT", Status: "FAILED", FailureCode: &code,
	}
	_, err = db.Exec(ctx, "INSERT INTO fabric_operation(deployment, operation_key, data) VALUES ($1,$2,$3)",
		deployment, operation.Key, operation)
	require.NoError(t, err)

	require.NoError(t, rt.advanceRun(ctx, run.Stage))
	failed, err := workflow.Run(ctx, owner, run.RunID)
	require.NoError(t, err)
	require.Equal(t, "FAILED", failed.Status)
	require.Len(t, failed.Steps, 1)
	require.Equal(t, run.Stage, failed.Steps[0].Stage)
	require.Equal(t, "FAILED", failed.Steps[0].Status)
	require.Equal(t, code, failed.Steps[0].Code)
	require.Equal(t, operation.TxID, failed.Steps[0].TxID)
	_, found, err := workflow.ClaimRun(ctx, run.Stage, time.Minute)
	require.NoError(t, err)
	require.False(t, found)
}

func TestBuyerRunJoinsOnlyBoundExecutionTraces(t *testing.T) {
	ctx := t.Context()
	db := testkit.OpenTestPool(t)
	require.NoError(t, postgres.ApplySchema(ctx, db))
	deployment := protocol.DigestBytes([]byte(t.Name()))
	workflow := postgres.NewWorkflowStore(db, deployment)
	const runID, taskID = "run-traces", "task-traces"
	worker := &runtime{
		workflow: workflow, traces: postgres.NewToolTraceStore(db, deployment, "B"),
	}
	require.NoError(t, workflow.Enqueue(ctx, domain.Dispatch{
		Run: domain.Run{RunID: runID, TaskID: taskID}, Actor: seed.SubjectB1, GrantID: "grant", Phase: "EXECUTE",
	}))

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/dispatches/"+runID+"/tool-traces" {
			http.NotFound(w, r)
			return
		}
		rows, err := worker.executionToolTraces(r.Context(), runID)
		peerResponse(w, r, rows, err)
	}))
	t.Cleanup(origin.Close)
	buyer := &runtime{
		cfg:     seed.Config{DomainID: "A", Peers: map[string]seed.PeerBinding{"B": {URL: origin.URL}}},
		clients: map[string]*http.Client{"B": origin.Client()},
		traces:  postgres.NewToolTraceStore(db, deployment, "A"),
	}
	for _, call := range []struct {
		store                           *postgres.ToolTraceStore
		domainID, subject, taskID, tool string
	}{
		{buyer.traces, "A", seed.SubjectA1, taskID, string(domain.DelegateGrantTool)},
		{worker.traces, "B", seed.SubjectB1, taskID, string(domain.RequestQuoteTool)},
		{worker.traces, "B", seed.SubjectB1, taskID, string(domain.CreateOrderTool)},
		{worker.traces, "B", seed.SubjectB1, "other-task", string(domain.CreateOrderTool)},
		{worker.traces, "B", "other-actor", taskID, string(domain.CreateOrderTool)},
	} {
		id, err := call.store.StartToolTrace(ctx, auth.MCPIdentity{
			Kind: auth.TokenActor, DeploymentID: deployment, DomainID: call.domainID, SubjectDID: call.subject,
		}, call.tool)
		require.NoError(t, err)
		require.NoError(t, call.store.FinishToolTrace(ctx, id, domain.ToolTraceOutcome{
			TaskID: call.taskID, RunID: runID, Code: "OK",
		}))
	}

	traces, err := buyer.runToolTraces(ctx, runID)
	require.NoError(t, err)
	require.Len(t, traces, 3)
	require.Equal(t, "A", traces[0].DomainID)
	require.Equal(t, "B", traces[1].DomainID)
	require.Equal(t, seed.SubjectB1, traces[2].SubjectDID)

	origin.Close()
	traces, err = buyer.runToolTraces(ctx, runID)
	require.NoError(t, err)
	require.Len(t, traces, 1)
	require.Equal(t, seed.SubjectA1, traces[0].SubjectDID)
}

type recoveringWalletPeer struct {
	wallet.GatewayPort
	request protocol.ReconciliationCaseRequest
}

func (p *recoveringWalletPeer) RegisterReconciliationCase(_ context.Context, request protocol.ReconciliationCaseRequest) (*protocol.ReconciliationCaseResponse, error) {
	p.request = request
	return &protocol.ReconciliationCaseResponse{
		CaseID: request.CaseID, DeploymentID: request.DeploymentID, SendRevision: request.SendRevision,
		RequestHash: request.RequestHash, Status: "REGISTERED", Actor: request.Request.Actor,
		TaskID: request.Request.TaskID, Action: request.Request.Action, IdempotencyKey: request.Request.IdempotencyKey,
		ChallengeIDs: request.ChallengeIDs,
	}, nil
}

func TestExpiredDispatchRecoversUnknownOrderWithoutActorLease(t *testing.T) {
	ctx := t.Context()
	db := testkit.OpenMigratedPool(t)
	require.NoError(t, postgres.ApplySchema(ctx, db))
	deployment := registry.Digest([]byte(t.Name()))
	store := postgres.NewWorkflowStore(db, deployment)
	intents := wallet.NewMemoryIntentStore()
	peer := new(recoveringWalletPeer)
	w, err := wallet.New(wallet.Config{
		DeploymentID: deployment, Audience: "https://supplier.example", Store: intents, Gateway: peer,
		ValidateScope: func(context.Context, wallet.ScopeBinding, bool) error {
			t.Fatal("recovery used an actor lease")
			return nil
		},
	})
	require.NoError(t, err)
	rt := runtime{wallet: w, workflow: store}
	dispatch := domain.Dispatch{
		Run: domain.Run{RunID: "run", TaskID: "task", Task: domain.Draft{
			Mode: registry.ModeResourcePreauth, ExpiresAt: time.Now().Add(-time.Minute).Unix(),
		}},
		Phase: "EXECUTE", Actor: seed.SubjectB1, GrantID: "grant",
	}
	require.NoError(t, store.Enqueue(ctx, dispatch))
	items, err := store.RecoverableOrders(ctx, domain.Dispatch{})
	require.NoError(t, err)
	require.Len(t, items, 1)
	key, err := rt.orderIntentKey(items[0])
	require.NoError(t, err)
	request := protocol.AccessRequest{
		DeploymentID: deployment, Actor: dispatch.Actor, TaskID: dispatch.TaskID, IdempotencyKey: key.IdempotencyKey,
		PrincipalDomain: "A", AuthorizationMode: dispatch.Task.Mode, Audience: "https://supplier.example",
		Resource: domain.OrdersURI, Action: domain.OrderCreate, Payload: json.RawMessage(`{}`),
	}
	hash, err := request.Hash(false)
	require.NoError(t, err)
	_, err = intents.Update(ctx, key, func(i *wallet.Intent) error {
		*i = wallet.Intent{IntentID: "intent", Status: wallet.IntentOutcomeUnknown, Request: request, RequestHash: hash,
			SendRevision: 1, ChallengeIDs: []string{"challenge"}}
		return nil
	})
	require.NoError(t, err)

	progress, err := rt.orderProgress(ctx, dispatch.RunID)
	require.NoError(t, err)
	require.True(t, progress.Unknown)
	registered := peer.request
	require.EqualValues(t, 2, registered.SendRevision)
	require.Equal(t, request, registered.Request)
	require.NotEmpty(t, registered.CaseID)
	progress, err = rt.orderProgress(ctx, dispatch.RunID)
	require.NoError(t, err)
	require.True(t, progress.Unknown)
	require.Equal(t, registered, peer.request)
	_, err = w.ApplyReconciliationReceipt(ctx, protocol.ReconciliationReceipt{
		CaseID: registered.CaseID, CheckNo: 1, SendRevision: registered.SendRevision, DeploymentID: deployment,
		Actor: request.Actor, TaskID: request.TaskID, Action: request.Action, IdempotencyKey: key.IdempotencyKey,
		RequestHash: hash, Outcome: gateway.OutcomeNotCreated,
	})
	require.NoError(t, err)
	progress, err = rt.orderProgress(ctx, dispatch.RunID)
	require.NoError(t, err)
	require.False(t, progress.Unknown)
}

func TestOrderRecoveryLogsFailedQueryAndRetries(t *testing.T) {
	ctx := t.Context()
	db := testkit.OpenMigratedPool(t)
	require.NoError(t, postgres.ApplySchema(ctx, db))
	deployment := registry.Digest([]byte(t.Name()))
	store := postgres.NewWorkflowStore(db, deployment)
	w, err := wallet.New(wallet.Config{
		DeploymentID: deployment, Audience: "https://supplier.example",
		Store: wallet.NewMemoryIntentStore(), Gateway: new(recoveringWalletPeer),
	})
	require.NoError(t, err)
	require.NoError(t, store.Enqueue(ctx, domain.Dispatch{
		Run: domain.Run{RunID: "retry-run", TaskID: "task", Task: domain.Draft{
			Mode: registry.ModeResourcePreauth, ExpiresAt: time.Now().Add(-time.Minute).Unix(),
		}},
		Phase: "EXECUTE", Actor: seed.SubjectB1, GrantID: "grant",
	}))
	_, err = db.Exec(ctx, `ALTER TABLE dispatches RENAME TO unavailable_dispatches`)
	require.NoError(t, err)

	logs := make(recoveryLogSink, 4)
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	workerCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	done := make(chan struct{})
	go func() {
		defer close(done)
		(&runtime{workflow: store, wallet: w}).recoverOrders(workerCtx)
	}()
	defer func() { cancel(); <-done }()

	select {
	case line := <-logs:
		var record map[string]any
		require.NoError(t, json.Unmarshal(line, &record))
		require.Equal(t, "order recovery query failed", record["msg"])
		require.Equal(t, registry.ErrCodeStateUnavailable, record["code"])
		require.NotContains(t, record, "error")
	case <-workerCtx.Done():
		t.Fatal("order recovery query failure was not logged")
	}
	_, err = db.Exec(ctx, `ALTER TABLE unavailable_dispatches RENAME TO dispatches`)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		var finished bool
		err := db.QueryRow(workerCtx, `SELECT order_recovery_done FROM dispatches WHERE run_id = 'retry-run'`).Scan(&finished)
		return err == nil && finished
	}, 3*time.Second, 25*time.Millisecond)
}

type recoveryLogSink chan []byte

func (s recoveryLogSink) Write(line []byte) (int, error) {
	select {
	case s <- append([]byte(nil), line...):
	default:
	}
	return len(line), nil
}

func TestPendingGrantControlSettlesFromOriginalJournalWithoutEnrollment(t *testing.T) {
	ctx := t.Context()
	db := testkit.OpenMigratedPool(t)
	require.NoError(t, postgres.ApplySchema(ctx, db))
	deployment := registry.Digest([]byte(t.Name()))
	store := postgres.NewWorkflowStore(db, deployment)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "network.env"), nil, 0600))
	instance, err := fabric.OpenInstance(dir)
	require.NoError(t, err)
	rt := runtime{cfg: seed.Config{DeploymentID: deployment, DomainID: "A"}, fixtures: &seed.Fixtures{},
		workflow: store, journal: fabric.NewJournal(instance, db, deployment)}
	const owner, runID, key = "owner", "reserved-run", "suspend"
	caller := registry.Management{MSPID: "AMsp", CertificateSHA256: registry.Digest([]byte(owner))}
	draft, err := store.SaveDraft(ctx, owner, domain.Draft{DraftID: "draft", ExpiresAt: time.Now().Add(time.Hour).Unix()})
	require.NoError(t, err)
	_, err = store.Confirm(ctx, owner, draft.DraftID, draft.Version, func(d domain.Draft) (domain.Run, error) {
		return domain.Run{RunID: runID, TaskID: "task", DraftID: d.DraftID, Task: d, Stage: "EXECUTE",
			Status: "WAITING_AGENT", GrantStatus: registry.Active, GrantRevision: 1}, nil
	})
	require.NoError(t, err)
	control := postgres.GrantControl{
		Method: "SuspendGrant", Caller: &caller,
		Mutation: registry.Mutation{Bound: registry.Bound{DeploymentID: deployment}, ID: "grant", ExpectedRevision: 1},
	}
	_, err = store.ReserveGrantControl(ctx, owner, runID, key, control)
	require.NoError(t, err)
	input, err := protocol.MarshalJCS(control.Mutation)
	require.NoError(t, err)
	// Seed the durable journal outcome left by the interrupted HTTP request.
	channel := instance.ChannelID()
	material, err := json.Marshal([]string{deployment, caller.String(), channel, registry.Registry, control.Method, string(input)})
	require.NoError(t, err)
	op := fabric.Operation{
		DeploymentID: deployment, Key: "control/" + runID + "/" + key, Caller: caller,
		InputDigest: registry.Digest(material), Method: control.Method, Channel: channel, Chaincode: registry.Registry,
		TxID: "original-tx", Stage: "COMMIT", Status: "CONFIRMED",
		Commit: &ledger.CommitEvidence{Code: "VALID"},
	}
	_, err = db.Exec(ctx, "INSERT INTO fabric_operation (deployment,operation_key,data) VALUES ($1,$2,$3)", deployment, op.Key, op)
	require.NoError(t, err)
	pending, err := store.PendingGrantControls(ctx, postgres.ReservedGrantControl{})
	require.NoError(t, err)
	require.Len(t, pending, 1)
	_, err = rt.completeGrantControl(ctx, pending[0], caller)
	require.NoError(t, err)
	projected, err := store.Run(ctx, owner, runID)
	require.NoError(t, err)
	require.EqualValues(t, 2, projected.GrantRevision)
	require.Equal(t, registry.Suspended, projected.GrantStatus)
	require.Equal(t, "original-tx", projected.Steps[0].TxID)
	p := auth.Principal{DomainID: "A", Role: auth.RoleBuyer, SubjectID: owner, Management: caller}
	proposal := domain.OperationProposal{Terms: domain.ProposalTerms{Kind: domain.ProposeSuspend,
		Run: &domain.RunProposalTarget{RunID: runID, GrantRevision: 1}}}
	receipt, err := rt.applyProposal(ctx, domain.ProposalScope{Principal: p}, domain.ProposalClaim{Proposal: proposal, Key: key})
	require.NoError(t, err)
	require.Equal(t, "original-tx", receipt.TxID)
	_, err = rt.applyProposal(ctx, domain.ProposalScope{Principal: p}, domain.ProposalClaim{Proposal: proposal, Key: "another-key"})
	require.True(t, registry.HasCode(err, protocol.ErrCodeStateChanged), "%v", err)
	pending, err = store.PendingGrantControls(ctx, postgres.ReservedGrantControl{})
	require.NoError(t, err)
	require.Empty(t, pending)
}
