// Package runner owns reproducible experiment manifests and run directories.
package runner

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	agentconfig "grad/agent/config"
	"grad/experiments/harness"
)

// Experiment identifies an implementation-independent suite.
type Experiment struct {
	ID           string
	Directory    string
	analyzeEmpty bool
}

var suites = []Experiment{
	{ID: "Exp-1", Directory: "exp1_functional", analyzeEmpty: true},
	{ID: "Exp-2", Directory: "exp2_security"},
	{ID: "Exp-3", Directory: "exp3_dynamic", analyzeEmpty: true},
	{ID: "Exp-4", Directory: "exp4_performance", analyzeEmpty: true},
}

func Select(name string) (Experiment, error) {
	for _, suite := range suites {
		if strings.EqualFold(suite.ID, strings.TrimSpace(name)) {
			return suite, nil
		}
	}
	return Experiment{}, fmt.Errorf("unsupported experiment %q (expected Exp-1 through Exp-4)", name)
}

type Options struct {
	Experiment, Revision, InstanceDir, OutRoot, RunID, AgentConfig, Workbench string
	BasePort, Seed                                                            int
	PlanOnly, WorkspaceSUT, SyntheticModel                                    bool
}

type Invocation struct {
	Experiment
	Options
	Repository, RunDir string
	scanSecrets        *[]string
}

// ProtectSecrets adds runtime values to the export scan without persisting them.
func (run Invocation) ProtectSecrets(secrets ...string) {
	if run.scanSecrets != nil {
		*run.scanSecrets = append(*run.scanSecrets, secrets...)
	}
}

type Case struct {
	ID     string `json:"id" csv:"id"`
	Status string `json:"status" csv:"status"`
	Code   string `json:"code" csv:"code"`
}

const (
	Pass            = "pass"
	Fail            = "fail"
	UpstreamBlocked = "upstream_blocked"
)

type Driver func(context.Context, Invocation) ([]Case, error)

type Analyzer func(*harness.AnalysisInputs, string) error

type Manifest struct {
	RunID             string    `json:"runId"`
	Experiment        string    `json:"experiment"`
	SourceCommit      string    `json:"sourceCommit"`
	WorkspaceDirty    bool      `json:"workspaceDirty"`
	BinaryRevision    string    `json:"binaryRevision"`
	BinaryModified    bool      `json:"binaryModified"`
	BinarySHA256      string    `json:"binarySha256"`
	SourceSHA256      string    `json:"sourceSnapshotSha256"`
	RootTaskSHA256    string    `json:"rootTaskSha256"`
	Seed              int       `json:"seed"`
	GoVersion         string    `json:"goVersion"`
	Host              string    `json:"host"`
	StartedAt         time.Time `json:"startedAt"`
	FabricInstance    string    `json:"fabricInstance,omitempty"`
	ConfigSource      string    `json:"configSource,omitempty"`
	SyntheticModel    bool      `json:"syntheticModel,omitempty"`
	ClockResolutionNs int64     `json:"clockResolutionNs"`
}

const CasesFile = "cases.json"

func Run(ctx context.Context, opts Options, driver Driver) (string, error) {
	build, _ := debug.ReadBuildInfo()
	return run(ctx, opts, driver, build)
}

