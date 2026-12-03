package exp3dynamic

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"grad/experiments/baseline"
	"grad/experiments/harness"
	"grad/framework/gateway"
	"grad/framework/ledger"
	"grad/framework/storage/fabric"
	"grad/protocol"
)

func TestRevocationWindowUsesDecisionAndOriginalProbe(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		decided   time.Duration
		checked   time.Duration
		height    int64
		violation int
		observed  bool
	}{
		{"late response after adoption", 2 * time.Millisecond, 2 * time.Millisecond, 9, 0, false},
		{"observed post-confirm decision", 4 * time.Millisecond, 4 * time.Millisecond, 9, 0, true},
		{"revocation height", 4 * time.Millisecond, 4 * time.Millisecond, 10, 1, true},
		{"after adoption", 6 * time.Millisecond, 6 * time.Millisecond, 9, 1, true},
		{"original monotonic deadline", 2 * time.Millisecond, time.Second, 9, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := round{
				DeltaNs: time.Second.Nanoseconds(), Number: 1,
				Mutation: baseline.MutationObservation{
					SubmittedAt: base, ConfirmedAt: base.Add(3 * time.Millisecond), TxID: "revoke",
					Commit: ledger.CommitEvidence{Point: ledger.Point{Number: 10}, Code: "VALID"},
				},
				Applied: &fabric.BlockAppliedEvent{BlockNumber: 10, AppliedAt: base.Add(4 * time.Millisecond)},
				Adopted: &fabric.AdoptEvent{BlockNumber: 10, AdoptedAt: base.Add(5 * time.Millisecond)},
				Samples: []baseline.AccessSample{
					{StartedAt: base, ResponseAt: base.Add(10 * time.Millisecond), Code: "ALLOW",
						Decision: &gateway.DecisionRecord{
							Outcome: "ALLOW", DecisionAt: base.Add(tc.decided),
							Fabric: &ledger.FabricCheckpoint{BlockNumber: tc.height, Probe: &ledger.ProbeLease{
								TxID: "probe", Deadline: base.Add(time.Second), DeadlineMonoNs: time.Second.Nanoseconds(), CheckedMonoNs: tc.checked.Nanoseconds(),
							}},
						}},
					{StartedAt: base.Add(12 * time.Millisecond), ResponseAt: base.Add(14 * time.Millisecond), Code: protocol.ErrCodeAncestorInactive},
				},
			}
			row, err := summarizeRound(r)
			if err != nil || row.Violations != tc.violation || (row.ObservedBoundMs != nil) != tc.observed {
				t.Fatalf("summarizeRound() = %+v, %v", row, err)
			}
		})
	}
}

func TestAnalyzeRetainsWindowsFromIncompleteRun(t *testing.T) {
	at := time.Unix(100, 0).UTC()
	complete := round{
		Number: 1, DeltaNs: deltas[0].Nanoseconds(),
		Mutation: baseline.MutationObservation{
			SubmittedAt: at, ConfirmedAt: at.Add(time.Millisecond), TxID: "revoke",
			Commit: ledger.CommitEvidence{Point: ledger.Point{Number: 10}, Code: "VALID"},
		},
		Applied: &fabric.BlockAppliedEvent{BlockNumber: 10, AppliedAt: at.Add(2 * time.Millisecond)},
		Adopted: &fabric.AdoptEvent{BlockNumber: 10, AdoptedAt: at.Add(3 * time.Millisecond)},
		Samples: []baseline.AccessSample{
			{StartedAt: at, ResponseAt: at.Add(time.Millisecond), Code: protocol.ErrCodeStateStale},
			{StartedAt: at.Add(25 * time.Millisecond), ResponseAt: at.Add(26 * time.Millisecond), Code: protocol.ErrCodeAncestorInactive},
		},
	}
	raw := t.TempDir()
	require.NoError(t, harness.WriteJSON(filepath.Join(raw, observationsFile), observations{
		DeploymentID: "dep", RequestedPeriodNs: samplePeriod.Nanoseconds(),
		Rounds: []round{complete, {Number: 2, DeltaNs: complete.DeltaNs}},
	}))
	input, output, err := harness.OpenAnalysis(raw, t.TempDir())
	require.NoError(t, err)
	require.NoError(t, harness.WriteJSON(filepath.Join(raw, "summary.json"), harness.RunConclusion{Status: "PASS"}))
	require.ErrorContains(t, Analyze(input, output), "revocation rounds missing or incomplete")
	require.NoError(t, harness.WriteJSON(filepath.Join(raw, "summary.json"), harness.RunConclusion{Status: "FAILED"}))
	require.NoError(t, Analyze(input, output))
	windows, err := harness.ReadCSV[windowRow](filepath.Join(output, "windows.csv"))
	require.NoError(t, err)
	require.Len(t, windows, 1)
	require.Equal(t, 1, windows[0].Round)
	summaries, err := harness.ReadCSV[deltaSummary](filepath.Join(output, "window-summary.csv"))
	require.NoError(t, err)
	require.Equal(t, 1, summaries[0].Rounds)
	missing, err := harness.ReadCSV[missingRound](filepath.Join(output, "missing-rounds.csv"))
	require.NoError(t, err)
	require.Len(t, missing, len(deltas)*roundsPerDelta-1)
	require.Contains(t, missing[0].Reason, "incomplete revocation evidence")
}

func TestRevocationRequiresRequestStartedAfterAdoption(t *testing.T) {
	at := time.Unix(100, 0).UTC()
	r := round{
		Number: 1, DeltaNs: deltas[0].Nanoseconds(),
		Mutation: baseline.MutationObservation{
			SubmittedAt: at, ConfirmedAt: at.Add(time.Millisecond), TxID: "revoke",
			Commit: ledger.CommitEvidence{Point: ledger.Point{Number: 10}, Code: "VALID"},
		},
		Applied: &fabric.BlockAppliedEvent{BlockNumber: 10, AppliedAt: at.Add(2 * time.Millisecond)},
		Adopted: &fabric.AdoptEvent{BlockNumber: 10, AdoptedAt: at.Add(3 * time.Millisecond)},
		Samples: []baseline.AccessSample{
			{StartedAt: at, ResponseAt: at.Add(time.Millisecond), Code: protocol.ErrCodeStateStale},
			{StartedAt: at.Add(2 * time.Millisecond), ResponseAt: at.Add(120 * time.Millisecond), Code: protocol.ErrCodeAncestorInactive},
		},
	}
	_, err := summarizeRound(r)
	require.ErrorIs(t, err, errMissingRound)
}
