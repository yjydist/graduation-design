// Package exp3dynamic records state changes and authorization decisions on a live Fabric deployment.
package exp3dynamic

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"grad/experiments/baseline"
	"grad/experiments/harness"
	"grad/experiments/runner"
	"grad/framework/ledger"
	"grad/framework/policy"
	"grad/framework/storage/fabric"
	"grad/procurement/domain"
	"grad/protocol"
	"grad/protocol/registry"
)

const (
	roundsPerDelta   = 5
	samplePeriod     = 25 * time.Millisecond
	observationsFile = "dynamic-observations.json"
)

var deltas = []time.Duration{time.Second, 5 * time.Second, 15 * time.Second}

type transition struct {
	ID       string                        `json:"id"`
	Mutation *baseline.MutationObservation `json:"mutation,omitempty"`
	Samples  []baseline.AccessSample       `json:"samples"`
	Failure  string                        `json:"failure,omitempty"`
}

// fail keeps the public diagnostic with the partial evidence. The original
// error is only returned to the caller and can contain private request data.
func (t *transition) fail(reason string, err error) error {
	t.Failure = reason
	return fmt.Errorf("trace %s: %s: %w", t.ID, reason, err)
}

func (t *transition) recordSample(sample baseline.AccessSample) {
	if !sample.StartedAt.IsZero() {
		t.Samples = append(t.Samples, sample)
	}
}

type round struct {
	DeltaNs  int64                        `json:"deltaNs"`
	Number   int                          `json:"number"`
	Mutation baseline.MutationObservation `json:"mutation"`
	Applied  *fabric.BlockAppliedEvent    `json:"applied,omitempty"`
	Adopted  *fabric.AdoptEvent           `json:"adopted,omitempty"`
	Samples  []baseline.AccessSample      `json:"samples"`
}

type observations struct {
	DeploymentID      string       `json:"deploymentId"`
	Seed              int          `json:"seed"`
	RequestedPeriodNs int64        `json:"requestedPeriodNs"`
	Trace             []transition `json:"trace"`
	Rounds            []round      `json:"rounds"`
}

func Run(ctx context.Context, input runner.Invocation) (cases []runner.Case, err error) {
	if input.InstanceDir == "" {
		return nil, harness.RunFailure("fabric-setup", "an isolated --instance is required", errors.New("missing instance"))
	}
	if input.BasePort != 0 {
		if err := harness.FabricNetworkCmd(ctx, input.Repository, "rebuild", input.InstanceDir, input.BasePort, filepath.Join(input.RunDir, "fabric.log")); err != nil {
			return nil, harness.RunFailure("fabric-start", "could not start the isolated Fabric network", err)
		}
	}
	fixture, err := baseline.OpenLiveFixture(ctx, input.InstanceDir)
	if err != nil {
		return nil, harness.RunFailure("fabric-setup", "could not open the isolated Fabric fixture", err)
	}
	defer fixture.Close()
	raw := observations{DeploymentID: fixture.DeploymentID(), Seed: input.Seed, RequestedPeriodNs: samplePeriod.Nanoseconds()}
	defer func() {
		err = errors.Join(err, harness.RunFailure("observations", "could not write dynamic observations", harness.WriteJSON(filepath.Join(input.RunDir, observationsFile), raw)))
	}()
	raw.Trace, err = captureTrace(ctx, fixture, input.Seed, input.RunID)
	cases = traceCases(raw.Trace)
	if err != nil {
		return cases, harness.RunFailure("transition-trace", "could not complete the grant and risk transition trace", err)
	}
	for _, delta := range deltas {
		for n := range roundsPerDelta {
			granted, err := fixture.Path(ctx, input.Seed, registry.ModeResourcePreauth, fmt.Sprintf("%s/%s/%d", input.RunID, delta, n+1))
			if err != nil {
				return cases, harness.RunFailure("revocation-window", "could not complete a revocation window sample", err)
			}
			measured, err := captureRound(ctx, fixture, granted, delta, n+1)
			raw.Rounds = append(raw.Rounds, measured)
			if err != nil {
				return cases, harness.RunFailure("revocation-window", "could not complete a revocation window sample", err)
			}
			row, err := summarizeRound(measured)
			if err != nil {
				return cases, harness.RunFailure("revocation-window", "could not complete a revocation window sample", err)
			}
			outcome := runner.Case{ID: fmt.Sprintf("window-%s-%02d", delta, n+1), Status: runner.Pass, Code: "NO_INVALID_ALLOW"}
			if row.Violations > 0 {
				outcome.Status, outcome.Code = runner.Fail, "INVALID_ALLOW"
			}
			cases = append(cases, outcome)
		}
	}
	return cases, nil
}

