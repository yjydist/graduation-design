// Command fwctl deploys and operates a Fabric authorization registry.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"grad/framework/ledger"
	"grad/framework/storage/fabric"
	"grad/framework/storage/fabric/provision"
	"grad/protocol/registry"
)

type cliOptions struct {
	dir      string
	readOrg  string
	readRole string
	timeout  time.Duration
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := newRootCommand(os.Stdout, os.Stderr).ExecuteContext(ctx)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func newRootCommand(out, errOut io.Writer) *cobra.Command {
	dir := strings.TrimSpace(os.Getenv("FABRIC_INSTANCE"))
	if dir == "" {
		dir = filepath.Join(".local", "fabric")
	}
	opts := &cliOptions{dir: dir, timeout: 2 * time.Minute}
	cmd := &cobra.Command{
		Use:           "fwctl",
		Short:         "Deploy and operate a Fabric authorization registry",
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(_ *cobra.Command, _ []string) error {
			if opts.timeout <= 0 {
				return fmt.Errorf("--timeout must be positive")
			}
			return nil
		},
	}
	cmd.SetOut(out)
	cmd.SetErr(errOut)
	cmd.CompletionOptions.DisableDefaultCmd = true
	cmd.PersistentFlags().StringVar(&opts.dir, "dir", opts.dir, "Fabric instance directory (defaults to $FABRIC_INSTANCE or .local/fabric)")
	cmd.PersistentFlags().StringVar(&opts.readOrg, "read-org", "", "Organization of the pinned read Peer")
	cmd.PersistentFlags().StringVar(&opts.readRole, "read-role", "", "Enrollment used for reads and commit confirmation")
	cmd.PersistentFlags().DurationVar(&opts.timeout, "timeout", opts.timeout, "Overall command timeout")
	cmd.AddCommand(opts.deploy(), opts.check(), opts.inspect(), opts.invoke(), opts.operation())
	return cmd
}

func (opts *cliOptions) openInstance() (*fabric.Instance, error) {
	return fabric.OpenInstance(opts.dir, fabric.WithReadRole(opts.readOrg, opts.readRole))
}

// withView owns the command-time database and closes it after its caller
// returns, including when a signal or timeout cancels the command.
func (opts *cliOptions) withView(cmd *cobra.Command, run func(context.Context, *fabric.Instance, fabric.View) error) error {
	ctx, cancel := context.WithTimeout(cmd.Context(), opts.timeout)
	defer cancel()
	inst, err := opts.openInstance()
	if err != nil {
		return err
	}
	deployment, err := inst.LoadDeployment()
	if err != nil {
		return err
	}
	db, err := inst.Database(ctx)
	if err != nil {
		return err
	}
	defer db.Close()
	view, err := fabric.OpenView(ctx, db, deployment)
	if err != nil {
		return err
	}
	return run(ctx, inst, *view)
}

func (opts *cliOptions) deploy() *cobra.Command {
	var manifestPath, targetArch string
	var retry bool
	cmd := &cobra.Command{
		Use:   "deploy",
		Short: "Approve, commit, and initialize the Fabric registry chaincode",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var config provision.DeployOptions
			if manifestPath != "" {
				raw, err := readInput(manifestPath)
				if err != nil {
					return err
				}
				if err := registry.DecodeStrictJSONWithOptions(raw, &config, registry.StrictJSONOptions{AllowOmittedFields: true}); err != nil {
					return fmt.Errorf("decode deployment manifest: %w", err)
				}
			}
			config.RetryInit, config.TargetArch = retry, targetArch
			ctx, cancel := context.WithTimeout(cmd.Context(), opts.timeout)
			defer cancel()
			inst, err := opts.openInstance()
			if err != nil {
				return err
			}
			deployment, err := provision.Deploy(ctx, inst, config)
			if err != nil {
				return err
			}
			return writeJSON(cmd.OutOrStdout(), deployment)
		},
	}
	cmd.Flags().StringVar(&manifestPath, "manifest", "", "Initial approval JSON with resourceOwner, taskCreators, and optional roles and authModeRules")
	cmd.Flags().StringVar(&targetArch, "target-arch", "", "Linux target architecture of the chaincode binary")
	cmd.Flags().BoolVar(&retry, "retry-initialization", false, "Request a new initialization operation after a rejected unsigned attempt")
	return cmd
}

func (opts *cliOptions) check() *cobra.Command {
	var grant, probeRole string
	var interval, lifetime time.Duration
	cmd := &cobra.Command{
		Use:   "check",
		Short: "Read an online registry snapshot backed by an original liveness probe",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(probeRole) == "" || interval < 100*time.Millisecond || lifetime < interval {
				return fmt.Errorf("invalid probe configuration (role=%q interval=%s lifetime=%s)", probeRole, interval, lifetime)
			}
			return opts.withView(cmd, func(ctx context.Context, inst *fabric.Instance, view fabric.View) error {
				online := &fabric.Online{View: view, Instance: inst, Role: probeRole, Interval: interval, TimeLimit: lifetime}
				stop, err := online.Start(ctx)
				if err != nil {
					return err
				}
				defer stop()
				snapshot, err := online.WaitOnline(ctx, grant)
				if err != nil {
					return err
				}
				return writeJSON(cmd.OutOrStdout(), snapshot)
			})
		},
	}
	cmd.Flags().StringVar(&grant, "grant", "", "Target grant ID (omit for registry readiness)")
	cmd.Flags().StringVar(&probeRole, "probe-role", "c:User6", "Dedicated, approved probe enrollment")
	cmd.Flags().DurationVar(&interval, "probe-interval", registry.ProbeInterval, "Original liveness probe interval")
	cmd.Flags().DurationVar(&lifetime, "probe-lifetime", registry.ProbeLifetime, "Original liveness probe lifetime")
	return cmd
}

