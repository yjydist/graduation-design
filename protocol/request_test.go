package protocol

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"grad/protocol/registry"
)

const vectorTaskSpecJSON = `{
  "resources": [
    "urn:grad:resource:records:archive",
    "urn:grad:resource:records:documents"
  ],
  "actions": [
    "doc.archive",
    "doc.read"
  ],
  "description": "Read or archive the specification",
  "constraints": {
    "documentId": {
      "op": "in",
      "value": [
        "spec"
      ]
    }
  }
}`

const vectorAccessRequestJSON = `{
  "deploymentId": "0000000000000000000000000000000000000000000000000000000000000000",
  "actor": "did:web:broker.example.test:agents:b1",
  "principalDomain": "A",
  "authorizationMode": "RESOURCE_PREAUTH",
  "taskId": "urn:grad:task:records-001",
  "audience": "https://records.example.test",
  "resource": "urn:grad:resource:records:documents",
  "action": "doc.read",
  "idempotencyKey": "records-001",
  "payload": {
    "documentId": "spec",
    "maxRows": 100
  }
}`

const vectorManagementDualProofJSON = `{
  "appJwsProtected": "eyJhbGciOiJFUzI1NiIsImtpZCI6ImRpZDp3ZWI6ZXhhbXBsZS50ZXN0OnZlY3RvciNrZXktMSIsInR5cCI6ImdyYWQtbWFuYWdlbWVudC1wcm9vZitqd3QifQ",
  "appJwsSignature": "2LYaffMKE64NCpnUxIYVB00_70QyslIaqjBMjPcqwRWWscw13tnxbAVTLfNAqCKQSD_FL7wk1B1H7N5JR-LNJA",
  "challenge": {
    "accountCommitment": "4444444444444444444444444444444444444444444444444444444444444444",
    "appKeyId": "did:web:example.test:vector#key-1",
    "appKeyVersion": 1,
    "appPublicKey": "040e91c7239c2640d7d28a3e39d4583fa63c0bc0a5df64a4fe672e573045ca78965df65c3b550dba221a22733bb8e0bd6d7e68833575e7a5ae138046543140ad55",
    "challengeId": "registration-vector",
    "deploymentId": "d3e5d04291347d3ce747a4024c6d466379c1451a867e7fe890a5f28568d11a5d",
    "didDocumentDigest": "3333333333333333333333333333333333333333333333333333333333333333",
    "domainId": "A",
    "expiresAt": 1794270060,
    "issuedAt": 1794270000,
    "managementIdentity": {
      "mspId": "AMsp",
      "certificateSha256": "c9e005f9ca9cd1c111927c213f7448a3817ebbb1deaf6d055a8f15e714d6ae56"
    },
    "nonce": "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8",
    "purpose": "identity-registration",
    "subjectId": "did:web:example.test:vector"
  },
  "challengeSha256": "9e73d8720434f7ffa0763e30185ee2d502f62fc43f1b2244cccc3d0c2b24c5a1",
  "deployment": {
    "channelId": "authchannel",
    "genesisHash": "1111111111111111111111111111111111111111111111111111111111111111",
    "instanceId": "2222222222222222222222222222222222222222222222222222222222222222",
    "purpose": "deployment",
    "registryName": "authregistry"
  },
  "deploymentId": "d3e5d04291347d3ce747a4024c6d466379c1451a867e7fe890a5f28568d11a5d",
  "managementCertificateDer": "MIIBVjCB_aADAgECAgEBMAoGCCqGSM49BAMCMCsxDzANBgNVBAsTBmNsaWVudDEYMBYGA1UEAxMPcHJvdG9jb2wgdmVjdG9yMB4XDTI2MTEwOTIzMjAwMFoXDTI2MTExMDAxMjAwMFowKzEPMA0GA1UECxMGY2xpZW50MRgwFgYDVQQDEw9wcm90b2NvbCB2ZWN0b3IwWTATBgcqhkjOPQIBBggqhkjOPQMBBwNCAATW0zre-hlbB6fDbaCQhTuM_YzRxoi1ikHe3Wk9HHhN74SquhbuGV1-P3gkX1WKXcsJoWarS5Xt7VUMEkWT0bymoxIwEDAOBgNVHQ8BAf8EBAMCB4AwCgYIKoZIzj0EAwIDSAAwRQIhAP0vtyBt2PlbhA6tNAnbw1VRi0_IIH87IdCUK3usbVtZAiBtNXQjtuq4x4J_cQpZbXkLRsUG1T3Mp3xSba4fDnshFQ",
  "managementSignatureDer": "MEUCIEcZm1d3Z4K5z9fHepa7j-2z8UUPlXiTPEGTKFi_R4pDAiEAoftb2cyAbnNFStb_tblPBPAvaUxNK4dl1hpjn_xtJpQ"
}`

