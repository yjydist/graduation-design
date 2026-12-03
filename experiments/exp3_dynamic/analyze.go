package exp3dynamic

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"grad/experiments/harness"
	"grad/experiments/runner"
	"grad/protocol"
)

type windowRow struct {
	DeltaMs           int64    `csv:"delta_ms"`
	Round             int      `csv:"round"`
	RevocationBlock   uint64   `csv:"revocation_block"`
	SubmitToConfirmMs float64  `csv:"submit_to_confirm_ms"`
	ConfirmToApplyMs  float64  `csv:"confirm_to_apply_ms"`
	ConfirmToAdoptMs  float64  `csv:"confirm_to_adopt_ms"`
	ObservedBoundMs   *float64 `csv:"observed_window_lower_bound_ms"`
	ResolutionMs      float64  `csv:"max_sample_gap_ms"`
	WindowStatus      string   `csv:"window_status"`
	Allowed           int      `csv:"allow_count"`
	Denied            int      `csv:"deny_count"`
	Stale             int      `csv:"stale_count"`
	Violations        int      `csv:"invalid_allow_count"`
}

type missingRound struct {
	DeltaMs int64  `csv:"delta_ms"`
	Round   int    `csv:"round"`
	Reason  string `csv:"reason"`
}

type deltaSummary struct {
	DeltaMs            int64    `csv:"delta_ms"`
	Rounds             int      `csv:"rounds"`
	Censored           int      `csv:"censored_rounds"`
	ResolutionMs       float64  `csv:"max_sample_gap_ms"`
	MaxObservedBoundMs *float64 `csv:"max_observed_window_lower_bound_ms"`
	Allowed            int      `csv:"allow_count"`
	Denied             int      `csv:"deny_count"`
	Stale              int      `csv:"stale_count"`
	Violations         int      `csv:"invalid_allow_count"`
}

var errMissingRound = errors.New("revocation observation missing")

