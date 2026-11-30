package bootstrap

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"grad/platform/core/domain/wallet"
	"grad/platform/internal/testutil"
	"grad/platform/internal/testutil/fabricfixture"
	"grad/platform/seed"
	"grad/platform/service/api/interdomain"
	"grad/protocol"
	"grad/protocol/registry"
)

func TestPrepareFixturesSchemaAndVerification(t *testing.T) {
	inst, dep := fabricfixture.NewOfflineInstance(t)

	ids := func(mode string) seed.ProcurementPathIDs {
		return seed.ProcurementPathIDs{
			Task: registry.Digest([]byte(mode + "/task")),
			G0:   registry.Digest([]byte(mode + "/G0")),
			G1:   registry.Digest([]byte(mode + "/G1")),
			G2:   registry.Digest([]byte(mode + "/G2")),
		}
	}
	setup := seed.ProcurementSetup{
		Spec: protocol.TaskSpec{
			SupplierID:  "urn:grad:supplier:C",
			ProductID:   "urn:grad:product:P1",
			MaxQuantity: 2,
			Currency:    "CNY",
			Description: "Unit test procurement setup",
			Resources:   []string{protocol.ResourceOrders, protocol.ResourceQuotes},
			Actions:     []string{protocol.ActionOrderCreate, protocol.ActionQuoteRead},
		},
		RP: ids(registry.RP),
		BM: ids(registry.BM),
	}

	f, err := seed.PrepareFixtures(inst, dep, &setup)
	require.NoError(t, err)
	require.Equal(t, protocol.SchemaVersion, f.SchemaVersion)
	require.Equal(t, dep.DeploymentID, f.DeploymentID)
	require.Equal(t, setup.RP.Task, f.RPTask.ID)
	require.Equal(t, setup.BM.Task, f.BMTask.ID)

	// Verify standardized credential key "C" and zero legacy keys.
	_, hasC := f.Credentials["C"]
	assert.True(t, hasC)
	_, hasLegacyCService := f.Credentials["C-service"]
	assert.False(t, hasLegacyCService)

	// Verify persisted fixtures.json schema: "procurementTaskSpec" present, NO "m2TaskSpec" or "synthetic".
	persisted, err := os.ReadFile(inst.RegistryPath("fixtures.json"))
	require.NoError(t, err)
	assert.Contains(t, string(persisted), `"procurementTaskSpec"`)
	assert.NotContains(t, string(persisted), `"m2TaskSpec"`)
	assert.NotContains(t, string(persisted), `"synthetic"`)

	// Strict reload must succeed and match; differing setup must fail.
	reloaded, err := seed.LoadFixtures(inst)
	require.NoError(t, err)
	assert.Equal(t, f.RPTask.ID, reloaded.RPTask.ID)
	_, err = seed.PrepareFixtures(inst, dep, &setup)
	require.NoError(t, err)

	modified := setup
	modified.Spec.MaxQuantity++
	_, err = seed.PrepareFixtures(inst, dep, &modified)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "differs from persisted fixtures")

	// Verify T private key is isolated under private/ with 0600 mode.
	info, err := os.Stat(inst.PrivatePath("app", "T.key.pem"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0600), info.Mode().Perm())

	// Verify both RP and BM 2-hop grant chains cryptographically.
	snap := seed.BuildFixtureSnapshot(dep, f, time.Now().UTC())
	for n, mode := range []string{registry.RP, registry.BM} {
		prefix := []string{"rp", "bm"}[n]
		grants := []registry.Grant{f.RPG0, f.RPG1, f.RPG2}
		if n == 1 {
			grants = []registry.Grant{f.BMG0, f.BMG1, f.BMG2}
		}
		var parsed []*protocol.ParsedGrant
		for hop, anchored := range grants {
			jwsBytes, err := os.ReadFile(inst.RegistryPath("grants", prefix+"_"+[]string{"g0", "g1", "g2"}[hop]+".jws"))
			require.NoError(t, err)
			issuer := snap.Identities[anchored.Issuer]
			pub, err := protocol.ParseAppPublicKey(issuer.PublicKey)
			require.NoError(t, err)
			p, err := protocol.ParseAndVerifyGrant(string(jwsBytes), pub, issuer.KeyID)
			require.NoError(t, err)
			assert.Equal(t, mode, p.Claims.AuthorizationMode)
			assert.Equal(t, []int64{500000, 500000, 100000}[hop], p.Claims.MaxAmountMinor)
			assert.Equal(t, uint8(2-hop), p.Claims.RemainingDepth)
			assert.Equal(t, anchored.Digest, registry.Digest(jwsBytes))
			parsed = append(parsed, p)
		}
		require.NoError(t, protocol.VerifyGrantChain(parsed))
	}

	// Verify sample AccessEvidencePackage against controlled did:web server.
	didSrv, resolver, err := StartRegistryDIDResolver(inst, dep)
	require.NoError(t, err)
	defer didSrv.Close()

	for _, sampleName := range []string{"evidence-sample.json", "u-quote-sample.json"} {
		sampleRaw, err := os.ReadFile(inst.RegistryPath(sampleName))
		require.NoError(t, err)
		var sample seed.EvidenceSample
		require.NoError(t, protocol.DecodeStrictJSON(sampleRaw, &sample))
		res, err := protocol.VerifyAccessEvidencePackage(context.Background(), &sample.Package, snap, resolver, protocol.ChallengeContext{
			ChallengeID: sample.ChallengeID,
			Nonce:       sample.Nonce,
			Audience:    sample.Audience,
			IssuedAt:    sample.IssuedAt,
			ExpiresAt:   sample.ExpiresAt,
		})
		require.NoError(t, err, "sample %s verification failed", sampleName)
		assert.Equal(t, sample.Bindings.EvidenceHash, res.Bindings.EvidenceHash)
	}
}

