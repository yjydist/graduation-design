//go:build db

package testkit

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"grad/framework/gateway"
	"grad/framework/policy"
	"grad/framework/storage/central"
	frameworkdb "grad/framework/storage/postgres"
	frameworkkit "grad/framework/testkit"
	"grad/framework/transport/gatewayhttp"
	"grad/framework/wallet"
	"grad/procurement/api"
	"grad/procurement/domain"
	"grad/procurement/seed"
	appdb "grad/procurement/storage/postgres"
	"grad/protocol"
	"grad/protocol/registry"
)

const procurementTestLimit = 90000

func TestMain(m *testing.M) { os.Exit(frameworkkit.RunWithPostgres(m)) }

// TestProcurementOrderUsesLockedRisk exercises S91 through the signed Q800
// workflow. Each pair uses the same initial NORMAL context and real SQL writes.
func TestProcurementOrderUsesLockedRisk(t *testing.T) {
	for _, scenario := range []struct {
		name, risk string
		afterLock  bool
	}{
		{policy.RiskNormal, policy.RiskNormal, false},
		{policy.RiskElevated, policy.RiskElevated, false},
		{policy.RiskBlocked, policy.RiskBlocked, false},
		{"context_row_lock", policy.RiskBlocked, true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			test := newProcurementActionHarness(t)
			quoteReply, err := test.scope.InvokeRetryableAction(ctx, test.quoteInput)
			require.NoError(t, err)
			var quote domain.Quote
			require.NoError(t, json.Unmarshal(quoteReply.Result, &quote))
			require.EqualValues(t, 80000, quote.TotalAmountMinor)

			paused := test.gate
			paused.afterLock, paused.arrived, paused.resume = scenario.afterLock, make(chan struct{}), make(chan struct{})
			orderPayload, err := json.Marshal(domain.OrderInput{Terms: quote.Terms, QuoteID: quote.QuoteID, AmountMinor: quote.TotalAmountMinor})
			require.NoError(t, err)
			order := wallet.ActionInput{Resource: domain.OrdersURI, Action: domain.OrderCreate, Payload: orderPayload}
			type execution struct {
				reply *protocol.ExecuteResponse
				err   error
			}
			done := make(chan execution, 1)
			go func() {
				reply, err := test.scope.InvokeAction(ctx, order)
				done <- execution{reply, err}
			}()
			select {
			case <-paused.arrived:
			case stopped := <-done:
				t.Fatalf("order stopped before reaching the context lock: %v", stopped.err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			require.Len(t, test.policy.orderRisks, 1)
			require.Equal(t, policy.RiskNormal, <-test.policy.orderRisks)

			require.Equal(t, policy.RiskNormal, test.initial.RiskLevel)
			update := gateway.ContextUpdateRequest{
				ExpectedContextVersion: test.initial.ContextVersion, ObservedAt: test.initial.ObservedAt,
				SourceID: test.initial.SourceID, RiskLevel: scenario.risk, AccessDeadline: test.initial.AccessDeadline,
			}
			wantContext := test.initial
			if scenario.afterLock {
				// PostgreSQL confirms a concurrent update cannot acquire its
				// row lock while the order still owns the shared lock.
				err := frameworkdb.RunInTx(ctx, test.db, func(tx frameworkdb.Tx) error {
					if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout = '150ms'"); err != nil {
						return err
					}
					_, err := test.gatewayStore.AdvanceContext(frameworkdb.TransactionContext(ctx, tx), gateway.TrustedContext{
						TaskID: quote.TaskID, ContextVersion: 2, SourceID: update.SourceID, ObservedAt: update.ObservedAt,
						RiskLevel: update.RiskLevel, AccessDeadline: update.AccessDeadline,
					})
					return err
				})
				var lockErr *pgconn.PgError
				require.ErrorAs(t, err, &lockErr)
				require.Equal(t, "55P03", lockErr.Code)
			} else {
				wantContext, err = test.service.UpdateContext(ctx, quote.TaskID, update)
				require.NoError(t, err)
				require.EqualValues(t, 2, wantContext.ContextVersion)
			}
			close(paused.resume)
			got := <-done
			require.Len(t, test.policy.orderRisks, 1)
			require.Equal(t, wantContext.RiskLevel, <-test.policy.orderRisks)
			if scenario.afterLock {
				updated, err := test.service.UpdateContext(ctx, quote.TaskID, update)
				require.NoError(t, err)
				require.EqualValues(t, 2, updated.ContextVersion)
				require.Equal(t, policy.RiskBlocked, updated.RiskLevel)
			}

			records, err := test.service.DecisionRecords(ctx, quote.Actor, quote.TaskID)
			require.NoError(t, err)
			records = slices.DeleteFunc(records, func(r gateway.DecisionRecord) bool { return r.Action != domain.OrderCreate })
			require.Len(t, records, 1)
			decision := records[0]
			require.Equal(t, *wantContext, decision.Context)
			require.Equal(t, test.policyDigest, decision.PolicyDigest)
			require.Equal(t, test.grantPath, decision.GrantPath)
			orders, err := test.actions.Orders(ctx, quote.TaskID)
			require.NoError(t, err)
			if wantContext.RiskLevel == policy.RiskNormal {
				require.NoError(t, got.err)
				require.Equal(t, decision.DecisionID, got.reply.DecisionID)
				require.Equal(t, gateway.DecisionAllow, decision.Outcome)
				require.Len(t, orders, 1)
				require.Equal(t, decision.DecisionID, orders[0].DecisionID)
				require.Equal(t, decision.ResultID, orders[0].Order.OrderID)
				require.Equal(t, quote.QuoteID, orders[0].Order.QuoteID)
				require.Equal(t, quote.TotalAmountMinor, orders[0].Order.TotalAmountMinor)
			} else {
				var denial *wallet.GatewayFailure
				require.ErrorAs(t, got.err, &denial)
				require.Equal(t, decision.DecisionID, denial.DecisionID)
				require.Equal(t, protocol.ErrCodePolicyDenied, registry.CodeOf(got.err))
				require.Equal(t, gateway.DecisionDeny, decision.Outcome)
				require.Equal(t, protocol.ErrCodePolicyDenied, decision.Code)
				require.Empty(t, decision.ResultID)
				require.Empty(t, orders)
			}
		})
	}
}

