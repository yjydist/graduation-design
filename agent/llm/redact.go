package llm

import (
	"context"
	"errors"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/openai/openai-go"

	"grad/agent/internal/redact"
)

// SanitizeText redacts private key PEM blocks, compact JWS tokens, SD-JWT disclosure
// segments, and any caller-supplied secret strings (such as API keys).
func SanitizeText(s string, secrets ...string) string {
	return redact.Text(s, secrets...)
}

// SanitizeMap returns a deep-sanitized copy of a JSON-compatible map without
// exposing private keys, raw tokens, disclosures, or caller-supplied secrets.
func SanitizeMap(in map[string]any, secrets ...string) map[string]any {
	return redact.Map(in, secrets...)
}

// SanitizedError preserves a provider HTTP status and context cancellation
// classification without retaining the provider's raw response or request.
type SanitizedError struct {
	message    string
	StatusCode int
	cause      error
}

func (e *SanitizedError) Error() string { return e.message }
func (e *SanitizedError) Unwrap() error { return e.cause }

// SanitizeError makes an error safe to pass outside the provider boundary.
func SanitizeError(err error, secrets ...string) error {
	if err == nil {
		return nil
	}
	clean := &SanitizedError{message: SanitizeText(err.Error(), secrets...)}
	var openAIError *openai.Error
	var anthropicError *anthropic.Error
	switch {
	case errors.As(err, &openAIError):
		clean.StatusCode = openAIError.StatusCode
	case errors.As(err, &anthropicError):
		clean.StatusCode = anthropicError.StatusCode
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		clean.cause = context.DeadlineExceeded
	case errors.Is(err, context.Canceled):
		clean.cause = context.Canceled
	}
	return clean
}
