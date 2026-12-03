// Package delegation verifies and delivers signed grants under registered authorization modes.
package delegation

import (
	"context"
	"maps"
	"strings"
	"sync"

	"grad/protocol"
	"grad/protocol/registry"
)

// ModeInput is derived from one fixed state view after the grant chain and
// credentials have been verified. A plugin may impose additional restrictions.
type ModeInput struct {
	Task          registry.Task
	Rule          registry.AuthModeRule
	RootIssuer    registry.Identity
	RootRecipient registry.Identity
	Principal     registry.Domain
	ResourceOwner string
}

type Mode struct {
	Validate func(context.Context, ModeInput) error
	Rego     string
}

// AuthModeRegistry holds host-approved off-chain extensions. The ledger rule
// remains authoritative, and a plugin can only restrict it.
type AuthModeRegistry struct {
	mu    sync.RWMutex
	modes map[string]Mode
}

func NewAuthModeRegistry() *AuthModeRegistry {
	return &AuthModeRegistry{modes: map[string]Mode{
		registry.ModeResourcePreauth: {},
		registry.ModeDomainAuthority: {},
	}}
}

func (r *AuthModeRegistry) Register(id string, mode Mode) error {
	if r == nil || !registry.ValidModeID(id) || mode.Validate == nil || strings.TrimSpace(mode.Rego) == "" {
		return registry.NewError(protocol.ErrCodeInvalidSchema, "mode id, verifier and policy module are required")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.modes[id]; exists {
		return registry.NewError(protocol.ErrCodeInvalidSchema, "mode is already registered")
	}
	if r.modes == nil {
		r.modes = make(map[string]Mode)
	}
	r.modes[id] = mode
	return nil
}

// ValidateRoot verifies the on-chain rule and applies the registered off-chain
// check. Pass the root claims from a verified chain.
func (r *AuthModeRegistry) ValidateRoot(ctx context.Context, snapshot *protocol.SnapshotView, root protocol.GrantClaims) error {
	if snapshot == nil {
		return registry.NewError(protocol.ErrCodeStateUnavailable, "mode snapshot unavailable")
	}
	rule, found := snapshot.AuthModeRules[root.AuthorizationMode]
	if !found || rule.ModeID != root.AuthorizationMode {
		return registry.NewError(protocol.ErrCodeAuthorizationModeMismatch, "authorization mode is not registered on the ledger")
	}
	if r == nil {
		r = NewAuthModeRegistry()
	}
	r.mu.RLock()
	mode, registered := r.modes[root.AuthorizationMode]
	r.mu.RUnlock()
	if !registered {
		return registry.NewError(protocol.ErrCodeAuthorizationModeMismatch, "authorization mode has no local verifier")
	}
	input := ModeInput{
		Task: snapshot.Tasks[root.TaskID], Rule: rule,
		RootIssuer: snapshot.Identities[root.Issuer], RootRecipient: snapshot.Identities[root.Grantee],
		Principal: snapshot.Domains[root.PrincipalDomain], ResourceOwner: snapshot.ResourceOwner,
	}
	if !rule.AllowsRoot(input.Task, input.RootIssuer, input.RootRecipient, input.Principal, input.ResourceOwner) {
		return registry.NewError(protocol.ErrCodeRootAuthorityInvalid, "root authority is invalid")
	}
	if mode.Validate != nil {
		return mode.Validate(ctx, input)
	}
	return nil
}

// Snapshot freezes the registered verifiers for a host that seals its policy at startup.
func (r *AuthModeRegistry) Snapshot() *AuthModeRegistry {
	if r == nil {
		return NewAuthModeRegistry()
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return &AuthModeRegistry{modes: maps.Clone(r.modes)}
}

// PolicyModules copies the installed modules for use in a sealed policy bundle.
func (r *AuthModeRegistry) PolicyModules() (map[string]string, map[string][]byte) {
	mapping := make(map[string]string)
	modules := make(map[string][]byte)
	if r == nil {
		return mapping, modules
	}
	r.mu.RLock()
	registered := maps.Clone(r.modes)
	r.mu.RUnlock()
	for id, mode := range registered {
		if mode.Rego != "" {
			filename := "mode_" + strings.ToLower(id) + ".rego"
			mapping[id], modules[filename] = filename, []byte(mode.Rego)
		}
	}
	return mapping, modules
}