const (
	wantTaskSpecDigest = "902ee0ced7822861d1546e98652ebe621b9f669eb82d3678bb5f9ad6fddec234"
	wantRequestHash    = "92d35b59ae8e28051ff54174dddd4e54e73bd1bb6380d22822b36df909b9ea78"
	wantDeploymentID   = "d3e5d04291347d3ce747a4024c6d466379c1451a867e7fe890a5f28568d11a5d"
	wantChallengeHash  = "9e73d8720434f7ffa0763e30185ee2d502f62fc43f1b2244cccc3d0c2b24c5a1"
)

func TestTaskSpecAndRequestVectors(t *testing.T) {
	spec, specDigest, err := ParseTaskSpec([]byte(vectorTaskSpecJSON))
	require.NoError(t, err)
	assert.Equal(t, wantTaskSpecDigest, specDigest)

	generatedSpecDigest, err := spec.Digest()
	require.NoError(t, err)
	assert.Equal(t, wantTaskSpecDigest, generatedSpecDigest)

	req, hash, err := ParseAccessRequest([]byte(vectorAccessRequestJSON), true)
	require.NoError(t, err)
	assert.Equal(t, wantRequestHash, hash)

	generatedHash, err := req.Hash(true)
	require.NoError(t, err)
	assert.Equal(t, wantRequestHash, generatedHash)
	otherPayload := *req
	otherPayload.Payload = testDocumentPayload("101")
	changedHash, err := otherPayload.Hash(true)
	require.NoError(t, err)
	assert.NotEqual(t, wantRequestHash, changedHash)

	unsortedSpec := *spec
	unsortedSpec.Actions = []string{testReadAction, testArchiveAction}
	assert.Equal(t, ErrCodeInvalidSchema, registry.CodeOf(unsortedSpec.Validate()))

	for _, alias := range []string{"", "*", "documents", "urn:grad:resource:documents"} {
		badAlias := *req
		badAlias.Resource = alias
		assert.Equal(t, ErrCodeInvalidSchema, registry.CodeOf(badAlias.Validate(true)), "resource=%q", alias)
	}
	assert.Equal(t, ErrCodeInvalidSchema, registry.CodeOf(req.Validate(false)))

	// Reject obsolete envelope members and invalid JSON inside application payloads.
	legacy := strings.Replace(vectorAccessRequestJSON, "{", `{"schemaVersion":"legacy",`, 1)
	_, _, err = ParseAccessRequest([]byte(legacy), true)
	assert.Equal(t, ErrCodeInvalidSchema, registry.CodeOf(err))
	for _, payload := range []string{"", "null", `{"x":1,"x":2}`, `{"x":9007199254740992}`} {
		bad := *req
		bad.Payload = json.RawMessage(payload)
		assert.Equal(t, ErrCodeInvalidSchema, registry.CodeOf(bad.Validate(true)), "payload=%q", payload)
	}
}

