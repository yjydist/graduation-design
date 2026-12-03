// Package doctor runs read-only connectivity checks for the independent Agent.
package doctor

import (
	"context"
	"errors"
	"fmt"

	"grad/agent/llm"
	"grad/agent/mcpclient"
)

type Report struct {
	Model string
	MCP   string
}

// Run probes both services, even if the first probe fails. The model calls a
// local diagnostic tool. MCP is used only for the handshake and tools/list.
func Run(ctx context.Context, model llm.RunnerConfig, endpoint mcpclient.Options) (Report, error) {
	report := Report{}
	modelDetail, modelErr := probeModel(ctx, model)
	if modelErr == nil {
		report.Model = modelDetail
	} else {
		report.Model = "FAILED: " + llm.SanitizeError(modelErr, model.APIKey, endpoint.BearerToken).Error()
	}

	mcpDetail, mcpErr := probeMCP(ctx, endpoint)
	if mcpErr == nil {
		report.MCP = mcpDetail
	} else {
		report.MCP = "FAILED: " + llm.SanitizeError(mcpErr, model.APIKey, endpoint.BearerToken).Error()
	}
	if modelErr != nil || mcpErr != nil {
		return report, errors.New("agent diagnostic failed")
	}
	return report, nil
}

func probeModel(ctx context.Context, model llm.RunnerConfig) (string, error) {
	fired := false
	model.MaxSteps = 2
	result, err := llm.RunToolLoop(ctx, model,
		"You are checking tool calling. Invoke diagnostic_echo exactly once with value grad-agent-ready, then acknowledge its success.",
		"Run the tool-calling diagnostic.", []llm.ToolSpec{{
			Name: "diagnostic_echo", Description: "Echo the diagnostic value without contacting external services.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"value": map[string]any{"type": "string"}},
				"required":   []string{"value"},
			},
		}}, func(_ context.Context, _ string, args map[string]any) (string, bool, error) {
			if fired || args["value"] != "grad-agent-ready" {
				return "", true, errors.New("expected one diagnostic_echo call with the requested value")
			}
			fired = true
			return `{"ok":true}`, false, nil
		})
	if err != nil {
		return "", err
	}
	if !fired || result.ToolCallsCount != 1 || result.ToolTraces[0].IsError {
		return "", errors.New("model did not complete the expected tool call")
	}
	return fmt.Sprintf("OK (%s, %s, tool calling)", result.Provider, result.RequestedModel), nil
}

func probeMCP(ctx context.Context, endpoint mcpclient.Options) (string, error) {
	if endpoint.URL != "" && endpoint.BearerToken == "" {
		return "", errors.New("HTTP endpoint has no configured MCP token")
	}
	client, err := mcpclient.Connect(ctx, endpoint)
	if err != nil {
		return "", err
	}
	defer client.Close()

	tools, err := client.Tools(ctx)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("OK (tools/list, %d visible tools)", len(tools)), nil
}
