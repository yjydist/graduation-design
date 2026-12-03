package harness

import (
	"context"
	"errors"
	"fmt"
)

type runFailure struct {
	stage  string
	reason string
	cause  error
}

func (f *runFailure) Error() string {
	return fmt.Sprintf("%s: %s: %v", f.stage, f.reason, f.cause)
}

func (f *runFailure) Unwrap() error { return f.cause }

// RunFailure marks a failure with a public stage and reason. Callers must use
// fixed descriptions or validated protocol fields here. The original error
// remains available to the caller, while archived summaries omit its text.
func RunFailure(stage, reason string, cause error) error {
	if cause == nil {
		return nil
	}
	return &runFailure{stage: stage, reason: reason, cause: cause}
}

// FailureDiagnostic extracts only text approved for the archived summary.
func FailureDiagnostic(err error, fallbackStage string) (stage, reason string) {
	var failure *runFailure
	if errors.As(err, &failure) {
		return failure.stage, failure.reason
	}
	switch {
	case errors.Is(err, context.Canceled):
		return fallbackStage, "execution cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return fallbackStage, "execution deadline exceeded"
	default:
		return fallbackStage, "unexpected failure without a structured diagnostic"
	}
}
