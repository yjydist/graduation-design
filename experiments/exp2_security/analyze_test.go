package exp2security

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"grad/experiments/harness"
	"grad/experiments/runner"
)

func TestAnalyzePreservesMissingAssertionsAndRejectsTampering(t *testing.T) {
	raw := t.TempDir()
	rows, observed := checkCases(nil)
	require.NoError(t, harness.WriteJSON(filepath.Join(raw, runner.CasesFile), rows))
	path := filepath.Join(raw, "boundary_checks.csv")
	require.NoError(t, harness.WriteCSV(path, observed))
	input, output, err := harness.OpenAnalysis(raw, t.TempDir())
	require.NoError(t, err)
	require.NoError(t, Analyze(input, output))
	report, err := harness.ReadCSV[Observation](filepath.Join(output, "boundary_checks.csv"))
	require.NoError(t, err)
	require.Equal(t, observed, report)

	observed[0].Evidence = checks[0].Evidence
	require.NoError(t, harness.WriteCSV(path, observed))
	require.ErrorContains(t, Analyze(input, output), "S01 disagrees")

	observed[0].Evidence = "unverified"
	rows[0].Code = "ASSERTIONS_PASS"
	require.NoError(t, harness.WriteJSON(filepath.Join(raw, runner.CasesFile), rows))
	require.NoError(t, harness.WriteCSV(path, observed))
	require.ErrorContains(t, Analyze(input, output), "S01 disagrees")
}
