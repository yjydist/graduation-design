package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"grad/platform/bootstrap"
	"grad/platform/bootstrap/prepare"
)

func main() {
	if err := executeWithSignals(newCommand().ExecuteContext); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// executeWithSignals shares process cancellation across the server and workers.
func executeWithSignals(execute func(context.Context) error) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return execute(ctx)
}

func newCommand() *cobra.Command {
	var config string
	cmd := &cobra.Command{
		Use:           "workbench",
		Short:         "Run one domain's browser workbench",
		Args:          cobra.NoArgs,
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return serve(cmd.Context(), config)
		},
	}
	cmd.CompletionOptions.DisableDefaultCmd = true
	cmd.Flags().StringVar(&config, "config", "", "Path to local domain JSON configuration")
	_ = cmd.MarkFlagRequired("config")

	var fabricPath, output string
	prepare := &cobra.Command{
		Use:   "prepare",
		Short: "Provision an isolated Fabric deployment for the three workbenches",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return prepare.PrepareWorkbench(cmd.Context(), fabricPath, output)
		},
	}
	prepare.Flags().StringVar(&fabricPath, "fabric", "", "Directory of the running isolated Fabric deployment")
	prepare.Flags().StringVar(&output, "output", "", "Directory for per-domain configuration and secrets")
	_ = prepare.MarkFlagRequired("fabric")
	_ = prepare.MarkFlagRequired("output")
	cmd.AddCommand(prepare)
	return cmd
}

func serve(ctx context.Context, config string) error {
	app, err := bootstrap.StartWorkbench(ctx, config)
	if err != nil {
		return err
	}
	defer app.Close()
	return serveWorkbench(ctx, app)
}

func serveWorkbench(ctx context.Context, app *bootstrap.Workbench) error {
	if app == nil || app.Browser == nil || app.BrowserAddr == "" {
		return errors.New("browser handler and listener address are required")
	}

	requestCtx, cancelRequests := context.WithCancel(ctx)
	defer cancelRequests()
	listeners := []workbenchListener{
		{name: "browser", server: newHTTPServer(requestCtx, app.BrowserAddr, app.Browser, 60*time.Second)},
	}
	if app.InternalAddr != "" {
		if app.Internal == nil || app.InternalTLS == nil || app.InternalTLS.ClientAuth != tls.RequireAndVerifyClientCert {
			return errors.New("the internal listener requires mutually authenticated TLS")
		}
		internal := newHTTPServer(requestCtx, app.InternalAddr, app.Internal, 35*time.Second)
		internal.TLSConfig = app.InternalTLS
		listeners = append(listeners, workbenchListener{name: "internal", server: internal})
	}

	var listenErr error
	var config net.ListenConfig
	for i := range listeners {
		entry := &listeners[i]
		listener, err := config.Listen(ctx, "tcp", entry.server.Addr)
		if err != nil {
			listenErr = errors.Join(listenErr, fmt.Errorf("%s listener: %w", entry.name, err))
			continue
		}
		entry.listener = listener
		defer listener.Close()
	}
	if listenErr != nil {
		return listenErr
	}

	serveErrors := make(chan error, len(listeners))
	for _, entry := range listeners {
		slog.InfoContext(ctx, "workbench listener starting", "listener", entry.name, "address", entry.listener.Addr().String())
		go func() {
			serveErrors <- entry.serve()
		}()
	}

	var err error
	remaining := len(listeners)
	select {
	case err = <-serveErrors:
		remaining--
	case <-ctx.Done():
	}
	// Signal active handlers to unwind their I/O before releasing app resources.
	cancelRequests()

	shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	slog.InfoContext(shutdown, "workbench shutdown started")
	shutdownErrors := make(chan error, len(listeners))
	for _, entry := range listeners {
		go func() {
			shutdownErrors <- entry.shutdown(shutdown)
		}()
	}
	for range listeners {
		err = errors.Join(err, <-shutdownErrors)
	}
	for range remaining {
		err = errors.Join(err, <-serveErrors)
	}

	if err != nil {
		slog.ErrorContext(shutdown, "workbench stopped with errors", "error", err)
	} else {
		slog.InfoContext(shutdown, "workbench stopped")
	}
	return err
}

type workbenchListener struct {
	name     string
	server   *http.Server
	listener net.Listener
}

func (l workbenchListener) serve() error {
	var err error
	if l.server.TLSConfig == nil {
		err = l.server.Serve(l.listener)
	} else {
		err = l.server.ServeTLS(l.listener, "", "")
	}
	if err == nil || errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return fmt.Errorf("%s server: %w", l.name, err)
}

func (l workbenchListener) shutdown(ctx context.Context) error {
	if err := l.server.Shutdown(ctx); err != nil {
		return fmt.Errorf("%s shutdown: %w", l.name, errors.Join(err, l.server.Close()))
	}
	return nil
}

func newHTTPServer(ctx context.Context, addr string, handler http.Handler, writeTimeout time.Duration) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    32 << 10,
	}
}
