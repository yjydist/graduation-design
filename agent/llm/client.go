package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"grad/agent/internal/redact"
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
	BearerAuth   bool            `json:"-"`
	APIKey       string          `json:"-"`
	Model        string          `json:"model"`
	Timeout      time.Duration   `json:"-"`
	MaxTokens    int64           `json:"maxTokens,omitempty"`
	MaxSteps     int             `json:"maxSteps"`
	SystemPrompt string          `json:"systemPrompt,omitempty"`
	HTTPClient   *http.Client    `json:"-"`
	Secrets      []string        `json:"-"`
	OnToolTrace  func(ToolTrace) `json:"-"`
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
		return out, fmt.Errorf("unsupported LLM provider (want %q or %q)", ProviderOpenAI, ProviderAnthropic)
	}
	if strings.TrimSpace(out.Model) == "" {
		return out, errors.New("RunnerConfig requires Model (or LLM_MODEL)")
	}
	if strings.TrimSpace(out.APIKey) == "" {
		return out, errors.New("RunnerConfig requires APIKey (or LLM_API_KEY)")
	}
	if out.Timeout <= 0 {
		out.Timeout = 30 * time.Second
	}
	baseURL, err := NormalizeBaseURL(out.Provider, out.BaseURL)
	if err != nil {
		return out, err
	}
	out.BaseURL = baseURL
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

// NormalizeBaseURL returns the provider SDK base URL for an HTTP(S) endpoint.
func NormalizeBaseURL(provider, endpoint string) (string, error) {
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		if provider == ProviderAnthropic {
			return "https://api.anthropic.com/", nil
		}
		return "https://api.openai.com/v1/", nil
	}
	base, err := url.Parse(endpoint)
	if err != nil || base.Hostname() == "" || (base.Scheme != "http" && base.Scheme != "https") ||
		base.User != nil || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" || base.RawPath != "" {
		return "", errors.New("LLM base_url must be an HTTP(S) endpoint without credentials, query, or fragment")
	}
	base.Path = strings.TrimRight(base.Path, "/")
	if provider == ProviderAnthropic {
		base.Path = strings.TrimSuffix(base.Path, "/v1")
	} else if !strings.HasSuffix(base.Path, "/v1") {
		base.Path += "/v1"
	}
	base.Path += "/"
	return base.String(), nil
}

// Message represents one prior or current conversation turn passed to a model.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
)

// RunToolLoop executes a bounded OpenAI or Anthropic multi-step tool-calling loop.
func RunToolLoop(
	ctx context.Context,
	cfg RunnerConfig,
	systemPrompt string,
	userPrompt string,
	tools []ToolSpec,
	exec ToolExecutor,
) (*RunResult, error) {
	return RunConversation(ctx, cfg, systemPrompt, []Message{{Role: RoleUser, Content: userPrompt}}, tools, exec)
}

