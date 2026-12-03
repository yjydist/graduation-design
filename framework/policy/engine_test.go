package policy

import (
	"testing"

	"github.com/stretchr/testify/require"

	"grad/protocol"
	"grad/protocol/registry"
)

func TestPolicyBundleBindingAndEvaluation(t *testing.T) {
	deployment := protocol.DigestBytes([]byte("deployment fixture"))
	const service = "did:web:records.example.test"
	const mode = "SELF_DELEGATION"
	root := registry.RootRecord{DID: "did:web:root.example.test", KeyVersion: 1}
	manifest := Manifest{
		DeploymentID: deployment, ServiceDID: service, PolicyID: "records",
		PolicyVersion: "1", Deadline: 200, ModeModules: map[string]string{mode: "self.rego"},
	}
	files, digest, err := BuildBundle(manifest, root, map[string][]byte{
		"document.rego": []byte(`package application
allow if input.request.action == "doc.read"
`),
		"self.rego": []byte(`package mode.self_delegation
allow if input.actorRole == "reader"
`),
	})
	require.NoError(t, err)
	engine, err := Load(t.Context(), files, digest, deployment, service, root)
	require.NoError(t, err)
	required := map[string]string{mode: "registered.rego"}
	require.NoError(t, engine.ValidateModeModules(required, map[string][]byte{"registered.rego": files["self.rego"]}))
	require.Error(t, engine.ValidateModeModules(required, map[string][]byte{"registered.rego": []byte("different")}))
	require.Error(t, engine.ValidateModeModules(map[string]string{"UNSEALED": "registered.rego"}, nil))
	input := Input{
		DeploymentID: deployment, ServiceDID: service, AuthorizationMode: mode,
		ActorRole: "reader", Now: 100, Request: protocol.AccessRequest{Action: "doc.read"},
		Context:      Context{Fresh: true, RiskLevel: RiskElevated},
		Verification: Verification{Identity: true, Task: true, Path: true, Constraints: true, BeforeDeadline: true},
	}
	decision, err := engine.Evaluate(t.Context(), input)
	require.NoError(t, err)
	require.True(t, decision.Allow)
	for _, invalidate := range []func(*Input){
		func(in *Input) { in.AuthorizationMode = mode; in.ActorRole = "guest" },
		func(in *Input) { in.Context.RiskLevel = RiskBlocked },
		func(in *Input) { in.Context.Fresh = false },
		func(in *Input) { in.Verification.Constraints = false },
		func(in *Input) { in.Now = 200 },
		func(in *Input) { in.Request.Action = "doc.write" },
	} {
		invalid := input
		invalidate(&invalid)
		decision, err = engine.Evaluate(t.Context(), invalid)
		require.True(t, registry.HasCode(err, protocol.ErrCodePolicyDenied), "%v", err)
		require.False(t, decision.Allow)
	}
	_, err = Load(t.Context(), files, digest, deployment, service, registry.RootRecord{})
	require.True(t, registry.HasCode(err, protocol.ErrCodeRootAuthorityInvalid))
	files["self.rego"] = []byte("changed")
	_, err = Load(t.Context(), files, digest, deployment, service, root)
	require.True(t, registry.HasCode(err, protocol.ErrCodeBindingMismatch))
}

func TestPolicyBundleRejectsUnsafeModules(t *testing.T) {
	manifest := Manifest{
		DeploymentID: protocol.DigestBytes([]byte(t.Name())), ServiceDID: "did:web:records.example.test",
		PolicyID: "test", PolicyVersion: "1",
	}
	root := registry.RootRecord{DID: "did:web:root.example.test"}
	for _, expression := range []string{
		`allow if time.now_ns() > 0`,
		`allow if http.send({"method": "get", "url": "http://example.test"}).status_code == 200`,
		`allow if input.context.fresh with input.context.fresh as true`,
	} {
		files, digest, err := BuildBundle(manifest, root, map[string][]byte{
			"rule.rego": []byte("package application\n" + expression + "\n"),
		})
		require.NoError(t, err)
		_, err = Load(t.Context(), files, digest, manifest.DeploymentID, manifest.ServiceDID, root)
		require.Error(t, err, expression)
	}
}

func TestPolicyDigestIncludesEvaluatedBaseline(t *testing.T) {
	manifest := Manifest{
		DeploymentID: protocol.DigestBytes([]byte(t.Name())),
		ServiceDID:   "did:web:records.example.test", PolicyID: "archive", PolicyVersion: "1",
	}
	root := registry.RootRecord{DID: "did:web:root.example.test"}
	files, current, err := BuildBundle(manifest, root, map[string][]byte{"rule.rego": []byte("package application\nallow := true\n")})
	require.NoError(t, err)
	require.Equal(t, baseline, string(files[baselineFile]))
	engine, err := Load(t.Context(), files, current, manifest.DeploymentID, manifest.ServiceDID, root)
	require.NoError(t, err)
	input := Input{
		DeploymentID: manifest.DeploymentID, ServiceDID: manifest.ServiceDID, Now: 1,
		Context:      Context{Fresh: true, RiskLevel: RiskNormal},
		Verification: Verification{Identity: true, Task: true, Path: true, Constraints: true, BeforeDeadline: true},
	}
	decision, err := engine.Evaluate(t.Context(), input)
	require.NoError(t, err)
	require.True(t, decision.Allow)
	require.Equal(t, current, decision.PolicyDigest)

	var sealed Manifest
	require.NoError(t, protocol.DecodeStrictJSON(files[ManifestFile], &sealed))
	files[baselineFile] = []byte("package framework\nallow := false\n")
	sealed.Files = listDigests(files)
	files[ManifestFile], err = protocol.MarshalJCS(sealed)
	require.NoError(t, err)
	historical := protocol.DigestBytes(files[ManifestFile])
	require.NotEqual(t, historical, current)
	_, err = Load(t.Context(), files, historical, manifest.DeploymentID, manifest.ServiceDID, root)
	require.Equal(t, protocol.ErrCodeBindingMismatch, registry.CodeOf(err))
	_, err = LoadArchived(t.Context(), files, current, manifest.DeploymentID, manifest.ServiceDID, root)
	require.Equal(t, protocol.ErrCodeBindingMismatch, registry.CodeOf(err))
	old, err := LoadArchived(t.Context(), files, historical, manifest.DeploymentID, manifest.ServiceDID, root)
	require.NoError(t, err)
	decision, err = old.Evaluate(t.Context(), input)
	require.Equal(t, protocol.ErrCodePolicyDenied, registry.CodeOf(err))
	require.False(t, decision.Allow)
	require.Equal(t, historical, decision.PolicyDigest)
}
