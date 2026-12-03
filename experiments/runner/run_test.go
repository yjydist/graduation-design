package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"testing"

	"github.com/stretchr/testify/require"

	agentconfig "grad/agent/config"
	"grad/experiments/harness"
)

func TestRunRetainsSanitizedFailureWithoutObservations(t *testing.T) {
	cause := errors.New("private token from transport failure")
	root, err := harness.RepoRoot()
	require.NoError(t, err)
	commit, dirty, err := harness.GitHeadRevision(root)
	require.NoError(t, err)
	build := &debug.BuildInfo{Settings: []debug.BuildSetting{
		{Key: "vcs", Value: "git"}, {Key: "vcs.revision", Value: commit}, {Key: "vcs.modified", Value: fmt.Sprint(dirty)},
	}}
	dir, err := run(t.Context(), Options{Experiment: "Exp-2", WorkspaceSUT: true, OutRoot: t.TempDir()},
		func(context.Context, Invocation) ([]Case, error) {
			return nil, harness.RunFailure("workbench-login", "workbench connection refused", cause)
		}, build)
	require.ErrorIs(t, err, cause)
	raw, err := os.ReadFile(filepath.Join(dir, "summary.json"))
	require.NoError(t, err)
	require.NotContains(t, string(raw), cause.Error())
	var summary harness.RunConclusion
	require.NoError(t, json.Unmarshal(raw, &summary))
	require.Equal(t, "FAILED", summary.Status)
	require.Equal(t, "workbench-login", summary.Stage)
	require.Equal(t, "workbench connection refused", summary.Diagnostic)
	raw, err = os.ReadFile(filepath.Join(dir, CasesFile))
	require.NoError(t, err)
	require.JSONEq(t, "[]", string(raw))

	path, err := Analyze("Exp-2", dir, t.TempDir(), func(*harness.AnalysisInputs, string) error {
		t.Fatal("suite analysis requires observations")
		return nil
	})
	require.NoError(t, err)
	derived, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NotContains(t, string(derived), cause.Error())
	var offline harness.RunConclusion
	require.NoError(t, json.Unmarshal(derived, &offline))
	require.Equal(t, summary, offline)
}

func TestVerifyBuildRevision(t *testing.T) {
	build := &debug.BuildInfo{Settings: []debug.BuildSetting{
		{Key: "vcs", Value: "git"}, {Key: "vcs.revision", Value: "built"}, {Key: "vcs.modified", Value: "false"},
	}}
	require.NoError(t, verifyBuildRevision(build, "built", false))
	require.ErrorContains(t, verifyBuildRevision(build, "checked-out", false), "rebuild it from this checkout")
	require.ErrorContains(t, verifyBuildRevision(build, "built", true), "modified=false")
	require.ErrorContains(t, verifyBuildRevision(nil, "built", false), "no Git build revision")
}

func TestRunWithPortRequiresNewFabricInstance(t *testing.T) {
	root, err := harness.RepoRoot()
	require.NoError(t, err)
	commit, dirty, err := harness.GitHeadRevision(root)
	require.NoError(t, err)
	build := &debug.BuildInfo{Settings: []debug.BuildSetting{
		{Key: "vcs", Value: "git"}, {Key: "vcs.revision", Value: commit}, {Key: "vcs.modified", Value: fmt.Sprint(dirty)},
	}}
	instance := t.TempDir()
	opts := Options{Experiment: "Exp-3", WorkspaceSUT: true, OutRoot: t.TempDir(), InstanceDir: instance, BasePort: 18050, PlanOnly: true}
	dir, err := run(t.Context(), opts, nil, build)
	require.ErrorContains(t, err, "isolated Fabric instance directory already exists")
	require.Empty(t, dir)
	entries, err := os.ReadDir(opts.OutRoot)
	require.NoError(t, err)
	require.Empty(t, entries)

	opts.InstanceDir = filepath.Join(instance, "new")
	_, err = run(t.Context(), opts, nil, build)
	require.NoError(t, err)
	require.NoDirExists(t, opts.InstanceDir)

	opts.InstanceDir, opts.BasePort = instance, 0
	_, err = run(t.Context(), opts, nil, build)
	require.NoError(t, err)
}

func TestAnalyzeRequiresFinalSummaryEvenWhenAllCasesPass(t *testing.T) {
	dir, outDir := t.TempDir(), t.TempDir()
	require.NoError(t, harness.WriteJSON(filepath.Join(dir, "manifest.json"), Manifest{
		Experiment: "Exp-2", RunID: "incomplete",
	}))
	require.NoError(t, harness.WriteJSON(filepath.Join(dir, CasesFile), []Case{
		{ID: "S01", Status: Pass, Code: "ASSERTIONS_PASS"},
	}))
	analyze := func() error {
		_, err := Analyze("Exp-2", dir, outDir, func(*harness.AnalysisInputs, string) error {
			t.Fatal("analysis ran before verifying final status")
			return nil
		})
		return err
	}
	require.ErrorContains(t, analyze(), "missing summary.json")
	require.NoError(t, harness.WriteJSON(filepath.Join(dir, "summary.json"), harness.RunConclusion{
		RunID: "incomplete", Status: "PLANNED", Stage: "plan",
	}))
	require.ErrorContains(t, analyze(), "no final run status")
	require.NoFileExists(t, filepath.Join(outDir, "summary.json"))
}