func TestQuoteReplayRechecksRiskAndValidity(t *testing.T) {
	ctx := t.Context()
	test := newProcurementActionHarness(t)
	first, err := test.scope.InvokeRetryableAction(ctx, test.quoteInput)
	require.NoError(t, err)
	var quote domain.Quote
	require.NoError(t, json.Unmarshal(first.Result, &quote))
	update := gateway.ContextUpdateRequest{
		ExpectedContextVersion: test.initial.ContextVersion, ObservedAt: test.initial.ObservedAt,
		SourceID: test.initial.SourceID, RiskLevel: policy.RiskBlocked, AccessDeadline: test.initial.AccessDeadline,
	}
	blocked, err := test.service.UpdateContext(ctx, quote.TaskID, update)
	require.NoError(t, err)
	refused, err := test.scope.InvokeRetryableAction(ctx, test.quoteInput)
	require.Nil(t, refused)
	require.Equal(t, protocol.ErrCodePolicyDenied, registry.CodeOf(err))

	update.ExpectedContextVersion, update.RiskLevel = blocked.ContextVersion, policy.RiskNormal
	_, err = test.service.UpdateContext(ctx, quote.TaskID, update)
	require.NoError(t, err)
	replayed, err := test.scope.InvokeRetryableAction(ctx, test.quoteInput)
	require.NoError(t, err)
	require.NotEqual(t, first.DecisionID, replayed.DecisionID)
	require.JSONEq(t, string(first.Result), string(replayed.Result))

	// Simulate reaching the original result's deadline while the task and
	// trusted context remain active.
	tag, err := test.db.Exec(ctx, `UPDATE business_keys SET action_result =
		jsonb_set(action_result, '{validUntil}', to_jsonb($1::bigint))
		WHERE task_id=$2 AND action=$3`, time.Now().Unix(), quote.TaskID, domain.QuoteRead)
	require.NoError(t, err)
	require.EqualValues(t, 1, tag.RowsAffected())
	refused, err = test.scope.InvokeRetryableAction(ctx, test.quoteInput)
	require.Nil(t, refused)
	require.Equal(t, domain.CodeQuoteExpiry, registry.CodeOf(err))
	quotes, err := test.actions.Quotes(ctx, quote.TaskID)
	require.NoError(t, err)
	require.Equal(t, []domain.Quote{quote}, quotes)

	fresh, err := test.scope.InvokeRenewableAction(ctx, test.quoteInput, domain.CodeQuoteExpiry)
	require.NoError(t, err)
	var renewed domain.Quote
	require.NoError(t, json.Unmarshal(fresh.Result, &renewed))
	require.NotEqual(t, quote.QuoteID, renewed.QuoteID)
	retried, err := test.scope.InvokeRenewableAction(ctx, test.quoteInput, domain.CodeQuoteExpiry)
	require.NoError(t, err)
	require.JSONEq(t, string(fresh.Result), string(retried.Result))
	quotes, err = test.actions.Quotes(ctx, quote.TaskID)
	require.NoError(t, err)
	require.Len(t, quotes, 2)
}

func TestFirstOrderReusesOriginalQuoteAfterWalletRestart(t *testing.T) {
	ctx := t.Context()
	test := newProcurementActionHarness(t)
	walletDB := frameworkkit.OpenMigratedPool(t)
	newScope := func() *wallet.ExecutionScope {
		intents, err := frameworkdb.NewWalletIntentStore(walletDB, test.config.DeploymentID)
		require.NoError(t, err)
		return test.newScope(t, intents)
	}
	before := newScope()
	first, err := before.InvokeRenewableAction(ctx, test.quoteInput, domain.CodeQuoteExpiry)
	require.NoError(t, err)
	var quote domain.Quote
	require.NoError(t, json.Unmarshal(first.Result, &quote))
	orders, err := test.actions.Orders(ctx, quote.TaskID)
	require.NoError(t, err)
	require.Empty(t, orders)

	// A fresh wallet with freshly loaded signer and grant materials only shares
	// the durable intent store with the process that obtained the quote.
	after := newScope()
	intent, err := after.InspectIntent(ctx, domain.QuoteRead)
	require.NoError(t, err)
	require.Equal(t, wallet.IntentCompleted, intent.Status)
	require.Equal(t, first.DecisionID, intent.DecisionID)
	replayed, err := after.InvokeRenewableAction(ctx, test.quoteInput, domain.CodeQuoteExpiry)
	require.NoError(t, err)
	require.JSONEq(t, string(first.Result), string(replayed.Result))

	payload, err := json.Marshal(domain.OrderInput{Terms: quote.Terms, QuoteID: quote.QuoteID, AmountMinor: quote.TotalAmountMinor})
	require.NoError(t, err)
	input := wallet.ActionInput{Resource: domain.OrdersURI, Action: domain.OrderCreate, Payload: payload}
	key := before.IdempotencyKey(domain.OrderCreate)
	require.Equal(t, key, after.IdempotencyKey(domain.OrderCreate))
	ordered, err := after.InvokeAction(ctx, input)
	require.NoError(t, err)
	retry, err := newScope().InvokeAction(ctx, input)
	require.NoError(t, err)
	require.Equal(t, ordered.DecisionID, retry.DecisionID)
	require.JSONEq(t, string(ordered.Result), string(retry.Result))
	orders, err = test.actions.Orders(ctx, quote.TaskID)
	require.NoError(t, err)
	require.Len(t, orders, 1)
	require.Equal(t, key, orders[0].Order.IdempotencyKey)
	require.Equal(t, quote.QuoteID, orders[0].Order.QuoteID)
	require.Equal(t, ordered.DecisionID, orders[0].DecisionID)
}