func run(ctx context.Context, opts Options, driver Driver, build *debug.BuildInfo) (string, error) {
	suite, err := Select(opts.Experiment)
	if err != nil {
		return "", err
	}
	root, err := harness.RepoRoot()
	if err != nil {
		return "", err
	}
	commit, dirty, err := harness.GitHeadRevision(root)
	if err != nil {
		return "", err
	}
	if err := verifyRevision(ctx, opts, root, commit, dirty); err != nil {
		return "", err
	}
	if err := verifyBuildRevision(build, commit, dirty); err != nil {
		return "", err
	}
	if opts.OutRoot == "" {
		opts.OutRoot = filepath.Join("experiments", suite.Directory, "runs")
	}
	if opts.RunID == "" {
		opts.RunID, err = harness.NewRunID()
		if err != nil {
			return "", err
		}
	}
	if opts.BasePort != 0 && (opts.BasePort < 1024 || opts.BasePort > 65526) {
		return "", errors.New("Fabric base port must be between 1024 and 65526")
	}
	if opts.InstanceDir != "" || opts.BasePort != 0 {
		opts.InstanceDir, err = harness.ValidateIsolatedInstance(root, opts.InstanceDir, opts.BasePort != 0)
		if err != nil {
			return "", err
		}
	}
	if suite.ID == "Exp-1" && opts.AgentConfig == "" {
		opts.AgentConfig = agentconfig.DefaultPath
	}
	if opts.AgentConfig != "" {
		opts.AgentConfig = rooted(root, opts.AgentConfig)
	}
	if opts.Workbench != "" {
		opts.Workbench = rooted(root, opts.Workbench)
	}
	runDir, err := harness.CreateRunDir(rooted(root, opts.OutRoot), opts.RunID)
	if err != nil {
		return "", err
	}
	manifest, err := prepareManifest(root, runDir, commit, dirty, suite, opts)
	if err != nil {
		return runDir, saveSetupFailure(runDir, opts.RunID, "could not prepare the run manifest", err)
	}
	manifest.BinaryRevision, manifest.BinaryModified = commit, dirty
	if err := harness.WriteJSON(filepath.Join(runDir, "manifest.json"), manifest); err != nil {
		return runDir, saveSetupFailure(runDir, opts.RunID, "could not write the run manifest", err)
	}
	conclusion := harness.RunConclusion{RunID: opts.RunID, Stage: "plan", Status: "PLANNED"}
	if opts.PlanOnly {
		return runDir, harness.WriteJSON(filepath.Join(runDir, "summary.json"), conclusion)
	}
	conclusion.Stage, conclusion.Status = "driver", "FAILED"
	var rows []Case
	var secrets []string
	if driver == nil {
		err = harness.RunFailure("driver", "experiment has no driver", fmt.Errorf("no driver for %s", suite.ID))
	} else {
		rows, err = driver(ctx, Invocation{Experiment: suite, Options: opts, Repository: root, RunDir: runDir, scanSecrets: &secrets})
	}
	if err == nil {
		err = validateCases(rows)
	}
	if err == nil {
		conclusion.Status = "PASS"
		for _, row := range rows {
			if row.Status != Pass {
				conclusion.Status = "FAILED"
				err = harness.RunFailure("case-validation", "one or more planned cases failed or were blocked", fmt.Errorf("case %s did not pass", row.ID))
				break
			}
		}
	}
	if rows == nil {
		rows = []Case{}
	}
	err = errors.Join(err, harness.RunFailure("case-evidence", "could not write the case records",
		harness.WriteJSON(filepath.Join(runDir, CasesFile), rows)))
	scan, scanErr := scanRunExports(runDir, opts.InstanceDir, secrets)
	conclusion.SecretScan = &scan
	// Report a scan failure as the terminal stage even when the driver
	// already returned a failure.
	if scanErr != nil {
		err = errors.Join(harness.RunFailure("secret-scan", "experiment export scan failed", scanErr), err)
	}
	if err != nil {
		conclusion.Status = "FAILED"
		conclusion.Stage, conclusion.Diagnostic = harness.FailureDiagnostic(err, "driver")
	}
	summaryErr := harness.WriteJSON(filepath.Join(runDir, "summary.json"), conclusion)
	return runDir, errors.Join(err, summaryErr)
}

var runScanProfile = harness.ScanProfile{PublicFiles: []string{
	"manifest.json", CasesFile, "driver-metadata.json", "workflows.json", "boundary_checks.csv",
	"dynamic-observations.json", "depth_samples.csv", "requests.csv", "order_checks.csv",
	"registry_writes.csv", "fabric.log",
}}

func scanRunExports(runDir, instanceDir string, secrets []string) (harness.SecretScanConclusion, error) {
	instanceSecrets, collectErr := harness.CollectInstanceSecrets(instanceDir)
	report, scanErr := runScanProfile.ScanExports(runDir, append(secrets, instanceSecrets...)...)
	if len(report.Findings) != 0 {
		scanErr = errors.Join(scanErr, fmt.Errorf("sensitive data detected in experiment exports: %s", report.Findings[0]))
	}
	err := errors.Join(collectErr, scanErr)
	return harness.SecretScanConclusion{Passed: err == nil, Files: report.Files, Findings: len(report.Findings)}, err
}

func saveSetupFailure(runDir, runID, reason string, err error) error {
	conclusion := harness.RunConclusion{RunID: runID, Stage: "manifest", Status: "FAILED", Diagnostic: reason}
	return errors.Join(err, harness.WriteJSON(filepath.Join(runDir, "summary.json"), conclusion))
}

