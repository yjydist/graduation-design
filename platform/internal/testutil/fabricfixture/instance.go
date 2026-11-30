// Package fabricfixture builds offline fixtures for Fabric composition and CLI tests.
package fabricfixture

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"grad/platform/core/ledger/fabric"
	"grad/platform/core/ledger/provision"
	"grad/platform/seed"
	"grad/protocol/registry"
)

// NewOfflineInstance writes a deployment and fixture enrollments without a running Fabric network.
func NewOfflineInstance(t *testing.T) (*fabric.Instance, *fabric.Deployment) {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "network.env"), []byte("FABRIC_DB=5432\n"), 0644))

	inst, err := seed.OpenInstance(dir)
	require.NoError(t, err)
	writeTestRoleCerts(t, inst)

	now := time.Now().UTC().Truncate(time.Second)
	mat, err := provision.EnsureBootstrapMaterials(inst, now)
	require.NoError(t, err)

	bindings := map[string]registry.Management{}
	for _, role := range []string{"init", "T", "U", "C"} {
		m, _, err := inst.Role(role)
		require.NoError(t, err)
		bindings[role] = m
	}

	fields := registry.DeploymentFields{
		ChannelID:     registry.Channel,
		GenesisHash:   registry.Digest([]byte("genesis/" + t.Name())),
		InstanceID:    registry.Digest([]byte("instance/" + t.Name())),
		RegistryName:  registry.Registry,
		SchemaVersion: registry.Schema,
	}
	boot := registry.Bootstrap{
		DeploymentFields: fields,
		Root: registry.RootRecord{
			DID:            "did:web:t.local",
			Management:     bindings["T"],
			DocumentDigest: mat.RootDIDDigest,
			KeyID:          "did:web:t.local#key-1",
			KeyVersion:     1,
			PublicKey:      mat.RootPubHex,
		},
		Initializer:        bindings["init"],
		TaskCreator:        registry.TaskAuthority{Domain: "A", Subject: seed.SubjectU, Management: bindings["U"]},
		ResourceID:         registry.Digest([]byte("resource:" + seed.SubjectC)),
		ResourceOwner:      seed.SubjectC,
		ResourceManagement: bindings["C"],
	}
	bootRaw, err := json.Marshal(boot)
	require.NoError(t, err)
	require.NoError(t, provision.WritePublicFile(inst.RegistryPath("bootstrap.json"), bootRaw))

	dep := &fabric.Deployment{
		DeploymentFields: fields,
		DeploymentID:     fields.DeploymentID(),
		ConfigDigest:     registry.Digest([]byte("config/" + t.Name())),
		BootstrapDigest:  registry.Digest(bootRaw),
		BuildDigest:      registry.Digest([]byte("build/" + t.Name())),
		SourceDigest:     registry.Digest([]byte("source/" + t.Name())),
		PackageIDs: map[string]string{
			"a": "authregistry_a:" + registry.Digest([]byte("pkg-a")),
			"b": "authregistry_b:" + registry.Digest([]byte("pkg-b")),
			"c": "authregistry_c:" + registry.Digest([]byte("pkg-c")),
		},
		DefinitionDigest: registry.Digest([]byte("def/" + t.Name())),
		DefinitionBlock:  fabric.Point{Number: 1, Hash: registry.Digest([]byte("blk1"))},
		DefinitionTxID:   registry.Digest([]byte("deftx")),
		InitBlock:        fabric.Point{Number: 2, Hash: registry.Digest([]byte("blk2"))},
		Bootstrap:        boot,
	}
	require.NoError(t, provision.WriteJSON(inst.RegistryPath("deployment.json"), dep))
	return inst, dep
}

func writeTestRoleCerts(t *testing.T, inst *fabric.Instance) {
	t.Helper()
	type loc struct{ org, user string }
	locs := map[string]loc{
		"init":                        {"a", "User1"},
		"T":                           {"t", "User1"},
		"domainA":                     {"a", "User2"},
		"registrarA":                  {"a", "User3"},
		"IA":                          {"a", "User4"},
		"U":                           {"a", "User5"},
		"A1":                          {"a", "User6"},
		"alt":                         {"a", "User7"},
		"PA":                          {"a", "User9"},
		"domainB":                     {"b", "User2"},
		"registrarB":                  {"b", "User3"},
		"IB":                          {"b", "User4"},
		"B1":                          {"b", "User5"},
		"U-in-B":                      {"b", "User6"},
		"B2":                          {"b", "User8"},
		"recoverB":                    {"b", "User9"},
		seed.PurchasingAuthorityBRole: {"b", "User7"},
		"domainC":                     {"c", "User2"},
		"registrarC":                  {"c", "User3"},
		"IC":                          {"c", "User4"},
		"C":                           {"c", "User5"},
		"probe1":                      {"c", "User6"},
		"probe2":                      {"c", "User7"},
		"read":                        {"c", "User8"},
	}
	now := time.Now().UTC()
	for _, r := range locs {
		user := r.user + "@" + r.org + ".local"
		certPath := filepath.Join(inst.OrgDir(r.org), "users", user, "msp", "signcerts", user+"-cert.pem")
		require.NoError(t, os.MkdirAll(filepath.Dir(certPath), 0755))
		priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(t, err)
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(1),
			Subject:      pkix.Name{CommonName: user},
			NotBefore:    now.Add(-time.Hour),
			NotAfter:     now.Add(24 * time.Hour),
			KeyUsage:     x509.KeyUsageDigitalSignature,
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
		require.NoError(t, err)
		certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		require.NoError(t, os.WriteFile(certPath, certPEM, 0644))
	}
}