// RunConversation executes a bounded multi-turn OpenAI or Anthropic tool-calling loop
// using native user/assistant role messages.
func RunConversation(
	ctx context.Context,
	cfg RunnerConfig,
	systemPrompt string,
	messages []Message,
	tools []ToolSpec,
	exec ToolExecutor,
) (*RunResult, error) {
	norm, err := cfg.normalized(systemPrompt)
	if err != nil {
		return nil, err
	}
	if len(messages) == 0 {
		return nil, errors.New("at least one user message is required")
	}
	for _, msg := range messages {
		if msg.Role != RoleUser && msg.Role != RoleAssistant {
			return nil, fmt.Errorf("unsupported message role %q", msg.Role)
		}
		if strings.TrimSpace(msg.Content) == "" {
			return nil, errors.New("message content is required")
		}
	}
	if messages[len(messages)-1].Role != RoleUser {
		return nil, errors.New("conversation must end with a user message")
	}
	if len(tools) > 0 && exec == nil {
		return nil, errors.New("tool executor is required when tools are provided")
	}
	return runModel(ctx, norm, messages, tools, exec)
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
	return runModel(ctx, norm, []Message{{Role: RoleUser, Content: userPrompt}}, nil, nil)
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
	conversation []Message,
	tools []ToolSpec,
	exec ToolExecutor,
) (*RunResult, error) {
	started := time.Now()
	var provider providerStep
	switch cfg.Provider {
	case ProviderOpenAI:
		provider = newOpenAIStep(cfg, conversation, tools)
	case ProviderAnthropic:
		provider = newAnthropicStep(cfg, conversation, tools)
	default:
		return nil, fmt.Errorf("unsupported LLM provider %q", cfg.Provider)
	}

	secrets := append([]string{cfg.APIKey}, cfg.Secrets...)
	res := &RunResult{Provider: cfg.Provider, RequestedModel: SanitizeText(cfg.Model, secrets...)}
	allowedTools := make(map[string]struct{}, len(tools))
	for _, tool := range tools {
		allowedTools[tool.Name] = struct{}{}
	}
	defer func() { res.TotalDurationMs = time.Since(started).Milliseconds() }()
	for step := 1; step <= cfg.MaxSteps; step++ {
		res.Steps = step
		turnStarted := time.Now()
		turnCtx, cancel := context.WithTimeout(ctx, cfg.Timeout)
		turn, err := provider.Next(turnCtx)
		cancel()
		res.LLMLatencyMs += time.Since(turnStarted).Milliseconds()
		model := SanitizeText(turn.Model, secrets...)
		if strings.TrimSpace(model) != "" {
			res.ResponseModels = append(res.ResponseModels, model)
		}
		if err != nil {
			return res, SanitizeError(fmt.Errorf("%s step %d: %w", cfg.Provider, step, err), secrets...)
		}
		if strings.TrimSpace(model) == "" {
			return res, fmt.Errorf("%s step %d returned no model identifier", cfg.Provider, step)
		}
		if len(turn.Calls) == 0 {
			res.FinalText = SanitizeText(turn.Text, secrets...)
			return res, nil
		}
		if exec == nil {
			return res, errors.New("dialogue returned a tool call")
		}

		results := make([]toolResult, 0, len(turn.Calls))
		for _, call := range turn.Calls {
			if err := ctx.Err(); err != nil {
				return res, err
			}
			_, allowed := allowedTools[call.Name]
			toolCtx, cancel := context.WithTimeout(ctx, cfg.Timeout)
			trace, content := executeTool(toolCtx, exec, step, call.Name, call.Arguments, allowed, secrets)
			cancel()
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
	allowed bool,
	secrets []string,
) (ToolTrace, string) {
	toolName := SanitizeText(name, secrets...)
	if !allowed {
		msg := "requested tool is outside the available tool list"
		errJSON, _ := json.Marshal(map[string]any{"error": msg})
		return ToolTrace{Step: step, ToolName: toolName, RawText: msg, IsError: true}, string(errJSON)
	}
	args := map[string]any{}
	trimmedArgs := strings.TrimSpace(rawArgsJSON)
	if trimmedArgs != "" {
		if err := json.Unmarshal([]byte(trimmedArgs), &args); err != nil {
			msg := SanitizeText("invalid tool JSON arguments: "+err.Error(), secrets...)
			trace := ToolTrace{
				Step:     step,
				ToolName: toolName,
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
	traceArgs := SanitizeMap(args, secrets...)

	t0 := time.Now()
	outputJSON, isErr, err := exec(ctx, name, args)
	durMs := time.Since(t0).Milliseconds()

	trace := ToolTrace{
		Step:       step,
		ToolName:   toolName,
		Arguments:  traceArgs,
		DurationMs: durMs,
	}
	if err != nil {
		msg := SanitizeText(err.Error(), secrets...)
		trace.IsError = true
		trace.RawText = msg
		errJSON, _ := json.Marshal(map[string]any{"error": msg})
		return trace, string(errJSON)
	}

	sanitized := redact.JSONText(outputJSON, secrets...)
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
