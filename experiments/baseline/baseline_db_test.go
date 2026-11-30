//go:build db

package baseline

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"grad/experiments/harness"
	"grad/platform/core/dao"
	domgw "grad/platform/core/domain/gateway"
	"grad/platform/core/ledger"
	"grad/platform/core/ledger/central"
	"grad/protocol"
	"grad/protocol/registry"
)

func testPgPool(t *testing.T) *dao.Database {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("TEST_POSTGRES_DSN"))
	if dsn == "" {
		dsn = strings.TrimSpace(os.Getenv("FABRIC_TEST_DSN"))
	}
	if dsn == "" {
		t.Skip("set TEST_POSTGRES_DSN or FABRIC_TEST_DSN to run PostgreSQL baseline tests")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db, err := dao.OpenDatabase(ctx, dsn)
	require.NoError(t, err)
	t.Cleanup(db.Close)
	require.NoError(t, db.Ping(ctx))
	require.NoError(t, dao.Up(ctx, db))
	return db
}

func TestBaselineRegistryReadbackUsesStoredAnchors(t *testing.T) {
	ctx := t.Context()
	db := testPgPool(t)
	r := newBaselineTestRun(t)
	r.deployment.DeploymentID = registry.Digest([]byte(t.TempDir()))
	root := registry.RootRecord{DID: "did:web:t.local", KeyVersion: 1}
	active := registry.Version{Status: registry.Active, Revision: 1}
	domain := registry.Domain{ID: "A", Version: active}
	grant := registry.Grant{ID: "grant-1", Digest: registry.Digest([]byte("signed grant")), Version: active}
	preload := &protocol.SnapshotView{
		DeploymentID: r.deployment.DeploymentID,
		Root:         root,
		Domains:      map[string]registry.Domain{domain.ID: domain},
		Grants:       map[string]registry.Grant{grant.ID: grant},
	}
	centralSrc, err := central.Initialize(ctx, db, preload)
	require.NoError(t, err)
	r.centralState = centralSrc

	blockHash := registry.Digest([]byte(t.Name()))
	domain.Revision = 3
	grantKey := registry.Key("grant", grant.ID)
	fabricSnapshot := ledger.RegistryReadback{
		Number: 50, Hash: blockHash, Root: root,
		Records: map[string]json.RawMessage{
			registry.Key("domain", domain.ID): marshalTestRecord(t, domain),
			grantKey:                          marshalTestRecord(t, grant),
		},
	}
	r.readFabricRegistry = func(_ context.Context, keys []string) (*ledger.RegistryReadback, error) {
		require.ElementsMatch(t, []string{registry.Key("domain", domain.ID), grantKey}, keys)
		if _, exists := fabricSnapshot.Records[grantKey]; !exists {
			return nil, ledger.ErrUnavailable
		}
		return &fabricSnapshot, nil
	}

	require.NoError(t, r.checkRegistryReadback(ctx, preload))
	getReadback := func() *baselineRegistryReadback {
		return r.evidence.Manifest["registry_readback"].(*baselineRegistryReadback)
	}
	matched := getReadback()
	require.NotNil(t, matched.Matched)
	assert.True(t, *matched.Matched)
	assert.Equal(t, int64(1), matched.C0.Revision)
	assert.False(t, matched.C0.StateReadAt.IsZero())
	assert.Equal(t, uint64(1), matched.C0.ObjectRevisions["domain/A"])
	assert.Equal(t, uint64(3), matched.Fabric.ObjectRevisions["domain/A"])
	assert.Equal(t, uint64(50), matched.Fabric.BlockNumber)
	assert.Equal(t, blockHash, matched.Fabric.BlockHash)

	// Change a signed anchor after preload without touching the original input.
	changed := grant
	changed.Digest = registry.Digest([]byte("other signed grant"))
	fabricSnapshot.Records[grantKey] = marshalTestRecord(t, changed)
	require.Error(t, r.checkRegistryReadback(ctx, preload), "accepted a different registered grant digest")
	mismatch := getReadback()
	require.NotNil(t, mismatch.Matched)
	assert.False(t, *mismatch.Matched)
	assert.Equal(t, matched.C0.AnchorDigest, mismatch.C0.AnchorDigest)
	assert.NotEqual(t, matched.Fabric.AnchorDigest, mismatch.Fabric.AnchorDigest)

	delete(fabricSnapshot.Records, grantKey)
	require.Error(t, r.checkRegistryReadback(ctx, preload), "accepted a missing Fabric grant")
	partial := getReadback()
	assert.NotNil(t, partial.C0)
	assert.Nil(t, partial.Fabric)
	assert.Nil(t, partial.Matched)
}

