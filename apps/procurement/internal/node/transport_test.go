package node

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"grad/framework/gateway"
	"grad/procurement/domain"
	"grad/protocol"
	"grad/protocol/registry"
)

func TestDeniedDecisionReferencesHistoricalLeafIssuer(t *testing.T) {
	const actor = "did:web:b.local:b1"
	decision := gateway.DecisionRecord{
		Actor: actor, GrantPath: []string{"root", "leaf"}, Outcome: gateway.DecisionDeny, Code: domain.CodeAmountLimit,
	}
	credential := registry.Credential{ID: "verified", Subject: actor, Issuer: "did:web:b.local:issuer"}
	snapshot := &protocol.SnapshotView{
		Grants: map[string]registry.Grant{"leaf": {Grantee: actor, GranteeCredential: credential.ID}},
		Credentials: map[string]registry.Credential{
			credential.ID: credential,
			"unrelated":   {ID: "unrelated", Subject: actor, Issuer: "did:web:other.local:issuer"},
		},
	}
	require.Equal(t, credential, historicalLeafCredential(snapshot, decision))
	decision.Actor = "did:web:b.local:b2"
	require.Empty(t, historicalLeafCredential(snapshot, decision))
}

func TestDelegationLimitsFromAnchoredMaterial(t *testing.T) {
	key, err := protocol.GenerateP256Key()
	require.NoError(t, err)
	const task = "task"
	signGrant := func(id string, amount int64) string {
		t.Helper()
		claims, err := protocol.MarshalJCS(protocol.GrantClaims{
			ID: id, TaskID: task, Resources: []string{}, Actions: []string{}, Audiences: []string{},
			Constraints: protocol.Constraints{"amountMinor": {Operator: "max", Value: json.RawMessage(strconv.FormatInt(amount, 10))}},
		})
		require.NoError(t, err)
		compact, err := protocol.SignCompactJWS(key, protocol.TypeGrantJWS, "did:web:issuer.example#key", claims)
		require.NoError(t, err)
		return compact
	}
	root, child := signGrant("root", 120000), signGrant("child", 80000)
	snapshot := &protocol.SnapshotView{Grants: map[string]registry.Grant{
		"root":    {ID: "root", Task: task, Grantee: "buyer", Mode: registry.ModeResourcePreauth, Digest: registry.Digest([]byte(root))},
		"child":   {ID: "child", Task: task, Grantee: "agent", Digest: registry.Digest([]byte(child))},
		"stale":   {ID: "stale", Task: task, Grantee: "agent", Digest: registry.Digest([]byte(signGrant("stale", 50000)))},
		"other":   {ID: "other", Task: "another-task", Grantee: "agent"},
		"decided": {ID: "decided", Task: task, Grantee: "agent"},
	}}
	fromDecision := int64(60000)
	grants := []domain.DelegationEvidence{
		{GrantID: "root"}, {GrantID: "child"}, {GrantID: "stale"},
		{GrantID: "other"}, {GrantID: "decided", MaxAmountMinor: &fromDecision, DecisionID: "decision"},
	}
	delivery := func(_ context.Context, recipient, id string, received bool) (protocol.DelegationEvidence, error) {
		switch id {
		case "root":
			require.Equal(t, "buyer", recipient)
			require.False(t, received, "supplier can project RP issuance without a receipt")
			return protocol.DelegationEvidence{Grants: []string{root}}, nil
		case "child":
			require.Equal(t, "agent", recipient)
			if received {
				return protocol.DelegationEvidence{Grants: []string{root, child}}, nil
			}
		case "stale":
			return protocol.DelegationEvidence{Grants: []string{root}}, nil
		default:
			t.Fatalf("unexpected material lookup for %q", id)
		}
		return protocol.DelegationEvidence{}, registry.Reject(protocol.ErrCodeMaterialNotSynced)
	}
	require.NoError(t, fillDelegationLimits(t.Context(), task, snapshot, grants, delivery))
	require.NotNil(t, grants[0].MaxAmountMinor)
	require.EqualValues(t, 120000, *grants[0].MaxAmountMinor)
	require.NotNil(t, grants[1].MaxAmountMinor)
	require.EqualValues(t, 80000, *grants[1].MaxAmountMinor)
	require.Nil(t, grants[2].MaxAmountMinor)
	require.Nil(t, grants[3].MaxAmountMinor)
	require.Equal(t, &fromDecision, grants[4].MaxAmountMinor)
	require.Equal(t, "decision", grants[4].DecisionID)
}
