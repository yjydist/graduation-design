// Package redact removes protocol secrets from diagnostic text and tool output.
package redact

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
)

// MinSecretLength keeps short literal values from masking ordinary text.
const MinSecretLength = 6

var (
	privateKeyPEM = regexp.MustCompile(`(?s)-----BEGIN [^-]*PRIVATE KEY-----.*?-----END [^-]*PRIVATE KEY-----`)
	compactJWS    = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`)
	disclosure    = regexp.MustCompile(`~[A-Za-z0-9_-]{8,}`)
)

// Text removes private key PEM, compact JWS, SD-JWT disclosures, and explicit
// secrets. Very short explicit values are skipped to preserve diagnostic text.
// The caller supplies the marker for explicit secrets to fit the output surface.
func Text(input, secretMarker string, secrets ...string) string {
	clean := privateKeyPEM.ReplaceAllString(input, "[REDACTED_PRIVATE_KEY]")
	clean = compactJWS.ReplaceAllString(clean, "[REDACTED_TOKEN]")
	clean = disclosure.ReplaceAllString(clean, "~[REDACTED_DISCLOSURE]")

	ordered := slices.Clone(secrets)
	// Match longer secrets first when two secrets share the same prefix.
	slices.SortFunc(ordered, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	replacements := make([]string, 0, 2*len(ordered))
	for _, secret := range ordered {
		if len(secret) >= MinSecretLength {
			replacements = append(replacements, secret, secretMarker)
		}
	}
	return strings.NewReplacer(replacements...).Replace(clean)
}