func TestOrderCanUseRenewedQuoteAfterCommittedRiskDenial(t *testing.T) {
	ctx := t.Context()
	test := newProcurementActionHarness(t)
	getQuote := func() domain.Quote {
		reply, err := test.scope.InvokeRenewableAction(ctx, test.quoteInput, domain.CodeQuoteExpiry)
		require.NoError(t, err)
		var quote domain.Quote
		require.NoError(t, json.Unmarshal(reply.Result, &quote))
		return quote
	}
	order := func(quote domain.Quote) (*protocol.ExecuteResponse, error) {
		raw, err := protocol.MarshalJCS(domain.OrderInput{Terms: quote.Terms, QuoteID: quote.QuoteID, AmountMinor: quote.TotalAmountMinor})
		require.NoError(t, err)
		return test.scope.InvokeAction(ctx, wallet.ActionInput{Resource: domain.OrdersURI, Action: domain.OrderCreate, Payload: raw})
	}

	prior := getQuote()
	update := gateway.ContextUpdateRequest{
		ExpectedContextVersion: test.initial.ContextVersion, ObservedAt: test.initial.ObservedAt,
		SourceID: test.initial.SourceID, RiskLevel: policy.RiskBlocked, AccessDeadline: test.initial.AccessDeadline,
	}
	blocked, err := test.service.UpdateContext(ctx, prior.TaskID, update)
	require.NoError(t, err)
	_, err = order(prior)
	var denial *wallet.GatewayFailure
	require.ErrorAs(t, err, &denial)
	require.Equal(t, protocol.ErrCodePolicyDenied, denial.Code)
	require.NotEmpty(t, denial.DecisionID)
	state, err := test.actions.InteractiveOrderState(ctx, prior.TaskID)
	require.NoError(t, err)
	require.True(t, state.Admitted)
	require.False(t, state.Ordered)

	// Advance the quote's effective expiry without advancing the task.
	expiredAt := time.Now().Unix()
	_, err = test.db.Exec(ctx, `UPDATE business_keys SET action_result = jsonb_set(action_result, '{validUntil}', to_jsonb($1::bigint))
		WHERE task_id=$2 AND action=$3`, expiredAt, prior.TaskID, domain.QuoteRead)
	require.NoError(t, err)
	_, err = test.db.Exec(ctx, `UPDATE quotes SET payload = jsonb_set(payload, '{validUntil}', to_jsonb($1::bigint))
		WHERE task_id=$2 AND quote_id=$3`, expiredAt, prior.TaskID, prior.QuoteID)
	require.NoError(t, err)

	update.ExpectedContextVersion, update.RiskLevel = blocked.ContextVersion, policy.RiskNormal
	_, err = test.service.UpdateContext(ctx, prior.TaskID, update)
	require.NoError(t, err)
	fresh := getQuote()
	require.NotEqual(t, prior.QuoteID, fresh.QuoteID)
	reply, err := order(fresh)
	require.NoError(t, err)
	orders, err := test.actions.Orders(ctx, prior.TaskID)
	require.NoError(t, err)
	require.Len(t, orders, 1)
	require.Equal(t, fresh.QuoteID, orders[0].Order.QuoteID)
	require.Equal(t, reply.DecisionID, orders[0].DecisionID)
	require.NotEqual(t, test.scope.IdempotencyKey(domain.OrderCreate), orders[0].Order.IdempotencyKey)

	replay, err := order(fresh)
	require.NoError(t, err)
	require.Equal(t, reply.DecisionID, replay.DecisionID)
}

