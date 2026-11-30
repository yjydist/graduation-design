package runner

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"grad/experiments/harness"
)

const sourceArchive = "driver-source.tar.gz"

func (run *formalRun) snapshot(workspaceCommit string, dirty bool) error {
	archive := filepath.Join(run.runDir, sourceArchive)
	digest, err := harness.BuildSourceSnapshot(run.repoRoot, archive, run.sourcePatterns)
	if err != nil {
		return fmt.Errorf("create source snapshot: %w", err)
	}
	files := map[string]string{}
	var included []string
	if err := readSources(archive, func(name string, contents []byte) error {
		files[name] = harness.SHA256Bytes(contents)
		included = append(included, name)
		return nil
	}); err != nil {
		return fmt.Errorf("inspect source snapshot: %w", err)
	}
	slices.Sort(included)
	run.manifest.Snapshot = &SourceSnapshot{
		WorkspaceCommit: workspaceCommit, WorkspaceDirty: dirty, ArchiveFile: sourceArchive,
		ArchiveSHA256: digest, IncludedFiles: included,
	}
	run.manifest.FileSHA256 = files
	return nil
}

func readSources(archive string, read func(string, []byte) error) (readErr error) {
	file, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer func() { readErr = errors.Join(readErr, file.Close()) }()
	compressed, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	defer func() { readErr = errors.Join(readErr, compressed.Close()) }()
	entries := tar.NewReader(compressed)
	for {
		entry, err := entries.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if entry.Typeflag != tar.TypeReg {
			return fmt.Errorf("unexpected snapshot entry %q", entry.Name)
		}
		contents, err := io.ReadAll(entries)
		if err != nil {
			return err
		}
		if err := read(entry.Name, contents); err != nil {
			return err
		}
	}
}

func (run *formalRun) prepareBuild(ctx context.Context, experiment string) error {
	cacheDir := filepath.Join(run.repoRoot, ".local")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return err
	}
	var err error
	run.workDir, err = os.MkdirTemp(cacheDir, experiment+"-build.")
	if err != nil {
		return err
	}
	if run.opts.WorkspaceSUT {
		run.buildDir = run.repoRoot
		run.manifest.SUTSource = "workspace"
		return nil
	}

	run.buildDir = run.workDir
	run.manifest.SUTSource = "git-archive"
	if err := run.deps.ArchiveCommit(ctx, run.repoRoot, run.manifest.SourceCommit, run.buildDir); err != nil {
		return fmt.Errorf("export commit %s: %w", run.manifest.SourceCommit, err)
	}

	experimentDir := path.Join("experiments", experiment)
	harnessDir := "experiments/harness"
	for _, dir := range []string{harnessDir, experimentDir} {
		if err := os.RemoveAll(filepath.Join(run.buildDir, filepath.FromSlash(dir))); err != nil {
			return err
		}
	}
	found := map[string]bool{}
	archive := filepath.Join(run.runDir, sourceArchive)
	digest, err := harness.SHA256File(archive)
	if err != nil {
		return err
	}
	if digest != run.manifest.Snapshot.ArchiveSHA256 {
		return fmt.Errorf("recorded driver snapshot changed before build")
	}
	if err := readSources(archive, func(name string, contents []byte) error {
		switch path.Dir(name) {
		case harnessDir, experimentDir, path.Join(experimentDir, "driver"):
			if path.Ext(name) != ".go" {
				return nil
			}
		default:
			if name != "experiments/go.mod" && name != "experiments/go.sum" {
				return nil
			}
		}
		if run.manifest.FileSHA256[name] != harness.SHA256Bytes(contents) {
			return fmt.Errorf("driver snapshot hash mismatch for %s", name)
		}
		found[name] = true
		return harness.WriteAtomic(filepath.Join(run.buildDir, filepath.FromSlash(name)), contents, 0o644)
	}); err != nil {
		return fmt.Errorf("stage recorded driver sources: %w", err)
	}
	for _, required := range []string{
		"experiments/go.mod", "experiments/go.sum", "experiments/harness/io.go",
		experimentDir + "/driver.go", experimentDir + "/driver/main.go",
	} {
		if !found[required] {
			return fmt.Errorf("driver source snapshot is missing %s", required)
		}
	}

	localTools := filepath.Join(cacheDir, "fabric-tools")
	info, err := os.Stat(localTools)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("Fabric tools cache is not a directory: %s", localTools)
	}
	buildCache := filepath.Join(run.buildDir, ".local")
	if err := os.MkdirAll(buildCache, 0o755); err != nil {
		return err
	}
	return os.Symlink(localTools, filepath.Join(buildCache, "fabric-tools"))
}