func verifyRevision(ctx context.Context, opts Options, root, commit string, dirty bool) error {
	if opts.Revision != "" && opts.Revision != "HEAD" {
		cmd := exec.CommandContext(ctx, "git", "rev-parse", "--verify", "--end-of-options", opts.Revision+"^{commit}")
		cmd.Dir = root
		requested, err := cmd.Output()
		if err != nil || strings.TrimSpace(string(requested)) != commit {
			return fmt.Errorf("requested revision does not match the current checkout")
		}
	}
	if dirty && !opts.WorkspaceSUT {
		return fmt.Errorf("check out a clean revision or use --workspace-sut to record a dirty checkout")
	}
	return nil
}

// verifyBuildRevision verifies the running Go executable, independently of
// --revision, which selects the source checkout. Dirty workspace runs record
// both hashes, since Git's build stamp cannot attest to uncommitted bytes.
func verifyBuildRevision(build *debug.BuildInfo, commit string, dirty bool) error {
	settings := make(map[string]string)
	if build != nil {
		for _, setting := range build.Settings {
			settings[setting.Key] = setting.Value
		}
	}
	if settings["vcs"] != "git" || settings["vcs.revision"] == "" {
		return fmt.Errorf("experiment executable has no Git build revision; rebuild it with -buildvcs=true")
	}
	if settings["vcs.revision"] != commit || settings["vcs.modified"] != fmt.Sprint(dirty) {
		return fmt.Errorf("experiment executable was built from revision %s (modified=%s), checkout is %s (modified=%t); rebuild it from this checkout",
			settings["vcs.revision"], settings["vcs.modified"], commit, dirty)
	}
	return nil
}

func prepareManifest(root, runDir, commit string, dirty bool, suite Experiment, opts Options) (Manifest, error) {
	manifest := Manifest{
		RunID: opts.RunID, Experiment: suite.ID, SourceCommit: commit, WorkspaceDirty: dirty,
		Seed: opts.Seed, FabricInstance: opts.InstanceDir, GoVersion: runtime.Version(),
		Host: runtime.GOOS + "/" + runtime.GOARCH, StartedAt: time.Now().UTC(),
		ClockResolutionNs: harness.MeasureClockResolutionNs(2000), SyntheticModel: opts.SyntheticModel,
	}
	if opts.AgentConfig != "" {
		configSource, err := filepath.Rel(root, opts.AgentConfig)
		if err != nil {
			return manifest, fmt.Errorf("resolve Agent config source: %w", err)
		}
		manifest.ConfigSource = configSource
	}
	executable, err := os.Executable()
	if err != nil {
		return manifest, err
	}
	if manifest.BinarySHA256, err = harness.SHA256File(executable); err != nil {
		return manifest, err
	}
	if manifest.RootTaskSHA256, err = harness.SHA256File(filepath.Join(root, "mise.toml")); err != nil {
		return manifest, err
	}
	paths := map[string]bool{"go.work": true, "go.work.sum": true, "mise.toml": true,
		"protocol/contexts/vc-v2.json": true, "docs/IMPLEMENTATION.md": true,
		"apps/procurement/api/openapi.json": true, "infra/fabric/compose.yaml": true,
		"experiments/baseline/baseline.json": true,
		"experiments/README.md":              true, "experiments/实验计划.md": true, "experiments/验证用例.md": true,
	}
	for _, folder := range []string{"protocol", "chaincode", "framework", "apps/procurement", "agent", "experiments", "infra/fabric"} {
		if err := filepath.WalkDir(filepath.Join(root, folder), func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				switch entry.Name() {
				case "runs", "analysis", "evidence", "testdata":
					return filepath.SkipDir
				}
				return nil
			}
			switch filepath.Ext(entry.Name()) {
			case ".go", ".mod", ".sum", ".rego", ".sql", ".sh":
			default:
				return nil
			}
			relative, err := filepath.Rel(root, path)
			if err == nil {
				paths[filepath.ToSlash(relative)] = true
			}
			return err
		}); err != nil {
			return manifest, err
		}
	}
	snapshotPath := filepath.Join(runDir, "source.tar.gz")
	manifest.SourceSHA256, err = harness.BuildSourceSnapshot(root, snapshotPath, slices.Sorted(maps.Keys(paths)))
	if err != nil {
		return manifest, err
	}
	// A custom output root may put the new snapshot outside the Git ignore rules.
	exclusions, err := snapshotStatusExclusions(root, snapshotPath)
	if err != nil {
		return manifest, err
	}
	afterCommit, afterDirty, err := harness.GitHeadRevision(root, exclusions...)
	if err == nil && (afterCommit != commit || afterDirty != dirty) {
		err = errors.New("checkout changed while collecting the source snapshot")
	}
	return manifest, err
}

