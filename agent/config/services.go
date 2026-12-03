package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v3"

	"grad/agent/mcpclient"
)

// PrepareServiceConfigs resolves just the required model profiles and writes
// one private mount per service. Endpoint URLs are supplied by the orchestrator.
// The caller separately provisions each worker's mcp-token file.
func (c *Config) PrepareServiceConfigs(output, a1URL, bURL, cURL string) error {
	output = strings.TrimSpace(output)
	if output == "" {
		return errors.New("service configuration output directory is required")
	}
	for _, endpointURL := range []string{a1URL, bURL, cURL} {
		if endpointURL == "" {
			return errors.New("all service MCP URLs are required")
		}
		if err := (mcpclient.Options{URL: endpointURL}).Validate(); err != nil {
			return err
		}
	}
	for _, service := range []struct {
		role   string
		config yamlConfig
	}{
		{"a1", yamlConfig{MCP: map[string]endpoint{"a1": {URL: a1URL, TokenFile: "mcp-token"}}}},
		{"b1", yamlConfig{MCP: map[string]endpoint{"b1": {URL: bURL, TokenFile: "mcp-token"}}}},
		{"b2", yamlConfig{MCP: map[string]endpoint{"b2": {URL: bURL, TokenFile: "mcp-token"}}}},
		{"assistant", yamlConfig{
			MCP:       map[string]endpoint{"a1": {URL: a1URL}, "b1": {URL: bURL}, "c": {URL: cURL}},
			Assistant: assistantSettings{MCPEndpoints: []string{"a1", "b1", "c"}},
		}},
	} {
		modelRole := service.role
		if _, configured := c.models.Profiles["b2"]; service.role == "b2" && !configured {
			modelRole = "b1"
		}
		model, err := c.Model(modelRole)
		if err != nil {
			return fmt.Errorf("resolve %s model: %w", service.role, err)
		}
		profile := modelProfile{
			Provider: model.Provider, BaseURL: model.BaseURL, Model: model.Model,
			MaxTokens: model.MaxTokens, MaxSteps: model.MaxSteps, Timeout: model.Timeout, APIKeyFile: "model-key",
		}
		if model.BearerAuth {
			profile.AuthHeader = "bearer"
		}
		dir := filepath.Join(output, service.role)
		if err := os.Mkdir(dir, 0700); err != nil {
			return err
		}
		service.config.LLM = modelProfiles{Default: profile}
		contents, err := yaml.Marshal(service.config)
		if err != nil {
			return fmt.Errorf("encode %s service profile: %w", service.role, err)
		}
		// Directories are freshly created above, so a stale mount or a
		// symlink cannot be silently overwritten by the orchestrator.
		if err := os.WriteFile(filepath.Join(dir, "agent.yaml"), contents, 0600); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "model-key"), []byte(model.APIKey), 0600); err != nil {
			return err
		}
	}
	return nil
}
