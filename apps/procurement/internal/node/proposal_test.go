package node

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"grad/framework/storage/fabric"
	"grad/procurement/auth"
	"grad/procurement/domain"
	"grad/protocol"
	"grad/protocol/registry"
)

func TestProposalScopesRequireAssistantGrant(t *testing.T) {
	for _, profile := range []struct {
		domainID string
		role     auth.Role
		extra    domain.ToolName
	}{
		{"A", auth.RoleBuyer, domain.ProposePurchaseTool},
		{"B", auth.RoleAdmin, domain.ProposeAuthorityTool},
		{"C", auth.RoleAuditor, domain.ProposeAuditTool},
	} {
		t.Run(string(profile.role), func(t *testing.T) {
			resolver := authority{domain: profile.domainID, state: &state{deploy: &fabric.Deployment{DeploymentID: "demo"}}}
			external := auth.MCPIdentity{DeploymentID: "demo", DomainID: profile.domainID, Kind: auth.TokenUser, Role: profile.role}
			ordinary, err := resolver.AllowedScopes(t.Context(), external)
			if err != nil || len(ordinary) == 0 || slices.Contains(ordinary, string(profile.extra)) {
				t.Fatalf("external scopes = %v, err %v", ordinary, err)
			}
			bound := external
			bound.Assistant = &auth.AssistantGrant{}
			assistant, err := resolver.AllowedScopes(t.Context(), bound)
			if err != nil || !slices.Contains(assistant, string(profile.extra)) || len(assistant) <= len(ordinary) {
				t.Fatalf("assistant scopes = %v, err %v", assistant, err)
			}
		})
	}
}

func TestRetryGrantBindsOriginalPathAndCurrentAuthorization(t *testing.T) {
	now := time.Now()
	run := domain.Run{RunID: "run", TaskID: "task", Task: domain.Draft{ExpiresAt: now.Add(time.Hour).Unix(), Mode: registry.ModeResourcePreauth}}
	interval := registry.Interval{NBF: now.Add(-time.Minute).Unix(), EXP: run.Task.ExpiresAt}
	g1 := registry.Grant{ID: run.GrantID("G1"), Interval: interval, Version: registry.Version{Status: registry.Active, Revision: 2}}
	g2 := registry.Grant{ID: "g2", Parent: g1.ID, Task: run.TaskID, Mode: run.Task.Mode, Grantee: "B1",
		Interval: interval, Version: registry.Version{Status: registry.Active, Revision: 1}}
	target := domain.Dispatch{Run: run, Actor: "B1", GrantID: g2.ID, Phase: "EXECUTE"}
	snapshot := &protocol.SnapshotView{Now: now, Grants: map[string]registry.Grant{g1.ID: g1, g2.ID: g2}}
	require.NoError(t, verifyRetryGrant(snapshot, target, g1.Revision))
	for _, change := range []string{registry.Suspended, registry.Revoked} {
		g1.Status = change
		snapshot.Grants[g1.ID] = g1
		require.True(t, registry.HasCode(verifyRetryGrant(snapshot, target, g1.Revision), protocol.ErrCodeAncestorInactive))
	}
	g1.Status, g1.Revision = registry.Active, 4
	snapshot.Grants[g1.ID] = g1
	require.True(t, registry.HasCode(verifyRetryGrant(snapshot, target, 2), protocol.ErrCodeStateChanged))
	require.NoError(t, verifyRetryGrant(snapshot, target, 4))
	old := target
	old.ReconcileOnly = true
	require.True(t, registry.HasCode(verifyRetryGrant(snapshot, old, 4), protocol.ErrCodeStateChanged))
	mismatch := target
	mismatch.Actor = "B2"
	require.True(t, registry.HasCode(verifyRetryGrant(snapshot, mismatch, 4), protocol.ErrCodeStateChanged))
	snapshot.Now = time.Unix(run.Task.ExpiresAt, 0)
	require.True(t, registry.HasCode(verifyRetryGrant(snapshot, target, 4), protocol.ErrCodeStateChanged))
}