func TestAnalyzeRejectsInvalidFinalSummary(t *testing.T) {
	for _, scenario := range []struct {
		name, summary, diagnostic string
	}{
		{"wrong-run", `{"runId":"another","status":"PASS"}`, "summary.json run ID does not match manifest"},
		{"corrupt-json", `{"runId":`, "decode summary.json: unexpected end of JSON input"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			dir, output := t.TempDir(), t.TempDir()
			require.NoError(t, harness.WriteJSON(filepath.Join(dir, "manifest.json"), Manifest{Experiment: "Exp-2", RunID: "original"}))
			require.NoError(t, harness.WriteJSON(filepath.Join(dir, CasesFile), []Case{
				{ID: "S01", Status: Pass, Code: "ASSERTIONS_PASS"},
			}))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "summary.json"), []byte(scenario.summary), 0600))

			_, err := Analyze("Exp-2", dir, output, func(*harness.AnalysisInputs, string) error {
				t.Fatal("invalid summary reached suite analysis")
				return nil
			})
			require.ErrorContains(t, err, scenario.diagnostic)
			require.NoFileExists(t, filepath.Join(output, "summary.json"))
		})
	}
}

func TestRunRecordsResolvedAgentConfig(t *testing.T) {
	root, err := harness.RepoRoot()
	require.NoError(t, err)
	commit, dirty, err := harness.GitHeadRevision(root)
	require.NoError(t, err)
	build := &debug.BuildInfo{Settings: []debug.BuildSetting{
		{Key: "vcs", Value: "git"}, {Key: "vcs.revision", Value: commit}, {Key: "vcs.modified", Value: fmt.Sprint(dirty)},
	}}
	for _, scenario := range []struct {
		name, experiment, option, source string
	}{
		{"default", "Exp-1", "", agentconfig.DefaultPath},
		{"explicit", "Exp-1", ".local/agent-custom.yaml", ".local/agent-custom.yaml"},
		{"no-agent", "Exp-2", "", ""},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			opts := Options{Experiment: scenario.experiment, AgentConfig: scenario.option, WorkspaceSUT: true, OutRoot: t.TempDir()}
			dir, err := run(t.Context(), opts, func(_ context.Context, input Invocation) ([]Case, error) {
				wantPath := ""
				if scenario.source != "" {
					wantPath = filepath.Join(root, scenario.source)
				}
				require.Equal(t, wantPath, input.AgentConfig)
				return []Case{{ID: "sample", Status: Pass, Code: "ASSERTIONS_PASS"}}, nil
			}, build)
			require.NoError(t, err)
			raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
			require.NoError(t, err)
			var manifest Manifest
			require.NoError(t, json.Unmarshal(raw, &manifest))
			require.Equal(t, scenario.source, manifest.ConfigSource)
		})
	}
}

func TestRunRejectsSensitiveExport(t *testing.T) {
	root, err := harness.RepoRoot()
	require.NoError(t, err)
	commit, dirty, err := harness.GitHeadRevision(root)
	require.NoError(t, err)
	build := &debug.BuildInfo{Settings: []debug.BuildSetting{
		{Key: "vcs", Value: "git"}, {Key: "vcs.revision", Value: commit}, {Key: "vcs.modified", Value: fmt.Sprint(dirty)},
	}}
	const secret = "test-runtime-token-value"
	dir, err := run(t.Context(), Options{Experiment: "Exp-1", WorkspaceSUT: true, OutRoot: t.TempDir()},
		func(_ context.Context, input Invocation) ([]Case, error) {
			input.ProtectSecrets(secret)
			return []Case{{ID: "case", Status: Pass}}, harness.WriteJSON(filepath.Join(input.RunDir, "driver-metadata.json"), []string{secret})
		}, build)
	require.ErrorContains(t, err, "sensitive data detected in experiment exports")
	require.NotContains(t, err.Error(), secret)
	raw, err := os.ReadFile(filepath.Join(dir, "summary.json"))
	require.NoError(t, err)
	require.NotContains(t, string(raw), secret)
	var summary harness.RunConclusion
	require.NoError(t, json.Unmarshal(raw, &summary))
	require.Equal(t, "FAILED", summary.Status)
	require.Equal(t, "secret-scan", summary.Stage)
	require.NotNil(t, summary.SecretScan)
	require.False(t, summary.SecretScan.Passed)
	require.Equal(t, 1, summary.SecretScan.Findings)
}
