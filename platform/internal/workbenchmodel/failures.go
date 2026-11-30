package workbenchmodel

import (
	"context"

	"grad/protocol/registry"
)

// RunFailure describes an attempt that encountered a fault while updating a
// procurement or dispatch run. It carries no underlying error text.
type RunFailure struct {
	RunID string
	Stage string
	Code  string
}

// RunFailureReporter reports operational faults separately from a run's durable
// business disposition. Implementations must return promptly and may be called
// concurrently by independent run workers.
type RunFailureReporter func(context.Context, RunFailure)

// Report publishes the safe error class for a failed attempt while the worker
// is running. fallback must be a fixed code selected by the caller.
func (report RunFailureReporter) Report(ctx context.Context, runID, stage, fallback string, err error) {
	if report == nil || err == nil || ctx.Err() == context.Canceled {
		return
	}
	report(ctx, RunFailure{RunID: runID, Stage: stage, Code: FailureCode(err, fallback)})
}

// FailureCode projects an operational error into a known protocol code or a
// caller-selected fixed fallback without disclosing the error message.
func FailureCode(err error, fallback string) string {
	code := registry.CodeOf(err)
	if !registry.IsKnownCode(code) {
		return fallback
	}
	return code
}
