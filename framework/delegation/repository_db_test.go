//go:build db

package delegation_test

import (
	"os"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"grad/framework/delegation"
	"grad/framework/ledger"
	"grad/framework/storage/postgres"
	"grad/framework/testkit"
	"grad/protocol"
	"grad/protocol/registry"
)

func TestMain(m *testing.M) { os.Exit(testkit.RunWithPostgres(m)) }

func TestDeliveryPersistenceIsImmutable(t *testing.T) {
	database := testkit.OpenMigratedPool(t)
	repository := postgres.NewRegistryStore(database)
	ctx := t.Context()
	key := delegation.GrantKey{DeploymentID: protocol.DigestBytes([]byte("deployment")), Recipient: "did:web:example.test", ID: "grant"}
	material := delegation.Material{Canonical: []byte(`{"grant":"signed"}`)}
	material.Digest = protocol.DigestBytes(material.Canonical)
	publication := delegation.Publication{
		GrantKey: key, Material: material, TxID: "tx", PublishedAt: 100,
		Commit: ledger.CommitEvidence{Point: ledger.Point{Number: 3}, Code: "VALID"},
	}
	var writes sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		writes.Go(func() { errs <- repository.PublishGrant(ctx, publication) })
	}
	writes.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	stored, err := repository.PublishedGrant(ctx, key)
	require.NoError(t, err)
	require.Equal(t, material.Digest, stored.Digest)
	require.Equal(t, material.Canonical, stored.Canonical)
	require.NoError(t, repository.ReceiveGrant(ctx, key, material, 101))

	changed := delegation.Material{Canonical: []byte(`{"grant":"different"}`)}
	changed.Digest = protocol.DigestBytes(changed.Canonical)
	err = repository.ReceiveGrant(ctx, key, changed, 102)
	require.True(t, registry.HasCode(err, protocol.ErrCodeDeliveryConflict), "%v", err)
	stored, err = repository.ReceivedGrant(ctx, key)
	require.NoError(t, err)
	require.Equal(t, material.Digest, stored.Digest)
}
