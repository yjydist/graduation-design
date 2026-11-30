package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	// ProviderOpenAI selects the OpenAI Chat Completions SDK runner.
	ProviderOpenAI = "openai"
	// ProviderAnthropic selects the Anthropic Messages SDK runner.
	ProviderAnthropic = "anthropic"
)

// RunnerConfig configures dual-SDK LLM execution.
type RunnerConfig struct {
	Provider     string          `json:"provider"`
	BaseURL      string          `json:"baseUrl,omitempty"`
	APIKey       string          `json:"-"`
	Model        string          `json:"model"`
	MaxTokens    int64           `json:"maxTokens,omitempty"`
	MaxSteps     int             `json:"maxSteps"`
	SystemPrompt string          `json:"systemPrompt,omitempty"`
	HTTPClient   *http.Client    `json:"-"`
	OnToolTrace  func(ToolTrace) `json:"-"`
}

// LoadRunnerConfigFromEnv reads LLM_PROVIDER, LLM_BASE_URL, LLM_API_KEY, LLM_MODEL,
// LLM_MAX_STEPS, and LLM_MAX_TOKENS. Anthropic also supports its native environment variables.
func LoadRunnerConfigFromEnv() RunnerConfig {
	maxSteps := 8
	if raw := strings.TrimSpace(os.Getenv("LLM_MAX_STEPS")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			maxSteps = n
		}
	}
	maxTokens, err := strconv.ParseInt(strings.TrimSpace(os.Getenv("LLM_MAX_TOKENS")), 10, 64)
	if err != nil || maxTokens < 0 {
		maxTokens = 0
	}
	out := RunnerConfig{
		Provider:  strings.ToLower(strings.TrimSpace(os.Getenv("LLM_PROVIDER"))),
		BaseURL:   strings.TrimSpace(os.Getenv("LLM_BASE_URL")),
		APIKey:    strings.TrimSpace(os.Getenv("LLM_API_KEY")),
		Model:     strings.TrimSpace(os.Getenv("LLM_MODEL")),
		MaxSteps:  maxSteps,
		MaxTokens: maxTokens,
	}
	if out.Provider == "" {
		out.Provider = ProviderOpenAI
	}
	if out.Provider == ProviderAnthropic {
		if out.APIKey == "" {
			out.APIKey = strings.TrimSpace(os.Getenv("ANTHROPIC_AUTH_TOKEN"))
		}
		if out.BaseURL == "" {
			out.BaseURL = strings.TrimSpace(os.Getenv("ANTHROPIC_BASE_URL"))
		}
	}
	return out
}

