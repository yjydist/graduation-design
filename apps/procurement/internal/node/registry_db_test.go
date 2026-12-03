//go:build db

package node

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"grad/framework/identity"
	"grad/framework/ledger"
	frameworkdb "grad/framework/storage/postgres"
	"grad/framework/testkit"
	"grad/framework/transport/didweb"
	"grad/framework/transport/httpx"
	"grad/procurement/seed"
	"grad/protocol"
	"grad/protocol/registry"
)

type registryTestJournal struct {
	winner string
}

func (registryTestJournal) CurrentRevision(context.Context, string, string) (uint64, bool, error) {
	return 2, true, nil
}

func (j registryTestJournal) SubmitAsync(_ context.Context, key, _ string, _ registry.Management, _ string, _ json.RawMessage, update ledger.OperationUpdate) {
	status, validation := "FAILED", "MVCC_READ_CONFLICT"
	if key == j.winner {
		status, validation = "CONFIRMED", "VALID"
	}
	commit := &ledger.CommitEvidence{Number: 3, Hash: strings.Repeat("b", 64), ObservedPeer: "peer-a", Code: validation}
	_ = update("COMMIT", status, protocol.DigestBytes([]byte(key)), commit, nil, false)
}

func TestRegistryManagementRoutesUsePinnedMTLSAndOriginalOperation(t *testing.T) {
	ctx := t.Context()
	pool := testkit.OpenMigratedPool(t)
	deployment := strings.Repeat("a", 64)
	caller := registry.Management{MSPID: "AMsp", CertificateSHA256: strings.Repeat("1", 64)}
	other := registry.Management{MSPID: "AMsp", CertificateSHA256: strings.Repeat("2", 64)}
	ca, err := didweb.NewCertificateAuthority("registry-management-test", time.Now())
	require.NoError(t, err)
	approved := auditTestCertificate(t, ca, seed.SubjectU, seed.RegistryClientRole, caller.MSPID)
	otherApproved := auditTestCertificate(t, ca, seed.SubjectA1, seed.RegistryClientRole, other.MSPID)
	unapproved := auditTestCertificate(t, ca, seed.SubjectU, seed.RegistryClientRole, caller.MSPID)
	missingMSP := auditTestCertificate(t, ca, seed.SubjectU, seed.RegistryClientRole, "")
	rt := runtime{cfg: seed.Config{DomainID: "A"},
		writes: identity.NewService(frameworkdb.NewRegistryStore(pool), deployment, registry.Management{}, registryTestJournal{winner: "original"}),
		registryClients: map[string]registry.Management{
			registry.Digest(approved.Certificate[0]):      caller,
			registry.Digest(otherApproved.Certificate[0]): other,
			registry.Digest(missingMSP.Certificate[0]):    caller,
		},
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca.Cert)
	server := httptest.NewUnstartedServer(rt.internalHandler())
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert}
	server.StartTLS()
	t.Cleanup(server.Close)
	const admission = "/registry/management/SetIdentityStatus"
	call := func(cert tls.Certificate, method, path, key, contentType string, body []byte, wantStatus int, out any) {
		t.Helper()
		transport := server.Client().Transport.(*http.Transport).Clone()
		defer transport.CloseIdleConnections()
		transport.TLSClientConfig.Certificates = []tls.Certificate{cert}
		client := &http.Client{Transport: transport}
		req, err := http.NewRequestWithContext(ctx, method, server.URL+path, bytes.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("Idempotency-Key", key)
		req.Header.Set("X-Caller-MSP", "AMsp")
		res, err := client.Do(req)
		require.NoError(t, err)
		defer res.Body.Close()
		require.Equal(t, wantStatus, res.StatusCode)
		require.NoError(t, json.NewDecoder(res.Body).Decode(out))
	}
	mutation := registry.IdentityStatusInput{
		Bound: registry.Bound{DeploymentID: deployment}, ID: seed.SubjectU, ExpectedRevision: 1, Status: registry.Suspended,
	}
	var envelope httpx.ErrorEnvelope
	var operation identity.OperationView
	post := func(cert tls.Certificate, key, media string, bytes []byte, wantStatus int, out any) {
		t.Helper()
		call(cert, http.MethodPost, admission, key, media, bytes, wantStatus, out)
	}
	for _, cert := range []tls.Certificate{unapproved, missingMSP} {
		post(cert, "auth", "text/plain", nil, http.StatusForbidden, &envelope)
		require.Equal(t, registry.ErrCodeIdentityManagementForbidden, envelope.Code)
	}
	post(approved, "media", "text/plain", nil, http.StatusUnsupportedMediaType, &envelope)
	post(approved, "size", "application/json", bytes.Repeat([]byte{' '}, protocol.MaxJSONBytes+1), http.StatusRequestEntityTooLarge, &envelope)
	stale, err := json.Marshal(mutation)
	require.NoError(t, err)
	post(approved, "stale", "application/json", stale, http.StatusConflict, &envelope)
	require.Equal(t, registry.ErrCodeStateChanged, envelope.Code)
	mutation.ExpectedRevision = 2
	body, err := json.Marshal(mutation)
	require.NoError(t, err)
	post(approved, "original", "application/json", body, http.StatusAccepted, &operation)
	require.Equal(t, "PENDING", operation.Status)
	require.Nil(t, operation.FailureCode)
	query := "/registry/operations/" + operation.OperationID
	call(otherApproved, http.MethodGet, query, "", "", nil, http.StatusForbidden, &envelope)
	var got identity.OperationView
	call(approved, http.MethodGet, query, "", "", nil, http.StatusOK, &got)
	require.Equal(t, operation, got)
	post(approved, "original", "application/json", body, http.StatusAccepted, &got)
	require.Equal(t, operation, got)
	mutation.Status = registry.Revoked
	changed, err := json.Marshal(mutation)
	require.NoError(t, err)
	post(approved, "original", "application/json", changed, http.StatusConflict, &envelope)
	require.Equal(t, registry.ErrCodeIdempotencyConflict, envelope.Code)
	var competitor identity.OperationView
	post(approved, "competitor", "application/json", changed, http.StatusAccepted, &competitor)
	call(approved, http.MethodPost, "/registry/management/RegisterIdentity", "register", "application/json", body, http.StatusForbidden, &envelope)
	require.Equal(t, registry.ErrCodeRegistrationProofInvalid, envelope.Code)
	require.NoError(t, rt.writes.ResumePending(ctx))
	call(approved, http.MethodGet, query, "", "", nil, http.StatusOK, &got)
	require.Equal(t, "CONFIRMED", got.Status)
	require.Equal(t, protocol.DigestBytes([]byte("original")), got.TxID)
	require.Nil(t, got.FailureCode)
	call(approved, http.MethodGet, "/registry/operations/"+competitor.OperationID, "", "", nil, http.StatusOK, &got)
	require.Equal(t, "FAILED", got.Status)
	require.NotNil(t, got.FailureCode)
	require.Equal(t, registry.ErrCodeStateChanged, *got.FailureCode)
	require.NotNil(t, got.ValidationCode)
	require.Equal(t, "MVCC_READ_CONFLICT", *got.ValidationCode)
}
