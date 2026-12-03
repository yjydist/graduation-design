package exp4performance

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"grad/experiments/baseline"
	"grad/experiments/harness"
	"grad/experiments/runner"
)

func measuredWrites(t *testing.T) []baseline.LedgerWriteSample {
	t.Helper()
	plan, err := baseline.Baseline(baseline.DefaultSeed)
	require.NoError(t, err)
	var rows []baseline.LedgerWriteSample
	for _, root := range plan.Fixture.Roots {
		for _, method := range append([]string{"RegisterTask"}, slices.Repeat([]string{"RegisterGrant"}, len(plan.Fixture.Path))...) {
			rows = append(rows, baseline.LedgerWriteSample{Mode: root.Mode, Method: method, TxID: fmt.Sprint(len(rows) + 1),
				ElapsedNs: 1, SignedProposalBytes: 1, SignedTransactionBytes: 1})
		}
	}
	return rows
}

func measuredRequests(t *testing.T) []baseline.RequestRow {
	t.Helper()
	plan, err := baseline.Baseline(baseline.DefaultSeed)
	require.NoError(t, err)
	now := time.Unix(100, 0).UTC()
	var rows []baseline.RequestRow
	for _, c := range plan.Cases {
		for _, action := range plan.Fixture.Actions {
			rows = append(rows, baseline.RequestRow{
				Configuration: c.Configuration, CaseID: c.CaseID, Action: action,
				StartedAt: harness.Some(now), FinishedAt: harness.Some(now.Add(time.Second)),
				ChallengeNs: harness.Some(int64(1)), ExecuteNs: harness.Some(int64(1)), ExecuteRequestBytes: harness.Some(int64(100)),
			})
		}
	}
	return rows
}

func recordPassingCases(t *testing.T, raw string, samples []DepthSample) {
	t.Helper()
	plan, err := baseline.Baseline(baseline.DefaultSeed)
	require.NoError(t, err)
	var summary baseline.Summary
	for _, c := range plan.Cases {
		summary.CaseResults = append(summary.CaseResults, baseline.CaseResult{
			Configuration: c.Configuration, CaseID: c.CaseID, Mode: c.Mode, AmountMinor: c.AmountMinor,
			ExpectedCode: c.ExpectedCode, ExpectedStatus: c.ExpectedStatus, ActualCode: &c.ExpectedCode, ActualStatus: &c.ExpectedStatus, Passed: true,
		})
	}
	require.NoError(t, harness.WriteJSON(filepath.Join(raw, "baseline", "summary.json"), summary))
	require.NoError(t, harness.WriteJSON(filepath.Join(raw, runner.CasesFile), append(baselineCases(summary.CaseResults), depthCases(samples)...)))
}

func recordRunStatus(t *testing.T, raw, status string) {
	t.Helper()
	require.NoError(t, harness.WriteJSON(filepath.Join(raw, "manifest.json"), runner.Manifest{
		RunID: "example", Experiment: "Exp-4", Seed: baseline.DefaultSeed,
	}))
	require.NoError(t, harness.WriteJSON(filepath.Join(raw, "summary.json"), harness.RunConclusion{
		RunID: "example", Status: status, Stage: "paired-baseline", Diagnostic: "baseline evidence",
	}))
}

func TestAnalyzeRequiresEachPlannedDepthTrialExactlyOnce(t *testing.T) {
	raw := t.TempDir()
	recordRunStatus(t, raw, "PASS")
	require.NoError(t, harness.WriteCSV(filepath.Join(raw, requestsFile), measuredRequests(t)))
	require.NoError(t, harness.WriteCSV(filepath.Join(raw, writesFile), measuredWrites(t)))
	var complete []DepthSample
	for _, depth := range plannedDepths {
		for trial := 1; trial <= depthTrials; trial++ {
			complete = append(complete, DepthSample{Depth: depth, GrantCount: depth + 1, Trial: trial, TokenSize: 100})
		}
	}
	recordPassingCases(t, raw, complete)
	for _, tc := range []struct {
		name, diagnostic string
		samples          []DepthSample
	}{
		{"complete", "", complete},
		{"missing depth", "depth 8 trial 1: sample missing", complete[:3*depthTrials]},
		{"missing trial", "depth 8 trial 50: sample missing", complete[:len(complete)-1]},
		{"duplicate trial", "duplicate sample at depth 1 trial 1", append(slices.Clone(complete), complete[0])},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, harness.WriteCSV(filepath.Join(raw, depthFile), tc.samples))
			input, output, err := harness.OpenAnalysis(raw, t.TempDir())
			require.NoError(t, err)
			err = Analyze(input, output)
			if tc.diagnostic == "" {
				require.NoError(t, err)
				require.FileExists(t, filepath.Join(output, "phases.csv"))
			} else {
				require.ErrorContains(t, err, tc.diagnostic)
				require.NoFileExists(t, filepath.Join(output, "phases.csv"))
			}
		})
	}
}