func TestFirstQuoteCanRetryAfterRiskRecovers(t *testing.T) {
	ctx := t.Context()
	test := newProcurementActionHarness(t)
	update := gateway.ContextUpdateRequest{
		ExpectedContextVersion: test.initial.ContextVersion, ObservedAt: test.initial.ObservedAt,
		SourceID: test.initial.SourceID, RiskLevel: policy.RiskBlocked, AccessDeadline: test.initial.AccessDeadline,
	}
	blocked, err := test.service.UpdateContext(ctx, test.initial.TaskID, update)
	require.NoError(t, err)
	_, err = test.scope.InvokeRetryableAction(ctx, test.quoteInput)
	var denial *wallet.GatewayFailure
	require.ErrorAs(t, err, &denial)
	require.Equal(t, protocol.ErrCodePolicyDenied, denial.Code)
	quotes, err := test.actions.Quotes(ctx, test.initial.TaskID)
	require.NoError(t, err)
	require.Empty(t, quotes)

	update.ExpectedContextVersion, update.RiskLevel = blocked.ContextVersion, policy.RiskNormal
	_, err = test.service.UpdateContext(ctx, test.initial.TaskID, update)
	require.NoError(t, err)
	reply, err := test.scope.InvokeRetryableAction(ctx, test.quoteInput)
	require.NoError(t, err)
	require.NotEqual(t, denial.DecisionID, reply.DecisionID)
	quotes, err = test.actions.Quotes(ctx, test.initial.TaskID)
	require.NoError(t, err)
	require.Len(t, quotes, 1)
}

func TestInspectWalletProjectsTheNarrowedGrantLimit(t *testing.T) {
	test := newProcurementActionHarness(t)
	inspection, err := domain.InspectWallet(t.Context(), test.scope)
	require.NoError(t, err)
	encoded, err := json.Marshal(inspection)
	require.NoError(t, err)
	var output map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(encoded, &output))
	require.JSONEq(t, strconv.Itoa(procurementTestLimit), string(output["maxAmountMinor"]))
	require.NotContains(t, output, "effectiveConstraints")
}

func TestCommittedPriceDenialSurvivesGatewayHTTP(t *testing.T) {
	ctx := t.Context()
	test := newProcurementActionHarness(t)
	_, err := test.db.Exec(ctx, "DELETE FROM catalog WHERE product_id=$1", domain.ProductP1)
	require.NoError(t, err)

	reply, err := test.scope.InvokeRetryableAction(ctx, test.quoteInput)
	require.Nil(t, reply)
	require.Equal(t, http.StatusServiceUnavailable, test.httpStatus)
	var denial *wallet.GatewayFailure
	require.ErrorAs(t, err, &denial)
	require.Equal(t, domain.CodePrice, denial.Code)
	require.True(t, denial.Rejected)
	require.NotEmpty(t, denial.DecisionID)
	record, err := test.gatewayStore.Decision(ctx, denial.DecisionID)
	require.NoError(t, err)
	require.Equal(t, gateway.DecisionDeny, record.Outcome)
	require.Equal(t, domain.CodePrice, record.Code)
	_, err = test.gatewayStore.DecisionEvidence(ctx, denial.DecisionID)
	require.ErrorIs(t, err, gateway.ErrNotFound)
	intent, err := test.scope.InspectIntent(ctx, domain.QuoteRead)
	require.NoError(t, err)
	require.Equal(t, wallet.IntentFailed, intent.Status)
	require.Equal(t, denial.DecisionID, intent.DecisionID)
}

// contextDecisionGate pauses the final transaction on the selected side of its
// context row read, after the evidence precheck has finished.
type contextDecisionGate struct {
	gateway.Store
	afterLock       bool
	arrived, resume chan struct{}
}

func (g *contextDecisionGate) Context(ctx context.Context, taskID string, lock bool) (gateway.TrustedContext, error) {
	if !lock || g.arrived == nil {
		return g.Store.Context(ctx, taskID, lock)
	}
	var trusted gateway.TrustedContext
	if g.afterLock {
		var err error
		trusted, err = g.Store.Context(ctx, taskID, true)
		if err != nil {
			return gateway.TrustedContext{}, err
		}
	}
	close(g.arrived)
	select {
	case <-ctx.Done():
		return gateway.TrustedContext{}, ctx.Err()
	case <-g.resume:
	}
	if g.afterLock {
		return trusted, nil
	}
	return g.Store.Context(ctx, taskID, true)
}

type procurementActionHarness struct {
	db           *pgxpool.Pool
	actions      *appdb.ActionStore
	gatewayStore *frameworkdb.GatewayStore
	service      *gateway.AuthGateway
	gate         *contextDecisionGate
	policyDigest string
	policy       *recordingOrderPolicy
	config       gateway.Config
	evidence     protocol.DelegationEvidence
	signer       wallet.Signer
	initial      *gateway.TrustedContext
	grantPath    []string
	walletConfig wallet.Config
	binding      wallet.ScopeBinding
	scope        *wallet.ExecutionScope
	quoteInput   wallet.ActionInput
	httpStatus   int
}

func (h *procurementActionHarness) newScope(t *testing.T, intents wallet.IntentStore) *wallet.ExecutionScope {
	t.Helper()
	cfg := h.walletConfig
	cfg.Store = intents
	broker, err := wallet.New(cfg)
	require.NoError(t, err)
	require.NoError(t, broker.RegisterSigner(h.signer))
	require.NoError(t, broker.AddGrant(h.evidence))
	scope, err := broker.Bind(h.binding)
	require.NoError(t, err)
	return scope
}

type lostOrderResponse struct {
	wallet.GatewayPort
	service       *gateway.AuthGateway
	recorder      gateway.CallerIdentity
	orderAttempts int
}

func (p *lostOrderResponse) Execute(ctx context.Context, pkg protocol.AccessEvidencePackage) (*protocol.ExecuteResponse, error) {
	if pkg.Request.Action == domain.OrderCreate {
		p.orderAttempts++
	}
	reply, err := p.GatewayPort.Execute(ctx, pkg)
	if err == nil && pkg.Request.Action == domain.OrderCreate {
		return nil, errors.New("order response lost after commit")
	}
	return reply, err
}

