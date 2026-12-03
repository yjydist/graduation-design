//go:build fabriclive

package provision

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"grad/framework/ledger"
	"grad/framework/storage/fabric"
	"grad/framework/storage/postgres"
	"grad/protocol/registry"
)

func TestFabricLiveInitializationRecoveryAndRebuild(t *testing.T) {
	if os.Getenv("FABRIC_INSTANCE") == "" {
		t.Skip("requires the Fabric integration environment")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Minute)
	defer cancel()
	parent := t.TempDir()
	port := unusedFabricPortRange(t)
	t.Setenv("FABRIC_PORT", port)
	t.Setenv("FABRIC_CHANNEL", "authchannel")
	inst := startProvisionTestNetwork(t, ctx, filepath.Join(parent, "original"), "up")
	opts := DeployOptions{
		ResourceOwner: "did:web:c.local:resource",
		TaskCreators:  []TaskCreatorEnrollment{{Domain: "A", Subject: "did:web:a.local:owner", Role: "a:User5"}},
	}.withDefaults()
	configPath := filepath.Join(parent, "approval.json")
	require.NoError(t, WriteJSON(configPath, opts))
	root, err := fabric.FindRepoRoot()
	require.NoError(t, err)
	fwctl := filepath.Join(parent, "fwctl")
	build := exec.CommandContext(ctx, "go", "build", "-o", fwctl, "grad/framework/cmd/fwctl")
	build.Dir = root
	output, err := build.CombinedOutput()
	require.NoError(t, err, "%s", output)
	runDeploy := func(args ...string) ([]byte, error) {
		command := []string{"deploy", "--dir", inst.Dir(), "--manifest", configPath}
		return exec.CommandContext(ctx, fwctl, append(command, args...)...).CombinedOutput()
	}
	arch, err := ResolveTargetArch(opts.TargetArch)
	require.NoError(t, err)

	p, err := inst.ReadPeer()
	require.NoError(t, err)
	defer p.Close()
	draft, raw, err := provisionRegistry(ctx, inst, p, opts)
	require.NoError(t, err)
	db, err := inst.Database(ctx)
	require.NoError(t, err)
	defer db.Close()
	require.NoError(t, postgres.Up(ctx, db))
	journal := fabric.NewJournal(inst, db, draft.DeploymentID)

	// Run a temporary CCaaS binary that rejects the approved bootstrap digest.
	// Keep the actual caller and input so the journal can resume the same workflow.
	binary := inst.RegistryPath("registry")
	approved, err := os.ReadFile(binary)
	require.NoError(t, err)
	probeOne, _, err := inst.Role(opts.ProbeOneRole)
	require.NoError(t, err)
	probeTwo, _, err := inst.Role(opts.ProbeTwoRole)
	require.NoError(t, err)
	_, err = buildChaincodeBinary(ctx, binary, arch, draft.ChannelID, registry.Digest([]byte("different bootstrap")),
		draft.Bootstrap.Initializer, probeOne, probeTwo)
	require.NoError(t, err)
	restartProvisionTestChaincode(t, ctx, inst)

	const key = "initialize/approved"
	rejected, err := journal.Write(ctx, key, opts.Initializer, "Initialize", raw)
	require.NoError(t, err)
	require.NoError(t, fabric.ExpectOperation(rejected, registry.ErrCodeInvalidStructure))
	require.True(t, rejected.RejectedBeforeSigning())
	require.NoError(t, p.RequireEmptyBootstrap(ctx))

	require.NoError(t, WriteAtomic(binary, approved, 0755))
	restartProvisionTestChaincode(t, ctx, inst)
	manifest := inst.RegistryPath("deployment.json")
	retryKey := key + "/retry/" + rejected.TxID
	output, err = runDeploy()
	require.Error(t, err)
	require.Contains(t, string(output), "--retry-initialization")
	require.NoFileExists(t, manifest)
	pending, err := journal.Load(ctx, retryKey)
	require.NoError(t, err)
	require.Nil(t, pending)
	require.NoError(t, p.RequireEmptyBootstrap(ctx))

	// Fail the post-commit write deterministically so the caller exits without a manifest.
	initializationPath := inst.RegistryPath("initialization.json")
	require.NoError(t, os.Mkdir(initializationPath, 0700))
	output, err = runDeploy("--retry-initialization")
	require.Error(t, err)
	require.Contains(t, string(output), "initialization.json")
	require.NoFileExists(t, manifest)
	original, err := journal.Load(ctx, retryKey)
	require.NoError(t, err)
	require.NoError(t, fabric.ExpectOperation(original, "VALID"))
	require.NotEqual(t, rejected.TxID, original.TxID)
	require.Equal(t, rejected.InputDigest, original.InputDigest)
	// Read the actual commit before resuming, then verify the recovered manifest pins it.
	confirmed, err := journal.VerifyOriginalCommit(ctx, p, original)
	require.NoError(t, err)
	require.Equal(t, original.Commit, confirmed)
	require.ErrorContains(t, p.RequireEmptyBootstrap(ctx), "already initialized")
	require.NoError(t, os.Remove(initializationPath))

	height, err := p.Height(ctx)
	require.NoError(t, err)
	output, err = runDeploy()
	require.NoError(t, err, "%s", output)
	recovered, err := inst.LoadDeployment()
	require.NoError(t, err)
	currentHeight, err := p.Height(ctx)
	require.NoError(t, err)
	require.Equal(t, height, currentHeight, "manifest recovery must leave the ledger unchanged")
	require.Equal(t, draft.DeploymentID, recovered.DeploymentID)
	require.Equal(t, original.Commit.Point, recovered.InitBlock)
	var attempts map[string]*fabric.Operation
	require.NoError(t, ReadJSON(initializationPath, &attempts))
	require.Len(t, attempts, 2)
	require.Equal(t, rejected.TxID, attempts[key].TxID)
	require.True(t, attempts[key].RejectedBeforeSigning())
	require.Equal(t, original.TxID, attempts["approved"].TxID)
	require.Equal(t, original.Commit, attempts["approved"].Commit)
	require.NoError(t, recovered.ValidatePeer(ctx, p))

	assertLifecycleQuorum(t, ctx, inst, recovered)

	require.NoError(t, inst.ApplyCommittedRegistry(ctx, db, recovered))
	view := fabric.View{DB: db, Deployment: recovered}
	checkpoint, err := view.Head(ctx, db, false)
	require.NoError(t, err)
	require.NotNil(t, checkpoint)
	p.Close()
	db.Close()
	_, err = RunNetwork(ctx, inst, "down")
	require.NoError(t, err)
	_, err = RunNetwork(ctx, inst, "up")
	require.NoError(t, err)
	restarted, err := Deploy(ctx, inst, opts)
	require.NoError(t, err)
	require.Equal(t, recovered, restarted)
	restartedDB, err := inst.Database(ctx)
	require.NoError(t, err)
	defer restartedDB.Close()
	afterRestart := fabric.View{DB: restartedDB, Deployment: restarted}
	preserved, err := afterRestart.Head(ctx, restartedDB, false)
	require.NoError(t, err)
	require.Equal(t, checkpoint, preserved)
	restartedDB.Close()
	_, err = RunNetwork(ctx, inst, "down")
	require.NoError(t, err)

	rebuild := filepath.Join(parent, "rebuilt")
	clean := startProvisionTestNetwork(t, ctx, rebuild, "rebuild", rebuild, port)
	fresh, err := Deploy(ctx, clean, opts)
	require.NoError(t, err)
	require.Equal(t, restarted.ChannelID, fresh.ChannelID)
	require.NotEqual(t, restarted.GenesisHash, fresh.GenesisHash)
	require.NotEqual(t, restarted.InstanceID, fresh.InstanceID)
	require.NotEqual(t, restarted.DeploymentID, fresh.DeploymentID)
	freshPeer, err := clean.ReadPeer()
	require.NoError(t, err)
	defer freshPeer.Close()
	require.ErrorIs(t, restarted.ValidatePeer(ctx, freshPeer), ledger.ErrDeploymentMismatch)
}

