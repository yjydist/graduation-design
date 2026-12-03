//go:build db

package testkit

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"grad/framework/gateway"
	frameworkdb "grad/framework/storage/postgres"
	"grad/procurement/domain"
	"grad/protocol"
	"grad/protocol/registry"
)

// orderRaceClock fixes issuance and lock-time timestamps while sharing the real
// PostgreSQL transaction, challenge rows and business key across both gateways.
type orderRaceClock struct {
	gateway.Store
	issuedAt, decisionAt time.Time
}

func (s orderRaceClock) Clock(ctx context.Context) (time.Time, error) {
	if _, locked := frameworkdb.Transaction(ctx); locked {
		return s.decisionAt, nil
	}
	return s.issuedAt, nil
}

func TestTwoGatewaysCommitOneOrderForDistinctChallenges(t *testing.T) {
	for _, expiry := range []bool{false, true} {
		name := "same_order_both_return_original"
		if expiry {
			name = "older_challenge_expires_in_lock_queue"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			test := newProcurementActionHarness(t)
			quoteReply, err := test.scope.InvokeRetryableAction(ctx, test.quoteInput)
			require.NoError(t, err)
			var quote domain.Quote
			require.NoError(t, json.Unmarshal(quoteReply.Result, &quote))
			order := domain.OrderInput{Terms: quote.Terms, QuoteID: quote.QuoteID, AmountMinor: quote.TotalAmountMinor}
			body, err := json.Marshal(order)
			require.NoError(t, err)
			request := protocol.AccessRequest{
				DeploymentID: test.config.DeploymentID, Audience: test.config.Audience, Actor: quote.Actor, TaskID: quote.TaskID,
				PrincipalDomain: "A", AuthorizationMode: registry.ModeResourcePreauth,
				Resource: domain.OrdersURI, Action: domain.OrderCreate, IdempotencyKey: "two-gateways", Payload: body,
			}
			key := gateway.ActionKey{Actor: request.Actor, TaskID: request.TaskID, Action: request.Action, IdempotencyKey: request.IdempotencyKey}
			now := time.Now().UTC().Truncate(time.Second)
			decisionAt := now
			if expiry {
				decisionAt = now.Add(time.Duration(gateway.ChallengeTTLSeconds-1) * time.Second)
			}
			var services [2]*gateway.AuthGateway
			var proofs [2]protocol.AccessEvidencePackage
			for index := range services {
				cfg := test.config
				cfg.Store = orderRaceClock{test.gatewayStore, now.Add(time.Duration(index-1) * time.Second), decisionAt}
				services[index], err = gateway.New(cfg)
				require.NoError(t, err)
				proofs[index] = signedOrder(t, test, services[index], request)
			}
			require.NotEqual(t, proofs[0].ChallengeID, proofs[1].ChallengeID)

			// Hold the real action-key lock until both transactions have taken
			// their individual challenge locks and are waiting for the same key.
			locked, release := make(chan struct{}), make(chan struct{})
			unlocked := make(chan error, 1)
			go func() {
				unlocked <- test.gatewayStore.Write(ctx, func(txCtx context.Context) error {
					if err := test.gatewayStore.LockActionKey(txCtx, key); err != nil {
						return err
					}
					close(locked)
					select {
					case <-release:
						return nil
					case <-txCtx.Done():
						return txCtx.Err()
					}
				})
			}()
			select {
			case <-locked:
			case err := <-unlocked:
				t.Fatalf("action lock was unavailable: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			type execution struct {
				reply *protocol.ExecuteResponse
				err   error
			}
			var done [2]chan execution
			for index, service := range services {
				done[index] = make(chan execution, 1)
				go func() {
					reply, err := service.Execute(ctx, "", proofs[index])
					done[index] <- execution{reply, err}
				}()
			}
			require.EventuallyWithT(t, func(wait *assert.CollectT) {
				var waiters int
				require.NoError(wait, test.db.QueryRow(ctx, `SELECT count(*) FROM pg_locks
					WHERE locktype='advisory' AND NOT granted
					AND database = (SELECT oid FROM pg_database WHERE datname=current_database())`).Scan(&waiters))
				require.Equal(wait, 2, waiters)
			}, 4*time.Second, 10*time.Millisecond)
			close(release)
			require.NoError(t, <-unlocked)
			older, newer := <-done[0], <-done[1]
			require.NoError(t, newer.err)
			first, err := services[0].ObserveChallenge(ctx, proofs[0].ChallengeID)
			require.NoError(t, err)
			second, err := services[1].ObserveChallenge(ctx, proofs[1].ChallengeID)
			require.NoError(t, err)
			require.NotNil(t, second.ConsumedAt)
			require.Equal(t, &newer.reply.DecisionID, second.DecisionID)
			if expiry {
				require.True(t, registry.HasCode(older.err, protocol.ErrCodeChallengeExpired), "%v", older.err)
				require.Nil(t, older.reply)
				require.Nil(t, first.ConsumedAt)
				require.Nil(t, first.DecisionID)
			} else {
				require.NoError(t, older.err)
				require.NotNil(t, first.ConsumedAt)
				require.Equal(t, &older.reply.DecisionID, first.DecisionID)
				require.NotEqual(t, older.reply.DecisionID, newer.reply.DecisionID)
				require.JSONEq(t, string(older.reply.Result), string(newer.reply.Result))
			}

			order.AmountMinor++
			request.Payload, err = json.Marshal(order)
			require.NoError(t, err)
			changed := signedOrder(t, test, services[1], request)
			_, err = services[1].Execute(ctx, "", changed)
			require.True(t, registry.HasCode(err, protocol.ErrCodeIdempotencyConflict), "%v", err)
			orders, err := test.actions.Orders(ctx, quote.TaskID)
			require.NoError(t, err)
			require.Len(t, orders, 1)
			var committed domain.Order
			require.NoError(t, json.Unmarshal(newer.reply.Result, &committed))
			require.Equal(t, orders[0].Order.OrderID, committed.OrderID)
			records, err := services[1].DecisionRecords(ctx, quote.Actor, quote.TaskID)
			require.NoError(t, err)
			decisionCount := 3 // Quote and both order decisions.
			if expiry {
				decisionCount--
			}
			require.Len(t, records, decisionCount)
		})
	}
}

func signedOrder(t *testing.T, test *procurementActionHarness, service *gateway.AuthGateway, request protocol.AccessRequest) protocol.AccessEvidencePackage {
	t.Helper()
	hash, err := request.Hash(false)
	require.NoError(t, err)
	challenge, err := service.CreateChallenge(t.Context(), protocol.ChallengeRequest{Actor: request.Actor, TaskID: request.TaskID, RequestHash: hash})
	require.NoError(t, err)
	proof := protocol.AccessEvidencePackage{Request: request, TaskSpec: test.evidence.TaskSpec,
		AncestorCredentials: test.evidence.AncestorCredentials, Grants: test.evidence.Grants, TrustPaths: test.evidence.TrustPaths}
	_, _, err = protocol.AssembleAccessEvidencePackage(&proof, test.signer.Presentation, test.signer.KeyID,
		test.signer.PrivateKey, protocol.ChallengeContext(*challenge), time.Now().Unix(), false)
	require.NoError(t, err)
	return proof
}
