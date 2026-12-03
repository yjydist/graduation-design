//go:build db

package wallet_test

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"grad/framework/storage/postgres"
	"grad/framework/testkit"
	"grad/protocol"
)

func TestMain(m *testing.M) { os.Exit(testkit.RunWithPostgres(m)) }

func TestPersistedIntentFencesRepeatAndMonotonicReceipts(t *testing.T) {
	pool := testkit.OpenMigratedPool(t)
	store, err := postgres.NewWalletIntentStore(pool, strings.Repeat("1", 64))
	require.NoError(t, err)
	checkWalletIntent(t, store)
}

func TestPersistedActionRetriesAfterConfirmedPreDecisionRejection(t *testing.T) {
	for _, code := range []string{protocol.ErrCodeAncestorInactive, protocol.ErrCodeChallengeExpired} {
		t.Run(code, func(t *testing.T) {
			pool := testkit.OpenMigratedPool(t)
			store, err := postgres.NewWalletIntentStore(pool, strings.Repeat("1", 64))
			require.NoError(t, err)
			checkRetryAfterPreDecisionRejection(t, store, code)
		})
	}
}
