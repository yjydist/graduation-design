//go:build db

package fabric_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"

	cb "github.com/hyperledger/fabric-protos-go-apiv2/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"grad/framework/ledger"
	"grad/framework/storage/fabric"
	"grad/framework/testkit"
	"grad/protocol/registry"
)

func observationConfigBlock(t *testing.T, number uint64, parent string) *fabric.Block {
	t.Helper()
	encode := func(m proto.Message) []byte {
		raw, err := proto.Marshal(m)
		require.NoError(t, err)
		return raw
	}
	previous, err := hex.DecodeString(parent)
	require.NoError(t, err)
	config := &cb.ConfigEnvelope{Config: &cb.Config{ChannelGroup: &cb.ConfigGroup{}}}
	header := &cb.ChannelHeader{Type: int32(cb.HeaderType_CONFIG), ChannelId: registry.DefaultChannel}
	payload := &cb.Payload{Header: &cb.Header{ChannelHeader: encode(header)}, Data: encode(config)}
	envelope := encode(&cb.Envelope{Payload: encode(payload)})
	digest := sha256.Sum256(envelope)
	metadata := make([][]byte, int(cb.BlockMetadataIndex_TRANSACTIONS_FILTER)+1)
	metadata[cb.BlockMetadataIndex_TRANSACTIONS_FILTER] = []byte{0}
	raw := encode(&cb.Block{
		Header:   &cb.BlockHeader{Number: number, PreviousHash: previous, DataHash: digest[:]},
		Data:     &cb.BlockData{Data: [][]byte{envelope}},
		Metadata: &cb.BlockMetadata{Metadata: metadata},
	})
	block, err := fabric.DecodeBlock(raw)
	require.NoError(t, err)
	return block
}

func TestAppliedObservationsThroughPublicView(t *testing.T) {
	ctx := t.Context()
	pool := testkit.OpenMigratedPool(t)
	genesis := observationConfigBlock(t, 0, "")
	second := observationConfigBlock(t, 1, genesis.Hash)
	deployment := &fabric.Deployment{
		DeploymentFields: registry.DeploymentFields{ChannelID: genesis.ChannelID, GenesisHash: genesis.Hash},
		DeploymentID:     registry.Digest([]byte(t.Name())),
		ConfigDigest:     genesis.ConfigDigest,
		DefinitionBlock:  fabric.Point{Number: 2},
		InitBlock:        fabric.Point{Number: 3},
	}
	view := fabric.View{DB: pool, Deployment: deployment}
	require.NoError(t, view.Apply(ctx, genesis, nil))
	require.NoError(t, view.Apply(ctx, second, nil))

	var points []fabric.Point
	for applied, err := range view.ListAppliedBlocks(ctx, 0) {
		require.NoError(t, err)
		decoded, err := fabric.DecodeBlock(applied.Raw)
		require.NoError(t, err)
		assert.Equal(t, applied.Block.Point, decoded.Point)
		points = append(points, applied.Block.Point)
	}
	assert.Equal(t, []fabric.Point{genesis.Point, second.Point}, points)
	for applied, err := range view.ListAppliedBlocks(ctx, 1) {
		require.NoError(t, err)
		assert.Equal(t, second.Point, applied.Block.Point)
		break
	}
	for range view.ListAppliedBlocks(ctx, 2) {
		t.Fatal("no block has been applied at the requested height")
	}

	// Put several changes at one height and a later deletion in the version index.
	key := registry.Key(registry.KeyKindGrant, "record")
	_, err := pool.Exec(ctx, `INSERT INTO fabric_version (deployment, key, block_no, tx_index, tx_id, value) VALUES
		($1,$2,0,0,'first',$3), ($1,$2,0,1,'amended',$4), ($1,$2,1,0,'deleted',NULL)`,
		deployment.DeploymentID, key, []byte(`{"revision":1}`), []byte(`{"revision":2}`))
	require.NoError(t, err)
	version, err := view.ReadAppliedVersion(ctx, key, 0)
	require.NoError(t, err)
	require.NotNil(t, version)
	assert.Equal(t, genesis.Point, version.Point)
	assert.Equal(t, key, version.Key)
	assert.Equal(t, 1, version.TransactionIndex)
	assert.Equal(t, "amended", version.TransactionID)
	assert.False(t, version.Deleted)
	var grant struct{ Revision int }
	require.NoError(t, json.Unmarshal(version.Value, &grant))
	assert.Equal(t, 2, grant.Revision)

	version, err = view.ReadAppliedVersion(ctx, key, 1)
	require.NoError(t, err)
	require.NotNil(t, version)
	assert.Equal(t, second.Point, version.Point)
	assert.True(t, version.Deleted)
	assert.Nil(t, version.Value)

	other := *deployment
	other.DeploymentID = registry.Digest([]byte("other deployment"))
	otherView := fabric.View{DB: pool, Deployment: &other}
	version, err = otherView.ReadAppliedVersion(ctx, key, 1)
	require.NoError(t, err)
	assert.Nil(t, version)
	for range otherView.ListAppliedBlocks(ctx, 0) {
		t.Fatal("different deployment exposed another deployment's blocks")
	}
	_, err = pool.Exec(ctx, `UPDATE fabric_head SET block_no=2 WHERE deployment=$1`, deployment.DeploymentID)
	require.NoError(t, err)
	missing := false
	for block, err := range view.ListAppliedBlocks(ctx, 2) {
		require.ErrorIs(t, err, ledger.ErrDeploymentMismatch)
		assert.Nil(t, block.Block)
		missing = true
	}
	assert.True(t, missing)
}
