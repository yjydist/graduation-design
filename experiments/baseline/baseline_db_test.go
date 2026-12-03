//go:build db

package baseline

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"grad/framework/ledger"
	"grad/framework/storage/central"
	"grad/framework/testkit"
	"grad/protocol"
	"grad/protocol/registry"
)

func TestMain(m *testing.M) { os.Exit(testkit.RunWithPostgres(m)) }

func TestBaselineRegistryReadbackUsesStoredAnchors(t *testing.T) {
	ctx := t.Context()
	db := testkit.OpenMigratedPool(t)
	r := newBaselineTestRun(t)
	r.deployment.DeploymentID = registry.Digest([]byte(t.TempDir()))
	root := registry.RootRecord{DID: "did:web:t.local", KeyVersion: 1}
	mode := registry.StandardAuthModeRules("delegation")[0]
	modeKey := registry.Key(registry.KeyKindMode, mode.ModeID)
	active := registry.Version{Status: registry.Active, Revision: 1}
	domain := registry.Domain{ID: "A", Version: active}
	grant := registry.Grant{ID: "grant-1", Digest: registry.Digest([]byte("signed grant")), Version: active}
	preload := &protocol.SnapshotView{
		DeploymentID:  r.deployment.DeploymentID,
		Root:          root,
		ResourceOwner: "did:web:c.local:service",
		AuthModeRules: map[string]registry.AuthModeRule{mode.ModeID: mode},
		Domains:       map[string]registry.Domain{domain.ID: domain},
		Grants:        map[string]registry.Grant{grant.ID: grant},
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
			modeKey:                           marshalTestRecord(t, mode),
			registry.Key("domain", domain.ID): marshalTestRecord(t, domain),
			grantKey:                          marshalTestRecord(t, grant),
		},
	}
	r.readFabricRegistry = func(_ context.Context, keys []string) (*ledger.RegistryReadback, error) {
		require.ElementsMatch(t, []string{registry.Key("domain", domain.ID), grantKey, modeKey}, keys)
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

func marshalTestRecord(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	require.NoError(t, err)
	return raw
}