func TestAnalyzeRequiresPlannedRegistryWrites(t *testing.T) {
	raw := t.TempDir()
	recordRunStatus(t, raw, "PASS")
	require.NoError(t, harness.WriteCSV(filepath.Join(raw, requestsFile), measuredRequests(t)))
	writes := measuredWrites(t)
	analyze := func(rows []baseline.LedgerWriteSample) (string, error) {
		require.NoError(t, harness.WriteCSV(filepath.Join(raw, writesFile), rows))
		input, output, err := harness.OpenAnalysis(raw, t.TempDir())
		require.NoError(t, err)
		return output, Analyze(input, output)
	}
	_, err := analyze(writes[:1])
	require.ErrorContains(t, err, "missing 3 of 3 registry write samples")
	duplicate := slices.Clone(writes)
	duplicate[len(duplicate)-1].TxID = duplicate[0].TxID
	_, err = analyze(duplicate)
	require.ErrorContains(t, err, "duplicate transaction ID")

	recordRunStatus(t, raw, "FAILED")
	output, err := analyze(writes[:1])
	require.NoError(t, err)
	missing, err := harness.ReadCSV[missingSample](filepath.Join(output, "missing-samples.csv"))
	require.NoError(t, err)
	require.Contains(t, missing, missingSample{writesFile, writes[0].Mode + "/RegisterGrant", "missing 3 of 3 registry write samples"})
}

func TestAnalyzeReportsMissingBaselineMeasurements(t *testing.T) {
	raw := t.TempDir()
	rows := slices.DeleteFunc(measuredRequests(t), func(row baseline.RequestRow) bool { return row.Configuration == "B1" })
	rows[0].ExecuteNs.Valid = false
	require.NoError(t, harness.WriteCSV(filepath.Join(raw, requestsFile), rows))
	recordRunStatus(t, raw, "PASS")
	require.NoError(t, harness.WriteJSON(filepath.Join(raw, runner.CasesFile), []runner.Case{
		{ID: "comparison", Status: runner.Pass, Code: "BASELINE_MATCH"},
	}))
	destination := t.TempDir()
	_, err := runner.Analyze("Exp-4", raw, destination, Analyze)
	require.ErrorContains(t, err, "missing fields: execute_ns")
	require.NoFileExists(t, filepath.Join(destination, "summary.json"))

	require.NoError(t, harness.WriteCSV(filepath.Join(raw, requestsFile), rows[1:]))
	_, err = runner.Analyze("Exp-4", raw, destination, Analyze)
	require.ErrorContains(t, err, "request row missing")

	recordRunStatus(t, raw, "FAILED")
	require.NoError(t, harness.WriteJSON(filepath.Join(raw, runner.CasesFile), []runner.Case{}))
	require.NoError(t, harness.WriteCSV(filepath.Join(raw, requestsFile), rows))
	summary, err := runner.Analyze("Exp-4", raw, destination, Analyze)
	require.NoError(t, err)
	require.FileExists(t, summary)
	missing, err := harness.ReadCSV[missingSample](filepath.Join(destination, "missing-samples.csv"))
	require.NoError(t, err)
	require.Contains(t, missing, missingSample{requestsFile, rows[0].Configuration + "/" + rows[0].CaseID + "/" + rows[0].Action, "missing fields: execute_ns"})
	require.True(t, slices.ContainsFunc(missing, func(sample missingSample) bool {
		return sample.File == requestsFile && strings.HasPrefix(sample.ID, "B1/") && sample.Reason == "request row missing"
	}))
}