func (p *lostOrderResponse) RegisterReconciliationCase(ctx context.Context, request protocol.ReconciliationCaseRequest) (*protocol.ReconciliationCaseResponse, error) {
	return p.service.RegisterReconciliationCase(ctx, p.recorder, request)
}

func TestOriginalCommittedOrderIsReconciledAfterResponseLoss(t *testing.T) {
	ctx := t.Context()
	test := newProcurementActionHarness(t)
	cfg := test.config
	auditor := gateway.CallerIdentity{DID: "did:web:c.local:audit", Role: "AUDITOR"}
	recorder := gateway.CallerIdentity{DID: "did:web:b.local:recorder", Role: "RECORDER"}
	cfg.Auditors = []gateway.CallerIdentity{auditor}
	cfg.AuthorizeRecovery = func(caller gateway.CallerIdentity, actor string) bool {
		return caller == recorder && actor == test.signer.DID
	}
	service, err := gateway.New(cfg)
	require.NoError(t, err)
	mux := http.NewServeMux()
	gatewayhttp.Mount(mux, service, gatewayhttp.Options{ActionErrorStatus: api.SupplierActionStatus})
	local := &http.Client{Transport: actionTestTransport(func(r *http.Request) (*http.Response, error) {
		reply := httptest.NewRecorder()
		mux.ServeHTTP(reply, r)
		return reply.Result(), nil
	})}
	client, err := gatewayhttp.NewClient(cfg.Audience, local, nil, nil)
	require.NoError(t, err)
	peer := &lostOrderResponse{GatewayPort: client, service: service, recorder: recorder}
	var retired bool
	broker, err := wallet.New(wallet.Config{DeploymentID: cfg.DeploymentID, Audience: cfg.Audience, Store: wallet.NewMemoryIntentStore(),
		Gateway: peer, ValidateActionResult: domain.ValidateActionResult, ExemptConstraints: domain.ExemptActionConstraints,
		ValidateScope: func(context.Context, wallet.ScopeBinding, bool) error {
			if retired {
				return registry.Reject(protocol.ErrCodeTaskScopeMismatch)
			}
			return nil
		}})
	require.NoError(t, err)
	require.NoError(t, broker.RegisterSigner(test.signer))
	require.NoError(t, broker.AddGrant(test.evidence))
	scope, err := broker.Bind(wallet.ScopeBinding{Actor: test.signer.DID, TaskID: test.evidence.TaskID,
		GrantID: test.grantPath[len(test.grantPath)-1], AuthorizationMode: protocol.ModeResourcePreauth, IdempotencyPrefix: "procurement"})
	require.NoError(t, err)
	quoteReply, err := scope.InvokeRetryableAction(ctx, test.quoteInput)
	require.NoError(t, err)
	var quote domain.Quote
	require.NoError(t, json.Unmarshal(quoteReply.Result, &quote))
	payload, err := json.Marshal(domain.OrderInput{Terms: quote.Terms, QuoteID: quote.QuoteID, AmountMinor: quote.TotalAmountMinor})
	require.NoError(t, err)
	_, err = scope.InvokeAction(ctx, wallet.ActionInput{Resource: domain.OrdersURI, Action: domain.OrderCreate, Payload: payload})
	require.True(t, registry.HasCode(err, wallet.IntentOutcomeUnknown), "%v", err)
	retired = true
	key := wallet.IntentKey{Actor: quote.Actor, TaskID: quote.TaskID, Action: domain.OrderCreate, IdempotencyKey: scope.IdempotencyKey(domain.OrderCreate)}
	unknown, err := broker.ReconcileStoredIntent(ctx, key)
	require.NoError(t, err)
	audit, err := service.AuditReconciliation(ctx, auditor, protocol.AuditReconciliationRequest{CaseID: unknown.CaseID})
	require.NoError(t, err)
	require.Equal(t, gateway.OutcomeCreated, audit.Outcome)
	_, err = broker.ApplyReconciliationReceipt(ctx, audit.Receipt)
	require.NoError(t, err)
	reconciled, err := broker.ReconcileStoredIntent(ctx, key)
	require.NoError(t, err)
	orders, err := test.actions.Orders(ctx, quote.TaskID)
	require.NoError(t, err)
	require.Len(t, orders, 1)
	require.Equal(t, orders[0].Order.OrderID, reconciled.ResultID)
	require.Equal(t, orders[0].DecisionID, reconciled.DecisionID)
	require.Equal(t, 1, peer.orderAttempts)
}

type recordingOrderPolicy struct {
	gateway.Policy
	orderRisks chan string
}

func (p *recordingOrderPolicy) Evaluate(ctx context.Context, input policy.Input) (policy.Decision, error) {
	if input.Request.Action == domain.OrderCreate {
		select {
		case p.orderRisks <- input.Context.RiskLevel:
		default:
		}
	}
	return p.Policy.Evaluate(ctx, input)
}