func assertLifecycleQuorum(t *testing.T, ctx context.Context, inst *fabric.Instance, dep *fabric.Deployment) {
	t.Helper()
	orderer, err := ordererArgs(inst)
	require.NoError(t, err)
	definition := []string{"-C", dep.ChannelID, "-n", registry.Registry, "-v", "next", "--sequence", "2", "--signature-policy", fabric.SignaturePolicy}
	var endorsers []string
	for _, org := range []string{"a", "b"} {
		approve := []string{"peer", org, "Admin", "lifecycle", "chaincode", "approveformyorg", "--package-id", dep.PackageIDs[org], "--waitForEventTimeout", "15s"}
		approve = append(approve, definition...)
		_, err := RunNetwork(ctx, inst, append(approve, orderer...)...)
		require.NoError(t, err)
		address, err := inst.Port("FABRIC_PEER_" + strings.ToUpper(org))
		require.NoError(t, err)
		endorsers = append(endorsers, "--peerAddresses", address, "--tlsRootCertFiles", inst.PeerTLS(org))
		commit := []string{"peer", "a", "Admin", "lifecycle", "chaincode", "commit", "--waitForEventTimeout", "15s"}
		commit = append(commit, definition...)
		commit = append(commit, endorsers...)
		_, err = RunNetwork(ctx, inst, append(commit, orderer...)...)
		require.ErrorContains(t, err, "ENDORSEMENT_POLICY_FAILURE", "lifecycle commit with peers %v", endorsers)
	}
	peer, err := inst.ReadPeer()
	require.NoError(t, err)
	defer peer.Close()
	require.NoError(t, dep.ValidatePeer(ctx, peer))
}

