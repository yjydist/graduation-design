// Package redact removes protocol secrets from diagnostic text and tool output.
package redact

import (
	"cmp"
	"encoding/json"
	"io"
	"regexp"
	"slices"
	"strings"
)

var (
	privateKeyPEM = regexp.MustCompile(`(?s)-----BEGIN [^-]*PRIVATE KEY-----.*?-----END [^-]*PRIVATE KEY-----`)
	compactJWS    = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`)
	mcpBearer     = regexp.MustCompile(`mcp_[A-Za-z0-9_-]{43}`)
	disclosure    = regexp.MustCompile(`~[A-Za-z0-9_-]{8,}`)
)

// Text removes private key PEM, compact JWS, SD-JWT disclosures, MCP bearers, and explicit
// secrets, including short credentials used by local providers.
func Text(input string, secrets ...string) string {
	ordered := slices.Clone(secrets)
	// Match longer secrets first when two secrets share the same prefix.
	slices.SortFunc(ordered, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	replacements := make([]string, 0, 2*len(ordered))
	for _, secret := range ordered {
		if secret != "" {
			replacements = append(replacements, secret, "[REDACTED_API_KEY]")
		}
	}
	clean := strings.NewReplacer(replacements...).Replace(input)
	clean = privateKeyPEM.ReplaceAllString(clean, "[REDACTED_PRIVATE_KEY]")
	clean = compactJWS.ReplaceAllString(clean, "[REDACTED_TOKEN]")
	clean = disclosure.ReplaceAllString(clean, "~[REDACTED_DISCLOSURE]")
	return mcpBearer.ReplaceAllString(clean, "[REDACTED_TOKEN]")
}

// Map returns a redacted copy of an object without mutating the source.
func Map(in map[string]any, secrets ...string) map[string]any {
	if len(in) == 0 {
		return in
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[Text(k, secrets...)] = sanitizeValue(v, secrets...)
	}
	return out
}

func sanitizeValue(v any, secrets ...string) any {
	switch tv := v.(type) {
	case nil, bool, json.Number, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return tv
	case string:
		return Text(tv, secrets...)
	case map[string]any:
		return Map(tv, secrets...)
	case []any:
		out := make([]any, len(tv))
		for i, item := range tv {
			out[i] = sanitizeValue(item, secrets...)
		}
		return out
	default:
		raw, err := json.Marshal(tv)
		if err != nil {
			return Text(err.Error(), secrets...)
		}
		var decoded any
		if err := json.Unmarshal(raw, &decoded); err != nil {
			return Text(string(raw), secrets...)
		}
		return sanitizeValue(decoded, secrets...)
	}
}

// Decode a JSON result before redacting it so escaped PEMs and credentials
// receive the same treatment as plain text without corrupting the JSON.
func JSONText(s string, secrets ...string) string {
	var body any
	decoder := json.NewDecoder(strings.NewReader(s))
	decoder.UseNumber()
	if err := decoder.Decode(&body); err != nil {
		return Text(s, secrets...)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return Text(s, secrets...)
	}
	raw, err := json.Marshal(sanitizeValue(body, secrets...))
	if err != nil {
		return Text(s, secrets...)
	}
	return string(raw)
}
