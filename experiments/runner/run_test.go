package runner

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"grad/experiments/e1"
	"grad/experiments/e6"
	"grad/experiments/harness"
)

func testRepoRoot(t *testing.T) string {
	t.Helper()
	root, err := harness.RepoRoot()
	require.NoError(t, err)
	return root
}

// E1 tests snapshot the real sources while reading model settings only from their own fixture.
func offlineE1Deps(t *testing.T, apiKey string) dependencies {
	t.Helper()
	deps := dependencies{}
	deps.RepoRoot = testRepoRoot(t)
	deps.ModelEnvFile = filepath.Join(t.TempDir(), "llm.env")
	config := "LLM_PROVIDER=openai\nLLM_MODEL=test-model\nLLM_BASE_URL=https://example.test\n"
	require.NoError(t, os.WriteFile(deps.ModelEnvFile, []byte(config), 0o600))
	deps.LookupEnv = func(key string) (string, bool) {
		if key == "LLM_API_KEY" && apiKey != "" {
			return apiKey, true
		}
		return "", false
	}
	return deps
}

func extractTarGz(t *testing.T, archivePath string) map[string][]byte {
	t.Helper()
	f, err := os.Open(archivePath)
	require.NoError(t, err)
	defer f.Close()
	gz, err := gzip.NewReader(f)
	require.NoError(t, err)
	defer gz.Close()
	tr := tar.NewReader(gz)
	files := map[string][]byte{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
		data, err := io.ReadAll(tr)
		require.NoError(t, err)
		files[hdr.Name] = data
	}
	return files
}

func TestRunPlanOnlyAndSourceSnapshotReconstruction(t *testing.T) {
	deps := offlineE1Deps(t, "test-secret-api-key-12345")
	tmp := t.TempDir()
	outRoot := filepath.Join(tmp, "runs")
	instanceDir := filepath.Join(tmp, "fabric-e1-plan")

	res, err := execute(context.Background(), Options{
		Experiment:  "E1",
		Revision:    "HEAD",
		InstanceDir: instanceDir,
		BasePort:    19500,
		OutRoot:     outRoot,
		E1:          E1Options{Seed: 2026},
		PlanOnly:    true,
	}, deps)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(res.RunID, "run-"))
	assert.Equal(t, "PLANNED", res.Summary.Status)

	var manifest map[string]any
	require.NoError(t, harness.ReadJSON(filepath.Join(res.RunDir, "manifest.json"), &manifest))
	assert.Equal(t, "E1", manifest["experiment"])
	assert.Equal(t, res.RunID, manifest["runId"])
	assert.Equal(t, DriverTypeRealLLMMCP, manifest["driverType"])
	assert.NotEmpty(t, manifest["sourceCommit"])
	assert.Equal(t, instanceDir, manifest["instance"])
	assert.Nil(t, manifest["binarySHA256"])

	rawManifest, err := os.ReadFile(filepath.Join(res.RunDir, "manifest.json"))
	require.NoError(t, err)
	assert.NotContains(t, string(rawManifest), "test-secret-api-key-12345")

	extracted := verifyPlanSnapshot(t, deps.RepoRoot, res.RunDir, "mise.toml", "experiments/e1/run.sh")
	assert.NotContains(t, extracted, "experiments/llm.env")
	for _, mustHave := range []string{
		"go.work",
		"experiments/go.mod",
		"experiments/go.sum",
		"experiments/harness/io.go",
		"experiments/runner/run.go",
		"experiments/e1/driver/main.go",
	} {
		assert.Contains(t, extracted, mustHave)
	}
}

func verifyPlanSnapshot(t *testing.T, repo, runDir string, entrypoints ...string) map[string][]byte {
	t.Helper()
	var manifest struct {
		DriverSnapshot SourceSnapshot
		FileSHA256     map[string]string
	}
	require.NoError(t, harness.ReadJSON(filepath.Join(runDir, "manifest.json"), &manifest))
	archive := filepath.Join(runDir, manifest.DriverSnapshot.ArchiveFile)
	hash, err := harness.SHA256File(archive)
	require.NoError(t, err)
	require.Equal(t, manifest.DriverSnapshot.ArchiveSHA256, hash)
	files := extractTarGz(t, archive)
	assert.NotContains(t, files, "experiments/mise.toml")
	for rel, expected := range manifest.FileSHA256 {
		require.Contains(t, files, rel)
		assert.Equal(t, expected, harness.SHA256Bytes(files[rel]), rel)
	}
	for _, rel := range entrypoints {
		hash, err := harness.SHA256File(filepath.Join(repo, rel))
		require.NoError(t, err)
		assert.Equal(t, hash, manifest.FileSHA256[rel], rel)
	}
	return files
}

