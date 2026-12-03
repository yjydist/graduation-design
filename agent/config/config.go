// Package config loads the independent Agent's model profiles and MCP endpoints.
package config

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"grad/agent/llm"
	"grad/agent/mcpclient"
)

const DefaultPath = ".local/agent.yaml"

type modelProfile struct {
	Provider   string        `yaml:"provider"`
	BaseURL    string        `yaml:"base_url"`
	Model      string        `yaml:"model"`
	APIKeyEnv  string        `yaml:"api_key_env"`
	APIKeyFile string        `yaml:"api_key_file"`
	AuthHeader string        `yaml:"auth_header,omitempty"`
	MaxTokens  int64         `yaml:"max_tokens"`
	MaxSteps   int           `yaml:"max_steps"`
	Timeout    time.Duration `yaml:"timeout"`
}

type modelProfiles struct {
	Default  modelProfile            `yaml:"default"`
	Profiles map[string]modelProfile `yaml:"profiles"`
}

type endpoint struct {
	URL        string        `yaml:"url"`
	Command    string        `yaml:"command"`
	Args       []string      `yaml:"args"`
	TokenEnv   string        `yaml:"token_env"`
	TokenFile  string        `yaml:"token_file"`
	CACertFile string        `yaml:"ca_cert_file"`
	Timeout    time.Duration `yaml:"timeout"`
}

type assistantSettings struct {
	MCPEndpoints []string `yaml:"mcp_endpoints"`
}

type yamlConfig struct {
	Assistant assistantSettings   `yaml:"assistant"`
	LLM       modelProfiles       `yaml:"llm"`
	MCP       map[string]endpoint `yaml:"mcp"`
}

// Config is an immutable copy of Agent configuration. Secrets are resolved
// only for the model or endpoint the caller selects.
type Config struct {
	directory string
	models    modelProfiles
	endpoints map[string]endpoint
	assistant assistantSettings
}

// Load strictly parses the configuration without reading secret files or
// contacting a model or MCP service. A blank path selects DefaultPath.
func Load(path string) (*Config, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		path = DefaultPath
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("locate Agent configuration: %w", err)
	}
	f, err := os.Open(absPath)
	if err != nil {
		return nil, fmt.Errorf("open Agent configuration: %w", err)
	}
	defer f.Close()

	var contents yamlConfig
	decoder := yaml.NewDecoder(f)
	decoder.KnownFields(true)
	if err := decoder.Decode(&contents); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("empty Agent YAML in %s", path)
		}
		// YAML diagnostics may quote scalar input. Report only position/type
		// information available without echoing configuration values.
		return nil, fmt.Errorf("invalid Agent YAML in %s", path)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, errors.New("Agent configuration must contain a single YAML document")
	}
	return &Config{
		directory: filepath.Dir(absPath),
		models:    contents.LLM,
		endpoints: contents.MCP,
		assistant: contents.Assistant,
	}, nil
}

// Model resolves a role over llm.default. LLM_PROVIDER, LLM_BASE_URL,
// LLM_MODEL, LLM_MAX_TOKENS and LLM_MAX_STEPS override YAML values. The
// credential order is a configured environment variable, LLM_API_KEY,
// the configured key file, and the selected provider's environment.
func (c *Config) Model(role string) (llm.RunnerConfig, error) {
	base := c.models.Default
	override := c.models.Profiles[role]
	baseProvider := strings.ToLower(first(base.Provider, llm.ProviderOpenAI))
	profileProvider := strings.ToLower(first(override.Provider, baseProvider))
	provider := strings.ToLower(first(env("LLM_PROVIDER"), profileProvider))
	// Provider-specific endpoints and credentials never follow a profile
	// to a different provider through inheritance or an environment override.
	if baseProvider != provider {
		base.BaseURL, base.Model, base.APIKeyEnv, base.APIKeyFile, base.AuthHeader = "", "", "", "", ""
	}
	if profileProvider != provider {
		override.BaseURL, override.Model, override.APIKeyEnv, override.APIKeyFile, override.AuthHeader = "", "", "", "", ""
	}
	if provider != llm.ProviderOpenAI && provider != llm.ProviderAnthropic {
		return llm.RunnerConfig{}, errors.New("llm provider must be openai or anthropic")
	}
	providerPrefix := strings.ToUpper(provider)
	baseURL, err := llm.NormalizeBaseURL(provider, first(env("LLM_BASE_URL"), override.BaseURL, base.BaseURL, env(providerPrefix+"_BASE_URL")))
	if err != nil {
		return llm.RunnerConfig{}, err
	}
	model := first(env("LLM_MODEL"), override.Model, base.Model)
	if model == "" {
		return llm.RunnerConfig{}, errors.New("llm model is required")
	}
	maxTokens, err := numericOption("LLM_MAX_TOKENS", override.MaxTokens, base.MaxTokens)
	if err != nil {
		return llm.RunnerConfig{}, err
	}
	maxSteps, err := numericOption("LLM_MAX_STEPS", int64(override.MaxSteps), int64(base.MaxSteps))
	if err != nil {
		return llm.RunnerConfig{}, err
	}
	if maxSteps > 32 {
		return llm.RunnerConfig{}, errors.New("llm max_steps must be at most 32")
	}
	timeout := firstNonzero(override.Timeout, base.Timeout)
	if timeout < 0 {
		return llm.RunnerConfig{}, errors.New("llm timeout must be positive")
	}
	base.APIKeyFile = strings.TrimSpace(base.APIKeyFile)
	override.APIKeyFile = strings.TrimSpace(override.APIKeyFile)
	keyEnv, keyFile := base.APIKeyEnv, base.APIKeyFile
	if override.APIKeyEnv != "" || override.APIKeyFile != "" {
		keyEnv, keyFile = override.APIKeyEnv, override.APIKeyFile
	}
	authHeader := first(override.AuthHeader, base.AuthHeader)
	if authHeader != "" && (provider != llm.ProviderAnthropic || (authHeader != "bearer" && authHeader != "api_key")) {
		return llm.RunnerConfig{}, errors.New("llm auth_header may only select bearer or api_key for Anthropic")
	}
	key, source, err := c.modelCredential(keyEnv, keyFile, provider)
	if err != nil {
		return llm.RunnerConfig{}, err
	}
	return llm.RunnerConfig{
		Provider:   provider,
		BaseURL:    baseURL,
		APIKey:     key,
		BearerAuth: provider == llm.ProviderAnthropic && (authHeader == "bearer" || (authHeader == "" && source == "ANTHROPIC_AUTH_TOKEN")),
		Model:      model,
		MaxTokens:  maxTokens,
		MaxSteps:   int(maxSteps),
		Timeout:    timeout,
	}, nil
}