func newProcurementActionHarness(t *testing.T) *procurementActionHarness {
	t.Helper()
	ctx := t.Context()
	rt, snapshot := NewMaterials(t)
	now := time.Now().UTC().Truncate(time.Second)
	draft := domain.Draft{ProductID: domain.ProductP1, Quantity: 1, Mode: protocol.ModeResourcePreauth,
		MaxAmountMinor: 100000, ExpiresAt: now.Add(time.Hour).Unix(), Description: "Q800 fixture"}
	spec := draft.TaskSpec()
	digest, err := spec.Digest()
	require.NoError(t, err)
	task := registry.Task{
		Bound: registry.Bound{DeploymentID: snapshot.DeploymentID}, ID: registry.Digest([]byte("test-task")),
		Mode: draft.Mode, Creator: seed.SubjectU, CreatorCredential: rt.Fixtures.Credentials["U"].ID, CreatorKeyVersion: 1,
		Domain: "A", Resource: rt.Deployment.Bootstrap.ResourceID, Digest: digest,
		Interval: registry.Interval{NBF: now.Add(-time.Minute).Unix(), EXP: draft.ExpiresAt},
		Version:  registry.Version{Status: registry.Active, Revision: 1},
	}
	snapshot.Tasks[task.ID] = task
	evidence, path, signer := rt.Proof(t, snapshot, task, spec, procurementTestLimit)

	db := frameworkkit.OpenMigratedPool(t)
	source, err := central.Initialize(ctx, db, snapshot)
	require.NoError(t, err)
	require.NoError(t, appdb.ApplySchema(ctx, db))
	actions := appdb.NewActionStore(db, snapshot.DeploymentID)
	require.NoError(t, actions.SeedCatalog(ctx))
	ordered, err := actions.BindInteractiveTask(ctx, task.ID)
	require.NoError(t, err)
	require.False(t, ordered)
	store, err := frameworkdb.NewGatewayStore(db, snapshot.DeploymentID)
	require.NoError(t, err)
	files, policyDigest, err := domain.PolicyBundle(policy.Manifest{
		DeploymentID: snapshot.DeploymentID, ServiceDID: seed.SubjectC, PolicyID: "procurement", PolicyVersion: "1",
	}, snapshot.Root, nil)
	require.NoError(t, err)
	engine, err := policy.Load(ctx, files, policyDigest, snapshot.DeploymentID, seed.SubjectC, snapshot.Root)
	require.NoError(t, err)
	gate := &contextDecisionGate{Store: store}
	recordedPolicy := &recordingOrderPolicy{Policy: engine, orderRisks: make(chan string, 8)}
	cfg := gateway.Config{
		DeploymentID: snapshot.DeploymentID, Audience: SupplierAudience, ServiceDID: seed.SubjectC, ServiceRole: "supplier-service",
		State: source, Store: gate, DIDs: rt.DIDs, Policy: recordedPolicy, Actions: domain.Actions(actions),
	}
	service, err := gateway.New(cfg)
	require.NoError(t, err)
	initial, err := service.UpdateContext(ctx, task.ID, gateway.ContextUpdateRequest{
		SourceID: "test-observer", ObservedAt: now.Unix(), RiskLevel: policy.RiskNormal, AccessDeadline: task.EXP,
	})
	require.NoError(t, err)
	test := &procurementActionHarness{db: db, actions: actions, gatewayStore: store, service: service,
		gate: gate, policyDigest: engine.Digest(), policy: recordedPolicy, config: cfg, evidence: evidence, signer: signer,
		initial: initial, grantPath: path}
	mux := http.NewServeMux()
	gatewayhttp.Mount(mux, service, gatewayhttp.Options{ActionErrorStatus: api.SupplierActionStatus})
	local := &http.Client{Transport: actionTestTransport(func(r *http.Request) (*http.Response, error) {
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, r)
		if r.URL.Path == "/access/execute" {
			test.httpStatus = recorder.Code
		}
		return recorder.Result(), nil
	})}

	client, err := gatewayhttp.NewClient(cfg.Audience, local, nil, nil)
	require.NoError(t, err)
	test.walletConfig = wallet.Config{DeploymentID: cfg.DeploymentID, Audience: cfg.Audience, Gateway: client,
		ValidateActionResult: domain.ValidateActionResult, ExemptConstraints: domain.ExemptActionConstraints,
		RetryCommittedDenial: func(req protocol.AccessRequest, code string) bool {
			return req.Action == domain.OrderCreate && domain.RetryOrderDenial(code)
		},
	}
	test.binding = wallet.ScopeBinding{Actor: signer.DID, TaskID: task.ID, GrantID: path[len(path)-1],
		AuthorizationMode: task.Mode, IdempotencyPrefix: "procurement"}
	test.scope = test.newScope(t, wallet.NewMemoryIntentStore())
	quotePayload, err := json.Marshal(draft.Terms())
	require.NoError(t, err)
	test.quoteInput = wallet.ActionInput{Action: domain.QuoteRead, Resource: domain.QuotesURI, Payload: quotePayload}
	return test
}