func TestE1PlanExportsOnlyPublicModelConfiguration(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(root, "experiments"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "go.work"), []byte("go 1.27"), 0o644))
	secret := "private-fixture-value"
	config := "LLM_PROVIDER=openai\nLLM_MODEL=test-model\nLLM_BASE_URL=https://example.test\nEXTRA_TOKEN=" + secret
	require.NoError(t, os.WriteFile(filepath.Join(root, "experiments", "llm.env"), []byte(config), 0o600))
	deps := dependencies{
		RepoRoot:     root,
		GitResolve:   func(context.Context, string, string) (string, error) { return "test-revision", nil },
		GitWorkspace: func(string) (string, bool, error) { return "test-revision", false, nil },
		LookupEnv:    func(string) (string, bool) { return "", false },
	}
	opts := Options{Experiment: "E1", PlanOnly: true, BasePort: 19500, InstanceDir: filepath.Join(root, "instance")}
	result, err := execute(t.Context(), opts, deps)
	require.NoError(t, err)
	files := extractTarGz(t, filepath.Join(result.RunDir, "driver-source.tar.gz"))
	assert.NotContains(t, files, "experiments/llm.env")
	for path, content := range files {
		assert.NotContains(t, string(content), secret, path)
	}
	raw, err := os.ReadFile(filepath.Join(result.RunDir, "manifest.json"))
	require.NoError(t, err)
	assert.NotContains(t, string(raw), secret)
	var manifest struct{ LLM map[string]string }
	require.NoError(t, json.Unmarshal(raw, &manifest))
	assert.Equal(t, "test-model", manifest.LLM["requestedModel"])
	assert.Equal(t, "openai", manifest.LLM["provider"])
	assert.Equal(t, "https://example.test/v1", manifest.LLM["baseURL"])

	deps.LookupEnv = func(key string) (string, bool) {
		return "https://example.test/?token=" + secret, key == "LLM_BASE_URL"
	}
	_, err = execute(t.Context(), opts, deps)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), secret)
}

func TestRunE6PlanOnlyAndValidation(t *testing.T) {
	repo := testRepoRoot(t)
	tmp := t.TempDir()
	deps := dependencies{}
	deps.RepoRoot = repo

	// Missing --mode must fail for E6.
	_, err := execute(context.Background(), Options{
		Experiment:  "E6",
		Revision:    "HEAD",
		InstanceDir: filepath.Join(tmp, "iso-e6-nomode"),
		BasePort:    19600,
		OutRoot:     filepath.Join(tmp, "runs"),
		PlanOnly:    true,
	}, deps)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--mode")

	res, err := execute(context.Background(), Options{
		Experiment:  "E6",
		Revision:    "HEAD",
		E6:          e6.Sampling{Mode: "RP"},
		InstanceDir: filepath.Join(tmp, "iso-e6-plan"),
		BasePort:    19600,
		OutRoot:     filepath.Join(tmp, "runs"),
		PlanOnly:    true,
	}, deps)
	require.NoError(t, err)
	assert.Equal(t, "PLANNED", res.Summary.Status)

	extracted := verifyPlanSnapshot(t, repo, res.RunDir, "mise.toml")
	assert.NotContains(t, extracted, "experiments/e1/run.sh")
	for _, mustHave := range []string{
		"go.work",
		"experiments/go.mod",
		"experiments/go.sum",
		"experiments/harness/io.go",
		"experiments/runner/run.go",
		"experiments/e6/driver/main.go",
	} {
		assert.Contains(t, extracted, mustHave)
	}
}

