package runner

import (
	"fmt"
	"net/url"
	"path"
	"path/filepath"
	"strings"
	"time"

	"grad/experiments/e1"
	"grad/experiments/harness"
	"grad/protocol/registry"
)

func (run *formalRun) planExperiment() error {
	experiment := run.opts.Experiment
	trialDir := path.Join("experiments", strings.ToLower(experiment))
	run.sourcePatterns = []string{
		"go.work", "go.work.sum", "mise.toml", "infra/fabric/compose.yaml", "infra/fabric/network.sh",
		"experiments/go.mod", "experiments/go.sum", "experiments/harness/*.go",
		"experiments/runner/*.go", "experiments/cmd/exp/*.go", "experiments/实验计划.md",
		trialDir + "/*.go", trialDir + "/driver/*.go", trialDir + "/run.sh", trialDir + "/method.md",
	}
	switch experiment {
	case "E1":
		run.sourcePatterns = append(run.sourcePatterns, "experiments/验证用例.md")
		return run.planE1()
	case "E6":
		return run.planE6()
	}
	return fmt.Errorf("unsupported experiment %q", experiment)
}

func (run *formalRun) planE1() error {
	modelEnvPath := run.deps.ModelEnvFile
	if modelEnvPath == "" {
		modelEnvPath = filepath.Join(run.repoRoot, "experiments", "llm.env")
	}
	fileEnv, err := harness.ParseEnvFile(modelEnvPath)
	if err != nil {
		return fmt.Errorf("load E1 model configuration: %w", err)
	}
	resolve := func(key string) string {
		if value, ok := run.deps.LookupEnv(key); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
		return strings.TrimSpace(fileEnv[key])
	}
	provider := resolve("LLM_PROVIDER")
	baseURL := resolve("LLM_BASE_URL")
	model := resolve("LLM_MODEL")
	apiKey, _ := run.deps.LookupEnv("LLM_API_KEY")
	apiKey = strings.TrimSpace(apiKey)
	if provider == "" || baseURL == "" || model == "" {
		return fmt.Errorf("LLM_PROVIDER, LLM_BASE_URL and LLM_MODEL must be set in experiments/llm.env")
	}
	endpoint, err := url.Parse(baseURL)
	if err != nil || endpoint.Host == "" || (endpoint.Scheme != "http" && endpoint.Scheme != "https") ||
		endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return fmt.Errorf("LLM_BASE_URL must be an HTTP(S) endpoint without credentials, query parameters or fragment")
	}
	if provider == "openai" && (endpoint.Path == "" || endpoint.Path == "/") {
		endpoint.Path = "/v1"
	}
	if !run.opts.PlanOnly && apiKey == "" {
		return fmt.Errorf("LLM_API_KEY must be exported in environment before running E1")
	}

	items := make([]PlannedItem, 0, 16)
	for number := 1; number <= 16; number++ {
		items = append(items, PlannedItem{ID: fmt.Sprintf("F%02d", number), Kind: "functional-case"})
	}
	run.plan = RunPlan{
		Experiment: "E1", DriverType: DriverTypeRealLLMMCP,
		Configuration:      "B0 (Fabric fixed-height, static signature cache disabled; real lease via ledgerctl check)",
		AuthorizationModes: []string{registry.RP, registry.BM}, Items: items,
		E1: &E1Plan{
			LLMDriverCases:     []string{"F05", "F06", "F07", "F15"},
			DeterministicCases: []string{"F01", "F02", "F03", "F04", "F08", "F09", "F10", "F11", "F12", "F13", "F14", "F16"},
		},
	}
	if run.opts.E1.Seed != 0 {
		run.plan.Seed = &run.opts.E1.Seed
	}
	run.model = &e1.ModelMetadata{
		Provider: provider, RequestedModel: model, ConfiguredBaseURL: baseURL, BaseURL: endpoint.String(),
		APIKeySource: "env:LLM_API_KEY",
	}
	run.apiKey = apiKey
	if apiKey != "" {
		run.secrets = append(run.secrets, apiKey)
	}
	return nil
}

func (run *formalRun) planE6() error {
	sampling := &run.opts.E6
	if sampling.Configuration == "" {
		sampling.Configuration = "B0"
	}
	if sampling.ProbeInterval == 0 {
		sampling.ProbeInterval = registry.ProbeInterval
	}
	if sampling.ProbeLifetime == 0 {
		sampling.ProbeLifetime = registry.ProbeLifetime
	}
	if sampling.DetectInterval == 0 {
		sampling.DetectInterval = 20 * time.Millisecond
	}
	if sampling.Duration == 0 {
		sampling.Duration = 12 * time.Second
	}
	if sampling.Instances == 0 {
		sampling.Instances = 2
	}
	if sampling.Seed == 0 {
		sampling.Seed = 1109
	}
	selection, err := sampling.Validate()
	if err != nil {
		return fmt.Errorf("invalid E6 options (--mode RP or BM): %w", err)
	}
	sampling.Mode, sampling.Configuration = selection.Mode, selection.Configuration
	authMode := selection.AuthorizationMode
	run.plan = RunPlan{
		Experiment: "E6", DriverType: DriverTypeDeterministic, Configuration: sampling.Configuration,
		AuthorizationModes: []string{authMode}, Seed: &sampling.Seed,
		Items: []PlannedItem{
			{ID: "warmup-order", Mode: authMode, Kind: "positive"},
			{ID: "revoke-G1", Mode: authMode, Kind: "revocation"},
			{ID: "post-revocation-window", Mode: authMode, Kind: "probing"},
		},
		E6: &E6Plan{
			Mode: sampling.Mode, Configuration: sampling.Configuration, GatewayInstances: sampling.Instances,
			ProbeIntervalMs: sampling.ProbeInterval.Milliseconds(), ProbeLifetimeMs: sampling.ProbeLifetime.Milliseconds(),
			DetectIntervalMs: sampling.DetectInterval.Milliseconds(), RevokeAfterMs: sampling.RevokeAfter.Milliseconds(),
			PostRevocationMs: sampling.Duration.Milliseconds(),
		},
	}
	return nil
}
