package main

import (
	"bytes"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"grad/experiments/baseline"
	"grad/experiments/harness"
	"grad/experiments/runner"
)

func execCLI(args ...string) (string, string, error) {
	cmd := newRootCmd()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return stdout.String(), stderr.String(), err
}

func TestCLIHelpAndSubcommands(t *testing.T) {
	cases := []struct {
		name     string
		args     []string
		contains []string
	}{
		{
			name:     "root",
			args:     []string{"--help"},
			contains: []string{"exp", "baseline", "run", "analyze"},
		},
		{
			name:     "baseline",
			args:     []string{"baseline", "--help"},
			contains: []string{"--dir", "--c0-database", "--out", "--seed", "1109", "--request-timeout", "15s", "--timeout", "10m0s"},
		},
		{
			name: "run",
			args: []string{"run", "--help"},
			contains: []string{
				"--experiment", "--revision", "--instance", "--port", "--out-root",
				"--run-id", "--seed", "--agent-config", "--workbench", "--synthetic-model", "--plan-only", "--workspace-sut",
			},
		},
		{
			name:     "analyze",
			args:     []string{"analyze", "--help"},
			contains: []string{"--experiment", "--run-dir", "--out"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, _, err := execCLI(tc.args...)
			require.NoError(t, err)
			for _, token := range tc.contains {
				assert.Contains(t, out, token)
			}
		})
	}

	_, _, err := execCLI("analyze", "--experiment", "Exp-1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "required")

	_, _, err = execCLI("analyze", "--experiment", "Exp-99", "--run-dir", t.TempDir(), "--out", t.TempDir())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported experiment")
}

func TestAnalyzeDispatch(t *testing.T) {
	for _, experiment := range []string{"Exp-1", "Exp-2", "Exp-3", "Exp-4"} {
		t.Run(experiment, func(t *testing.T) {
			raw, derived := t.TempDir(), t.TempDir()
			require.NoError(t, harness.WriteJSON(filepath.Join(raw, "manifest.json"), runner.Manifest{
				RunID: "sample", Experiment: experiment, Seed: baseline.DefaultSeed,
			}))
			require.NoError(t, harness.WriteJSON(filepath.Join(raw, "summary.json"), harness.RunConclusion{
				RunID: "sample", Status: "FAILED", Stage: "case-validation",
			}))
			cases := []runner.Case{{ID: "one", Status: runner.Pass}, {ID: "two", Status: runner.UpstreamBlocked}}
			if experiment == "Exp-4" {
				cases = []runner.Case{{ID: "depth-1", Status: runner.UpstreamBlocked, Code: "DEPTH_UNOBSERVED"}}
			}
			require.NoError(t, harness.WriteJSON(filepath.Join(raw, runner.CasesFile), cases))
			_, _, err := execCLI("analyze", "--experiment", experiment, "--run-dir", raw, "--out", derived)
			if experiment == "Exp-1" {
				require.ErrorContains(t, err, "unexpected or duplicate case")
				return
			}
			if experiment == "Exp-2" {
				require.ErrorContains(t, err, "expected 22 boundary checks")
				return
			}
			if experiment == "Exp-3" {
				require.NoError(t, err)
				require.FileExists(t, filepath.Join(derived, "missing-rounds.csv"))
				require.FileExists(t, filepath.Join(derived, "summary.json"))
				return
			}
			if experiment == "Exp-4" {
				require.NoError(t, err)
				require.FileExists(t, filepath.Join(derived, "missing-samples.csv"))
			}
		})
	}
}