func TestRunGuardsAntiOverwriteIsolatedInstanceAndRevisionConflict(t *testing.T) {
	deps := offlineE1Deps(t, "")
	tmp := t.TempDir()
	outRoot := filepath.Join(tmp, "runs")

	// 1. Refuse default Fabric instance.
	_, err := execute(context.Background(), Options{
		Experiment:  "E1",
		Revision:    "HEAD",
		InstanceDir: filepath.Join(deps.RepoRoot, ".local", "fabric-d0"),
		BasePort:    19540,
		OutRoot:     outRoot,
		PlanOnly:    true,
	}, deps)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "default Fabric instance")

	// 2. Refuse already-existing isolated instance directory.
	existingInst := filepath.Join(tmp, "already-exists")
	require.NoError(t, os.MkdirAll(existingInst, 0o755))
	_, err = execute(context.Background(), Options{
		Experiment:  "E1",
		Revision:    "HEAD",
		InstanceDir: existingInst,
		BasePort:    19540,
		OutRoot:     outRoot,
		PlanOnly:    true,
	}, deps)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "already exists")

	// 3. Refuse --workspace-sut with explicit non-HEAD revision.
	_, err = execute(context.Background(), Options{
		Experiment:   "E1",
		Revision:     "79125cc40855014c16fcfb0a962bc276202023d8",
		InstanceDir:  filepath.Join(tmp, "iso-ws-conflict"),
		BasePort:     19540,
		OutRoot:      outRoot,
		WorkspaceSUT: true,
	}, deps)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--workspace-sut")

	// 4. Refuse invalid port.
	_, err = execute(context.Background(), Options{
		Experiment:  "E1",
		Revision:    "HEAD",
		InstanceDir: filepath.Join(tmp, "iso-bad-port"),
		BasePort:    80,
		OutRoot:     outRoot,
		PlanOnly:    true,
	}, deps)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "base port")

	// 5. Anti-overwrite protection on duplicate run ID.
	r1, err := execute(context.Background(), Options{
		Experiment:  "E1",
		Revision:    "HEAD",
		InstanceDir: filepath.Join(tmp, "iso-1"),
		BasePort:    19540,
		OutRoot:     outRoot,
		PlanOnly:    true,
	}, deps)
	require.NoError(t, err)

	r2, err := execute(context.Background(), Options{
		Experiment:  "E1",
		Revision:    "HEAD",
		InstanceDir: filepath.Join(tmp, "iso-2"),
		BasePort:    19545,
		OutRoot:     outRoot,
		PlanOnly:    true,
	}, deps)
	require.NoError(t, err)
	assert.NotEqual(t, r1.RunID, r2.RunID)

	beforeHash, err := harness.SHA256File(filepath.Join(r1.RunDir, "manifest.json"))
	require.NoError(t, err)

	_, err = execute(context.Background(), Options{
		Experiment:  "E1",
		Revision:    "HEAD",
		InstanceDir: filepath.Join(tmp, "iso-3"),
		BasePort:    19550,
		OutRoot:     outRoot,
		RunID:       r1.RunID,
		PlanOnly:    true,
	}, deps)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "already exists")

	afterHash, err := harness.SHA256File(filepath.Join(r1.RunDir, "manifest.json"))
	require.NoError(t, err)
	assert.Equal(t, beforeHash, afterHash)
}