// ToolSpec describes a callable tool in a transport-agnostic form for LLM tool calling.
type ToolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"inputSchema,omitempty"`
}

// ToolExecutor invokes a single named tool with decoded arguments and returns the
// serialized output payload, whether the tool returned an application-level error,
// or an invocation error.
type ToolExecutor func(ctx context.Context, name string, args map[string]any) (outputJSON string, isError bool, err error)

// ToolTrace records a single sanitized tool invocation produced during an LLM loop.
type ToolTrace struct {
	Step       int            `json:"step"` // Model turns start at 1. Non-LLM service calls use 0.
	ToolName   string         `json:"toolName"`
	Arguments  map[string]any `json:"arguments,omitempty"`
	Output     map[string]any `json:"output,omitempty"`
	RawText    string         `json:"rawText,omitempty"`
	IsError    bool           `json:"isError"`
	DurationMs int64          `json:"durationMs"`
}

// RunResult summarizes a bounded LLM run without exposing credentials.
type RunResult struct {
	Provider        string      `json:"provider"`
	RequestedModel  string      `json:"requestedModel"`
	ResponseModels  []string    `json:"responseModels"`
	FinalText       string      `json:"finalText"`
	LLMLatencyMs    int64       `json:"llmLatencyMs"`
	TotalDurationMs int64       `json:"totalDurationMs"`
	ToolCallsCount  int         `json:"toolCallsCount"`
	Steps           int         `json:"steps"`
	ToolTraces      []ToolTrace `json:"toolTraces"`
}

func (c RunnerConfig) normalized(systemPrompt string) (RunnerConfig, error) {
	out := c
	out.Provider = strings.ToLower(strings.TrimSpace(out.Provider))
	if out.Provider == "" {
		out.Provider = ProviderOpenAI
	}
	if out.Provider != ProviderOpenAI && out.Provider != ProviderAnthropic {
		return out, fmt.Errorf("unsupported LLM provider %q (want %q or %q)", out.Provider, ProviderOpenAI, ProviderAnthropic)
	}
	if strings.TrimSpace(out.Model) == "" {
		return out, errors.New("RunnerConfig requires Model (or LLM_MODEL)")
	}
	if strings.TrimSpace(out.APIKey) == "" {
		return out, errors.New("RunnerConfig requires APIKey (or LLM_API_KEY)")
	}
	if out.MaxSteps <= 0 {
		out.MaxSteps = 8
	}
	if out.MaxSteps > 32 {
		out.MaxSteps = 32
	}
	if strings.TrimSpace(systemPrompt) != "" {
		out.SystemPrompt = systemPrompt
	}
	return out, nil
}

// RunToolLoop executes a bounded OpenAI or Anthropic multi-step tool-calling loop.
func RunToolLoop(
	ctx context.Context,
	cfg RunnerConfig,
	systemPrompt string,
	userPrompt string,
	tools []ToolSpec,
	exec ToolExecutor,
) (*RunResult, error) {
	norm, err := cfg.normalized(systemPrompt)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(userPrompt) == "" {
		return nil, errors.New("userPrompt is required")
	}
	if len(tools) > 0 && exec == nil {
		return nil, errors.New("tool executor is required when tools are provided")
	}
	return runModel(ctx, norm, userPrompt, tools, exec)
}

// RunDialogue executes a single-turn text/JSON completion with no tools.
func RunDialogue(
	ctx context.Context,
	cfg RunnerConfig,
	systemPrompt string,
	userPrompt string,
) (*RunResult, error) {
	norm, err := cfg.normalized(systemPrompt)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(userPrompt) == "" {
		return nil, errors.New("userPrompt is required")
	}
	norm.MaxSteps = 1
	return runModel(ctx, norm, userPrompt, nil, nil)
}

// providerStep owns one conversation and translates provider messages and tool results.
type providerStep interface {
	Next(context.Context) (modelTurn, error)
	AddToolResults([]toolResult)
}

type toolCall struct {
	ID        string
	Name      string
	Arguments string
}

type modelTurn struct {
	Model string
	Text  string
	Calls []toolCall
}

type toolResult struct {
	ID      string
	Content string
	IsError bool
}

func runModel(
	ctx context.Context,
	cfg RunnerConfig,
	userPrompt string,
	tools []ToolSpec,
	exec ToolExecutor,
) (*RunResult, error) {
	started := time.Now()
	var provider providerStep
	switch cfg.Provider {
	case ProviderOpenAI:
		provider = newOpenAIStep(cfg, userPrompt, tools)
	case ProviderAnthropic:
		provider = newAnthropicStep(cfg, userPrompt, tools)
	default:
		return nil, fmt.Errorf("unsupported LLM provider %q", cfg.Provider)
	}

	res := &RunResult{Provider: cfg.Provider, RequestedModel: cfg.Model}
	for step := 1; step <= cfg.MaxSteps; step++ {
		res.Steps = step
		turnStarted := time.Now()
		turn, err := provider.Next(ctx)
		res.LLMLatencyMs += time.Since(turnStarted).Milliseconds()
		model := SanitizeText(turn.Model, cfg.APIKey)
		if strings.TrimSpace(model) != "" {
			res.ResponseModels = append(res.ResponseModels, model)
		}
		if err != nil {
			return res, SanitizeError(fmt.Errorf("%s step %d: %w", cfg.Provider, step, err), cfg.APIKey)
		}
		if strings.TrimSpace(model) == "" {
			return res, fmt.Errorf("%s step %d returned no model identifier", cfg.Provider, step)
		}
		if len(turn.Calls) == 0 {
			res.FinalText = SanitizeText(turn.Text, cfg.APIKey)
			res.TotalDurationMs = time.Since(started).Milliseconds()
			return res, nil
		}
		if exec == nil {
			return res, errors.New("dialogue returned a tool call")
		}

		results := make([]toolResult, 0, len(turn.Calls))
		for _, call := range turn.Calls {
			trace, content := executeTool(ctx, exec, step, call.Name, call.Arguments, cfg.APIKey)
			res.ToolCallsCount++
			res.ToolTraces = append(res.ToolTraces, trace)
			if cfg.OnToolTrace != nil {
				cfg.OnToolTrace(trace)
			}
			results = append(results, toolResult{ID: call.ID, Content: content, IsError: trace.IsError})
		}
		provider.AddToolResults(results)
	}
	return res, fmt.Errorf("%s agent loop exceeded maxSteps (%d)", cfg.Provider, cfg.MaxSteps)
}

func executeTool(
	ctx context.Context,
	exec ToolExecutor,
	step int,
	name string,
	rawArgsJSON string,
	apiKey string,
) (ToolTrace, string) {
	args := map[string]any{}
	trimmedArgs := strings.TrimSpace(rawArgsJSON)
	if trimmedArgs != "" {
		if err := json.Unmarshal([]byte(trimmedArgs), &args); err != nil {
			msg := SanitizeText("invalid tool JSON arguments: "+err.Error(), apiKey)
			trace := ToolTrace{
				Step:     step,
				ToolName: name,
				RawText:  msg,
				IsError:  true,
			}
			errJSON, _ := json.Marshal(map[string]any{"error": msg})
			return trace, string(errJSON)
		}
	}
	if args == nil {
		args = map[string]any{}
	}
	traceArgs := SanitizeMap(args, apiKey)

	t0 := time.Now()
	outputJSON, isErr, err := exec(ctx, name, args)
	durMs := time.Since(t0).Milliseconds()

	trace := ToolTrace{
		Step:       step,
		ToolName:   name,
		Arguments:  traceArgs,
		DurationMs: durMs,
	}
	if err != nil {
		msg := SanitizeText(err.Error(), apiKey)
		trace.IsError = true
		trace.RawText = msg
		errJSON, _ := json.Marshal(map[string]any{"error": msg})
		return trace, string(errJSON)
	}

	sanitized := SanitizeText(outputJSON, apiKey)
	trace.IsError = isErr
	trace.RawText = sanitized
	if sanitized != "" {
		var decoded map[string]any
		if uErr := json.Unmarshal([]byte(sanitized), &decoded); uErr == nil && decoded != nil {
			trace.Output = decoded
		}
	} else {
		sanitized = "{}"
	}
	return trace, sanitized
}

func normalizedSchemaMap(schema map[string]any) map[string]any {
	if len(schema) == 0 {
		return map[string]any{
			"type":       "object",
			"properties": map[string]any{},
		}
	}
	out := make(map[string]any, len(schema))
	for k, v := range schema {
		out[k] = v
	}
	if _, ok := out["type"]; !ok {
		out["type"] = "object"
	}
	if _, ok := out["properties"]; !ok {
		out["properties"] = map[string]any{}
	}
	return out
}

func toStringSlice(v any) ([]string, bool) {
	switch raw := v.(type) {
	case []string:
		out := make([]string, len(raw))
		copy(out, raw)
		return out, true
	case []any:
		out := make([]string, 0, len(raw))
		for _, item := range raw {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out, true
	default:
		return nil, false
	}
}
