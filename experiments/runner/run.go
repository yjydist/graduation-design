package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"grad/experiments/e1"
	"grad/experiments/harness"
)

type dependencies struct {
	RepoRoot      string
	ModelEnvFile  string
	RunCommand    func(context.Context, string, []string, string, string, ...string) error
	Network       func(context.Context, string, string, string, int, string) error
	GitResolve    func(context.Context, string, string) (string, error)
	GitWorkspace  func(string) (string, bool, error)
	ArchiveCommit func(context.Context, string, string, string) error
	LookupEnv     func(string) (string, bool)
}

func (deps *dependencies) applyDefaults() {
	if deps.RunCommand == nil {
		deps.RunCommand = runCommand
	}
	if deps.Network == nil {
		deps.Network = harness.FabricNetworkCmd
	}
	if deps.GitResolve == nil {
		deps.GitResolve = gitResolveCommit
	}
	if deps.GitWorkspace == nil {
		deps.GitWorkspace = harness.GitHeadRevision
	}
	if deps.ArchiveCommit == nil {
		deps.ArchiveCommit = harness.ExportGitWorktree
	}
	if deps.LookupEnv == nil {
		deps.LookupEnv = os.LookupEnv
	}
}

type formalRun struct {
	opts           Options
	deps           dependencies
	repoRoot       string
	instanceDir    string
	runDir         string
	workDir        string
	buildDir       string
	sourcePatterns []string
	plan           RunPlan
	manifest       Manifest
	summary        Summary
	stage          string
	model          *e1.ModelMetadata
	apiKey         string
	secrets        []string
}

// Run prepares, acquires and finalizes an isolated experiment. After creating
// its run directory, it returns the path even if acquisition or cleanup fails.
func Run(ctx context.Context, opts Options) (*Result, error) {
	return execute(ctx, opts, dependencies{})
}

func execute(ctx context.Context, opts Options, deps dependencies) (*Result, error) {
	deps.applyDefaults()
	opts.Experiment = strings.ToUpper(strings.TrimSpace(opts.Experiment))
	if opts.Experiment != "E1" && opts.Experiment != "E6" {
		return nil, fmt.Errorf("experiment must be E1 or E6, got %q", opts.Experiment)
	}
	if opts.WorkspaceSUT && opts.Revision != "" && opts.Revision != "HEAD" {
		return nil, fmt.Errorf("--workspace-sut cannot be combined with explicit --revision %q", opts.Revision)
	}
	if opts.Revision == "" {
		opts.Revision = "HEAD"
	}

	repoRoot := deps.RepoRoot
	if repoRoot == "" {
		var err error
		repoRoot, err = harness.RepoRoot()
		if err != nil {
			return nil, fmt.Errorf("locate repository root: %w", err)
		}
	}
	if opts.BasePort < 1024 || opts.BasePort > 60000 {
		return nil, fmt.Errorf("base port must be between 1024 and 60000, got %d", opts.BasePort)
	}
	instanceDir, err := harness.ValidateIsolatedInstance(repoRoot, opts.InstanceDir, true)
	if err != nil {
		return nil, err
	}
	sourceCommit, err := deps.GitResolve(ctx, repoRoot, opts.Revision)
	if err != nil {
		return nil, fmt.Errorf("resolve revision %q: %w", opts.Revision, err)
	}
	workspaceCommit, workspaceDirty, err := deps.GitWorkspace(repoRoot)
	if err != nil {
		return nil, fmt.Errorf("inspect workspace git state: %w", err)
	}
	run := &formalRun{opts: opts, deps: deps, repoRoot: repoRoot, instanceDir: instanceDir, stage: "plan"}
	if err := run.planExperiment(); err != nil {
		return nil, err
	}

	outRoot := opts.OutRoot
	if outRoot == "" {
		outRoot = filepath.Join(repoRoot, "experiments", strings.ToLower(opts.Experiment), "runs")
	} else if !filepath.IsAbs(outRoot) {
		outRoot = filepath.Join(repoRoot, outRoot)
	}
	runID := strings.TrimSpace(opts.RunID)
	if runID == "" {
		runID, err = harness.NewRunID()
		if err != nil {
			return nil, err
		}
	}
	run.runDir, err = harness.CreateRunDir(outRoot, runID)
	if err != nil {
		return nil, err
	}

	started := time.Now().UTC()
	run.manifest = Manifest{
		RunIdentity:   harness.RunIdentity{RunID: runID, SourceCommit: sourceCommit},
		SchemaVersion: "grad-experiment-manifest-v2", Experiment: opts.Experiment,
		DriverType: run.plan.DriverType, Configuration: run.plan.Configuration, AuthorizationModes: run.plan.AuthorizationModes,
		Plan: run.plan, Seed: run.plan.Seed, StartedAt: started, Status: statusInitialized, Stage: run.stage,
		Instance: instanceDir, BasePort: opts.BasePort, Host: runtime.GOOS + "/" + runtime.GOARCH,
		Go: runtime.Version(), Clock: "host-utc-unix-ns and per-process monotonic ns", LLM: run.model,
	}
	run.summary = Summary{
		RunConclusion: harness.RunConclusion{RunID: runID, Status: statusIncomplete, Stage: run.stage},
		Experiment:    opts.Experiment, StartedAt: started, PlannedCount: len(run.plan.Items),
	}
	if err := run.snapshot(workspaceCommit, workspaceDirty); err != nil {
		return run.finish(ctx, err)
	}
	if opts.PlanOnly {
		return run.finish(ctx, nil)
	}

	run.summary.MissingItems = missingItems(run.plan.Items, "run initialized; execution not started")
	run.summary.MissingCount = len(run.summary.MissingItems)
	if err := run.save(); err != nil {
		return run.finish(ctx, err)
	}
	return run.finish(ctx, run.acquire(ctx))
}

func (run *formalRun) save() error {
	run.manifest.Stage = run.stage
	return errors.Join(
		harness.WriteJSON(filepath.Join(run.runDir, "manifest.json"), run.manifest),
		harness.WriteJSON(filepath.Join(run.runDir, "summary.json"), run.summary),
	)
}