func captureTrace(ctx context.Context, fixture *baseline.LiveFixture, seed int, runID string) ([]transition, error) {
	path, err := fixture.Path(ctx, seed, registry.ModeResourcePreauth, runID+"/trace")
	if err != nil {
		return nil, err
	}
	access, err := fixture.StartAccess(ctx, 5*time.Second, nil)
	if err != nil {
		return nil, err
	}
	defer access.Close()
	if err := access.MarkRisk(ctx, path, 0, policy.RiskNormal); err != nil {
		return nil, err
	}
	return captureTransitions(ctx, fixture, access, path)
}

type traceMutations interface {
	MutateAncestor(context.Context, baseline.LivePath, string, uint64) (baseline.MutationObservation, error)
	Replace(context.Context, baseline.LivePath) (baseline.LivePath, baseline.MutationObservation, error)
}

type gatewayView interface {
	View(context.Context, baseline.LivePath) (*ledger.StateSnapshot, error)
}

type traceAccess interface {
	gatewayView
	MarkRisk(context.Context, baseline.LivePath, int64, string) error
	Sample(context.Context, baseline.LivePath, string) (baseline.AccessSample, error)
	UsePriorQuote(context.Context, baseline.LivePath, string, string) (baseline.AccessSample, error)
}

func captureTransitions(ctx context.Context, fixture traceMutations, access traceAccess, path baseline.LivePath) ([]transition, error) {
	type step struct {
		id, method string
		revision   uint64
	}
	steps := []step{
		{id: "initial"},
		{id: "suspend", method: "SuspendGrant", revision: 1},
		{id: "resume", method: "ResumeGrant", revision: 2},
		{id: "replace", method: "ReplaceGrant"},
		{id: "risk"},
		{id: "revoke", method: "RevokeGrant", revision: 3},
	}
	var trace []transition
	current := path
	var priorQuote string
	for _, step := range steps {
		trace = append(trace, transition{ID: step.id, Samples: []baseline.AccessSample{}})
		event := &trace[len(trace)-1]
		var mutation baseline.MutationObservation
		var err error
		switch step.id {
		case "risk":
			err = access.MarkRisk(ctx, current, 1, policy.RiskBlocked)
		case "replace":
			current, mutation, err = fixture.Replace(ctx, path)
		default:
			if step.method != "" {
				mutation, err = fixture.MutateAncestor(ctx, current, step.method, step.revision)
			}
		}
		if !mutation.SubmittedAt.IsZero() {
			event.Mutation = &mutation
		}
		if err != nil {
			return trace, event.fail("could not apply the transition", err)
		}
		if err := awaitView(ctx, access, current, mutation.Commit.Number); err != nil {
			return trace, event.fail("gateway view did not reach the required height", err)
		}
		if step.id == "replace" {
			old, err := access.Sample(ctx, path, "trace-replace-old")
			event.recordSample(old)
			if err != nil {
				return trace, event.fail("could not probe the replaced grant", err)
			}
			if priorQuote == "" {
				return trace, event.fail("prior actor quote missing", errors.New("initial decision has no quote ID"))
			}
			order, err := access.UsePriorQuote(ctx, current, "trace-replace-quote", priorQuote)
			event.recordSample(order)
			if err != nil {
				return trace, event.fail("could not probe the prior actor's quote", err)
			}
		}
		sample, err := access.Sample(ctx, current, "trace-"+step.id)
		event.recordSample(sample)
		if err != nil {
			return trace, event.fail("could not sample access after the transition", err)
		}
		if step.id == "initial" && sample.Decision != nil {
			priorQuote = sample.Decision.ResultID
		}
	}
	return trace, nil
}

func awaitView(ctx context.Context, access gatewayView, path baseline.LivePath, height uint64) error {
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	ticker := time.NewTicker(30 * time.Millisecond)
	defer ticker.Stop()
	for {
		view, err := access.View(ctx, path)
		if err == nil && view.Fabric != nil && uint64(view.Fabric.BlockNumber) >= height {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for gateway height %d: %w", height, errors.Join(ctx.Err(), err))
		case <-ticker.C:
		}
	}
}

