package exp3dynamic

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"grad/experiments/baseline"
	"grad/experiments/harness"
	"grad/framework/gateway"
	"grad/framework/ledger"
	"grad/protocol"
)

func TestCaptureTracePreservesPartialEvents(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	timedOut := &failingTrace{stopAfterSuspend: cancel}
	trace, err := captureTransitions(ctx, timedOut, timedOut, baseline.LivePath{})
	require.ErrorIs(t, err, context.Canceled)
	require.Len(t, trace, 2)
	require.Equal(t, "suspend", trace[1].ID)
	require.Equal(t, "SuspendGrant", trace[1].Mutation.TxID)
	require.Equal(t, "VALID", trace[1].Mutation.Commit.Code)
	require.Contains(t, trace[1].Failure, "did not reach the required height")

	failedProbe := &failingTrace{quoteError: errors.New("private probe diagnostic")}
	trace, err = captureTransitions(t.Context(), failedProbe, failedProbe, baseline.LivePath{})
	require.ErrorIs(t, err, failedProbe.quoteError)
	require.Len(t, trace, 4)
	replacement := trace[3]
	require.Equal(t, "replace", replacement.ID)
	require.Equal(t, "ReplaceGrant", replacement.Mutation.TxID)
	require.Len(t, replacement.Samples, 1)
	require.Equal(t, protocol.ErrCodeGrantInactive, replacement.Samples[0].Code)
	require.Equal(t, "INCOMPLETE_TRANSITION", traceCases(trace)[3].Code)

	raw, derived := t.TempDir(), t.TempDir()
	path := filepath.Join(raw, observationsFile)
	require.NoError(t, harness.WriteJSON(path, observations{
		DeploymentID: "deployment", RequestedPeriodNs: samplePeriod.Nanoseconds(), Trace: trace,
	}))
	contents, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NotContains(t, string(contents), failedProbe.quoteError.Error())
	input, output, err := harness.OpenAnalysis(raw, derived)
	require.NoError(t, err)
	require.NoError(t, harness.WriteJSON(filepath.Join(raw, "summary.json"), harness.RunConclusion{Status: "PASS"}))
	require.ErrorContains(t, Analyze(input, output), "could not probe the prior actor's quote")
	require.NoError(t, harness.WriteJSON(filepath.Join(raw, "summary.json"), harness.RunConclusion{Status: "FAILED"}))
	require.NoError(t, Analyze(input, output))
	require.FileExists(t, filepath.Join(output, "transitions.json"))
}

type failingTrace struct {
	stopAfterSuspend context.CancelFunc
	quoteError       error
}

func (*failingTrace) View(ctx context.Context, _ baseline.LivePath) (*ledger.StateSnapshot, error) {
	return &ledger.StateSnapshot{Fabric: &ledger.FabricCheckpoint{BlockNumber: 1}}, ctx.Err()
}

func (*failingTrace) MarkRisk(context.Context, baseline.LivePath, int64, string) error { return nil }

func (*failingTrace) Sample(_ context.Context, _ baseline.LivePath, label string) (baseline.AccessSample, error) {
	sample := baseline.AccessSample{StartedAt: time.Now(), Code: "ALLOW", Decision: &gateway.DecisionRecord{ResultID: "quote"}}
	switch label {
	case "trace-suspend":
		sample.Code = protocol.ErrCodeAncestorInactive
	case "trace-replace-old":
		sample.Code = protocol.ErrCodeGrantInactive
	}
	return sample, nil
}

func (f *failingTrace) UsePriorQuote(context.Context, baseline.LivePath, string, string) (baseline.AccessSample, error) {
	return baseline.AccessSample{}, f.quoteError
}

func (f *failingTrace) MutateAncestor(_ context.Context, _ baseline.LivePath, method string, _ uint64) (baseline.MutationObservation, error) {
	if method == "SuspendGrant" && f.stopAfterSuspend != nil {
		f.stopAfterSuspend()
	}
	return committedMutation(method), nil
}

func (*failingTrace) Replace(_ context.Context, path baseline.LivePath) (baseline.LivePath, baseline.MutationObservation, error) {
	return path, committedMutation("ReplaceGrant"), nil
}

func committedMutation(txID string) baseline.MutationObservation {
	return baseline.MutationObservation{TxID: txID, SubmittedAt: time.Now(),
		Commit: ledger.CommitEvidence{Point: ledger.Point{Number: 1}, Code: "VALID"}}
}
