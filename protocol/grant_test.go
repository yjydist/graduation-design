package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"grad/protocol/registry"
)

func TestGrantSignVerifyAndDelegationChain(t *testing.T) {
	privC, _ := mustGenKeyPair(t)
	privU, _ := mustGenKeyPair(t)
	depID := strings.Repeat("aa", 32)
	taskID := strings.Repeat("bb", 32)
	resourceID := strings.Repeat("cc", 32)
	g0ID := strings.Repeat("10", 32)
	g1ID := strings.Repeat("20", 32)

	now := time.Now().UTC().Truncate(time.Second)
	nbf := now.Add(-time.Hour).Unix()
	exp := now.Add(24 * time.Hour).Unix()

	g0Claims := GrantClaims{
		ID:           g0ID,
		DeploymentID: depID,
		RootID:       g0ID,
		TaskID:       taskID, TaskSpecDigest: depID,
		AuthorizationMode:   ModeResourcePreauth,
		PrincipalDomain:     "A",
		ResourceID:          resourceID,
		Issuer:              "did:web:c.local:records",
		Grantee:             "did:web:a.local:u",
		IssuerKeyVersion:    1,
		GranteeKeyVersion:   1,
		IssuerCredentialID:  "urn:grad:credential:C-01",
		GranteeCredentialID: "urn:grad:credential:U-01",
		Resources:           []string{testArchiveResource, testDocumentResource},
		Actions:             []string{testArchiveAction, testReadAction},
		Audiences:           []string{"https://c.local"},
		Constraints:         rowLimit("100000"),
		NBF:                 nbf,
		EXP:                 exp,
		RemainingDepth:      2,
	}
	g0JWS, g0Digest, err := SignGrant(privC, "did:web:c.local:records#key-1", &g0Claims)
	require.NoError(t, err)
	sum0 := sha256.Sum256([]byte(g0JWS))
	assert.Equal(t, hex.EncodeToString(sum0[:]), g0Digest)

	g1Claims := GrantClaims{
		ID:           g1ID,
		DeploymentID: depID,
		ParentID:     &g0ID,
		ParentDigest: &g0Digest,
		RootID:       g0ID,
		TaskID:       taskID, TaskSpecDigest: depID,
		AuthorizationMode:   ModeResourcePreauth,
		PrincipalDomain:     "A",
		ResourceID:          resourceID,
		Issuer:              "did:web:a.local:u",
		Grantee:             "did:web:b.local:broker",
		IssuerKeyVersion:    1,
		GranteeKeyVersion:   1,
		IssuerCredentialID:  "urn:grad:credential:U-01",
		GranteeCredentialID: "urn:grad:credential:B-01",
		Resources:           []string{testArchiveResource, testDocumentResource},
		Actions:             []string{testArchiveAction, testReadAction},
		Audiences:           []string{"https://c.local"},
		Constraints:         rowLimit("90000"),
		NBF:                 nbf + 10,
		EXP:                 exp - 10,
		RemainingDepth:      1,
	}
	g1JWS, _, err := SignGrant(privU, "did:web:a.local:u#key-1", &g1Claims)
	require.NoError(t, err)

	pg0, err := ParseAndVerifyGrant(g0JWS, &privC.PublicKey, "did:web:c.local:records#key-1")
	require.NoError(t, err)
	pg1, err := ParseAndVerifyGrant(g1JWS, &privU.PublicKey, "did:web:a.local:u#key-1")
	require.NoError(t, err)
	require.NoError(t, VerifyGrantChain([]*ParsedGrant{pg0, pg1}))

	// Negative 1: wrong signer key.
	_, err = ParseAndVerifyGrant(g0JWS, &privU.PublicKey, "did:web:c.local:records#key-1")
	assert.True(t, registry.HasCode(err, ErrCodeSignatureInvalid), "got %v", err)

	// Negative 2: child widens row limit above parent.
	widenedRows := g1Claims
	widenedRows.Constraints = rowLimit("150000")
	widenedRowsJWS, _, err := SignGrant(privU, "did:web:a.local:u#key-1", &widenedRows)
	require.NoError(t, err)
	pgWidenedRows, err := ParseAndVerifyGrant(widenedRowsJWS, &privU.PublicKey, "")
	require.NoError(t, err)
	err = VerifyGrantChain([]*ParsedGrant{pg0, pgWidenedRows})
	assert.True(t, registry.HasCode(err, ErrCodeDelegationExpansion) && registry.HasCode(err, ErrCodeGrantChainInvalid), "got %v", err)

	// Negative 3: child widens actions outside parent.
	badAct := g1Claims
	badAct.Actions = []string{testArchiveAction, "doc.cancel"}
	badActJWS, _, err := SignGrant(privU, "did:web:a.local:u#key-1", &badAct)
	require.NoError(t, err)
	pgBadAct, err := ParseAndVerifyGrant(badActJWS, &privU.PublicKey, "")
	require.NoError(t, err)
	err = VerifyGrantChain([]*ParsedGrant{pg0, pgBadAct})
	assert.True(t, registry.HasCode(err, ErrCodeDelegationExpansion) && registry.HasCode(err, ErrCodeGrantChainInvalid), "got %v", err)

	widerAudience := *pg1
	widerAudience.Claims.Audiences = []string{"https://c.local", "https://other.local"}
	err = VerifyGrantChain([]*ParsedGrant{pg0, &widerAudience})
	assert.Equal(t, ErrCodeDelegationExpansion, registry.CodeOf(err))

	differentTask := *pg1
	differentTask.Claims.TaskSpecDigest = DigestBytes([]byte("different task spec"))
	err = VerifyGrantChain([]*ParsedGrant{pg0, &differentTask})
	assert.Equal(t, ErrCodePathInvalid, registry.CodeOf(err))

	// Negative 4: remainingDepth fails to decrement.
	badDepth := g1Claims
	badDepth.RemainingDepth = 2
	badDepthJWS, _, err := SignGrant(privU, "did:web:a.local:u#key-1", &badDepth)
	require.NoError(t, err)
	pgBadDepth, err := ParseAndVerifyGrant(badDepthJWS, &privU.PublicKey, "")
	require.NoError(t, err)
	err = VerifyGrantChain([]*ParsedGrant{pg0, pgBadDepth})
	assert.True(t, registry.HasCode(err, ErrCodeDelegationExpansion) && registry.HasCode(err, ErrCodeGrantChainInvalid), "got %v", err)

	// Negative 5: child window exceeds parent EXP.
	badExp := g1Claims
	badExp.EXP = exp + 60
	badExpJWS, _, err := SignGrant(privU, "did:web:a.local:u#key-1", &badExp)
	require.NoError(t, err)
	pgBadExp, err := ParseAndVerifyGrant(badExpJWS, &privU.PublicKey, "")
	require.NoError(t, err)
	err = VerifyGrantChain([]*ParsedGrant{pg0, pgBadExp})
	assert.True(t, registry.HasCode(err, ErrCodeDelegationExpansion) && registry.HasCode(err, ErrCodeGrantChainInvalid), "got %v", err)

	// Negative 6: parentDigest mismatch.
	badParentDigest := g1Claims
	wrongDig := strings.Repeat("ef", 32)
	badParentDigest.ParentDigest = &wrongDig
	badDigJWS, _, err := SignGrant(privU, "did:web:a.local:u#key-1", &badParentDigest)
	require.NoError(t, err)
	pgBadDig, err := ParseAndVerifyGrant(badDigJWS, &privU.PublicKey, "")
	require.NoError(t, err)
	err = VerifyGrantChain([]*ParsedGrant{pg0, pgBadDig})
	assert.True(t, registry.HasCode(err, ErrCodePathInvalid) && registry.HasCode(err, ErrCodeGrantChainInvalid), "got %v", err)

	t.Run("S11", func(t *testing.T) {
		expanded := *pg1
		expanded.Claims.Resources = []string{"urn:grad:resource:other:documents"}
		require.Equal(t, ErrCodeDelegationExpansion, registry.CodeOf(VerifyGrantChain([]*ParsedGrant{pg0, &expanded})))
		expanded = *pg1
		expanded.Claims.Actions = []string{"doc.cancel"}
		require.Equal(t, ErrCodeDelegationExpansion, registry.CodeOf(VerifyGrantChain([]*ParsedGrant{pg0, &expanded})))
		parent := Constraints{"destination": {OperatorIn, json.RawMessage(`["C"]`)}}
		require.NoError(t, VerifyAttenuation(parent, parent))
		require.Equal(t, ErrCodeDelegationExpansion, registry.CodeOf(VerifyAttenuation(parent,
			Constraints{"destination": {OperatorIn, json.RawMessage(`["C","D"]`)}})))
	})
	t.Run("S12", func(t *testing.T) {
		parent := Constraints{
			"valueMinor": {OperatorMax, json.RawMessage(`80000`)},
			"currency":   {OperatorEq, json.RawMessage(`"CNY"`)},
		}
		require.NoError(t, VerifyAttenuation(parent, parent))
		for _, values := range []struct {
			key, value, code string
		}{
			{"valueMinor", "80001", ErrCodeDelegationExpansion},
			{"valueMinor", `"800.00"`, ErrCodeInvalidSchema},
			{"valueMinor", "800.01", ErrCodeInvalidSchema},
			{"currency", `"USD"`, ErrCodeDelegationExpansion},
		} {
			child := cloneConstraints(parent)
			c := child[values.key]
			c.Value = json.RawMessage(values.value)
			child[values.key] = c
			require.Equal(t, values.code, registry.CodeOf(VerifyAttenuation(parent, child)))
		}
	})
	t.Run("S13", func(t *testing.T) {
		for _, change := range []func(*GrantClaims){
			func(c *GrantClaims) { c.NBF = pg0.Claims.NBF - 1 },
			func(c *GrantClaims) { c.EXP = pg0.Claims.EXP + 1 },
			func(c *GrantClaims) { c.RemainingDepth = pg0.Claims.RemainingDepth },
		} {
			expanded := *pg1
			change(&expanded.Claims)
			require.Equal(t, ErrCodeDelegationExpansion, registry.CodeOf(VerifyGrantChain([]*ParsedGrant{pg0, &expanded})))
		}
	})
	t.Run("S15", func(t *testing.T) {
		sibling := *pg0
		sibling.Digest = DigestBytes([]byte("another branch"))
		require.Equal(t, ErrCodePathInvalid, registry.CodeOf(VerifyGrantChain([]*ParsedGrant{&sibling, pg1})))
	})
	t.Run("S17", func(t *testing.T) {
		differentCredential := *pg1
		differentCredential.Claims.IssuerCredentialID = "urn:grad:credential:another"
		require.Equal(t, ErrCodePathInvalid, registry.CodeOf(VerifyGrantChain([]*ParsedGrant{pg0, &differentCredential})))
		differentKey := *pg1
		differentKey.Claims.IssuerKeyVersion++
		require.Equal(t, ErrCodePathInvalid, registry.CodeOf(VerifyGrantChain([]*ParsedGrant{pg0, &differentKey})))
	})

	// Negative 7: wildcard action rejected in schema.
	wildcard := g0Claims
	wildcard.Actions = []string{"*"}
	assert.True(t, registry.HasCode(wildcard.ValidateStructure(), ErrCodeInvalidSchema))

	// Negative 8: legacy non-canonical resource aliases rejected in grant.resources.
	for _, legacyRes := range []string{"archive", "documents", "urn:grad:resource:archive", "urn:grad:resource:documents"} {
		badRes := g0Claims
		badRes.Resources = []string{legacyRes}
		assert.True(t, registry.HasCode(badRes.ValidateStructure(), ErrCodeInvalidSchema), "legacyRes=%q", legacyRes)
	}
}