func TestRunFourModuleBuildPathsAndWorkspaceSUT(t *testing.T) {
	deps := offlineE1Deps(t, "super-secret-llm-key-987654")
	tmp := t.TempDir()
	outRoot := filepath.Join(tmp, "runs")
	instanceDir := filepath.Join(tmp, "fabric-e1-enrich")

	type buildCall struct {
		dir    string
		target string
	}
	var buildCalls []buildCall

	deps.ArchiveCommit = func(_ context.Context, _, _, destDir string) error {
		driverDir := filepath.Join(destDir, "experiments/e1/driver")
		require.NoError(t, os.MkdirAll(driverDir, 0o755))
		return os.WriteFile(filepath.Join(driverDir, "obsolete.go"), []byte("package obsolete"), 0o644)
	}
	deps.RunCommand = func(_ context.Context, dir string, _ []string, logPath string, name string, args ...string) error {
		if logPath != "" {
			_ = os.WriteFile(logPath, []byte("ok\n"), 0o644)
		}
		if name == "go" && len(args) >= 4 && args[0] == "build" && args[1] == "-o" {
			buildCalls = append(buildCalls, buildCall{dir: dir, target: args[len(args)-1]})
			if args[len(args)-1] == "./e1/driver" {
				stagedDir := filepath.Join(dir, "e1", "driver")
				_, err := os.Stat(filepath.Join(stagedDir, "obsolete.go"))
				assert.True(t, os.IsNotExist(err), "archived driver file must be stripped before build")
				stagedHash, err := harness.SHA256File(filepath.Join(stagedDir, "main.go"))
				require.NoError(t, err)
				var manifest map[string]any
				require.NoError(t, harness.ReadJSON(filepath.Join(outRoot, "run-fixed-e1", "manifest.json"), &manifest))
				assert.Equal(t, manifest["fileSHA256"].(map[string]any)["experiments/e1/driver/main.go"], stagedHash)
			}
			return os.WriteFile(args[2], []byte("binary:"+filepath.Base(args[2])), 0o755)
		}
		return writeSuccessfulE1DriverRecords(driverOutput(args))
	}
	deps.Network = mockNetwork("FABRIC_DB=19510\nINSTANCE_ID=iso-123\nDB_PASSWORD=should-not-export\n", nil)

	res, err := execute(context.Background(), Options{
		Experiment:  "E1",
		Revision:    "HEAD",
		InstanceDir: instanceDir,
		BasePort:    19500,
		OutRoot:     outRoot,
		RunID:       "run-fixed-e1",
	}, deps)
	require.NoError(t, err)
	assert.Equal(t, "PASS", res.Summary.Status)

	require.Len(t, buildCalls, 2)
	assert.Equal(t, "platform", filepath.Base(buildCalls[0].dir))
	assert.Equal(t, "./cmd/ledgerctl", buildCalls[0].target)
	assert.Equal(t, "experiments", filepath.Base(buildCalls[1].dir))
	assert.Equal(t, "./e1/driver", buildCalls[1].target)

	var m map[string]any
	require.NoError(t, harness.ReadJSON(filepath.Join(res.RunDir, "manifest.json"), &m))
	bins := m["binarySHA256"].(map[string]any)
	assert.NotEmpty(t, bins["ledgerctl"])
	assert.NotEmpty(t, bins["driver"])
	netEnv := m["networkEnv"].(map[string]any)
	assert.Equal(t, "19510", netEnv["FABRIC_DB"])
	assert.NotContains(t, netEnv, "DB_PASSWORD")

	// WorkspaceSUT builds directly in repoRoot/{platform,experiments} without calling ArchiveCommit.
	archiveCalled := false
	buildCalls = nil
	deps.ArchiveCommit = func(_ context.Context, _, _, _ string) error {
		archiveCalled = true
		return nil
	}
	deps.RunCommand = func(_ context.Context, dir string, _ []string, logPath string, name string, args ...string) error {
		if logPath != "" {
			_ = os.WriteFile(logPath, []byte("ok\n"), 0o644)
		}
		if name == "go" && len(args) >= 4 && args[0] == "build" {
			buildCalls = append(buildCalls, buildCall{dir: dir, target: args[len(args)-1]})
			return os.WriteFile(args[2], []byte("fake-bin"), 0o755)
		}
		return writeSuccessfulE1DriverRecords(driverOutput(args))
	}
	resWS, err := execute(context.Background(), Options{
		Experiment:   "E1",
		Revision:     "HEAD",
		InstanceDir:  filepath.Join(tmp, "iso-e1-ws"),
		BasePort:     19565,
		OutRoot:      outRoot,
		WorkspaceSUT: true,
	}, deps)
	require.NoError(t, err)
	assert.False(t, archiveCalled)
	require.Len(t, buildCalls, 2)
	assert.Equal(t, filepath.Join(deps.RepoRoot, "platform"), buildCalls[0].dir)
	assert.Equal(t, filepath.Join(deps.RepoRoot, "experiments"), buildCalls[1].dir)

	var mWS map[string]any
	require.NoError(t, harness.ReadJSON(filepath.Join(resWS.RunDir, "manifest.json"), &mWS))
	assert.Equal(t, "workspace", mWS["sutSource"])
}