func restartProvisionTestChaincode(t *testing.T, ctx context.Context, inst *fabric.Instance) {
	t.Helper()
	services := []string{"cc-a", "cc-b", "cc-c"}
	_, err := RunNetwork(ctx, inst, append([]string{"compose", "--profile", "registry", "restart"}, services...)...)
	require.NoError(t, err)
	_, err = RunNetwork(ctx, inst, append([]string{"compose", "--profile", "registry", "up", "-d", "--wait", "--wait-timeout", "25"}, services...)...)
	require.NoError(t, err)
}

func startProvisionTestNetwork(t *testing.T, ctx context.Context, dir string, args ...string) *fabric.Instance {
	t.Helper()
	root, err := fabric.FindRepoRoot()
	require.NoError(t, err)
	cmd := exec.CommandContext(ctx, "sh", append([]string{"infra/fabric/network.sh"}, args...)...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "FABRIC_INSTANCE="+dir)
	t.Cleanup(func() {
		if _, err := os.Stat(filepath.Join(dir, "network.env")); os.IsNotExist(err) {
			return
		}
		inst, err := fabric.OpenInstance(dir)
		require.NoError(t, err)
		cleanup, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		_, err = RunNetwork(cleanup, inst, "compose", "--profile", "*", "down", "-v")
		require.NoError(t, err)
	})
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", output)
	inst, err := fabric.OpenInstance(dir)
	require.NoError(t, err)
	return inst
}

// Probe candidate loopback ports while holding each listener to find a whole
// range for the ten published ports of a temporary Fabric network.
func unusedFabricPortRange(t *testing.T) string {
	t.Helper()
	for range 30 {
		first, err := net.Listen("tcp4", "127.0.0.1:0")
		require.NoError(t, err)
		base := first.Addr().(*net.TCPAddr).Port
		reservations := []net.Listener{first}
		for port := base + 1; port <= min(base+9, 65535); port++ {
			listener, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(port))
			if err != nil {
				break
			}
			reservations = append(reservations, listener)
		}
		for _, listener := range reservations {
			require.NoError(t, listener.Close())
		}
		if len(reservations) == 10 && base <= 65526 {
			return strconv.Itoa(base)
		}
	}
	t.Fatal("could not find an unused Fabric port range")
	return ""
}