func TestTwoHopGrantChainErrorCodes(t *testing.T) {
	privPA, _ := mustGenKeyPair(t)
	privU, _ := mustGenKeyPair(t)
	privA1, _ := mustGenKeyPair(t)
	depID := strings.Repeat("bb", 32)
	taskID := strings.Repeat("cc", 32)
	g0ID := strings.Repeat("d0", 32)
	g1ID := strings.Repeat("d1", 32)
	g2ID := strings.Repeat("d2", 32)
	now := time.Now().UTC().Unix()
	nbf, exp := now-60, now+3600

	g0Claims := GrantClaims{
		ID: g0ID, DeploymentID: depID, RootID: g0ID, TaskID: taskID, TaskSpecDigest: depID,
		AuthorizationMode: ModeDomainAuthority, PrincipalDomain: "A", ResourceID: testArchiveResource,
		Issuer: "did:web:a.local:pa", Grantee: "did:web:a.local:u",
		IssuerKeyVersion: 1, GranteeKeyVersion: 1,
		IssuerCredentialID: "urn:grad:credential:PA-01", GranteeCredentialID: "urn:grad:credential:U-01",
		Resources: []string{testArchiveResource, testDocumentResource},
		Actions:   []string{testArchiveAction, testReadAction}, Audiences: []string{"https://c.local"}, Constraints: rowLimit("500000"), NBF: nbf, EXP: exp, RemainingDepth: 2,
	}
	g0JWS, g0Dig, err := SignGrant(privPA, "did:web:a.local:pa#key-1", &g0Claims)
	require.NoError(t, err)

	g1Claims := GrantClaims{
		ID: g1ID, DeploymentID: depID, ParentID: &g0ID, ParentDigest: &g0Dig,
		RootID: g0ID, TaskID: taskID, TaskSpecDigest: depID, AuthorizationMode: ModeDomainAuthority, PrincipalDomain: "A",
		ResourceID: testArchiveResource, Issuer: "did:web:a.local:u", Grantee: "did:web:a.local:a1",
		IssuerKeyVersion: 1, GranteeKeyVersion: 1,
		IssuerCredentialID: "urn:grad:credential:U-01", GranteeCredentialID: "urn:grad:credential:A1-01",
		Resources: []string{testArchiveResource, testDocumentResource},
		Actions:   []string{testArchiveAction, testReadAction}, Audiences: []string{"https://c.local"}, Constraints: rowLimit("500000"), NBF: nbf, EXP: exp, RemainingDepth: 1,
	}
	g1JWS, g1Dig, err := SignGrant(privU, "did:web:a.local:u#key-1", &g1Claims)
	require.NoError(t, err)

	g2Claims := GrantClaims{
		ID: g2ID, DeploymentID: depID, ParentID: &g1ID, ParentDigest: &g1Dig,
		RootID: g0ID, TaskID: taskID, TaskSpecDigest: depID, AuthorizationMode: ModeDomainAuthority, PrincipalDomain: "A",
		ResourceID: testArchiveResource, Issuer: "did:web:a.local:a1", Grantee: "did:web:b.local:b1",
		IssuerKeyVersion: 1, GranteeKeyVersion: 1,
		IssuerCredentialID: "urn:grad:credential:A1-01", GranteeCredentialID: "urn:grad:credential:B1-01",
		Resources: []string{testArchiveResource, testDocumentResource},
		Actions:   []string{testArchiveAction, testReadAction}, Audiences: []string{"https://c.local"}, Constraints: rowLimit("100000"), NBF: nbf, EXP: exp, RemainingDepth: 0,
	}
	g2JWS, _, err := SignGrant(privA1, "did:web:a.local:a1#key-1", &g2Claims)
	require.NoError(t, err)

	pg0, err := ParseAndVerifyGrant(g0JWS, &privPA.PublicKey, "")
	require.NoError(t, err)
	pg1, err := ParseAndVerifyGrant(g1JWS, &privU.PublicKey, "")
	require.NoError(t, err)
	pg2, err := ParseAndVerifyGrant(g2JWS, &privA1.PublicKey, "")
	require.NoError(t, err)
	require.NoError(t, VerifyGrantChain([]*ParsedGrant{pg0, pg1, pg2}))

	// Expansion -> DELEGATION_EXPANSION + GRANT_CHAIN_INVALID without duplicated error text.
	expG2 := g2Claims
	expG2.Constraints = rowLimit("600000")
	expG2JWS, _, err := SignGrant(privA1, "did:web:a.local:a1#key-1", &expG2)
	require.NoError(t, err)
	pgExpG2, err := ParseAndVerifyGrant(expG2JWS, &privA1.PublicKey, "")
	require.NoError(t, err)
	err = VerifyGrantChain([]*ParsedGrant{pg0, pg1, pgExpG2})
	assert.True(t, registry.HasCode(err, ErrCodeDelegationExpansion) && registry.HasCode(err, ErrCodeGrantChainInvalid), "got %v", err)
	assert.Equal(t, ErrCodeDelegationExpansion, registry.CodeOf(err))
	assert.NotContains(t, err.Error(), ErrCodeGrantChainInvalid)

	// RemainingDepth uses uint8: negative JSON value or > MaxGrantDepth rejected.
	var negDepth GrantClaims
	err = DecodeStrictJSON([]byte(`{"remainingDepth":-1}`), &negDepth)
	assert.True(t, registry.HasCode(err, ErrCodeInvalidSchema))
	overDepth := g0Claims
	overDepth.RemainingDepth = MaxGrantDepth + 1
	assert.True(t, registry.HasCode(overDepth.ValidateStructure(), ErrCodeInvalidSchema))

	// Mode mismatch -> AUTHORIZATION_MODE_MISMATCH + GRANT_CHAIN_INVALID.
	modeG2 := g2Claims
	modeG2.AuthorizationMode = ModeResourcePreauth
	modeG2JWS, _, err := SignGrant(privA1, "did:web:a.local:a1#key-1", &modeG2)
	require.NoError(t, err)
	pgModeG2, err := ParseAndVerifyGrant(modeG2JWS, &privA1.PublicKey, "")
	require.NoError(t, err)
	err = VerifyGrantChain([]*ParsedGrant{pg0, pg1, pgModeG2})
	assert.True(t, registry.HasCode(err, ErrCodeAuthorizationModeMismatch) && registry.HasCode(err, ErrCodeGrantChainInvalid), "got %v", err)

	// Skipping G1 (G0 -> G2) -> PATH_INVALID + GRANT_CHAIN_INVALID.
	err = VerifyGrantChain([]*ParsedGrant{pg0, pg2})
	assert.True(t, registry.HasCode(err, ErrCodePathInvalid) && registry.HasCode(err, ErrCodeGrantChainInvalid), "got %v", err)
}
