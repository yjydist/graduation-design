package protocol

import (
	"regexp"

	"grad/protocol/registry"
)

// Error is the canonical structured error shared with registry.
// Construct and inspect structured errors directly with registry.NewError,
// registry.NewErrorWithAliases, registry.WrapError, registry.CodeOf, and registry.HasCode.
type Error = registry.Error

// Canonical error codes re-exported from grad/protocol/registry.
const (
	// Protocol and gateway error codes.
	ErrCodeInvalidSchema               = registry.ErrCodeInvalidSchema
	ErrCodeInvalidDisclosure           = registry.ErrCodeInvalidDisclosure
	ErrCodeSignatureInvalid            = registry.ErrCodeSignatureInvalid
	ErrCodeHolderMismatch              = registry.ErrCodeHolderMismatch
	ErrCodeDIDDocumentMismatch         = registry.ErrCodeDIDDocumentMismatch
	ErrCodeDIDKeyPurposeInvalid        = registry.ErrCodeDIDKeyPurposeInvalid
	ErrCodeDomainCertificationInvalid  = registry.ErrCodeDomainCertificationInvalid
	ErrCodeIssuerScopeInvalid          = registry.ErrCodeIssuerScopeInvalid
	ErrCodeCredentialStatusInvalid     = registry.ErrCodeCredentialStatusInvalid
	ErrCodeGrantChainInvalid           = registry.ErrCodeGrantChainInvalid
	ErrCodeBindingMismatch             = registry.ErrCodeBindingMismatch
	ErrCodeChallengeMismatch           = registry.ErrCodeChallengeMismatch
	ErrCodeChallengeUnknown            = registry.ErrCodeChallengeUnknown
	ErrCodeChallengeExpired            = registry.ErrCodeChallengeExpired
	ErrCodeChallengeReplay             = registry.ErrCodeChallengeReplay
	ErrCodeRegistrationProofInvalid    = registry.ErrCodeRegistrationProofInvalid
	ErrCodeMaterialNotSynced           = registry.ErrCodeMaterialNotSynced
	ErrCodeDeliveryConflict            = registry.ErrCodeDeliveryConflict
	ErrCodeMaterialInvalid             = registry.ErrCodeMaterialInvalid
	ErrCodeStateUnavailable            = registry.ErrCodeStateUnavailable
	ErrCodeStateStale                  = registry.ErrCodeStateStale
	ErrCodeStateChanged                = registry.ErrCodeStateChanged
	ErrCodePolicyDenied                = registry.ErrCodePolicyDenied
	ErrCodeRootAuthorityInvalid        = registry.ErrCodeRootAuthorityInvalid
	ErrCodeIdempotencyConflict         = registry.ErrCodeIdempotencyConflict
	ErrCodeContextStale                = registry.ErrCodeContextStale
	ErrCodeTaskScopeMismatch           = registry.ErrCodeTaskScopeMismatch
	ErrCodeTaskInactive                = registry.ErrCodeTaskInactive
	ErrCodeGrantExpired                = registry.ErrCodeGrantExpired
	ErrCodePayloadTooLarge             = registry.ErrCodePayloadTooLarge
	ErrCodeUnsupportedMediaType        = registry.ErrCodeUnsupportedMediaType
	ErrCodeDelegationExpansion         = registry.ErrCodeDelegationExpansion
	ErrCodePathInvalid                 = registry.ErrCodePathInvalid
	ErrCodeAuthorizationModeMismatch   = registry.ErrCodeAuthorizationModeMismatch
	ErrCodeAncestorInactive            = registry.ErrCodeAncestorInactive
	ErrCodeLinkProofInvalid            = registry.ErrCodeLinkProofInvalid
	ErrCodeLinkApprovalForbidden       = registry.ErrCodeLinkApprovalForbidden
	ErrCodeLinkProposalMismatch        = registry.ErrCodeLinkProposalMismatch
	ErrCodeLinkStateConflict           = registry.ErrCodeLinkStateConflict
	ErrCodeKeyVersionStale             = registry.ErrCodeKeyVersionStale
	ErrCodeIdentityInactive            = registry.ErrCodeIdentityInactive
	ErrCodeIdentityStateConflict       = registry.ErrCodeIdentityStateConflict
	ErrCodeIdentityManagementForbidden = registry.ErrCodeIdentityManagementForbidden
	ErrCodeIdentityRecoveryForbidden   = registry.ErrCodeIdentityRecoveryForbidden
	ErrCodeRecoveryProofInvalid        = registry.ErrCodeRecoveryProofInvalid
	ErrCodeTrustManagementForbidden    = registry.ErrCodeTrustManagementForbidden
	ErrCodeDomainInactive              = registry.ErrCodeDomainInactive
	ErrCodeTaskStateConflict           = registry.ErrCodeTaskStateConflict
	ErrCodeGrantInactive               = registry.ErrCodeGrantInactive
	ErrCodeGrantStateConflict          = registry.ErrCodeGrantStateConflict
	ErrCodeAuditForbidden              = registry.ErrCodeAuditForbidden

	// Management operation outcomes.
	ErrCodeOperationUnknown    = registry.ErrCodeOperationUnknown
	ErrCodeEndorsementRejected = registry.ErrCodeEndorsementRejected
	ErrCodeCommitInvalid       = registry.ErrCodeCommitInvalid

	// Registry chaincode-specific error codes (6).
	ErrCodeInvalidStructure  = registry.ErrCodeInvalidStructure
	ErrCodeUnauthorized      = registry.ErrCodeUnauthorized
	ErrCodeMissingDependency = registry.ErrCodeMissingDependency
	ErrCodeInvalidState      = registry.ErrCodeInvalidState
	ErrCodeIDAlreadyUsed     = registry.ErrCodeIDAlreadyUsed
	ErrCodeAlreadyRevoked    = registry.ErrCodeAlreadyRevoked
)

// Canonical protocol identifiers, built-in modes, and entity kinds.
const (
	DeploymentPurpose   = registry.DeploymentPurpose
	ModeResourcePreauth = registry.ModeResourcePreauth
	ModeDomainAuthority = registry.ModeDomainAuthority

	EntityDomain  = registry.EntityDomain
	EntityIssuer  = registry.EntityIssuer
	EntityUser    = registry.EntityUser
	EntityAgent   = registry.EntityAgent
	EntityService = registry.EntityService
	RoleRegistrar = registry.RoleRegistrar
)

var canonicalResource = regexp.MustCompile(`^urn:grad:resource:[A-Za-z0-9._~-]+:[A-Za-z0-9._~-]+(?::[A-Za-z0-9._~-]+)*$`)

// IsCanonicalResource checks that resource is a qualified resource URN with
// an explicit namespace and identifier. Applications bind actions to resources.
func IsCanonicalResource(resource string) bool {
	return canonicalResource.MatchString(resource)
}
