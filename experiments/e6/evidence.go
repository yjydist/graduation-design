package e6

import "grad/experiments/harness"

func buildRevocationCSVRows(runID, authMode string, cfg Config, rev *revocationEvent, tApplyNs *int64, trackers []*instanceTracker, clockResNs int64) []RevocationRow {
	rows := make([]RevocationRow, 0, len(trackers))
	for _, tr := range trackers {
		adoptAt, adoptH := tr.resolveFirstAdopt(int64(rev.BlockNumber))
		var adoptAtNs *int64
		unobs := ""
		if adoptAt != nil {
			v := adoptAt.UTC().UnixNano()
			adoptAtNs = &v
		} else {
			unobs = "instance_did_not_adopt_r_during_window"
		}
		rows = append(rows, RevocationRow{
			RunID:               runID,
			Mode:                authMode,
			Configuration:       cfg.Configuration,
			RevokedGrantID:      rev.GrantID,
			RevocationTxID:      rev.TxID,
			RevocationBlockR:    int64(rev.BlockNumber),
			RevocationBlockHash: rev.BlockHash,
			TxIndex:             rev.TxIndex,
			ValidationCode:      rev.ValidationCode,
			TSubmitNs:           harness.Some(rev.SubmittedAt.UTC().UnixNano()),
			TValidNs:            harness.Some(rev.ValidObservedAt.UTC().UnixNano()),
			TApplyNs:            harness.FromPointer(tApplyNs),
			InstanceID:          tr.id,
			ProbeRole:           tr.probeRole,
			TAdoptNs:            harness.FromPointer(adoptAtNs),
			AdoptBlockH:         harness.FromPointer(adoptH),
			ProbeIntervalMs:     cfg.ProbeInterval.Milliseconds(),
			ProbeLifetimeMs:     cfg.ProbeLifetime.Milliseconds(),
			DetectIntervalMs:    cfg.DetectInterval.Milliseconds(),
			ClockTimebase:       clockTimebaseHostUTC,
			ClockResolutionNs:   clockResNs,
			ClockErrorNs:        0,
			Status:              rev.Status,
			UnobservedReason:    unobs,
		})
	}
	return rows
}

func buildRequestCSVRows(runID, authMode, configuration string, clockResNs int64, records []probeSlotRecord) []RequestRow {
	rows := make([]RequestRow, 0, len(records))
	for _, r := range records {
		rows = append(rows, RequestRow{
			RunID:               runID,
			Mode:                authMode,
			Configuration:       configuration,
			Phase:               r.Phase,
			InstanceID:          r.InstanceID,
			ProbeRole:           r.ProbeRole,
			Seq:                 r.Seq,
			PlannedAtNs:         r.PlannedAtNs,
			ActualIntervalNs:    harness.FromPointer(r.ActualIntervalNs),
			SubmittedAtNs:       harness.FromPointer(r.SubmittedAtNs),
			DecisionAtNs:        harness.FromPointer(r.DecisionAtNs),
			CommittedAtNs:       harness.FromPointer(r.CommittedAtNs),
			RespondedAtNs:       harness.FromPointer(r.RespondedAtNs),
			DecisionAtSec:       harness.FromPointer(r.DecisionAtSec),
			IdempotencyKey:      r.IdempotencyKey,
			RequestID:           r.RequestID,
			ChallengeID:         r.ChallengeID,
			DecisionID:          r.DecisionID,
			OrderID:             r.OrderID,
			HTTPStatus:          harness.FromPointer(r.HTTPStatus),
			Code:                r.Code,
			Outcome:             r.Outcome,
			Disposition:         r.Disposition,
			BlockNumber:         harness.FromPointer(r.BlockNumber),
			BlockHash:           r.BlockHash,
			G1StatusAtBlock:     r.G1StatusAtBlock,
			ProbeTxID:           r.ProbeTxID,
			ProbeBlock:          harness.FromPointer(r.ProbeBlock),
			ProbeSentAtNs:       harness.FromPointer(r.ProbeSentAtNs),
			ProbeDeadlineNs:     harness.FromPointer(r.ProbeDeadlineNs),
			ProbeSentMonoNs:     harness.FromPointer(r.ProbeSentMonoNs),
			ProbeCheckedMonoNs:  harness.FromPointer(r.ProbeCheckedMonoNs),
			ProbeDeadlineMonoNs: harness.FromPointer(r.ProbeDeadlineMonoNs),
			ClockTimebase:       clockTimebaseHostUTC,
			ClockResolutionNs:   clockResNs,
			UnobservedReason:    r.UnobservedReason,
		})
	}
	return rows
}

// accountProbeRows uses the same planned-slot population in acquisition and
// offline analysis. Only completed probe slots contribute actual intervals.
func accountProbeRows(rows []RequestRow) SampleAccounting {
	var accounting harness.RequestAccounting
	var warmups int
	var intervals []float64
	for _, row := range rows {
		if row.Phase == "warmup" {
			warmups++
			continue
		}
		outcome := harness.OutcomeError
		switch row.Disposition {
		case "missed":
			outcome = harness.OutcomeMissed
		case "timeout":
			outcome = harness.OutcomeTimeout
		case "allowed":
			outcome = harness.OutcomeAllow
		case "denied":
			outcome = harness.OutcomeDeny
		}
		accounting.Record(outcome, -1)
		if outcome != harness.OutcomeMissed && outcome != harness.OutcomeTimeout &&
			row.ActualIntervalNs.Valid && row.ActualIntervalNs.Value > 0 {
			intervals = append(intervals, nsToMs(row.ActualIntervalNs.Value))
		}
	}
	counts := accounting.Snapshot()
	samples := SampleAccounting{
		Warmup: warmups, Planned: counts.Total, Started: counts.Total - counts.Missed,
		Completed: counts.Allow + counts.Deny + counts.Error,
		Missed:    counts.Missed, Timeout: counts.Timeout,
		Allowed: counts.Allow, Denied: counts.Deny, Error: counts.Error,
	}
	if samples.Planned > 0 {
		rate := float64(samples.Completed) / float64(samples.Planned)
		samples.AvailabilityRate = &rate
	}
	if len(intervals) > 0 {
		statistics := harness.ComputeLatencyStats(intervals)
		samples.IntervalStats = &statistics
		samples.MedianIntervalMs = &statistics.P50Ms
		samples.MaxIntervalMs = &statistics.MaxMs
	}
	return samples
}
