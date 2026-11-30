// Package mtls binds internal service callers to verified mTLS transport identities.
package mtls

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"

	"grad/platform/internal/localhttp"
)

// MSPIDURIPrefix identifies the URI SAN carrying a Fabric MSP identifier.
const MSPIDURIPrefix = "urn:grad:msp:"

// Identity is installed by a trusted host or extracted from a verified client certificate,
// never decoded from self-asserted HTTP request headers.
type Identity struct {
	DID         string
	Role        string
	MSPID       string
	Fingerprint string
}

type identityKey struct{}

// WithIdentity attaches a trusted Identity for in-process dispatch by the service host.
// Network adapters must rely on verified client certificates instead.
func WithIdentity(ctx context.Context, id Identity) context.Context {
	return context.WithValue(ctx, identityKey{}, id)
}

// Caller extracts the verified transport Identity from r.
// Self-asserted headers are always ignored, even when a client certificate is present.
func Caller(r *http.Request) (Identity, bool) {
	if r == nil {
		return Identity{}, false
	}
	if id, ok := r.Context().Value(identityKey{}).(Identity); ok {
		return id, id.Role != ""
	}
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.VerifiedChains[0]) == 0 {
		return Identity{}, false
	}
	leaf := r.TLS.VerifiedChains[0][0]
	if leaf == nil || len(leaf.Subject.OrganizationalUnit) != 1 {
		return Identity{}, false
	}
	role := strings.TrimSpace(leaf.Subject.OrganizationalUnit[0])
	if role == "" {
		return Identity{}, false
	}
	id := Identity{Role: strings.ToUpper(role)}
	for _, uri := range leaf.URIs {
		if uri == nil {
			return Identity{}, false
		}
		s := uri.String()
		switch {
		case uri.Scheme == "did":
			if id.DID != "" || uri.Opaque == "" {
				return Identity{}, false
			}
			id.DID = s
		case strings.HasPrefix(s, MSPIDURIPrefix):
			mspID := strings.TrimPrefix(s, MSPIDURIPrefix)
			if id.MSPID != "" || strings.TrimSpace(mspID) == "" {
				return Identity{}, false
			}
			id.MSPID = mspID
		}
	}
	if id.DID == "" || id.MSPID == "" {
		return Identity{}, false
	}
	sum := sha256.Sum256(leaf.Raw)
	id.Fingerprint = hex.EncodeToString(sum[:])
	return id, true
}

type localTransport struct {
	handler  http.Handler
	identity Identity
}

func (t localTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(WithIdentity(r.Context(), t.identity))
	return (localhttp.Transport{Handler: t.handler}).RoundTrip(r)
}

// NewLocalClient creates an explicit role-bound in-process channel.
// It never grants identities to incoming network requests.
func NewLocalClient(handler http.Handler, identity Identity) *http.Client {
	return &http.Client{Transport: localTransport{handler: handler, identity: identity}}
}
