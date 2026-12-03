package node

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestServeHTTPCancelsBothListenersAndBackground(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	listenerAddr := func() string {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		addr := listener.Addr().String()
		require.NoError(t, listener.Close())
		return addr
	}
	fixtureTLS := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(fixtureTLS.Close)
	client := fixtureTLS.Client()
	t.Cleanup(client.CloseIdleConnections)
	public := &http.Server{Addr: listenerAddr()}
	internal := &http.Server{Addr: listenerAddr(), TLSConfig: fixtureTLS.TLS.Clone()}

	type requestOutcome struct {
		status int
		body   string
		err    error
	}
	type endpoint struct {
		server   *http.Server
		url      string
		started  chan struct{}
		response chan requestOutcome
	}
	routes := []*endpoint{
		{public, "http://" + public.Addr, make(chan struct{}, 1), make(chan requestOutcome, 1)},
		{internal, "https://" + internal.Addr, make(chan struct{}, 1), make(chan requestOutcome, 1)},
	}
	for _, route := range routes {
		mux := http.NewServeMux()
		mux.HandleFunc("GET /ready", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
		mux.HandleFunc("GET /active", func(w http.ResponseWriter, r *http.Request) {
			route.started <- struct{}{}
			<-r.Context().Done()
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, "drained")
		})
		route.server.Handler = mux
	}
	workerStopped := make(chan struct{})
	finished := make(chan struct{})
	var serveErr error
	go func() {
		defer close(finished)
		serveErr = serveHTTP(ctx, public, internal, func(ctx context.Context) {
			<-ctx.Done()
			close(workerStopped)
		})
	}()
	defer func() { cancel(); <-finished }()

	for _, route := range routes {
		require.Eventually(t, func() bool {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, route.url+"/ready", nil)
			if err != nil {
				return false
			}
			resp, err := client.Do(req)
			if err != nil {
				return false
			}
			_ = resp.Body.Close()
			return resp.StatusCode == http.StatusNoContent
		}, 2*time.Second, 20*time.Millisecond)
		// The client stays connected while the server's context is canceled.
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, route.url+"/active", nil)
		require.NoError(t, err)
		go func() {
			resp, err := client.Do(req)
			if err != nil {
				route.response <- requestOutcome{err: err}
				return
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			route.response <- requestOutcome{resp.StatusCode, string(body), err}
		}()
		select {
		case <-route.started:
		case <-ctx.Done():
			t.Fatal("request did not enter the server")
		}
	}
	cancel()
	deadline := time.After(3 * time.Second)
	for _, route := range routes {
		select {
		case response := <-route.response:
			require.NoError(t, response.err)
			require.Equal(t, http.StatusServiceUnavailable, response.status)
			require.Equal(t, "drained", response.body)
		case <-deadline:
			t.Fatal("request failed to drain")
		}
	}
	select {
	case <-finished:
		require.NoError(t, serveErr)
	case <-deadline:
		t.Fatal("server failed to stop")
	}
	select {
	case <-workerStopped:
	default:
		t.Fatal("server exited before the background worker stopped")
	}
}