func TestManagementDualProofVectorAndTampering(t *testing.T) {
	var bundle ManagementDualProofBundle
	require.NoError(t, DecodeStrictJSON([]byte(vectorManagementDualProofJSON), &bundle))
	require.NoError(t, bundle.Verify())

	depID, err := ComputeDeploymentID(bundle.Deployment)
	require.NoError(t, err)
	assert.Equal(t, wantDeploymentID, depID)

	chalBytes, err := MarshalJCS(bundle.Challenge)
	require.NoError(t, err)
	assert.Equal(t, wantChallengeHash, DigestBytes(chalBytes))

	// Negative 1: mutate nonce with another valid 43-char canonical nonce.
	tamperedNonce := bundle
	validOtherNonce := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{0x11}, ChallengeNonceBytes))
	require.NoError(t, ValidateNonce(validOtherNonce))
	tamperedNonce.Challenge.Nonce = validOtherNonce
	tamperedBytes, err := MarshalJCS(tamperedNonce.Challenge)
	require.NoError(t, err)
	tamperedNonce.ChallengeSha256 = DigestBytes(tamperedBytes)
	assert.True(t, registry.HasCode(tamperedNonce.Verify(), ErrCodeSignatureInvalid))

	// Negative 2: mutate deploymentId.
	tamperedDep := bundle
	tamperedDep.Challenge.DeploymentID = strings.Repeat("a", 64)
	assert.True(t, registry.HasCode(tamperedDep.Verify(), ErrCodeBindingMismatch))

	// Negative 3: mutate management signature.
	tamperedMgmt := bundle
	mgmtSignature, err := DecodeStrictBase64URL(tamperedMgmt.ManagementSignatureDER)
	require.NoError(t, err)
	mgmtSignature[len(mgmtSignature)-1] ^= 1
	tamperedMgmt.ManagementSignatureDER = base64.RawURLEncoding.EncodeToString(mgmtSignature)
	assert.Error(t, tamperedMgmt.Verify())

	// Negative 4: mutate app signature.
	tamperedApp := bundle
	tamperedApp.AppJWSSignature = "A" + tamperedApp.AppJWSSignature[1:]
	assert.True(t, registry.HasCode(tamperedApp.Verify(), ErrCodeSignatureInvalid))

	// Negative 5: Registration dual proof enforces the same (0, 300]s TTL cap as recovery dual proof.
	badTTLZero := bundle
	badTTLZero.Challenge.ExpiresAt = badTTLZero.Challenge.IssuedAt
	assert.True(t, registry.HasCode(badTTLZero.Verify(), ErrCodeInvalidSchema))

	badTTLOver := bundle
	badTTLOver.Challenge.ExpiresAt = badTTLOver.Challenge.IssuedAt + MaxDualProofChallengeTTLSeconds + 1
	assert.True(t, registry.HasCode(badTTLOver.Verify(), ErrCodeInvalidSchema))

	// Negative 6: wrong management certificate SHA-256 fingerprint rejected.
	badCertFP := bundle
	badCertFP.Challenge.ManagementIdentity.CertificateSHA256 = strings.Repeat("b", 64)
	badCertFPBytes, err := MarshalJCS(badCertFP.Challenge)
	require.NoError(t, err)
	badCertFP.ChallengeSha256 = DigestBytes(badCertFPBytes)
	assert.True(t, registry.HasCode(badCertFP.Verify(), ErrCodeBindingMismatch))

	// Negative 7: empty domainId, challengeId, subjectId, or empty key fragment rejected.
	emptyDom := bundle
	emptyDom.Challenge.DomainID = ""
	assert.True(t, registry.HasCode(emptyDom.Verify(), ErrCodeInvalidSchema))

	emptyChal := bundle
	emptyChal.Challenge.ChallengeID = ""
	assert.True(t, registry.HasCode(emptyChal.Verify(), ErrCodeInvalidSchema))

	emptySub := bundle
	emptySub.Challenge.SubjectID = ""
	emptySub.Challenge.AppKeyID = "#key-1"
	assert.True(t, registry.HasCode(emptySub.Verify(), ErrCodeInvalidSchema))

	emptyFrag := bundle
	emptyFrag.Challenge.AppKeyID = bundle.Challenge.SubjectID + "#"
	assert.True(t, registry.HasCode(emptyFrag.Verify(), ErrCodeInvalidSchema))
}

