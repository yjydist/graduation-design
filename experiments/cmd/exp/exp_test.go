package main

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
				"--run-id", "--seed", "--mode", "--configuration", "--probe-interval",
				"--probe-lifetime", "--detect-interval", "--revoke-after", "--duration",
				"--instances", "--plan-only", "--workspace-sut",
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

	_, _, err := execCLI("analyze", "--experiment", "E1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "required")

	_, _, err = execCLI("analyze", "--experiment", "E99", "--run-dir", t.TempDir(), "--out", t.TempDir())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported experiment")
}

func TestAnalyzeDispatch(t *testing.T) {
	for _, experiment := range []string{"E1", "E6"} {
		t.Run(experiment, func(t *testing.T) {
			out, _, err := execCLI("analyze", "--experiment", experiment, "--run-dir", t.TempDir(), "--out", t.TempDir())
			require.NoError(t, err)
			assert.Contains(t, out, "analyzer/")
		})
	}
}