// captureRound keeps requests flowing across the mutation and then marks the
// first application and adoption of its original block. Observers run concurrently.
func captureRound(ctx context.Context, fixture *baseline.LiveFixture, path baseline.LivePath, delta time.Duration, n int) (round, error) {
	measured := round{DeltaNs: delta.Nanoseconds(), Number: n}
	var mu sync.Mutex
	applied := map[uint64]fabric.BlockAppliedEvent{}
	adopted := map[uint64]fabric.AdoptEvent{}
	access, err := fixture.StartAccess(ctx, delta, func(_ string, _ time.Time, event any) {
		mu.Lock()
		defer mu.Unlock()
		switch event := event.(type) {
		case fabric.BlockAppliedEvent:
			applied[event.BlockNumber] = event
		case fabric.AdoptEvent:
			if previous, has := adopted[event.BlockNumber]; !has || event.AdoptedAt.Before(previous.AdoptedAt) {
				adopted[event.BlockNumber] = event
			}
		}
	})
	if err != nil {
		return measured, err
	}
	defer access.Close()
	if err := access.MarkRisk(ctx, path, 0, policy.RiskNormal); err != nil {
		return measured, err
	}
	if err := awaitView(ctx, access, path, 0); err != nil {
		return measured, err
	}
	before, err := access.Sample(ctx, path, "before-revocation")
	measured.Samples = append(measured.Samples, before)
	if err != nil || before.Code != "ALLOW" {
		return measured, errors.Join(fmt.Errorf("initial access code %s", before.Code), err)
	}
	stop := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		ticker := time.NewTicker(samplePeriod)
		defer ticker.Stop()
		for sampleNo := 0; ; sampleNo++ {
			select {
			case <-stop:
				done <- nil
				return
			case <-ctx.Done():
				done <- ctx.Err()
				return
			case <-ticker.C:
			}
			sample, err := access.Sample(ctx, path, fmt.Sprintf("revocation-%d", sampleNo))
			measured.Samples = append(measured.Samples, sample)
			if err != nil {
				done <- err
				return
			}
		}
	}()
	measured.Mutation, err = fixture.MutateAncestor(ctx, path, "RevokeGrant", 1)
	if err == nil {
		err = awaitView(ctx, access, path, measured.Mutation.Commit.Number)
	}
	close(stop)
	err = errors.Join(err, <-done)
	if err == nil {
		// awaitView returns after adoption. Drain the last in-flight
		// request before starting an explicit post-adoption sample.
		var after baseline.AccessSample
		after, err = access.Sample(ctx, path, "after-adoption")
		if !after.StartedAt.IsZero() {
			measured.Samples = append(measured.Samples, after)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	height := measured.Mutation.Commit.Number
	if event, has := applied[height]; has {
		measured.Applied = &event
	}
	for h, event := range adopted {
		if h >= height && (measured.Adopted == nil || event.AdoptedAt.Before(measured.Adopted.AdoptedAt)) {
			measured.Adopted = &event
		}
	}
	return measured, err
}

func traceCases(trace []transition) []runner.Case {
	expected := map[string][]string{
		"initial": {"ALLOW"}, "suspend": {protocol.ErrCodeAncestorInactive},
		"resume": {"ALLOW"}, "replace": {protocol.ErrCodeGrantInactive, domain.CodeQuoteScope, "ALLOW"},
		"risk": {protocol.ErrCodePolicyDenied}, "revoke": {protocol.ErrCodeAncestorInactive},
	}
	var cases []runner.Case
	for _, event := range trace {
		codes := expected[event.ID]
		matches := len(event.Samples) == len(codes)
		if matches {
			for i, sample := range event.Samples {
				matches = matches && sample.Code == codes[i]
			}
		}
		entry := runner.Case{ID: event.ID, Status: runner.Pass, Code: "TRANSITION_MATCH"}
		if event.Failure != "" {
			entry.Status, entry.Code = runner.Fail, "INCOMPLETE_TRANSITION"
		} else if !matches {
			entry.Status, entry.Code = runner.Fail, "TRANSITION_MISMATCH"
		}
		cases = append(cases, entry)
	}
	return cases
}
