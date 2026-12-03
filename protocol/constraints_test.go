package protocol

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"grad/protocol/registry"
)

const (
	testArchiveResource  = "urn:grad:resource:records:archive"
	testDocumentResource = "urn:grad:resource:records:documents"
	testArchiveAction    = "doc.archive"
	testReadAction       = "doc.read"
)

func rowLimit(bound string) Constraints {
	return Constraints{"maxRows": {Operator: OperatorMax, Value: json.RawMessage(bound)}}
}

func testModeRules() map[string]registry.AuthModeRule {
	rules := make(map[string]registry.AuthModeRule)
	for _, rule := range registry.StandardAuthModeRules("records") {
		rules[rule.ModeID] = rule
	}
	return rules
}

func testDocumentConstraints() Constraints {
	return Constraints{"documentId": {Operator: OperatorIn, Value: json.RawMessage(`["spec"]`)}}
}

func testDocumentPayload(rows string) json.RawMessage {
	return json.RawMessage(`{"documentId":"spec","maxRows":` + rows + `}`)
}

func TestConstraintAttenuation(t *testing.T) {
	parent := Constraints{
		"maxRows":    {Operator: OperatorMax, Value: json.RawMessage("500")},
		"age":        {Operator: OperatorMin, Value: json.RawMessage("65")},
		"documentId": {Operator: OperatorIn, Value: json.RawMessage(`["handbook","spec"]`)},
		"format":     {Operator: OperatorEq, Value: json.RawMessage(`{"kind":"text","summary":false}`)},
	}
	child := Constraints{
		"maxRows":    {Operator: OperatorMax, Value: json.RawMessage("100")},
		"age":        {Operator: OperatorMin, Value: json.RawMessage("70")},
		"documentId": {Operator: OperatorIn, Value: json.RawMessage(`["spec"]`)},
		"format":     {Operator: OperatorEq, Value: json.RawMessage(`{"summary":false,"kind":"text"}`)},
		"public":     {Operator: OperatorEq, Value: json.RawMessage("true")},
	}
	require.NoError(t, VerifyAttenuation(parent, child))

	for _, tc := range []struct {
		key     string
		relaxed Constraint
	}{
		{"maxRows", Constraint{OperatorMax, json.RawMessage("501")}},
		{"age", Constraint{OperatorMin, json.RawMessage("64")}},
		{"documentId", Constraint{OperatorIn, json.RawMessage(`["meeting"]`)}},
		{"format", Constraint{OperatorEq, json.RawMessage(`{"kind":"text","summary":true}`)}},
		{"maxRows", Constraint{OperatorMin, json.RawMessage("100")}},
	} {
		widened := cloneConstraints(child)
		widened[tc.key] = tc.relaxed
		assert.Equal(t, ErrCodeDelegationExpansion, registry.CodeOf(VerifyAttenuation(parent, widened)))
	}
	removed := cloneConstraints(child)
	delete(removed, "documentId")
	assert.Equal(t, ErrCodeDelegationExpansion, registry.CodeOf(VerifyAttenuation(parent, removed)))

	for _, tc := range []Constraint{
		{OperatorMax, json.RawMessage("9.5")},
		{OperatorMin, json.RawMessage("9007199254740992")},
		{OperatorIn, json.RawMessage("[]")},
		{OperatorIn, json.RawMessage(`["spec","spec"]`)},
		{OperatorIn, json.RawMessage(`["*"]`)},
		{OperatorEq, json.RawMessage(`{"key":1,"key":2}`)},
		{OperatorEq, json.RawMessage("null")},
		{"unknown", json.RawMessage("1")},
	} {
		assert.Equal(t, ErrCodeInvalidSchema, registry.CodeOf(VerifyAttenuation(nil, Constraints{"field": tc})))
	}
}

func TestCustomOperatorCanSignAndVerifyConstraints(t *testing.T) {
	var operators OperatorRegistry
	const opName = "prefix"
	prefix := func(bound, value json.RawMessage) bool {
		var expected, candidate string
		return DecodeStrictJSON(bound, &expected) == nil && DecodeStrictJSON(value, &candidate) == nil && strings.HasPrefix(candidate, expected)
	}
	op := Operator{
		Validate: func(bound json.RawMessage) error {
			var value string
			return DecodeStrictJSON(bound, &value)
		},
		Attenuates: prefix,
		Allows:     prefix,
	}
	require.NoError(t, operators.Register(opName, op))
	assert.Error(t, operators.Register(opName, op))
	assert.Error(t, operators.Register(OperatorMax, op))
	assert.Error(t, operators.Register("missing", Operator{}))
	bound := func(value string) Constraints {
		return Constraints{"path": {opName, json.RawMessage(value)}}
	}
	require.NoError(t, operators.VerifyAttenuation(bound(`"/docs/"`), bound(`"/docs/shared/"`)))
	assert.Equal(t, ErrCodeDelegationExpansion, registry.CodeOf(operators.VerifyAttenuation(bound(`"/docs/"`), bound(`"/"`))))
	oneDocument := map[string]json.RawMessage{"path": json.RawMessage(`"/docs/shared/spec"`)}
	require.NoError(t, operators.VerifyValues(bound(`"/docs/"`), oneDocument))
	assert.Equal(t, ErrCodeBindingMismatch, registry.CodeOf(operators.VerifyValues(bound(`"/notes/"`), oneDocument)))
	assert.Equal(t, ErrCodeBindingMismatch, registry.CodeOf(operators.VerifyValues(bound(`"/docs/"`), nil)))

	key, _ := mustGenKeyPair(t)
	claims := GrantClaims{
		ID: "g0", RootID: "g0", TaskID: "t", TaskSpecDigest: strings.Repeat("2", 64),
		DeploymentID: strings.Repeat("1", 64), AuthorizationMode: ModeResourcePreauth, PrincipalDomain: "local",
		ResourceID: "resource", Issuer: "did:web:local:issuer", Grantee: "did:web:local:user",
		IssuerKeyVersion: 1, GranteeKeyVersion: 1, IssuerCredentialID: "issuer", GranteeCredentialID: "holder",
		Resources: []string{testDocumentResource}, Actions: []string{testReadAction}, Audiences: []string{"https://local"},
		Constraints: bound(`"/docs/"`), NBF: 1, EXP: 2,
	}
	compact, _, err := operators.SignGrant(key, claims.Issuer+"#key", &claims)
	require.NoError(t, err)
	_, err = operators.ParseAndVerifyGrant(compact, &key.PublicKey, claims.Issuer+"#key")
	require.NoError(t, err)
	_, err = ParseAndVerifyGrant(compact, &key.PublicKey, claims.Issuer+"#key")
	assert.Equal(t, ErrCodeInvalidSchema, registry.CodeOf(err))

	stable, digest, err := operators.SignStableGrant(key, claims.Issuer+"#key", &claims)
	require.NoError(t, err)
	retried, retryDigest, err := operators.SignStableGrant(key, claims.Issuer+"#key", &claims)
	require.NoError(t, err)
	assert.Equal(t, stable, retried)
	assert.Equal(t, digest, retryDigest)
	_, err = operators.ParseAndVerifyGrant(stable, &key.PublicKey, claims.Issuer+"#key")
	require.NoError(t, err)
}