func (c *Config) modelCredential(keyEnv, keyFile, provider string) (key, source string, err error) {
	for _, name := range []string{keyEnv, "LLM_API_KEY"} {
		if key := env(name); key != "" {
			return key, name, nil
		}
	}
	if keyFile != "" {
		key, err := readSecret(c.absolute(keyFile))
		return key, "file", err
	}

	names := []string{"OPENAI_API_KEY"}
	if provider == llm.ProviderAnthropic {
		names = []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"}
	}
	for _, name := range names {
		if key := env(name); key != "" {
			return key, name, nil
		}
	}
	return "", "", errors.New("llm API credential is missing")
}

// Endpoint resolves a named MCP connection. A configured token environment
// variable takes precedence over its token file.
func (c *Config) Endpoint(name string) (mcpclient.Options, error) {
	entry, ok := c.endpoints[name]
	if !ok {
		return mcpclient.Options{}, fmt.Errorf("mcp endpoint %q is not configured", name)
	}
	token := env(entry.TokenEnv)
	if file := strings.TrimSpace(entry.TokenFile); token == "" && file != "" {
		var err error
		token, err = readSecret(c.absolute(file))
		if err != nil {
			return mcpclient.Options{}, err
		}
	}
	if token == "" && entry.TokenEnv != "" {
		return mcpclient.Options{}, errors.New("configured MCP token is missing")
	}
	return c.endpointOptions(entry, token)
}

// AssistantEndpoints loads the exact allowed HTTP callback endpoints, without
// resolving persistent credentials. Each callback supplies its own token.
func (c *Config) AssistantEndpoints() ([]mcpclient.Options, error) {
	if len(c.assistant.MCPEndpoints) == 0 {
		return nil, errors.New("assistant.mcp_endpoints must name at least one MCP HTTP endpoint")
	}
	endpoints := make([]mcpclient.Options, 0, len(c.assistant.MCPEndpoints))
	for _, name := range c.assistant.MCPEndpoints {
		entry, ok := c.endpoints[name]
		if !ok || entry.URL == "" {
			return nil, fmt.Errorf("assistant MCP HTTP endpoint %q is not configured", name)
		}
		opts, err := c.endpointOptions(entry, "")
		if err != nil {
			return nil, err
		}
		endpoints = append(endpoints, opts)
	}
	return endpoints, nil
}

func (c *Config) endpointOptions(entry endpoint, token string) (mcpclient.Options, error) {
	opts := mcpclient.Options{
		URL:         strings.TrimSpace(entry.URL),
		Command:     strings.TrimSpace(entry.Command),
		Args:        append([]string(nil), entry.Args...),
		BearerToken: token,
		CACertFile:  c.absolute(entry.CACertFile),
		Timeout:     entry.Timeout,
	}
	if err := opts.Validate(); err != nil {
		return mcpclient.Options{}, err
	}
	return opts, nil
}

func (c *Config) absolute(name string) string {
	name = strings.TrimSpace(name)
	if name == "" || filepath.IsAbs(name) {
		return name
	}
	return filepath.Join(c.directory, name)
}

func readSecret(path string) (string, error) {
	const limit = 16 << 10
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open secret file: %w", err)
	}
	defer f.Close()
	contents, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return "", fmt.Errorf("read secret file: %w", err)
	}
	value := strings.TrimSpace(string(contents))
	if value == "" || len(contents) > limit {
		return "", errors.New("secret file is empty or exceeds 16 KiB")
	}
	return value, nil
}

func env(name string) string {
	return strings.TrimSpace(os.Getenv(strings.TrimSpace(name)))
}

func first(values ...string) string {
	for _, value := range values {
		if clean := strings.TrimSpace(value); clean != "" {
			return clean
		}
	}
	return ""
}

func firstNonzero[T ~int64](override, fallback T) T {
	if override != 0 {
		return override
	}
	return fallback
}

func numericOption(name string, override, fallback int64) (int64, error) {
	value := firstNonzero(override, fallback)
	if raw := env(name); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("%s must be a nonnegative integer", name)
		}
		value = parsed
	}
	if value < 0 {
		return 0, fmt.Errorf("%s must be a nonnegative integer", name)
	}
	return value, nil
}
