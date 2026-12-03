package config_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"grad/agent/config"
)

func TestModelProfilesAndCredentialPrecedence(t *testing.T) {
	for _, name := range []string{
		"LLM_BASE_URL", "LLM_PROVIDER", "LLM_MODEL", "LLM_API_KEY", "LLM_MAX_TOKENS", "LLM_MAX_STEPS",
		"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "OPENAI_API_KEY",
	} {
		t.Setenv(name, "")
	}
	folder := t.TempDir()
	cfg := writeConfig(t, folder, `
llm:
  default:
    provider: openai
    model: default-model
    base_url: https://openai.example.test
    api_key_file: model-key
    max_steps: 7
    timeout: 12s
  profiles:
    b1: {model: secondary-model, api_key_env: TEST_REBUILD_PROFILE_API_KEY}
    assistant: {provider: anthropic, model: anthropic-model}
`)
	if err := os.WriteFile(filepath.Join(folder, "model-key"), []byte("file-credential\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_REBUILD_PROFILE_API_KEY", "role-credential")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "anthropic-bearer")

	model, err := cfg.Model("a1")
	if err != nil || model.APIKey != "file-credential" || model.Model != "default-model" ||
		model.BaseURL != "https://openai.example.test/v1/" || model.Timeout != 12*time.Second || model.MaxSteps != 7 {
		t.Fatalf("unexpected default profile selection: %v", err)
	}
	t.Setenv("LLM_API_KEY", "environment-credential")
	model, err = cfg.Model("a1")
	if err != nil || model.APIKey != "environment-credential" {
		t.Fatalf("environment did not override key file: %v", err)
	}
	model, err = cfg.Model("b1")
	if err != nil || model.APIKey != "role-credential" || model.Model != "secondary-model" {
		t.Fatalf("role override did not apply: %v", err)
	}
	t.Setenv("LLM_API_KEY", "")
	model, err = cfg.Model("assistant")
	if err != nil || !model.BearerAuth || model.APIKey != "anthropic-bearer" || model.BaseURL != "https://api.anthropic.com/" {
		t.Fatalf("provider-specific values leaked across profiles: %v", err)
	}
}