func TestBaselineChecksHTTPOrderAndPrimaryIndependently(t *testing.T) {
	db := testPgPool(t)

	for _, tc := range []struct {
		name          string
		order         *domgw.OrderPayload
		decisionError bool
		badPrimary    bool
		verdict       string
	}{
		{name: "matching", order: &domgw.OrderPayload{OrderID: "order", QuoteID: "quote", Status: "CREATED", TotalAmountMinor: 80000}, verdict: "PASS"},
		{name: "missing-order", decisionError: true, verdict: "FAIL"},
		{name: "wrong-order-id", order: &domgw.OrderPayload{OrderID: "wrong", QuoteID: "quote", Status: "CREATED", TotalAmountMinor: 80000}, decisionError: true, verdict: "FAIL"},
		{name: "wrong-quote-id", order: &domgw.OrderPayload{OrderID: "order", QuoteID: "wrong", Status: "CREATED", TotalAmountMinor: 80000}, decisionError: true, verdict: "FAIL"},
		{name: "wrong-status", order: &domgw.OrderPayload{OrderID: "order", QuoteID: "quote", Status: "WRONG", TotalAmountMinor: 80000}, verdict: "FAIL"},
		{name: "wrong-amount", order: &domgw.OrderPayload{OrderID: "order", QuoteID: "quote", Status: "CREATED", TotalAmountMinor: 120000}, verdict: "FAIL"},
		{name: "wrong-primary-key-status", order: &domgw.OrderPayload{OrderID: "order", QuoteID: "quote", Status: "CREATED", TotalAmountMinor: 80000}, badPrimary: true, verdict: "FAIL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repository := dao.NewGatewayRepository(db, registry.Digest([]byte(t.TempDir())))
			storeOrderFacts(t, repository, tc.badPrimary)

			r := newBaselineTestRun(t)
			row, check := &r.evidence.Requests[1], &r.evidence.Orders[0]
			row.TaskID = someString("task")
			row.Actor = someString("actor")
			row.IdempotencyKey = someString("key")
			row.QuoteID = someString("quote")
			r.options.RequestTimeout = time.Second

			handler := harness.GatewayObserver(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-Request-Id", "request")
				require.NoError(t, json.NewEncoder(w).Encode(domgw.ExecuteResponse{
					DecisionID: "decision",
					Code:       "ALLOW",
					Order:      tc.order,
				}))
			}))

			r.action(t.Context(), row, nil, func(ctx context.Context) error {
				req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/access/execute", strings.NewReader(`{"challengeId":"challenge"}`))
				handler.ServeHTTP(httptest.NewRecorder(), req)
				return nil
			})
			row.RequestHash = someString("hash")
			httpID, httpQuoteID := row.OrderID, row.QuoteID
			err := r.decision(t.Context(), repository, row)
			if tc.decisionError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, httpID, row.OrderID, "database lookup overwrote HTTP order_id")
			assert.Equal(t, httpQuoteID, row.QuoteID, "database lookup overwrote HTTP quote_id")

			r.checkOrder(t.Context(), repository, r.inputs.Cases[0], row, check, 0, "quote")
			assert.Equal(t, tc.verdict, check.Verdict)
			assert.Equal(t, someString("order"), check.OrderID)
			assert.Equal(t, someString("CREATED"), check.OrderStatus)
		})
	}

	t.Run("execute-failure-without-decision", func(t *testing.T) {
		repository := dao.NewGatewayRepository(db, registry.Digest([]byte(t.TempDir())))
		storeOrderFacts(t, repository, false)
		require.NoError(t, repository.InsertChallenge(t.Context(), domgw.Challenge{
			ChallengeContext: protocol.ChallengeContext{ChallengeID: "failed-challenge", Nonce: "failed-nonce", IssuedAt: 1, ExpiresAt: 2},
			Actor:            "actor", TaskID: "task", RequestHash: "failed-hash",
		}))
		r := newBaselineTestRun(t)
		row, check := &r.evidence.Requests[1], &r.evidence.Orders[0]
		row.TaskID = someString("task")
		row.Actor = someString("actor")
		row.IdempotencyKey = someString("failed-key")
		row.FailureStage = someString("execute")
		row.ChallengeID = someString("failed-challenge")

		r.checkDecision(t.Context(), repository, row, "order-decision")
		r.checkOrder(t.Context(), repository, r.inputs.Cases[0], row, check, 1, "quote")
		assert.Equal(t, "FAIL", check.Verdict)
		assert.Equal(t, someString("order execution returned no decision"), check.FailureReason)
		assert.Equal(t, someInt64(1), check.OrderRowsAfter)
		assert.Equal(t, someInt64(0), check.OrderKeyRows)
		assert.Equal(t, someBool(false), check.ChallengeConsumed)
		assert.False(t, check.DecisionID.Valid)
		assert.Empty(t, r.evidence.Summary.Failures)
	})
}

