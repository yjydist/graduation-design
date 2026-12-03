package provision

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"grad/framework/storage/fabric"
	"grad/protocol/registry"
)

func TestRegistrySourceDigestScope(t *testing.T) {
	realDigest, err := RegistrySourceDigest()
	require.NoError(t, err)
	assert.True(t, registry.IsDigest(realDigest))

	root := t.TempDir()
	writeFile := func(rel, content string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0755))
		require.NoError(t, os.WriteFile(p, []byte(content), 0644))
	}
	writeFile("chaincode/go.mod", "module grad/chaincode\n")
	writeFile("chaincode/go.sum", "sum-v1\n")
	writeFile("chaincode/registry/main.go", "package main\n")
	writeFile("chaincode/registry/main_test.go", "package main\n")
	writeFile("protocol/registry/types.go", "package registry\n")
	writeFile("protocol/registry/types_test.go", "package registry\n")
	writeFile("protocol/other.go", "package protocol\n")
	writeFile("framework/go.mod", "module grad/framework\n")

	base, err := registrySourceDigestAt(root)
	require.NoError(t, err)
	assert.True(t, registry.IsDigest(base))

	for _, ignored := range []string{
		"chaincode/registry/main_test.go",
		"protocol/registry/types_test.go",
		"protocol/other.go",
		"framework/go.mod",
	} {
		writeFile(ignored, "// mutated ignored file\n")
		got, err := registrySourceDigestAt(root)
		require.NoError(t, err)
		assert.Equal(t, base, got, "modifying %s must not change registrySourceDigest", ignored)
	}

	for _, tracked := range []string{
		"chaincode/go.mod",
		"chaincode/go.sum",
		"chaincode/registry/main.go",
		"protocol/registry/types.go",
	} {
		orig, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(tracked)))
		require.NoError(t, err)
		writeFile(tracked, string(orig)+"// changed\n")
		got, err := registrySourceDigestAt(root)
		require.NoError(t, err)
		assert.NotEqual(t, base, got, "modifying %s must change registrySourceDigest", tracked)
		writeFile(tracked, string(orig))
	}
}

func TestBuildChaincodePackageDeterminism(t *testing.T) {
	cert := []byte("-----BEGIN CERTIFICATE-----\nTEST\n-----END CERTIFICATE-----\n")
	approval := []byte(`{"deploymentId":"abc"}`)

	id1, data1, err := BuildChaincodePackage("a", cert, approval)
	require.NoError(t, err)
	id2, data2, err := BuildChaincodePackage("a", cert, approval)
	require.NoError(t, err)
	assert.Equal(t, id1, id2)
	assert.Equal(t, data1, data2)

	id3, data3, err := BuildChaincodePackage("a", cert, []byte(`{"deploymentId":"def"}`))
	require.NoError(t, err)
	assert.NotEqual(t, id1, id3)
	assert.NotEqual(t, data1, data3)
}

func TestResolveTargetArchDefaultsToHostAndAllowsOverride(t *testing.T) {
	t.Setenv("CHAINCODE_GOARCH", "")
	arch, err := ResolveTargetArch("")
	require.NoError(t, err)
	assert.Equal(t, runtime.GOARCH, arch)

	t.Setenv("CHAINCODE_GOARCH", "amd64")
	arch, err = ResolveTargetArch("")
	require.NoError(t, err)
	assert.Equal(t, "amd64", arch)

	arch, err = ResolveTargetArch("arm64")
	require.NoError(t, err)
	assert.Equal(t, "arm64", arch)

	_, err = ResolveTargetArch("amd64;rm -rf /")
	require.Error(t, err)
}

func openTempInstance(t *testing.T) *fabric.Instance {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "network.env"), []byte("FABRIC_DB=5432\n"), 0600))
	inst, err := fabric.OpenInstance(dir)
	require.NoError(t, err)
	return inst
}

func TestLoadAllDIDDocsRejectsPathTraversal(t *testing.T) {
	inst := openTempInstance(t)
	require.NoError(t, WritePublicFile(inst.RegistryPath("did", "t.local.did.json"), []byte(`{"id":"did:web:t.local"}`)))
	require.NoError(t, WritePrivateFile(inst.PrivatePath("secret.txt"), []byte("TOP-SECRET")))
	require.NoError(t, WritePublicFile(inst.RegistryPath("secret.json"), []byte(`{"secret":true}`)))

	// Valid entry succeeds.
	require.NoError(t, WritePublicJSON(inst.RegistryPath("did", "index.json"), map[string]string{
		"did:web:t.local": "did/t.local.did.json",
	}))
	docs, err := LoadAllDIDDocs(inst)
	require.NoError(t, err)
	assert.Equal(t, `{"id":"did:web:t.local"}`, string(docs["did:web:t.local"]))

	// Traversal attempts must all be rejected.
	for _, badRel := range []string{
		"did/../secret.json",
		"did/../../private/secret.txt",
		"../private/secret.txt",
		"/etc/passwd",
		"did/.",
		"did",
	} {
		t.Run(badRel, func(t *testing.T) {
			require.NoError(t, WritePublicJSON(inst.RegistryPath("did", "index.json"), map[string]string{
				"did:web:evil.local": badRel,
			}))
			_, err := LoadAllDIDDocs(inst)
			require.Error(t, err, "expected traversal path %q to be rejected", badRel)
		})
	}
}

func TestUpdateDIDIndexRefusesCorruptJSONWithoutOverwriting(t *testing.T) {
	inst := openTempInstance(t)
	indexPath := inst.RegistryPath("did", "index.json")
	corrupt := []byte(`{"did:web:t.local": "did/t.local.did.json",`)
	require.NoError(t, WritePublicFile(indexPath, corrupt))

	err := UpdateDIDIndex(inst, map[string]string{
		"did:web:a.local": "did/a.local.did.json",
	})
	require.Error(t, err)

	// Confirm the existing file was NOT wiped or overwritten.
	after, readErr := os.ReadFile(indexPath)
	require.NoError(t, readErr)
	assert.Equal(t, corrupt, after)
}