// TestProcurementOrderLimitScopeExpiryAndRevocation covers RP/BM 800-allow vs
// 1200-AMOUNT_LIMIT_EXCEEDED, cross-task QUOTE_SCOPE_MISMATCH, exact-second
// order QUOTE_EXPIRED, and G1 revocation -> ANCESTOR_INACTIVE with zero side effects.
func TestProcurementOrderLimitScopeExpiryAndRevocation(t *testing.T) {
	for _, mode := range []string{protocol.ModeResourcePreauth, protocol.ModeDomainAuthority} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			rt, snapshot := NewMaterials(t)
			now := time.Now().UTC().Truncate(time.Second)

			makeTask := func(label, product string, limit int64) (registry.Task, domain.Draft, protocol.DelegationEvidence, []string, wallet.Signer) {
				draft := domain.Draft{
					ProductID: product, Quantity: 1, Mode: mode,
					MaxAmountMinor: 150000, ExpiresAt: now.Add(time.Hour).Unix(), Description: label,
				}
				spec := draft.TaskSpec()
				digest, err := spec.Digest()
				require.NoError(t, err)
				task := registry.Task{
					Bound: registry.Bound{DeploymentID: snapshot.DeploymentID}, ID: registry.Digest([]byte(mode + "-" + label)),
					Mode: mode, Creator: seed.SubjectU, CreatorCredential: rt.Fixtures.Credentials["U"].ID, CreatorKeyVersion: 1,
					Domain: "A", Resource: rt.Deployment.Bootstrap.ResourceID, Digest: digest,
					Interval: registry.Interval{NBF: now.Add(-time.Minute).Unix(), EXP: draft.ExpiresAt},
					Version:  registry.Version{Status: registry.Active, Revision: 1},
				}
				snapshot.Tasks[task.ID] = task
				ev, path, signer := rt.Proof(t, snapshot, task, spec, limit)
				return task, draft, ev, path, signer
			}

			taskOK, draftOK, evOK, pathOK, signer := makeTask("p1-800", domain.ProductP1, 100000)
			taskOver, draftOver, evOver, pathOver, _ := makeTask("p2-1200", domain.ProductP2, 100000)
			taskRevoke, draftRevoke, evRevoke, pathRevoke, _ := makeTask("revoke-g1", domain.ProductP1, 100000)

			db := frameworkkit.OpenMigratedPool(t)
			source, err := central.Initialize(ctx, db, snapshot)
			require.NoError(t, err)
			require.NoError(t, appdb.ApplySchema(ctx, db))
			actions := appdb.NewActionStore(db, snapshot.DeploymentID)
			require.NoError(t, actions.SeedCatalog(ctx))
			store, err := frameworkdb.NewGatewayStore(db, snapshot.DeploymentID)
			require.NoError(t, err)
			files, policyDigest, err := domain.PolicyBundle(policy.Manifest{
				DeploymentID: snapshot.DeploymentID, ServiceDID: seed.SubjectC, PolicyID: "procurement", PolicyVersion: "1",
			}, snapshot.Root, nil)
			require.NoError(t, err)
			engine, err := policy.Load(ctx, files, policyDigest, snapshot.DeploymentID, seed.SubjectC, snapshot.Root)
			require.NoError(t, err)
			cfg := gateway.Config{
				DeploymentID: snapshot.DeploymentID, Audience: SupplierAudience, ServiceDID: seed.SubjectC, ServiceRole: "supplier-service",
				State: source, Store: store, DIDs: rt.DIDs, Policy: engine, Actions: domain.Actions(actions),
			}
			service, err := gateway.New(cfg)
			require.NoError(t, err)
			for _, tk := range []registry.Task{taskOK, taskOver, taskRevoke} {
				_, err := actions.BindInteractiveTask(ctx, tk.ID)
				require.NoError(t, err)
				_, err = service.UpdateContext(ctx, tk.ID, gateway.ContextUpdateRequest{
					SourceID: "test-observer", ObservedAt: now.Unix(), RiskLevel: policy.RiskNormal, AccessDeadline: tk.EXP,
				})
				require.NoError(t, err)
			}

			var lastStatus int
			mux := http.NewServeMux()
			gatewayhttp.Mount(mux, service, gatewayhttp.Options{ActionErrorStatus: api.SupplierActionStatus})
			local := &http.Client{Transport: actionTestTransport(func(r *http.Request) (*http.Response, error) {
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, r)
				if r.URL.Path == "/access/execute" {
					lastStatus = rec.Code
				}
				return rec.Result(), nil
			})}
			client, err := gatewayhttp.NewClient(cfg.Audience, local, nil, nil)
			require.NoError(t, err)
			broker, err := wallet.New(wallet.Config{
				DeploymentID: cfg.DeploymentID, Audience: cfg.Audience, Store: wallet.NewMemoryIntentStore(), Gateway: client,
				ValidateActionResult: domain.ValidateActionResult, ExemptConstraints: domain.ExemptActionConstraints,
			})
			require.NoError(t, err)
			require.NoError(t, broker.RegisterSigner(signer))
			for _, ev := range []protocol.DelegationEvidence{evOK, evOver, evRevoke} {
				require.NoError(t, broker.AddGrant(ev))
			}

			bind := func(taskID, grantID, prefix string) *wallet.ExecutionScope {
				scope, err := broker.Bind(wallet.ScopeBinding{
					Actor: signer.DID, TaskID: taskID, GrantID: grantID, AuthorizationMode: mode, IdempotencyPrefix: prefix,
				})
				require.NoError(t, err)
				return scope
			}
			quoteFor := func(scope *wallet.ExecutionScope, d domain.Draft) domain.Quote {
				raw, err := json.Marshal(d.Terms())
				require.NoError(t, err)
				reply, err := scope.InvokeRetryableAction(ctx, wallet.ActionInput{Action: domain.QuoteRead, Resource: domain.QuotesURI, Payload: raw})
				require.NoError(t, err)
				var q domain.Quote
				require.NoError(t, json.Unmarshal(reply.Result, &q))
				return q
			}

			// 1. 800 CNY order succeeds (HTTP 200, 1 order).
			scopeOK := bind(taskOK.ID, pathOK[len(pathOK)-1], "ok")
			q800 := quoteFor(scopeOK, draftOK)
			require.EqualValues(t, 80000, q800.TotalAmountMinor)
			rawOrder800, err := json.Marshal(domain.OrderInput{Terms: q800.Terms, QuoteID: q800.QuoteID, AmountMinor: q800.TotalAmountMinor})
			require.NoError(t, err)
			orderReply, err := scopeOK.InvokeAction(ctx, wallet.ActionInput{Resource: domain.OrdersURI, Action: domain.OrderCreate, Payload: rawOrder800})
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, lastStatus)
			require.NotEmpty(t, orderReply.DecisionID)
			ordersOK, err := actions.Orders(ctx, taskOK.ID)
			require.NoError(t, err)
			require.Len(t, ordersOK, 1)

			// 2. 1200 CNY order triggers 403 AMOUNT_LIMIT_EXCEEDED with zero orders.
			scopeOver := bind(taskOver.ID, pathOver[len(pathOver)-1], "over")
			q1200 := quoteFor(scopeOver, draftOver)
			require.EqualValues(t, 120000, q1200.TotalAmountMinor)
			rawOrder1200, err := json.Marshal(domain.OrderInput{Terms: q1200.Terms, QuoteID: q1200.QuoteID, AmountMinor: q1200.TotalAmountMinor})
			require.NoError(t, err)
			_, err = scopeOver.InvokeAction(ctx, wallet.ActionInput{Resource: domain.OrdersURI, Action: domain.OrderCreate, Payload: rawOrder1200})
			require.Equal(t, domain.CodeAmountLimit, registry.CodeOf(err))
			require.Equal(t, http.StatusForbidden, lastStatus)
			ordersOver, err := actions.Orders(ctx, taskOver.ID)
			require.NoError(t, err)
			require.Empty(t, ordersOver)

			// 3. Cross-task quote triggers 403 QUOTE_SCOPE_MISMATCH with zero orders.
			scopeRev := bind(taskRevoke.ID, pathRevoke[len(pathRevoke)-1], "scope-mismatch")
			rawCross, err := json.Marshal(domain.OrderInput{Terms: q800.Terms, QuoteID: q800.QuoteID, AmountMinor: q800.TotalAmountMinor})
			require.NoError(t, err)
			_, err = scopeRev.InvokeAction(ctx, wallet.ActionInput{Resource: domain.OrdersURI, Action: domain.OrderCreate, Payload: rawCross})
			require.Equal(t, domain.CodeQuoteScope, registry.CodeOf(err))
			require.Equal(t, http.StatusForbidden, lastStatus)

			// 4. Exact-second quote expiration on order.create triggers 409 QUOTE_EXPIRED with zero orders.
			scopeExp := bind(taskRevoke.ID, pathRevoke[len(pathRevoke)-1], "exact-exp")
			qRev := quoteFor(scopeExp, draftRevoke)
			_, err = db.Exec(ctx, `UPDATE quotes SET payload = jsonb_set(payload, '{validUntil}', to_jsonb(floor(extract(epoch from clock_timestamp()))::bigint)) WHERE deployment_id=$1 AND quote_id=$2`,
				snapshot.DeploymentID, qRev.QuoteID)
			require.NoError(t, err)
			rawExp, err := json.Marshal(domain.OrderInput{Terms: qRev.Terms, QuoteID: qRev.QuoteID, AmountMinor: qRev.TotalAmountMinor})
			require.NoError(t, err)
			_, err = scopeExp.InvokeAction(ctx, wallet.ActionInput{Resource: domain.OrdersURI, Action: domain.OrderCreate, Payload: rawExp})
			require.Equal(t, domain.CodeQuoteExpiry, registry.CodeOf(err))
			require.Equal(t, http.StatusConflict, lastStatus)

			// 5. Revoking ancestor grant G1 rejects order.create with 403 ANCESTOR_INACTIVE and zero orders.
			_, err = db.Exec(ctx, `UPDATE quotes SET payload = jsonb_set(payload, '{validUntil}', to_jsonb($3::bigint)) WHERE deployment_id=$1 AND quote_id=$2`,
				snapshot.DeploymentID, qRev.QuoteID, now.Add(time.Hour).Unix())
			require.NoError(t, err)
			require.NoError(t, source.Update(ctx, 1, func(snap *protocol.SnapshotView) error {
				g1 := snap.Grants[pathRevoke[1]]
				g1.Status = registry.Revoked
				g1.Revision++
				snap.Grants[g1.ID] = g1
				return nil
			}))
			scopeAfterRev := bind(taskRevoke.ID, pathRevoke[len(pathRevoke)-1], "after-revoke")
			_, err = scopeAfterRev.InvokeAction(ctx, wallet.ActionInput{Resource: domain.OrdersURI, Action: domain.OrderCreate, Payload: rawExp})
			require.Equal(t, protocol.ErrCodeAncestorInactive, registry.CodeOf(err))
			require.Equal(t, http.StatusForbidden, lastStatus)
			ordersRev, err := actions.Orders(ctx, taskRevoke.ID)
			require.NoError(t, err)
			require.Empty(t, ordersRev)
		})
	}
}

type actionTestTransport func(*http.Request) (*http.Response, error)

func (send actionTestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return send(r)
}