func TestRunControlledFailureAbortAndSecretScan(t *testing.T) {
	deps := offlineE1Deps(t, "secret-key-build-fail-1234")
	tmp := t.TempDir()

	// Controlled build failure.
	deps.ArchiveCommit = func(_ context.Context, _, _, destDir string) error {
		return os.MkdirAll(filepath.Join(destDir, "infra", "fabric"), 0o755)
	}
	deps.RunCommand = func(_ context.Context, _ string, _ []string, logPath string, _ string, _ ...string) error {
		if logPath != "" {
			_ = os.WriteFile(logPath, []byte("compile error\n"), 0o644)
		}
		return os.ErrInvalid
	}
	resFail, err := execute(context.Background(), Options{
		Experiment:  "E1",
		Revision:    "HEAD",
		InstanceDir: filepath.Join(tmp, "iso-build-fail"),
		BasePort:    19510,
		OutRoot:     filepath.Join(tmp, "runs"),
	}, deps)
	require.Error(t, err)
	require.NotNil(t, resFail)
	assert.Equal(t, "FAIL", resFail.Summary.Status)
	assert.Equal(t, "build", resFail.Summary.Stage)
	assert.Equal(t, 16, resFail.Summary.MissingCount)
	require.NotNil(t, resFail.Summary.SecretScan)
	assert.True(t, resFail.Summary.SecretScan.Passed)

	// Controlled abort during execution preserves partial outputs and runs teardown.
	ctx, cancel := context.WithCancel(context.Background())
	teardownCalled := false
	deps.RunCommand = func(_ context.Context, _ string, _ []string, _ string, name string, args ...string) error {
		if name == "go" && len(args) >= 3 && args[0] == "build" {
			return os.WriteFile(args[2], []byte("fake-bin"), 0o755)
		}
		out := driverOutput(args)
		require.NotEmpty(t, out)
		require.NoError(t, os.WriteFile(filepath.Join(out, "events.jsonl"), []byte(`{"case":"F04"}`+"\n"), 0o644))
		cases := make([]e1.CaseResult, 0, 16)
		for number := 1; number <= 16; number++ {
			entry := e1.CaseResult{Name: fmt.Sprintf("F%02d", number), Category: e1.CasePass}
			if number > 4 {
				entry.Category = e1.CaseNotExecuted
				entry.MissingReason = "context canceled"
			}
			cases = append(cases, entry)
		}
		require.NoError(t, harness.WriteJSON(filepath.Join(out, e1.DriverSummaryFile), e1.DriverSummary{
			RunID: filepath.Base(out), Status: "ABORTED", Cases: cases,
		}))
		cancel()
		return context.Canceled
	}
	deps.Network = mockNetwork("FABRIC_DB=19535\n", func() error {
		teardownCalled = true
		return nil
	})

	resAbort, err := execute(ctx, Options{
		Experiment:  "E1",
		Revision:    "HEAD",
		InstanceDir: filepath.Join(tmp, "iso-abort"),
		BasePort:    19535,
		OutRoot:     filepath.Join(tmp, "runs"),
	}, deps)
	require.Error(t, err)
	assert.True(t, teardownCalled)
	assert.Equal(t, "ABORTED", resAbort.Summary.Status)
	assert.True(t, resAbort.Summary.Aborted)
	assert.Equal(t, 4, resAbort.Summary.ExecutedCount)
	assert.Equal(t, 12, resAbort.Summary.MissingCount)
	assert.FileExists(t, filepath.Join(resAbort.RunDir, "events.jsonl"))

	// Secret scanner detects restricted material and passes clean exports.
	dirtyDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dirtyDir, "F01.json"), []byte("-----BEGIN EC PRIVATE KEY-----\nabc\n"), 0o644))
	scanDirty := scanRunExports(dirtyDir, "", nil)
	assert.False(t, scanDirty.Passed)
	assert.NotEmpty(t, scanDirty.Findings)

	cleanDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cleanDir, "manifest.json"), []byte(`{"runId":"run-clean","status":"PASS"}`), 0o644))
	scanClean := scanRunExports(cleanDir, "", []string{"unrelated-secret-key"})
	assert.True(t, scanClean.Passed)
	assert.Equal(t, 1, scanClean.Files)
}

func driverOutput(args []string) string {
	for index, arg := range args[:max(0, len(args)-1)] {
		if arg == "-out" {
			return args[index+1]
		}
	}
	return ""
}

