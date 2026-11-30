package llm

import (
	"context"
	"errors"
	"strings"

	"github.com/anthropics/anthropic-sdk-go"
	anthropicOption "github.com/anthropics/anthropic-sdk-go/option"
	"github.com/openai/openai-go"
	openaiOption "github.com/openai/openai-go/option"
	"github.com/openai/openai-go/shared"
)

type openAIStep struct {
	client openai.Client
	params openai.ChatCompletionNewParams
}

func newOpenAIStep(cfg RunnerConfig, userPrompt string, toolSpecs []ToolSpec) *openAIStep {
	opts := []openaiOption.RequestOption{
		openaiOption.WithAPIKey(cfg.APIKey),
	}
	if cfg.BaseURL != "" {
		opts = append(opts, openaiOption.WithBaseURL(cfg.BaseURL))
	}
	if cfg.HTTPClient != nil {
		opts = append(opts, openaiOption.WithHTTPClient(cfg.HTTPClient))
	}
	client := openai.NewClient(opts...)

	tools := make([]openai.ChatCompletionToolParam, 0, len(toolSpecs))
	for _, t := range toolSpecs {
		fn := shared.FunctionDefinitionParam{
			Name:       t.Name,
			Parameters: shared.FunctionParameters(normalizedSchemaMap(t.InputSchema)),
		}
		if t.Description != "" {
			fn.Description = openai.String(t.Description)
		}
		tools = append(tools, openai.ChatCompletionToolParam{Function: fn})
	}

	messages := make([]openai.ChatCompletionMessageParamUnion, 0, 2)
	if strings.TrimSpace(cfg.SystemPrompt) != "" {
		messages = append(messages, openai.SystemMessage(cfg.SystemPrompt))
	}
	messages = append(messages, openai.UserMessage(userPrompt))

	params := openai.ChatCompletionNewParams{Model: shared.ChatModel(cfg.Model), Messages: messages, Tools: tools}
	if cfg.MaxTokens > 0 {
		params.MaxCompletionTokens = openai.Int(cfg.MaxTokens)
	}
	return &openAIStep{client: client, params: params}
}

func (s *openAIStep) Next(ctx context.Context) (modelTurn, error) {
	resp, err := s.client.Chat.Completions.New(ctx, s.params)
	if err != nil {
		return modelTurn{}, err
	}
	turn := modelTurn{Model: string(resp.Model)}
	if len(resp.Choices) == 0 {
		return turn, errors.New("chat completions returned zero choices")
	}
	msg := resp.Choices[0].Message
	turn.Text = msg.Content
	for _, call := range msg.ToolCalls {
		turn.Calls = append(turn.Calls, toolCall{ID: call.ID, Name: call.Function.Name, Arguments: call.Function.Arguments})
	}
	if len(turn.Calls) > 0 {
		s.params.Messages = append(s.params.Messages, msg.ToParam())
	}
	return turn, nil
}

func (s *openAIStep) AddToolResults(results []toolResult) {
	for _, result := range results {
		s.params.Messages = append(s.params.Messages, openai.ToolMessage(result.Content, result.ID))
	}
}

type anthropicStep struct {
	client anthropic.Client
	params anthropic.MessageNewParams
}

func newAnthropicStep(cfg RunnerConfig, userPrompt string, toolSpecs []ToolSpec) *anthropicStep {
	opts := []anthropicOption.RequestOption{
		anthropicOption.WithAPIKey(cfg.APIKey),
	}
	if cfg.BaseURL != "" {
		opts = append(opts, anthropicOption.WithBaseURL(cfg.BaseURL))
	}
	if cfg.HTTPClient != nil {
		opts = append(opts, anthropicOption.WithHTTPClient(cfg.HTTPClient))
	}
	client := anthropic.NewClient(opts...)

	tools := make([]anthropic.ToolUnionParam, 0, len(toolSpecs))
	for _, t := range toolSpecs {
		schemaMap := normalizedSchemaMap(t.InputSchema)
		required, _ := toStringSlice(schemaMap["required"])
		tp := anthropic.ToolParam{
			Name: t.Name,
			InputSchema: anthropic.ToolInputSchemaParam{
				Properties: schemaMap["properties"],
				Required:   required,
			},
		}
		if t.Description != "" {
			tp.Description = anthropic.String(t.Description)
		}
		tools = append(tools, anthropic.ToolUnionParam{OfTool: &tp})
	}

	messages := []anthropic.MessageParam{
		anthropic.NewUserMessage(anthropic.NewTextBlock(userPrompt)),
	}

	var systemBlocks []anthropic.TextBlockParam
	if strings.TrimSpace(cfg.SystemPrompt) != "" {
		systemBlocks = []anthropic.TextBlockParam{{Text: cfg.SystemPrompt}}
	}

	maxTokens := cfg.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 2048
	}
	return &anthropicStep{client: client, params: anthropic.MessageNewParams{
		Model: anthropic.Model(cfg.Model), MaxTokens: maxTokens, System: systemBlocks, Messages: messages, Tools: tools,
	}}
}

func (s *anthropicStep) Next(ctx context.Context) (modelTurn, error) {
	resp, err := s.client.Messages.New(ctx, s.params)
	if err != nil {
		return modelTurn{}, err
	}
	turn := modelTurn{Model: string(resp.Model)}
	var text []string
	for _, block := range resp.Content {
		switch block.Type {
		case "tool_use":
			turn.Calls = append(turn.Calls, toolCall{ID: block.ID, Name: block.Name, Arguments: string(block.Input)})
		case "text":
			if block.Text != "" {
				text = append(text, block.Text)
			}
		}
	}
	turn.Text = strings.Join(text, "\n")
	if len(turn.Calls) > 0 {
		s.params.Messages = append(s.params.Messages, resp.ToParam())
	}
	return turn, nil
}

func (s *anthropicStep) AddToolResults(results []toolResult) {
	blocks := make([]anthropic.ContentBlockParamUnion, 0, len(results))
	for _, result := range results {
		blocks = append(blocks, anthropic.NewToolResultBlock(result.ID, result.Content, result.IsError))
	}
	s.params.Messages = append(s.params.Messages, anthropic.NewUserMessage(blocks...))
}
