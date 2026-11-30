package bootstrap

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"

	"grad/platform/internal/workbenchmodel"
	"grad/protocol/registry"
)

func TestWorkbenchLogsSafeBackgroundFailureCodes(t *testing.T) {
	t.Parallel()
	var log bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&log, nil))
	fault := errors.New("private remote error detail")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	report := workbenchRunFailures(logger)
	report.Report(ctx, "procurement-1", "delegate_model", "MODEL_REQUEST_FAILED", fault)
	require.Contains(t, log.String(), `"runId":"procurement-1"`)
	require.Contains(t, log.String(), `"code":"MODEL_REQUEST_FAILED"`)

	attempts := 0
	runWorkbenchWorker(ctx, logger, func(context.Context) error {
		attempts++
		if attempts == 1 {
			return fault
		}
		cancel()
		return nil
	})
	require.Equal(t, 2, attempts)
	require.Contains(t, log.String(), `"code":"`+registry.ErrCodeStateUnavailable+`"`)
	require.NotContains(t, log.String(), fault.Error())
	require.Equal(t, registry.ErrCodeStateChanged, workbenchmodel.FailureCode(registry.Reject(registry.ErrCodeStateChanged), "fallback"))
}