func TestRecoveryDualProofAndDIDCanonicalVectors(t *testing.T) {
	now := time.Now().UTC()
	dep := DeploymentBinding{
		Purpose:      DeploymentPurpose,
		ChannelID:    registry.DefaultChannel,
		RegistryName: "authregistry",
		GenesisHash:  strings.Repeat("1", 64),
		InstanceID:   strings.Repeat("2", 64),
	}
	depID, err := ComputeDeploymentID(dep)
	require.NoError(t, err)

	// Verify DIDDocument digest invariance under JSON whitespace / key-order permutation.
	privDoc, _ := mustGenKeyPair(t)
	doc, err := NewDIDDocument("did:web:a.local:u", "did:web:a.local:u#key-2", &privDoc.PublicKey, KeyPurposeAssertionMethod, KeyPurposeAuthentication)
	require.NoError(t, err)
	docDigest1, err := doc.Digest()
	require.NoError(t, err)
	canonicalDocBytes, err := MarshalJCS(doc)
	require.NoError(t, err)
	var generic map[string]any
	require.NoError(t, json.Unmarshal(canonicalDocBytes, &generic))
	indentedBytes, err := json.MarshalIndent(generic, "", "  ")
	require.NoError(t, err)
	_, parsedDigest, err := ParseDIDDocument(indentedBytes)
	require.NoError(t, err)
	assert.Equal(t, docDigest1, parsedDigest)

	// Self-signed new management cert & app key for RecoveryDualProofBundle.
	mgmtPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(42),
		Subject:      pkix.Name{CommonName: "u-recovered"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	mgmtDER, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &mgmtPriv.PublicKey, mgmtPriv)
	require.NoError(t, err)
	mgmtSum := sha256.Sum256(mgmtDER)
	newAppPriv, newAppPubHex := mustGenKeyPair(t)
	nonce, err := GenerateNonce()
	require.NoError(t, err)
	assert.Len(t, nonce, ChallengeNonceLen)

	chal := RecoveryChallenge{
		Purpose:               RecoveryChallengePurpose,
		ChallengeID:           "rec-chal-001",
		DeploymentID:          depID,
		DomainID:              "A",
		SubjectID:             "did:web:a.local:u",
		AccountCommitment:     strings.Repeat("4", 64),
		OldManagementIdentity: ManagementIdentity{MSPID: "AMsp", CertificateSHA256: strings.Repeat("a", 64)},
		NewManagementIdentity: ManagementIdentity{MSPID: "AMsp", CertificateSHA256: hex.EncodeToString(mgmtSum[:])},
		ExpectedRevision:      1,
		ExpectedKeyVersion:    1,
		NewAppKeyID:           "did:web:a.local:u#key-2",
		NewAppKeyVersion:      2,
		NewAppPublicKey:       newAppPubHex,
		DIDDocumentDigest:     docDigest1,
		Nonce:                 nonce,
		IssuedAt:              now.Unix(),
		ExpiresAt:             now.Unix() + 120,
	}

	bundle, err := SignRecoveryDualProofBundle(dep, chal, mgmtDER, mgmtPriv, newAppPriv)
	require.NoError(t, err)
	require.NoError(t, bundle.Verify())

	// Negative 1: mutate new application key proof.
	badApp := *bundle
	signature, err := DecodeStrictBase64URLFixed(badApp.NewAppJWSSignature, 64)
	require.NoError(t, err)
	signature[0] ^= 1
	badApp.NewAppJWSSignature = base64.RawURLEncoding.EncodeToString(signature)
	assert.True(t, registry.HasCode(badApp.Verify(), ErrCodeRecoveryProofInvalid))

	// Negative 2: mutate subjectId -> RECOVERY_PROOF_INVALID; mutate challengeId -> CHALLENGE_MISMATCH.
	badSub := *bundle
	badSub.Challenge.SubjectID = "did:web:a.local:other"
	assert.True(t, registry.HasCode(badSub.Verify(), ErrCodeRecoveryProofInvalid))

	badChalID := *bundle
	badChalID.Challenge.ChallengeID = "rec-chal-tampered"
	assert.True(t, registry.HasCode(badChalID.Verify(), ErrCodeChallengeMismatch))

	// Negative 3: TTL > 300s and ExpiresAt <= IssuedAt rejected.
	badTTL := chal
	badTTL.ExpiresAt = badTTL.IssuedAt + 301
	_, err = SignRecoveryDualProofBundle(dep, badTTL, mgmtDER, mgmtPriv, newAppPriv)
	assert.True(t, registry.HasCode(err, ErrCodeRecoveryProofInvalid))

	badTTLZero := *bundle
	badTTLZero.Challenge.ExpiresAt = badTTLZero.Challenge.IssuedAt
	assert.True(t, registry.HasCode(badTTLZero.Verify(), ErrCodeRecoveryProofInvalid))

	// Negative 4: wrong management certificate fingerprint rejected.
	badRecFP := *bundle
	badRecFP.Challenge.NewManagementIdentity.CertificateSHA256 = strings.Repeat("c", 64)
	badRecFPBytes, err := MarshalJCS(badRecFP.Challenge)
	require.NoError(t, err)
	badRecFP.ChallengeSha256 = DigestBytes(badRecFPBytes)
	assert.True(t, registry.HasCode(badRecFP.Verify(), ErrCodeBindingMismatch))

	// Negative 5: invalid management P-256 ASN.1 signature rejected.
	badRecMgmt := *bundle
	rawMgmtSig, err := DecodeStrictBase64URL(badRecMgmt.NewManagementSignatureDER)
	require.NoError(t, err)
	rawMgmtSig[len(rawMgmtSig)-1] ^= 0xff
	badRecMgmt.NewManagementSignatureDER = base64.RawURLEncoding.EncodeToString(rawMgmtSig)
	assert.True(t, registry.HasCode(badRecMgmt.Verify(), ErrCodeRecoveryProofInvalid))

	// Negative 6: empty domainId, challengeId, or subjectId rejected.
	emptyRecDom := *bundle
	emptyRecDom.Challenge.DomainID = ""
	assert.True(t, registry.HasCode(emptyRecDom.Verify(), ErrCodeRecoveryProofInvalid))

	emptyRecSub := *bundle
	emptyRecSub.Challenge.SubjectID = ""
	emptyRecSub.Challenge.NewAppKeyID = "#key-2"
	assert.True(t, registry.HasCode(emptyRecSub.Verify(), ErrCodeRecoveryProofInvalid))
}

