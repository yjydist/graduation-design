package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"grad/platform/bootstrap"
)

func TestWorkbenchSignalDrainsInflightWork(t *testing.T) {
	t.Parallel()
	const childAddr = "GRAD_TEST_WORKBENCH_SIGNAL_ADDR"
	if addr := os.Getenv(childAddr); addr != "" {
		require.NoError(t, executeWithSignals(func(ctx context.Context) error {
			workerCtx, stopWorker := context.WithCancel(ctx)
			workerDone := make(chan struct{})
			go func() {
				defer close(workerDone)
				<-workerCtx.Done()
				if ctx.Err() != nil {
					fmt.Println("worker drained after process signal")
				}
			}()
			defer func() {
				stopWorker()
				<-workerDone
			}()
			mux := http.NewServeMux()
			mux.HandleFunc("GET /ready", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			})
			mux.HandleFunc("GET /inflight", func(w http.ResponseWriter, r *http.Request) {
				_, _ = fmt.Fprintln(w, "started")
				w.(http.Flusher).Flush()
				<-r.Context().Done()
				_, _ = fmt.Fprintln(w, "drained")
			})
			return serveWorkbench(ctx, &bootstrap.Workbench{BrowserAddr: addr, Browser: mux})
		}))
		return
	}

	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	addr := reserveLoopbackAddr(t)
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWorkbenchSignalDrainsInflightWork$")
	child.Env = append(os.Environ(), childAddr+"="+addr)
	var log bytes.Buffer
	child.Stdout, child.Stderr = &log, &log
	require.NoError(t, child.Start())
	defer func() {
		if child.ProcessState == nil {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	}()

	client := &http.Client{Timeout: 4 * time.Second}
	defer client.CloseIdleConnections()
	require.Eventually(t, func() bool {
		resp, err := client.Get("http://" + addr + "/ready")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusNoContent
	}, 3*time.Second, 20*time.Millisecond)

	response, err := client.Get("http://" + addr + "/inflight")
	require.NoError(t, err)
	defer response.Body.Close()
	body := bufio.NewScanner(response.Body)
	require.True(t, body.Scan())
	require.Equal(t, "started", body.Text())
	require.NoError(t, child.Process.Signal(syscall.SIGTERM))
	require.True(t, body.Scan(), "active handler failed to drain: %v", body.Err())
	require.Equal(t, "drained", body.Text())
	err = child.Wait()
	require.NoError(t, err, log.String())
	require.Contains(t, log.String(), "worker drained after process signal")
}
