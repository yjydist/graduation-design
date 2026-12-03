package wallet_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"grad/framework/wallet"
	"grad/protocol"
	"grad/protocol/registry"
)

func TestScopedChildDelegationUsesStableDistinctKeysAndChecksBounds(t *testing.T) {
	const recipient = "did:web:caller.example:agents:recipient"
	var submissions []string
	var replacements []*registry.Mutation
	var conflictingTrust bool
	_, scope, port, bundle := newWalletScope(t, wallet.NewMemoryIntentStore(), func(cfg *wallet.Config) {
		cfg.ResolveRecipient = func(_ context.Context, did string) (wallet.Recipient, error) {
			r := wallet.Recipient{DID: did, KeyVersion: 1, CredentialID: "credential:recipient", Presentation: "fixture~"}
			if conflictingTrust {
				r.TrustPaths = []protocol.TrustPathEntry{
					{Issuer: "did:web:caller.example:registrar", DomainCertification: "different-certification"},
				}
			}
			return r, nil
		}
		cfg.SubmitGrant = func(_ context.Context, key string, _ protocol.DelegationEvidence, replaced *registry.Mutation) error {
			submissions = append(submissions, key)
			replacements = append(replacements, replaced)
			return nil
		}
	})
	input := wallet.DelegateInput{
		RecipientDID: recipient, Resources: bundle.TaskSpec.Resources, Actions: bundle.TaskSpec.Actions,
		Audiences: []string{audience}, Constraints: protocol.Constraints{},
		NotBefore: port.now.Unix(), ExpiresAt: port.now.Add(time.Minute).Unix(), RemainingDepth: 1,
	}
	ctx := t.Context()
	first, err := scope.Delegate(ctx, input)
	require.NoError(t, err)
	retry, err := scope.Delegate(ctx, input)
	require.NoError(t, err)
	require.Equal(t, first, retry)
	input.ExpiresAt -= 1
	second, err := scope.Delegate(ctx, input)
	require.NoError(t, err)
	require.NotEqual(t, first.ID, second.ID)
	require.Equal(t, submissions[0], submissions[1])
	require.NotEqual(t, submissions[0], submissions[2])

	old := registry.Mutation{
		Bound: registry.Bound{DeploymentID: registry.Digest([]byte("other deployment"))},
		ID:    first.ID, ExpectedRevision: 1, ExpectedDigest: registry.Digest([]byte("old child")),
	}
	_, err = scope.Replace(ctx, old, input)
	require.Error(t, err)
	proof, err := protocol.ParseCompactJWS(bundle.Grants[0], protocol.TypeGrantJWS)
	require.NoError(t, err)
	var parent protocol.GrantClaims
	require.NoError(t, protocol.DecodeStrictJSON(proof.PayloadBytes, &parent))
	old.DeploymentID = parent.DeploymentID
	_, err = scope.Replace(ctx, old, input)
	require.NoError(t, err)
	require.Equal(t, &old, replacements[3])
	input.RemainingDepth = 2
	_, err = scope.Replace(ctx, old, input)
	require.Equal(t, protocol.ErrCodeDelegationExpansion, registry.CodeOf(err))
	input.RemainingDepth = 1
	input.RecipientDID = attemptDID
	_, err = scope.Delegate(ctx, input)
	require.ErrorContains(t, err, "invalid trusted recipient")
	input.RecipientDID = recipient
	conflictingTrust = true
	_, err = scope.Delegate(ctx, input)
	require.ErrorContains(t, err, "conflicting certification")
	require.Len(t, submissions, 4)
}
