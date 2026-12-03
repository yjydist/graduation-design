package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"grad/experiments/baseline"
	"grad/experiments/exp1_functional"
	"grad/experiments/exp2_security"
	"grad/experiments/exp3_dynamic"
	"grad/experiments/exp4_performance"
	"grad/experiments/runner"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cmd := newRootCmd()
	if err := cmd.ExecuteContext(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "exp",
		Short:         "Unified experiment CLI for baseline, Exp-1 through Exp-4, and offline analysis",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddCommand(
		newBaselineCmd(),
		newRunCmd(),
		newAnalyzeCmd(),
	)
	return root
}

func newBaselineCmd() *cobra.Command {
	var opts baseline.Options
	cmd := &cobra.Command{
		Use:   "baseline",
		Short: "Run the three-group (C0/B0/B1) paired procurement baseline",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			res, err := baseline.Run(cmd.Context(), opts)
			if res != nil {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				err = errors.Join(err, enc.Encode(res))
			}
			return err
		},
	}
	cmd.Flags().StringVar(&opts.Dir, "dir", "", "isolated Fabric instance directory")
	cmd.Flags().StringVar(&opts.C0Database, "c0-database", "", "new PostgreSQL database name for C0 (baseline_*)")
	cmd.Flags().StringVar(&opts.OutDir, "out", "", "new output directory for baseline evidence")
	cmd.Flags().IntVar(&opts.Seed, "seed", baseline.DefaultSeed, "paired fixture seed")
	cmd.Flags().DurationVar(&opts.RequestTimeout, "request-timeout", baseline.DefaultRequestTimeout, "timeout per wallet action")
	cmd.Flags().DurationVar(&opts.Timeout, "timeout", baseline.DefaultTimeout, "total preparation and execution timeout")
	return cmd
}

func newRunCmd() *cobra.Command {
	var opts runner.Options
	cmd := &cobra.Command{
		Use:   "run",
		Short: "Run Exp-1 through Exp-4 in an isolated environment",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().Changed("port") && opts.BasePort == 0 {
				return fmt.Errorf("Fabric base port must be between 1024 and 65526")
			}
			suite, err := runner.Select(opts.Experiment)
			if err != nil {
				return err
			}
			var driver runner.Driver
			switch suite.ID {
			case "Exp-1":
				driver = exp1functional.Run
			case "Exp-2":
				driver = exp2security.Run
			case "Exp-3":
				driver = exp3dynamic.Run
			case "Exp-4":
				driver = exp4performance.Run
			}
			res, err := runner.Run(cmd.Context(), opts, driver)
			if res != "" {
				_, writeErr := fmt.Fprintln(cmd.OutOrStdout(), res)
				err = errors.Join(err, writeErr)
			}
			return err
		},
	}
	cmd.Flags().StringVar(&opts.Experiment, "experiment", "", "experiment identifier (Exp-1 through Exp-4)")
	cmd.Flags().StringVar(&opts.Revision, "revision", "HEAD", "verify the current checkout matches this Git revision")
	cmd.Flags().StringVar(&opts.InstanceDir, "instance", "", "new isolated Fabric instance directory")
	cmd.Flags().IntVar(&opts.BasePort, "port", 0, "base TCP port for isolated Fabric network")
	cmd.Flags().StringVar(&opts.OutRoot, "out-root", "", "optional override for runs root directory")
	cmd.Flags().StringVar(&opts.RunID, "run-id", "", "optional explicit run ID (must not already exist)")
	cmd.Flags().IntVar(&opts.Seed, "seed", baseline.DefaultSeed, "paired experiment seed")
	cmd.Flags().StringVar(&opts.Workbench, "workbench", "", "private JSON setup for an isolated workbench with pinned deploymentId and backendSha256")
	cmd.Flags().StringVar(&opts.AgentConfig, "agent-config", "", "Agent YAML configuration (defaults to .local/agent.yaml)")
	cmd.Flags().BoolVar(&opts.SyntheticModel, "synthetic-model", false, "label model responses as synthetic fixture output")
	cmd.Flags().BoolVar(&opts.PlanOnly, "plan-only", false, "write initial manifest and source snapshot then stop before build")
	cmd.Flags().BoolVar(&opts.WorkspaceSUT, "workspace-sut", false, "allow a dirty checkout and record the actual source snapshot")
	return cmd
}

func newAnalyzeCmd() *cobra.Command {
	var exp, runDir, outDir string
	cmd := &cobra.Command{
		Use:   "analyze",
		Short: "Recompute experiment results offline from a read-only run directory",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(exp) == "" || strings.TrimSpace(runDir) == "" || strings.TrimSpace(outDir) == "" {
				return fmt.Errorf("experiment, run-dir and out are required")
			}
			suite, err := runner.Select(exp)
			if err != nil {
				return err
			}
			var analyzer runner.Analyzer
			switch suite.ID {
			case "Exp-1":
				analyzer = exp1functional.Analyze
			case "Exp-2":
				analyzer = exp2security.Analyze
			case "Exp-3":
				analyzer = exp3dynamic.Analyze
			case "Exp-4":
				analyzer = exp4performance.Analyze
			}
			output, err := runner.Analyze(exp, runDir, outDir, analyzer)
			if err == nil {
				_, err = fmt.Fprintln(cmd.OutOrStdout(), output)
			}
			return err
		},
	}
	cmd.Flags().StringVar(&exp, "experiment", "", "experiment identifier (Exp-1 through Exp-4)")
	cmd.Flags().StringVar(&runDir, "run-dir", "", "raw run directory to analyze (read-only)")
	cmd.Flags().StringVar(&outDir, "out", "", "derived output directory (must be outside raw run-dir)")
	return cmd
}
