package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"grad/agent/config"
	"grad/agent/doctor"
	agentruntime "grad/agent/runtime"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	usage := func() {
		fmt.Fprintln(stdout, "Usage: grad-agent <worker|serve|doctor> [options]")
		fmt.Fprintln(stdout, "  worker  Claim and execute tasks using an actor's MCP token")
		fmt.Fprintln(stdout, "  serve   Serve the workspace's assistant callback")
		fmt.Fprintln(stdout, "  doctor  Check model tool calling and MCP authentication")
	}
	if len(args) == 0 {
		usage()
		return errors.New("missing grad-agent subcommand")
	}
	command := args[0]
	switch command {
	case "-h", "--help", "help":
		usage()
		return nil
	case "worker", "serve", "doctor":
	default:
		usage()
		return errors.New("unknown grad-agent subcommand")
	}

	flags := flag.NewFlagSet("grad-agent "+command, flag.ContinueOnError)
	flags.SetOutput(stderr)
	configPath := flags.String("config", config.DefaultPath, "Agent YAML configuration path")
	var role, address string
	var runPrompt agentruntime.RunPrompt
	var interval time.Duration
	var jsonLogs, workerReady bool
	var prepared, a1MCP, b1MCP, cMCP string
	if command == "serve" {
		flags.StringVar(&address, "listen", "127.0.0.1:8080", "assistant HTTP listen address")
		role = "assistant"
	} else {
		flags.StringVar(&role, "role", "a1", "MCP role (a1, b1 or b2)")
	}
	if command == "worker" {
		flags.DurationVar(&interval, "poll-interval", 2*time.Second, "time between task claims")
		flags.StringVar(&runPrompt.RunID, "prompt-run-id", "", "run ID for a custom system prompt")
		flags.StringVar(&runPrompt.SystemPrompt, "run-system-prompt", "", "system prompt for the specified run only")
		flags.BoolVar(&jsonLogs, "json-logs", false, "emit worker status as JSON lines on stderr")
	}
	if command == "doctor" {
		flags.BoolVar(&workerReady, "worker-ready", false, "check the actor's MCP connection and claim_task scope without calling a model")
		flags.StringVar(&prepared, "prepare-service-configs", "", "resolve local profiles into a private deployment directory without network checks")
		flags.StringVar(&a1MCP, "mcp-a1", "", "orchestrator-provided A1 MCP URL")
		flags.StringVar(&b1MCP, "mcp-b1", "", "orchestrator-provided B-domain MCP URL")
		flags.StringVar(&cMCP, "mcp-c", "", "orchestrator-provided C-domain MCP URL")
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() > 0 {
		return errors.New("unexpected grad-agent positional arguments")
	}
	if command != "serve" && role != "a1" && role != "b1" && role != "b2" {
		return errors.New("MCP role must be a1, b1 or b2")
	}
	if command == "worker" && interval <= 0 {
		return errors.New("poll-interval must be positive")
	}

	if command == "doctor" {
		provided := make(map[string]bool)
		flags.Visit(func(f *flag.Flag) { provided[f.Name] = true })
		if !provided["prepare-service-configs"] && (provided["mcp-a1"] || provided["mcp-b1"] || provided["mcp-c"]) {
			return errors.New("--mcp-* flags require --prepare-service-configs")
		}
		if provided["prepare-service-configs"] && strings.TrimSpace(prepared) == "" {
			return errors.New("--prepare-service-configs requires an output directory")
		}
		if workerReady && provided["prepare-service-configs"] {
			return errors.New("--worker-ready and --prepare-service-configs cannot be combined")
		}
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	if prepared != "" {
		return cfg.PrepareServiceConfigs(prepared, a1MCP, b1MCP, cMCP)
	}
	if workerReady {
		endpoint, err := cfg.Endpoint(role)
		if err != nil {
			return fmt.Errorf("check MCP configuration: %w", err)
		}
		probe, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		return agentruntime.CheckWorkerMCP(probe, endpoint)
	}
	model, err := cfg.Model(role)
	if err != nil {
		return fmt.Errorf("check LLM configuration: %w", err)
	}
	if command == "serve" {
		endpoints, err := cfg.AssistantEndpoints()
		if err != nil {
			return fmt.Errorf("check assistant configuration: %w", err)
		}
		handler, err := agentruntime.NewAssistant(model, endpoints, nil)
		if err != nil {
			return err
		}
		return serve(ctx, address, handler)
	}

	endpoint, err := cfg.Endpoint(role)
	if err != nil {
		return fmt.Errorf("check MCP configuration: %w", err)
	}
	if command == "doctor" {
		report, err := doctor.Run(ctx, model, endpoint)
		fmt.Fprintln(stdout, "LLM", report.Model)
		fmt.Fprintln(stdout, "MCP", report.MCP)
		return err
	}
	worker := agentruntime.Worker{Role: role, Endpoint: endpoint, Model: model, Interval: interval, RunPrompt: runPrompt}
	if jsonLogs {
		worker.Logger = slog.New(slog.NewJSONHandler(stderr, nil))
	}
	return worker.Run(ctx)
}

func serve(ctx context.Context, address string, handler http.Handler) error {
	const requestTimeout = 2 * time.Minute
	server := &http.Server{
		Addr: address,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Keep the handler attached to the server until its MCP and model
			// calls have unwound, including during shutdown.
			call, cancel := context.WithTimeout(r.Context(), requestTimeout)
			defer cancel()
			handler.ServeHTTP(w, r.WithContext(call))
		}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      requestTimeout + 10*time.Second,
		IdleTimeout:       time.Minute,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	done := make(chan error, 1)
	go func() { done <- server.ListenAndServe() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			slog.Warn("assistant graceful shutdown did not drain", "error", err)
			return server.Close()
		}
		return nil
	}
}