func writeSuccessfulE1DriverRecords(output string) error {
	var cases []e1.CaseResult
	for number := 1; number <= 16; number++ {
		cases = append(cases, e1.CaseResult{Name: fmt.Sprintf("F%02d", number), Category: e1.CasePass})
	}
	if err := harness.WriteJSON(filepath.Join(output, e1.DriverMetadataFile), e1.DriverMetadata{
		DeploymentID: "dep-abc", PolicyDigest: "policy-123",
	}); err != nil {
		return err
	}
	return harness.WriteJSON(filepath.Join(output, e1.DriverSummaryFile), e1.DriverSummary{
		RunID: filepath.Base(output), Status: "PASS", DeploymentID: "dep-abc", Cases: cases,
	})
}

func mockNetwork(config string, onDown func() error) func(context.Context, string, string, string, int, string) error {
	return func(_ context.Context, _ string, action string, instance string, _ int, logPath string) error {
		switch action {
		case "rebuild":
			return harness.WriteAtomic(filepath.Join(instance, "network.env"), []byte(config), 0o644)
		case "down":
			if onDown != nil {
				if err := onDown(); err != nil {
					return err
				}
			}
			return harness.WriteAtomic(logPath, []byte("down\n"), 0o644)
		default:
			return fmt.Errorf("unexpected Fabric action %q", action)
		}
	}
}

func TestE6TeardownFailureIsRecordedAfterDriverEvidence(t *testing.T) {
	root := t.TempDir()
	teardownErr := fmt.Errorf("network shutdown failed")
	var actions, targets []string
	deps := dependencies{
		RepoRoot: testRepoRoot(t),
		RunCommand: func(_ context.Context, _ string, _ []string, _ string, name string, args ...string) error {
			if name == "go" {
				targets = append(targets, args[len(args)-1])
				return os.WriteFile(args[2], []byte("e6 binary"), 0o755)
			}
			out := driverOutput(args)
			require.NotEmpty(t, out)
			require.Contains(t, args, "BM")
			require.NoError(t, harness.WriteJSON(filepath.Join(out, e6.DriverMetadataFile), e6.DriverMetadata{
				Deployment: e6.DeploymentMetadata{DeploymentID: "e6-deployment"},
			}))
			return harness.WriteJSON(filepath.Join(out, e6.DriverSummaryFile), e6.DriverSummary{
				RunID: filepath.Base(out), Status: "PASS", DeploymentID: "e6-deployment",
				Revocation:        &e6.RevocationSummary{TxID: "committed-revocation"},
				RequestAccounting: e6.SampleAccounting{Warmup: 1, Planned: 12},
			})
		},
		Network: func(_ context.Context, dir, action, instance string, port int, logPath string) error {
			actions = append(actions, action)
			assert.Equal(t, testRepoRoot(t), dir)
			if action == "rebuild" {
				assert.Equal(t, 19700, port)
				return harness.WriteAtomic(filepath.Join(instance, "network.env"), []byte("FABRIC_DB=19709\n"), 0o644)
			}
			require.NoError(t, harness.WriteAtomic(logPath, []byte("teardown error\n"), 0o644))
			return teardownErr
		},
	}
	res, err := execute(t.Context(), Options{
		Experiment: "E6", WorkspaceSUT: true, E6: e6.Sampling{Mode: "BM"},
		BasePort: 19700, InstanceDir: filepath.Join(root, "fabric"), OutRoot: filepath.Join(root, "runs"),
	}, deps)
	require.ErrorIs(t, err, teardownErr)
	require.NotNil(t, res)
	assert.Equal(t, []string{"./e6/driver"}, targets)
	assert.Equal(t, []string{"rebuild", "down"}, actions)
	assert.Equal(t, "FAIL", res.Summary.Status)
	assert.Equal(t, "teardown", res.Summary.Stage)
	assert.Equal(t, 3, res.Summary.ExecutedCount)
	assert.Equal(t, 0, res.Summary.MissingCount)
	require.NotNil(t, res.Summary.E6)
	assert.Equal(t, "committed-revocation", res.Summary.E6.Revocation.TxID)
	var summary Summary
	require.NoError(t, harness.ReadJSON(filepath.Join(res.RunDir, "summary.json"), &summary))
	assert.Equal(t, res.Summary.Status, summary.Status)
	assert.Contains(t, summary.Diagnostic, teardownErr.Error())
	assert.FileExists(t, filepath.Join(res.RunDir, "network-down.log"))
}