func milliseconds(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// summarizeRound uses decision time for the window and the original monotonic
// probe lease for expiry. Responses can land on either side of those boundaries.
func summarizeRound(r round) (windowRow, error) {
	row := windowRow{
		DeltaMs: time.Duration(r.DeltaNs).Milliseconds(), Round: r.Number, RevocationBlock: r.Mutation.Commit.Number,
		WindowStatus: "NO_POST_CONFIRM_ALLOW",
	}
	confirmed := r.Mutation.ConfirmedAt
	if r.Mutation.Commit.Code != "VALID" || r.Mutation.TxID == "" || r.Mutation.SubmittedAt.IsZero() ||
		confirmed.IsZero() || r.Applied == nil || r.Adopted == nil || r.Applied.AppliedAt.IsZero() || r.Adopted.AdoptedAt.IsZero() {
		return row, fmt.Errorf("incomplete revocation evidence for %d ms round %d: %w", row.DeltaMs, row.Round, errMissingRound)
	}
	if r.Number <= 0 || confirmed.Before(r.Mutation.SubmittedAt) || r.Adopted.AdoptedAt.Before(r.Applied.AppliedAt) ||
		r.Applied.BlockNumber != row.RevocationBlock || r.Adopted.BlockNumber < row.RevocationBlock {
		return row, fmt.Errorf("invalid revocation evidence for %d ms round %d", row.DeltaMs, row.Round)
	}
	row.SubmitToConfirmMs = milliseconds(confirmed.Sub(r.Mutation.SubmittedAt))
	row.ConfirmToApplyMs = milliseconds(r.Applied.AppliedAt.Sub(confirmed))
	row.ConfirmToAdoptMs = milliseconds(r.Adopted.AdoptedAt.Sub(confirmed))
	var previous time.Time
	var sampledAfterAdoption bool
	for _, sample := range r.Samples {
		if sample.StartedAt.IsZero() || sample.StartedAt.Before(previous) || sample.ResponseAt.Before(sample.StartedAt) || sample.Code == "" {
			return row, fmt.Errorf("invalid access timing in %d ms round %d", row.DeltaMs, row.Round)
		}
		if !previous.IsZero() {
			row.ResolutionMs = max(row.ResolutionMs, milliseconds(sample.StartedAt.Sub(previous)))
		}
		previous = sample.StartedAt
		sampledAfterAdoption = sampledAfterAdoption || sample.StartedAt.After(r.Adopted.AdoptedAt)
		if sample.Code != "ALLOW" {
			row.Denied++
			if sample.Code == protocol.ErrCodeStateStale || sample.Code == protocol.ErrCodeStateUnavailable {
				row.Stale++
			}
			continue
		}
		decision := sample.Decision
		if decision == nil || decision.Outcome != "ALLOW" || decision.Fabric == nil || decision.Fabric.Probe == nil ||
			decision.DecisionAt.Before(sample.StartedAt) || decision.DecisionAt.After(sample.ResponseAt) {
			return row, fmt.Errorf("allow missing decision or probe evidence in %d ms round %d", row.DeltaMs, row.Round)
		}
		probe := decision.Fabric.Probe
		if probe.TxID == "" || probe.DeadlineMonoNs-probe.SentMonoNs != r.DeltaNs ||
			probe.CheckedMonoNs < probe.SentMonoNs {
			return row, fmt.Errorf("allow has invalid original probe timing in %d ms round %d", row.DeltaMs, row.Round)
		}
		row.Allowed++
		if decision.Fabric.BlockNumber >= int64(row.RevocationBlock) ||
			!decision.DecisionAt.Before(r.Adopted.AdoptedAt) ||
			probe.CheckedMonoNs >= probe.DeadlineMonoNs ||
			!decision.DecisionAt.Before(probe.Deadline) {
			row.Violations++
		}
		if delay := decision.DecisionAt.Sub(confirmed); delay > 0 {
			bound := milliseconds(delay)
			if row.ObservedBoundMs == nil || bound > *row.ObservedBoundMs {
				row.ObservedBoundMs = &bound
			}
		}
	}
	if len(r.Samples) < 2 || !sampledAfterAdoption {
		return row, fmt.Errorf("no access sample started after adoption in %d ms round %d: %w", row.DeltaMs, row.Round, errMissingRound)
	}
	if row.ObservedBoundMs != nil {
		row.WindowStatus = "OBSERVED_LOWER_BOUND"
	} else if row.ResolutionMs >= row.ConfirmToAdoptMs {
		row.WindowStatus = "RESOLUTION_INSUFFICIENT"
	}
	return row, nil
}

// Analyze reconstructs the transition and window outcomes without online state.
func Analyze(input *harness.AnalysisInputs, output string) error {
	var conclusion harness.RunConclusion
	found, err := input.JSON("summary.json", &conclusion)
	if err != nil {
		return err
	}
	if !found || (conclusion.Status != "PASS" && conclusion.Status != "FAILED") {
		return errors.New("summary.json: final run status is unavailable")
	}
	var raw observations
	found, err = input.JSON(observationsFile, &raw)
	if err != nil {
		return err
	}
	failed := conclusion.Status == "FAILED"
	if (found && (raw.DeploymentID == "" || raw.RequestedPeriodNs <= 0)) || (!found && !failed) {
		return errors.New("dynamic run lacks complete trace: observation metadata is missing")
	}
	trace := traceCases(raw.Trace)
	var problems []error
	ordered := []string{"initial", "suspend", "resume", "replace", "risk", "revoke"}
	if len(trace) != len(ordered) && !failed {
		problems = append(problems, errors.New("dynamic trace transitions are missing or out of order"))
	}
	for i, step := range trace {
		switch {
		case i >= len(ordered) || step.ID != ordered[i]:
			problems = append(problems, fmt.Errorf("unexpected dynamic transition %s at position %d", step.ID, i+1))
		case raw.Trace[i].Failure != "" && failed:
			// An interrupted transition is retained in transitions.json.
		case raw.Trace[i].Failure != "":
			problems = append(problems, fmt.Errorf("dynamic transition %s is incomplete: %s", step.ID, raw.Trace[i].Failure))
		case step.Status != runner.Pass:
			problems = append(problems, fmt.Errorf("dynamic transition %s did not match", step.ID))
		}
	}
	var rows []windowRow
	var summaries []deltaSummary
	var missing []missingRound
	seen := make(map[[2]int64]bool)
	for _, measured := range raw.Rounds {
		delta := time.Duration(measured.DeltaNs)
		key := [2]int64{measured.DeltaNs, int64(measured.Number)}
		if !slices.Contains(deltas, delta) || measured.Number < 1 || measured.Number > roundsPerDelta || seen[key] {
			problems = append(problems, fmt.Errorf("invalid or duplicate delta/round %s/%d", delta, measured.Number))
			continue
		}
		seen[key] = true
		row, err := summarizeRound(measured)
		if row.Violations > 0 {
			problems = append(problems, fmt.Errorf("revocation round %d/%d allowed a request past its authorization boundary", row.DeltaMs, row.Round))
		}
		if errors.Is(err, errMissingRound) {
			missing = append(missing, missingRound{delta.Milliseconds(), measured.Number, err.Error()})
			continue
		}
		if err != nil {
			problems = append(problems, err)
			continue
		}
		rows = append(rows, row)
	}
	for _, delta := range deltas {
		for number := 1; number <= roundsPerDelta; number++ {
			if !seen[[2]int64{delta.Nanoseconds(), int64(number)}] {
				missing = append(missing, missingRound{delta.Milliseconds(), number, "round missing"})
			}
		}
	}
	if len(missing) > 0 {
		if !failed {
			problems = append(problems, fmt.Errorf("%d revocation rounds missing or incomplete", len(missing)))
		}
		problems = append(problems, harness.WriteCSV(filepath.Join(output, "missing-rounds.csv"), missing))
	}
	for _, delta := range deltas {
		group := deltaSummary{DeltaMs: delta.Milliseconds()}
		for _, row := range rows {
			if row.DeltaMs != group.DeltaMs {
				continue
			}
			group.Rounds++
			if row.ObservedBoundMs == nil {
				group.Censored++
			} else if group.MaxObservedBoundMs == nil || *row.ObservedBoundMs > *group.MaxObservedBoundMs {
				group.MaxObservedBoundMs = row.ObservedBoundMs
			}
			group.ResolutionMs = max(group.ResolutionMs, row.ResolutionMs)
			group.Allowed += row.Allowed
			group.Denied += row.Denied
			group.Stale += row.Stale
			group.Violations += row.Violations
		}
		summaries = append(summaries, group)
	}
	return errors.Join(append(problems,
		harness.WriteJSON(filepath.Join(output, "transitions.json"), trace),
		harness.WriteCSV(filepath.Join(output, "windows.csv"), rows),
		harness.WriteCSV(filepath.Join(output, "window-summary.csv"), summaries),
	)...)
}