func TestIdentityLinkProofBundleSignVerifyAndTamper(t *testing.T) {
	srcPriv, _ := mustGenKeyPair(t)
	dstPriv, _ := mustGenKeyPair(t)
	now := time.Now().UTC().Unix()

	proposal := IdentityLinkProposal{
		DeploymentID:            strings.Repeat("5", 64),
		ID:                      "urn:grad:link:u-a-b-1",
		ProposedAt:              now,
		ExpiresAt:               now + 3600,
		SourceDomain:            "A",
		SourceSubject:           "did:web:a.local:u",
		SourceKeyID:             "did:web:a.local:u#key-1",
		SourceKeyVersion:        1,
		SourceAccountCommitment: strings.Repeat("6", 64),
		TargetDomain:            "B",
		TargetSubject:           "did:web:b.local:u-in-b",
		TargetKeyID:             "did:web:b.local:u-in-b#key-1",
		TargetKeyVersion:        1,
		TargetAccountCommitment: strings.Repeat("7", 64),
	}

	bundle, err := SignIdentityLinkProofBundle(proposal, srcPriv, dstPriv)
	require.NoError(t, err)
	require.NoError(t, bundle.Verify(&srcPriv.PublicKey, &dstPriv.PublicKey))

	// Wrong public key rejected.
	assert.True(t, registry.HasCode(bundle.Verify(&dstPriv.PublicKey, &dstPriv.PublicKey), ErrCodeLinkProofInvalid))

	// Tampered proposalDigest rejected.
	badDig := *bundle
	badDig.ProposalDigest = strings.Repeat("9", 64)
	assert.True(t, registry.HasCode(badDig.Verify(&srcPriv.PublicKey, &dstPriv.PublicKey), ErrCodeLinkProposalMismatch))
}

func TestAccessRequestRequiresAnObjectPayload(t *testing.T) {
	var request AccessRequest
	require.NoError(t, json.Unmarshal([]byte(vectorAccessRequestJSON), &request))
	for _, raw := range []string{`123`, `"str"`, `[]`, `true`, `null`, ` {`} {
		request.Payload = json.RawMessage(raw)
		require.Equal(t, ErrCodeInvalidSchema, registry.CodeOf(request.Validate(true)), "%s", raw)
	}
	request.Payload = json.RawMessage(` { "number": 123 } `)
	require.NoError(t, request.Validate(true))
}
