package delegation

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"grad/protocol"
	"grad/protocol/registry"
)

func TestCustomModeRequiresBothRegistries(t *testing.T) {
	const name = "SELF_DELEGATION"
	mode := registry.AuthModeRule{
		ModeID: name, IssuerRule: registry.IssuerTaskCreator,
		AllowedIssuerKinds: []string{registry.EntityUser}, RequireSameDomain: true,
	}
	const issuer, holder = "did:web:example.test:principal", "did:web:example.test:assistant"
	snap := &protocol.SnapshotView{
		AuthModeRules: map[string]registry.AuthModeRule{name: mode},
		Tasks:         map[string]registry.Task{"task": {ID: "task", Mode: name, Domain: "X", Creator: issuer}},
		Identities: map[string]registry.Identity{
			issuer: {ID: issuer, Domain: "X", Kind: registry.EntityUser, Version: registry.Version{Status: registry.Active}},
			holder: {ID: holder, Domain: "X", Kind: registry.EntityAgent, Version: registry.Version{Status: registry.Active}},
		},
	}
	grant := protocol.GrantClaims{AuthorizationMode: name, TaskID: "task", Issuer: issuer, Grantee: holder, PrincipalDomain: "X"}
	modes := NewAuthModeRegistry()
	require.True(t, registry.HasCode(modes.ValidateRoot(t.Context(), snap, grant), protocol.ErrCodeAuthorizationModeMismatch))
	calls := 0
	require.NoError(t, modes.Register(name, Mode{
		Validate: func(_ context.Context, input ModeInput) error {
			calls++
			require.Equal(t, issuer, input.RootIssuer.ID)
			return nil
		},
		Rego: "package mode.self_delegation\nallow := true\n",
	}))
	require.NoError(t, modes.ValidateRoot(t.Context(), snap, grant))
	require.Equal(t, 1, calls)
	mapping, files := modes.PolicyModules()
	require.NotEmpty(t, files[mapping[name]])

	grant.Issuer, grant.Grantee = holder, issuer
	require.True(t, registry.HasCode(modes.ValidateRoot(t.Context(), snap, grant), protocol.ErrCodeRootAuthorityInvalid))
	require.Equal(t, 1, calls)
	delete(snap.AuthModeRules, name)
	require.True(t, registry.HasCode(modes.ValidateRoot(t.Context(), snap, grant), protocol.ErrCodeAuthorizationModeMismatch))
}