func (opts *cliOptions) inspect() *cobra.Command {
	var grant string
	var block int64
	cmd := &cobra.Command{
		Use:   "inspect",
		Short: "Reconstruct a historical registry snapshot at a locally applied block",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if block < 1 {
				return fmt.Errorf("--block must be at least 1")
			}
			return opts.withView(cmd, func(ctx context.Context, _ *fabric.Instance, view fabric.View) error {
				height := uint64(block)
				snapshot, err := view.RawSnapshot(ctx, grant, &height, nil, nil)
				if err != nil {
					return err
				}
				return writeJSON(cmd.OutOrStdout(), snapshot)
			})
		},
	}
	cmd.Flags().StringVar(&grant, "grant", "", "Target grant ID (omit for the registry bootstrap record)")
	cmd.Flags().Int64Var(&block, "block", -1, "Required positive Fabric block number")
	_ = cmd.MarkFlagRequired("block")
	return cmd
}

func (opts *cliOptions) invoke() *cobra.Command {
	var key, role, method, inputPath string
	cmd := &cobra.Command{
		Use:   "invoke",
		Short: "Submit or resume a durable registry operation under its original transaction ID",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(key) == "" || strings.TrimSpace(role) == "" ||
				strings.TrimSpace(method) == "" || strings.TrimSpace(inputPath) == "" {
				return fmt.Errorf("invoke requires --key, --role, --method, and --input")
			}
			raw, err := readInput(inputPath)
			if err != nil {
				return err
			}
			return opts.withView(cmd, func(ctx context.Context, inst *fabric.Instance, view fabric.View) error {
				journal := fabric.NewJournal(inst, view.DB, view.Deployment.DeploymentID)
				op, err := journal.SubmitOrResume(ctx, view.Deployment, key, role, method, raw)
				return writeOperation(cmd, op, err)
			})
		},
	}
	cmd.Flags().StringVar(&key, "key", "", "Durable operation key")
	cmd.Flags().StringVar(&role, "role", "", "Management enrollment")
	cmd.Flags().StringVar(&method, "method", "", "Registry chaincode method")
	cmd.Flags().StringVar(&inputPath, "input", "", "Path to registry input file")
	for _, name := range []string{"key", "role", "method", "input"} {
		_ = cmd.MarkFlagRequired(name)
	}
	return cmd
}

func (opts *cliOptions) operation() *cobra.Command {
	var key string
	cmd := &cobra.Command{
		Use:   "operation",
		Short: "Query or recover an existing durable registry operation",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(key) == "" {
				return fmt.Errorf("operation requires --key")
			}
			return opts.withView(cmd, func(ctx context.Context, inst *fabric.Instance, view fabric.View) error {
				journal := fabric.NewJournal(inst, view.DB, view.Deployment.DeploymentID)
				op, err := journal.QueryOrRecover(ctx, view.Deployment, key)
				return writeOperation(cmd, op, err)
			})
		},
	}
	cmd.Flags().StringVar(&key, "key", "", "Durable operation key")
	_ = cmd.MarkFlagRequired("key")
	return cmd
}

func readInput(path string) ([]byte, error) {
	input, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer input.Close()
	raw, err := io.ReadAll(io.LimitReader(input, registry.MaxJSONBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > registry.MaxJSONBytes {
		return nil, registry.Reject(registry.ErrCodePayloadTooLarge)
	}
	return raw, nil
}

func writeJSON(w io.Writer, value any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(value)
}

// writeOperation keeps signed envelopes and remote error messages inside the
// journal. It writes only the operation's original commit evidence.
func writeOperation(cmd *cobra.Command, op *fabric.Operation, commandErr error) error {
	if op == nil {
		return commandErr
	}
	report := struct {
		Key         string                 `json:"operationKey"`
		TxID        string                 `json:"txId"`
		Stage       string                 `json:"stage"`
		Status      string                 `json:"status"`
		FailureCode *string                `json:"failureCode"`
		Commit      *ledger.CommitEvidence `json:"commit,omitempty"`
	}{
		Key: op.Key, TxID: op.TxID, Stage: op.Stage, Status: op.Status,
		FailureCode: op.FailureCode, Commit: op.Commit,
	}
	if commandErr != nil {
		return errors.Join(commandErr, writeJSON(cmd.ErrOrStderr(), report))
	}
	return writeJSON(cmd.OutOrStdout(), report)
}