func TestSameProviderKeysInheritAuthHeader(t *testing.T) {
	for _, name := range []string{"LLM_PROVIDER", "LLM_BASE_URL", "LLM_MODEL", "LLM_API_KEY", "LLM_MAX_TOKENS", "LLM_MAX_STEPS"} {
		t.Setenv(name, "")
	}
	t.Setenv("TEST_PROFILE_ANTHROPIC_KEY", "profile-env-key")
	folder := t.TempDir()
	if err := os.WriteFile(filepath.Join(folder, "profile-key"), []byte("profile-file-key\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := writeConfig(t, folder, `
llm:
  default:
    provider: anthropic
    base_url: https://proxy.example.test
    model: default-model
    auth_header: bearer
    api_key_file: unused-default-key
  profiles:
    b1: {api_key_file: profile-key}
    b2: {api_key_env: TEST_PROFILE_ANTHROPIC_KEY}
    assistant: {api_key_env: TEST_PROFILE_ANTHROPIC_KEY, auth_header: api_key}
`)
	for _, want := range []struct {
		role, key string
		bearer    bool
	}{
		{"b1", "profile-file-key", true},
		{"b2", "profile-env-key", true},
		{"assistant", "profile-env-key", false},
	} {
		t.Run(want.role, func(t *testing.T) {
			model, err := cfg.Model(want.role)
			if err != nil || model.APIKey != want.key || model.BearerAuth != want.bearer || model.BaseURL != "https://proxy.example.test/" {
				t.Fatalf("unexpected key source, auth header or proxy URL: %v", err)
			}
		})
	}
}

func TestEndpointResolutionAndStrictYAML(t *testing.T) {
	folder := t.TempDir()
	cfg := writeConfig(t, folder, `
mcp:
  a1:
    url: https://example.test/mcp
    token_env: TEST_REBUILD_MCP_TOKEN
    token_file: bearer-token
    ca_cert_file: ca.pem
  b1:
    command: worker
    args: [mcp]
`)
	if err := os.WriteFile(filepath.Join(folder, "bearer-token"), []byte("file-token\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_REBUILD_MCP_TOKEN", "")
	opts, err := cfg.Endpoint("a1")
	if err != nil || opts.BearerToken != "file-token" || opts.CACertFile != filepath.Join(folder, "ca.pem") {
		t.Fatalf("unexpected HTTP endpoint configuration: %v", err)
	}
	t.Setenv("TEST_REBUILD_MCP_TOKEN", "environment-token")
	opts, err = cfg.Endpoint("a1")
	if err != nil || opts.BearerToken != "environment-token" {
		t.Fatalf("unexpected HTTP token precedence: %v", err)
	}
	opts, err = cfg.Endpoint("b1")
	if err != nil || opts.Command != "worker" || len(opts.Args) != 1 || opts.Args[0] != "mcp" {
		t.Fatalf("unexpected stdio endpoint configuration: %v", err)
	}

	path := filepath.Join(folder, "invalid.yaml")
	if err := os.WriteFile(path, []byte("mcp: {a1: {secret: fake-secret}}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.Load(path); err == nil {
		t.Fatal("accepted an unknown configuration field")
	}
}

func writeConfig(t *testing.T, folder, contents string) *config.Config {
	t.Helper()
	path := filepath.Join(folder, "agent.yaml")
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestServiceConfigsIsolateModelKeysAndCallbackEndpoints(t *testing.T) {
	for _, name := range []string{"LLM_PROVIDER", "LLM_MODEL", "LLM_BASE_URL", "LLM_API_KEY", "LLM_MAX_STEPS", "LLM_MAX_TOKENS", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"} {
		t.Setenv(name, "")
	}
	t.Setenv("TEST_REBUILD_DEFAULT_MODEL_KEY", "worker-model-key")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "assistant-bearer-token")
	input := writeConfig(t, t.TempDir(), `
llm:
  default:
    model: worker-model
    api_key_env: TEST_REBUILD_DEFAULT_MODEL_KEY
  profiles:
    assistant:
      provider: anthropic
      model: assistant-model
mcp:
  a1: {url: https://standalone.example.test/mcp}
`)
	output := t.TempDir()
	if err := input.PrepareServiceConfigs(output,
		"http://procurement-a:8080/mcp", "http://procurement-b:8080/mcp", "http://procurement-c:8080/mcp"); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"b1", "b2"} {
		dir := filepath.Join(output, role)
		projection, err := config.Load(filepath.Join(dir, "agent.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		token := role + "-private-token"
		if err := os.WriteFile(filepath.Join(dir, "mcp-token"), []byte(token), 0600); err != nil {
			t.Fatal(err)
		}
		endpoint, err := projection.Endpoint(role)
		if err != nil || endpoint.URL != "http://procurement-b:8080/mcp" || endpoint.BearerToken != token {
			t.Fatalf("%s did not receive its own B-domain profile", role)
		}
	}
	dir := filepath.Join(output, "assistant")
	projection, err := config.Load(filepath.Join(dir, "agent.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	model, err := projection.Model("assistant")
	if err != nil || model.Model != "assistant-model" || model.APIKey != "assistant-bearer-token" || !model.BearerAuth {
		t.Fatal("assistant model credential or header was not projected independently")
	}
	endpoints, err := projection.AssistantEndpoints()
	if err != nil || len(endpoints) != 3 || endpoints[0].URL != "http://procurement-a:8080/mcp" || endpoints[0].BearerToken != "" {
		t.Fatal("assistant did not get the orchestrator's scoped callback plan")
	}
	if _, err := os.Stat(filepath.Join(dir, "mcp-token")); !os.IsNotExist(err) {
		t.Fatal("assistant received a persistent actor token")
	}
	info, err := os.Stat(filepath.Join(dir, "model-key"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("projected model key is not restricted to its owner")
	}
}