func TestScanDirForPrivateKeysAndPublicFileCollection(t *testing.T) {
	inst, dep := fabricfixture.NewOfflineInstance(t)
	_, err := seed.PrepareFixtures(inst, dep, nil)
	require.NoError(t, err)

	scanned, err := testutil.ScanDirForPrivateKeys(inst.RegistryPath("."))
	require.NoError(t, err)
	assert.GreaterOrEqual(t, len(scanned), 25)

	pubFiles, err := testutil.CollectRegistryPublicFiles(inst.RegistryPath("."))
	require.NoError(t, err)
	assert.Contains(t, pubFiles, "fixtures.json")
	assert.Contains(t, pubFiles, "credentials/C.sdjwt")
	assert.Contains(t, pubFiles, "certifications/A.jws")
	assert.Contains(t, pubFiles, "grants/rp_g2.jws")
	assert.Contains(t, pubFiles, "grants/bm_g2.jws")

	// Reject leaked private key PEM content.
	leakDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(leakDir, "leaked.pem"), []byte("-----BEGIN EC PRIVATE KEY-----\nAAAA\n-----END EC PRIVATE KEY-----\n"), 0644))
	_, err = testutil.ScanDirForPrivateKeys(leakDir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "PRIVATE KEY")

	// Reject forbidden filename.
	nameLeakDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(nameLeakDir, "actor.key.pem"), []byte("not-pem"), 0644))
	_, err = testutil.ScanDirForPrivateKeys(nameLeakDir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "forbidden private key filename")
}

func TestBuildWalletOfflineAndMCPStdioHandshake(t *testing.T) {
	inst, dep := fabricfixture.NewOfflineInstance(t)
	f, err := seed.PrepareFixtures(inst, dep, nil)
	require.NoError(t, err)

	// Verify seed.SeedReport helper methods.
	rep := &seed.SeedReport{Fixtures: f, Scope: "unit"}
	assert.Equal(t, f, rep.Fixtures)
	assert.Equal(t, dep.DeploymentID, rep.RegistrationSnapshot(dep).DeploymentID)

	// Build offline wallet (db=nil, handler=nil) and inspect B1 grants.
	w, err := BuildWallet(context.Background(), inst, dep, f, nil, nil, WithGatewayURL("https://c.local"))
	require.NoError(t, err)
	out, err := w.InspectWallet(context.Background(), wallet.InspectWalletInput{Actor: "B1"})
	require.NoError(t, err)
	assert.Equal(t, f.Identities["B1"].ID, out.DID)
	assert.Len(t, out.Grants, 2) // RP G2 and BM G2

	// Verify localMTLSClient forwards requests cleanly to interdomain.NewWalletReceiptHandler.
	client := localMTLSClient(interdomain.NewWalletReceiptHandler(w), defaultAuditSvcDID, "C_AUDIT_SERVICE", "CMsp")
	resp, err := client.Post(receiptEndpointPath, "application/json", bytes.NewReader([]byte(`{}`)))
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode) // Authenticated mTLS caller passes authz, fails schema validation.

	// Verify RunMCP over io.Pipe() completes initialize + tools/list with all 6 tools.
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	facade, err := OpenLedger(inst.Dir())
	require.NoError(t, err)
	srvErrCh := make(chan error, 1)
	go func() {
		defer s2cW.Close()
		srvErrCh <- facade.RunMCP(ctx, true, "https://c.local", c2sR, s2cW)
	}()

	mcpClient := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v1.0.0"}, nil)
	session, err := mcpClient.Connect(ctx, &mcp.IOTransport{Reader: s2cR, Writer: c2sW}, nil)
	require.NoError(t, err)

	toolsResp, err := session.ListTools(ctx, &mcp.ListToolsParams{})
	require.NoError(t, err)
	var names []string
	for _, tool := range toolsResp.Tools {
		names = append(names, tool.Name)
	}
	assert.ElementsMatch(t, []string{
		"inspect_wallet",
		"delegate_grant",
		"replace_grant",
		"request_quote",
		"create_order",
		"reconcile_order",
	}, names)

	// Invoke inspect_wallet via MCP and confirm zero private key or JWS leaks.
	callRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "inspect_wallet",
		Arguments: map[string]any{"actor": "B1"},
	})
	require.NoError(t, err)
	rawRes, err := json.Marshal(callRes)
	require.NoError(t, err)
	assert.Contains(t, string(rawRes), f.Identities["B1"].ID)
	assert.NotContains(t, string(rawRes), "PRIVATE KEY")
	assert.False(t, strings.Contains(string(rawRes), "~"), "MCP tool output must never leak SD-JWT disclosure segments")

	require.NoError(t, session.Close())
	cancel()
	select {
	case <-srvErrCh:
	case <-time.After(3 * time.Second):
		t.Fatal("RunMCP did not exit after closing client session")
	}
}
