package fabric

import (
	"bytes"
	"fmt"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestFabricReportsBackgroundFailureWithoutObserver(t *testing.T) {
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	online := &Online{View: View{Deployment: &Deployment{DeploymentID: "test-deployment"}}, Role: "probe"}
	online.emitFailure(t.Context(), "probe_error", fmt.Errorf("sending probe: %w", status.Error(codes.Unavailable, "private peer detail")))
	require.Contains(t, log.String(), `"event":"probe_error"`)
	require.Contains(t, log.String(), `"code":"Unavailable"`)
	require.Contains(t, log.String(), `"deploymentId":"test-deployment"`)
	require.NotContains(t, log.String(), "private peer detail")
}