// snapshotStatusExclusions locates the generated snapshot as Git sees it,
// including when the output root is reached through a symlink.
func snapshotStatusExclusions(root, path string) ([]string, error) {
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	relative, err := filepath.Rel(root, path)
	if err != nil || !filepath.IsLocal(relative) {
		return nil, err
	}
	return []string{filepath.ToSlash(relative)}, nil
}

func validateCases(rows []Case) error {
	if len(rows) == 0 {
		return harness.RunFailure("case-validation", "driver produced no case records", errors.New("missing observations"))
	}
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		if row.ID == "" || seen[row.ID] || (row.Status != Pass && row.Status != Fail && row.Status != UpstreamBlocked) {
			return harness.RunFailure("case-validation", "driver produced an invalid or duplicate case", fmt.Errorf("invalid case record %q", row.ID))
		}
		seen[row.ID] = true
	}
	return nil
}

func rooted(root, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(root, filepath.FromSlash(path))
}

func Analyze(experiment, runDir, outDir string, analyzeSuite Analyzer) (string, error) {
	suite, err := Select(experiment)
	if err != nil {
		return "", err
	}
	root, err := harness.RepoRoot()
	if err != nil {
		return "", err
	}
	input, output, err := harness.OpenAnalysis(rooted(root, runDir), rooted(root, outDir))
	if err != nil {
		return "", err
	}
	var manifest Manifest
	read, err := input.JSON("manifest.json", &manifest)
	if err != nil {
		return "", err
	}
	if !read || manifest.Experiment != suite.ID || manifest.RunID == "" {
		return "", fmt.Errorf("run manifest must identify %s", suite.ID)
	}
	var conclusion harness.RunConclusion
	hasConclusion, err := input.JSON("summary.json", &conclusion)
	if err != nil {
		return "", err
	}
	if !hasConclusion {
		return "", fmt.Errorf("missing summary.json: final run status is unavailable")
	}
	if conclusion.RunID != manifest.RunID {
		return "", fmt.Errorf("summary.json run ID does not match manifest")
	}
	if conclusion.Status != "PASS" && conclusion.Status != "FAILED" {
		return "", fmt.Errorf("summary.json has no final run status: %q", conclusion.Status)
	}

	var rows []Case
	read, err = input.JSON(CasesFile, &rows)
	if err != nil {
		return "", err
	}
	noObservations := len(rows) == 0 && conclusion.Status == "FAILED" &&
		conclusion.Stage != "" && conclusion.Diagnostic != ""
	if !noObservations {
		if !read {
			return "", fmt.Errorf("missing %s", CasesFile)
		}
		if err := validateCases(rows); err != nil {
			return "", fmt.Errorf("read %s: %w", CasesFile, err)
		}
	}
	var suiteErr error
	if analyzeSuite != nil && (!noObservations || suite.analyzeEmpty) {
		suiteErr = analyzeSuite(input, output)
		if suiteErr != nil && conclusion.Status != "FAILED" {
			return "", suiteErr
		}
	}

	counts := map[string]int{Pass: 0, Fail: 0, UpstreamBlocked: 0}
	status := "PASS"
	for _, row := range rows {
		counts[row.Status]++
		if row.Status != Pass {
			status = "FAILED"
		}
	}
	if conclusion.Status == "FAILED" {
		status = conclusion.Status
	}
	if len(rows) > 0 {
		if err := harness.WriteCSV(filepath.Join(output, "cases.csv"), rows); err != nil {
			return "", err
		}
	}
	path := filepath.Join(output, "summary.json")
	err = harness.WriteJSON(path, struct {
		RunID      string                        `json:"runId"`
		Experiment string                        `json:"experiment"`
		Status     string                        `json:"status"`
		Stage      string                        `json:"stage,omitempty"`
		Diagnostic string                        `json:"diagnostic,omitempty"`
		Counts     map[string]int                `json:"counts"`
		Inputs     map[string]string             `json:"inputs"`
		SecretScan *harness.SecretScanConclusion `json:"secretScan,omitempty"`
	}{RunID: manifest.RunID, Experiment: suite.ID, Status: status, Stage: conclusion.Stage, Diagnostic: conclusion.Diagnostic,
		Counts: counts, Inputs: input.Hashes, SecretScan: conclusion.SecretScan})
	return path, errors.Join(err, suiteErr)
}