func storeOrderFacts(t *testing.T, repository *dao.GatewayRepository, pending bool) {
	t.Helper()
	ctx := t.Context()
	price := domgw.DefaultProductPriceMinor
	require.NoError(t, repository.InsertChallenge(ctx, domgw.Challenge{
		ChallengeContext: protocol.ChallengeContext{ChallengeID: "challenge", Nonce: "nonce", IssuedAt: 1, ExpiresAt: 2},
		Actor:            "actor", TaskID: "task", RequestHash: "hash",
	}))
	require.NoError(t, repository.ConsumeChallenge(ctx, "challenge", "decision", 1))
	require.NoError(t, repository.InsertQuote(ctx, protocol.QuotePayload{
		QuoteID: "quote", TaskID: "task", Actor: "actor", Quantity: 1, UnitPriceMinor: price,
		TotalAmountMinor: price,
	}, "quote-decision"))
	require.NoError(t, repository.InsertOrder(ctx, protocol.OrderPayload{
		OrderID: "order", QuoteID: "quote", TaskID: "task", Actor: "actor",
		IdempotencyKey: "key", Quantity: 1, TotalAmountMinor: price, Status: domgw.OrderCreated,
	}, "decision"))
	quoteID, orderID := "quote", "order"
	require.NoError(t, repository.InsertDecision(ctx, domgw.DecisionRecord{
		StateSource: "centralized", DecisionID: "decision", RequestID: "request", ChallengeID: "challenge",
		Actor: "actor", TaskID: "task", Action: protocol.ActionOrderCreate, IdempotencyKey: "key",
		Outcome: domgw.DecisionAllow, Code: domgw.DecisionAllow, QuoteID: &quoteID, OrderID: &orderID, GrantPath: []string{},
	}))
	key := domgw.ActionKey{Actor: "actor", TaskID: "task", Action: protocol.ActionOrderCreate, IdempotencyKey: "key"}
	created, err := repository.BeginBusinessKey(ctx, key, "hash")
	require.NoError(t, err)
	require.True(t, created)
	if !pending {
		require.NoError(t, repository.CompleteBusinessKey(ctx, key, "order", "decision"))
	}
}

func marshalTestRecord(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	require.NoError(t, err)
	return raw
}
