package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"grad/framework/storage/fabric"
)

func TestHelpAndValidationRequireNoInstance(t *testing.T) {
	t.Setenv("FABRIC_INSTANCE", filepath.Join(t.TempDir(), "missing instance"))
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"help", []string{"--help"}, "Deploy and operate"},
		{"deploy help", []string{"deploy", "--help"}, "--manifest"},
		{"inspect help", []string{"inspect", "--help"}, "--block"},
		{"missing historical point", []string{"inspect"}, `required flag(s) "block" not set`},
		{"negative historical point", []string{"inspect", "--block", "-1"}, "--block must be at least 1"},
		{"invalid interval", []string{"check", "--probe-interval", "1ms"}, "invalid probe configuration"},
		{"invalid timeout", []string{"operation", "--key", "known", "--timeout", "0s"}, "--timeout must be positive"},
		{"empty operation key", []string{"operation", "--key", ""}, "operation requires --key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			cmd := newRootCommand(&output, &output)
			cmd.SetArgs(tc.args)
			err := cmd.ExecuteContext(t.Context())
			if err != nil {
				require.ErrorContains(t, err, tc.want)
				return
			}
			assert.Contains(t, output.String(), tc.want)
		})
	}
	cmd := newRootCommand(&bytes.Buffer{}, &bytes.Buffer{})
	for _, name := range []string{"deploy", "check", "inspect", "invoke", "operation"} {
		found, _, err := cmd.Find([]string{name})
		require.NoError(t, err)
		assert.Equal(t, name, found.Name())
	}
}

func TestDeployValidatesManifestBeforeOpeningInstance(t *testing.T) {
	t.Setenv("FABRIC_INSTANCE", filepath.Join(t.TempDir(), "missing instance"))
	path := filepath.Join(t.TempDir(), "initial manifest.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"taskCreators":[{"domainId":"subject-domain","subject":"bad-field","role":"a:User5"}]}`), 0600))
	var output bytes.Buffer
	cmd := newRootCommand(&output, &output)
	cmd.SetArgs([]string{"deploy", "--manifest", path})
	require.ErrorContains(t, cmd.ExecuteContext(t.Context()), "decode deployment manifest")
}

func TestOperationOutputUsesOnlyReceipt(t *testing.T) {
	var out, diagnostics bytes.Buffer
	op := &fabric.Operation{
		Key: "original", TxID: "transaction", Status: "FAILED", Stage: "ENDORSE",
		Proposal: []byte("signed proposal"), Signed: []byte("signed transaction"),
		Observation: "remote diagnostic",
	}
	cmd := newRootCommand(&out, &diagnostics)
	failure := errors.New("submission failed")
	require.ErrorIs(t, writeOperation(cmd, op, failure), failure)
	assert.Empty(t, out.String())
	var report map[string]any
	require.NoError(t, json.Unmarshal(diagnostics.Bytes(), &report))
	assert.Equal(t, "original", report["operationKey"])
	assert.Equal(t, "transaction", report["txId"])
	assert.Len(t, report, 5)
}