func (run *formalRun) acquire(ctx context.Context) (acquireErr error) {
	run.stage = "build"
	started := time.Now()
	experiment := strings.ToLower(run.opts.Experiment)
	if err := run.prepareBuild(ctx, experiment); err != nil {
		return err
	}

	type binary struct {
		name, directory, packagePath, output string
	}
	driver := binary{"driver", "experiments", "./" + experiment + "/driver", filepath.Join(run.workDir, experiment+"-driver")}
	binaries := []binary{driver}
	var ledgerctlPath string
	if run.opts.Experiment == "E1" {
		ledgerctlPath = filepath.Join(run.workDir, "ledgerctl")
		binaries = []binary{{"ledgerctl", "platform", "./cmd/ledgerctl", ledgerctlPath}, driver}
	}
	run.manifest.BinarySHA256 = make(map[string]string, len(binaries))
	buildLog := filepath.Join(run.runDir, "build.log")
	for _, target := range binaries {
		if err := run.deps.RunCommand(ctx, filepath.Join(run.buildDir, target.directory), nil, buildLog,
			"go", "build", "-o", target.output, target.packagePath); err != nil {
			return fmt.Errorf("build %s: %w", target.name, err)
		}
		digest, err := harness.SHA256File(target.output)
		if err != nil {
			return fmt.Errorf("hash %s: %w", target.name, err)
		}
		run.manifest.BinarySHA256[target.name] = digest
	}
	buildDuration := time.Since(started).Milliseconds()
	run.manifest.BuildDurationMs = &buildDuration
	if err := run.save(); err != nil {
		return err
	}

	run.stage = "network"
	parent := filepath.Dir(run.instanceDir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	claimName := "." + filepath.Base(run.instanceDir) + ".experiment-run"
	release, err := harness.ClaimInstance(parent, claimName, run.manifest.RunID)
	if err != nil {
		return err
	}
	defer func() { acquireErr = errors.Join(acquireErr, release()) }()
	if _, err := os.Lstat(run.instanceDir); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return err
		}
		return fmt.Errorf("isolated instance directory already exists: %s", run.instanceDir)
	}
	defer func() {
		if err := run.stopNetwork(ctx); err != nil {
			if acquireErr == nil {
				run.stage = "teardown"
			}
			acquireErr = errors.Join(acquireErr, fmt.Errorf("stop isolated Fabric network: %w", err))
		}
	}()
	if err := run.deps.Network(ctx, run.buildDir, "rebuild", run.instanceDir, run.opts.BasePort, filepath.Join(run.runDir, "network-up.log")); err != nil {
		return fmt.Errorf("prepare isolated Fabric network: %w", err)
	}
	networkEnv, err := readPublicNetworkEnv(filepath.Join(run.instanceDir, "network.env"))
	if err != nil {
		return fmt.Errorf("read initialized Fabric network configuration: %w", err)
	}
	run.manifest.NetworkEnv = networkEnv
	if err := run.save(); err != nil {
		return err
	}

	run.stage = "execution"
	return run.startDriver(ctx, driver.output, ledgerctlPath)
}

func (run *formalRun) stopNetwork(ctx context.Context) error {
	_, err := os.Stat(filepath.Join(run.instanceDir, "network.env"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
	defer cancel()
	return run.deps.Network(cleanup, run.buildDir, "down", run.instanceDir, 0, filepath.Join(run.runDir, "network-down.log"))
}

func (run *formalRun) startDriver(ctx context.Context, executable, ledgerctlPath string) error {
	args := []string{"-revision", run.manifest.SourceCommit, "-dir", run.instanceDir, "-out", run.runDir}
	var env []string
	switch run.opts.Experiment {
	case "E1":
		args = append(args, "-ledgerctl", ledgerctlPath)
		env = append(os.Environ(),
			"LLM_PROVIDER="+run.model.Provider, "LLM_BASE_URL="+run.model.ConfiguredBaseURL,
			"LLM_MODEL="+run.model.RequestedModel, "LLM_API_KEY="+run.apiKey,
		)
	case "E6":
		sampling := run.opts.E6
		args = append(args,
			"-mode", sampling.Mode, "-configuration", sampling.Configuration,
			"-probe-interval", sampling.ProbeInterval.String(), "-probe-lifetime", sampling.ProbeLifetime.String(),
			"-detect-interval", sampling.DetectInterval.String(), "-revoke-after", sampling.RevokeAfter.String(),
			"-duration", sampling.Duration.String(), "-instances", strconv.Itoa(sampling.Instances), "-seed", strconv.Itoa(sampling.Seed),
		)
	}
	if err := run.deps.RunCommand(ctx, run.buildDir, env, filepath.Join(run.runDir, "driver.log"), executable, args...); err != nil {
		return fmt.Errorf("execute %s driver: %w", run.opts.Experiment, err)
	}
	return nil
}

func gitResolveCommit(ctx context.Context, root, revision string) (string, error) {
	raw, err := exec.CommandContext(ctx, "git", "-C", root, "rev-parse", "--verify", revision+"^{commit}").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}

func runCommand(ctx context.Context, dir string, env []string, logPath, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	if len(env) != 0 {
		cmd.Env = env
	}
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 25 * time.Second
	if logPath == "" {
		var output bytes.Buffer
		cmd.Stdout, cmd.Stderr = &output, &output
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(output.String()))
		}
		return nil
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	cmd.Stdout, cmd.Stderr = logFile, logFile
	runErr := cmd.Run()
	if runErr != nil {
		runErr = fmt.Errorf("%s: %w (see %s)", name, runErr, filepath.Base(logPath))
	}
	return errors.Join(runErr, logFile.Close())
}
