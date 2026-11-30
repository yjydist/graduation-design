//go:build db

package auth_test

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"grad/platform/adapter/password"
	"grad/platform/core/dao"
	"grad/platform/core/domain/auth"
	"grad/platform/internal/testutil"
	preg "grad/protocol/registry"
)

func TestMain(m *testing.M) { os.Exit(testutil.RunWithPostgres(m)) }

type verifyPrincipal func(context.Context, auth.Principal) error

func (v verifyPrincipal) VerifyPrincipal(ctx context.Context, p auth.Principal) error {
	return v(ctx, p)
}

func TestLoginChecksCredentialsAgainAfterUnblockedAuthorityRead(t *testing.T) {
	ctx := t.Context()
	pool := testutil.OpenMigratedPool(t)
	store := dao.NewSessionStore(pool, "test", "A")
	hasher := password.Bcrypt{}
	account := auth.AccountSeed{
		Username: "buyer", Password: "original",
		Principal: auth.Principal{DomainID: "A", SubjectID: "did:web:a.local:u", Role: auth.RoleBuyer,
			Management: preg.Management{MSPID: "AMsp", CertificateSHA256: strings.Repeat("a", 64)}},
	}
	seed, err := auth.NewSessionService(store, "A", nil, hasher)
	require.NoError(t, err)
	require.NoError(t, seed.SeedAccounts(ctx, []auth.AccountSeed{account}))
	changed, err := hasher.Hash("changed")
	require.NoError(t, err)

	verifier := verifyPrincipal(func(ctx context.Context, _ auth.Principal) error {
		// A verifier may wait on its peer independently of accounts being updated.
		var user string
		err := pool.QueryRow(ctx, `SELECT username FROM workbench_accounts WHERE username='buyer' FOR UPDATE NOWAIT`).Scan(&user)
		if err != nil {
			return err
		}
		_, err = pool.Exec(ctx, `UPDATE workbench_accounts SET password_hash=$1 WHERE username='buyer'`, changed)
		return err
	})
	service, err := auth.NewSessionService(store, "A", verifier, hasher)
	require.NoError(t, err)
	token, _, _, err := service.Login(ctx, "buyer", "original", "")
	require.ErrorIs(t, err, auth.ErrLoginFailed)
	require.Empty(t, token)
	var count int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM workbench_sessions`).Scan(&count))
	require.Zero(t, count)
}
