package httpx

import (
	"errors"
	"net/http"

	"grad/protocol/registry"
)

// MappedError is a transport classification with a client-safe message.
type MappedError struct {
	StatusCode int
	Code       string
	DecisionID *string
	Message    string
}

// MapError classifies request and domain errors using the platform-wide REST
// contract. Unclassified failures are internal errors with a generic message.
func MapError(err error) MappedError {
	switch {
	case errors.Is(err, ErrUnsupportedMediaType):
		return MappedError{StatusCode: http.StatusUnsupportedMediaType, Code: registry.ErrCodeUnsupportedMediaType, Message: "Content-Type application/json is required"}
	case errors.Is(err, ErrPayloadTooLarge):
		return MappedError{StatusCode: http.StatusRequestEntityTooLarge, Code: registry.ErrCodePayloadTooLarge, Message: "request body exceeds the size limit"}
	case errors.Is(err, ErrInvalidJSON):
		return MappedError{StatusCode: http.StatusBadRequest, Code: registry.ErrCodeInvalidSchema, Message: "invalid JSON request body"}
	}

	code := registry.CodeOf(err)
	status := statusForCode(code)
	message := http.StatusText(status)
	if status < 500 {
		var coded *registry.Error
		if errors.As(err, &coded) && coded.Message != "" {
			message = coded.Message
		}
	} else if code == "" {
		code = "INTERNAL_ERROR"
	}

	var decisionID *string
	var rejection interface{ RejectionDecisionID() string }
	if errors.As(err, &rejection) {
		if id := rejection.RejectionDecisionID(); id != "" {
			decisionID = &id
		}
	}
	return MappedError{StatusCode: status, Code: code, DecisionID: decisionID, Message: message}
}

// WriteDomainError emits the canonical error envelope for a request failure.
func WriteDomainError(w http.ResponseWriter, r *http.Request, err error) {
	mapped := MapError(err)
	WriteError(w, mapped.StatusCode, RequestID(r), mapped.Code, mapped.DecisionID, mapped.Message)
}

func statusForCode(code string) int {
	switch code {
	case registry.ErrCodeInvalidSchema, registry.ErrCodeInvalidStructure,
		registry.ErrCodeInvalidDisclosure:
		return http.StatusBadRequest
	case "LOGIN_FAILED", "SESSION_REQUIRED", registry.ErrCodeSignatureInvalid, registry.ErrCodeHolderMismatch,
		registry.ErrCodeDIDDocumentMismatch,
		registry.ErrCodeChallengeUnknown, registry.ErrCodeChallengeExpired, registry.ErrCodeChallengeMismatch:
		return http.StatusUnauthorized
	case "CSRF_INVALID", registry.ErrCodeBindingMismatch, registry.ErrCodePolicyDenied, registry.ErrCodeSupplierPolicyDenied,
		registry.ErrCodeRootAuthorityInvalid, registry.ErrCodePurchasingAuthorityInvalid,
		registry.ErrCodeDelegationExpansion, registry.ErrCodePathInvalid, registry.ErrCodeAuthorizationModeMismatch,
		registry.ErrCodeAncestorInactive, registry.ErrCodeAmountLimitExceeded, registry.ErrCodeQuoteScopeMismatch,
		registry.ErrCodeTaskScopeMismatch, registry.ErrCodeTaskInactive, registry.ErrCodeGrantExpired,
		registry.ErrCodeGrantInactive, registry.ErrCodeGrantChainInvalid, registry.ErrCodeCredentialStatusInvalid,
		registry.ErrCodeDomainCertificationInvalid, registry.ErrCodeDomainInactive, registry.ErrCodeKeyVersionStale,
		registry.ErrCodeIdentityInactive, registry.ErrCodeIdentityManagementForbidden,
		registry.ErrCodeIdentityRecoveryForbidden, registry.ErrCodeTrustManagementForbidden,
		registry.ErrCodeAuditForbidden, registry.ErrCodeIssuerScopeInvalid, registry.ErrCodeLinkApprovalForbidden,
		registry.ErrCodeLinkProofInvalid, registry.ErrCodeUnauthorized, registry.ErrCodeDIDKeyPurposeInvalid,
		registry.ErrCodeRegistrationProofInvalid, registry.ErrCodeRecoveryProofInvalid:
		return http.StatusForbidden
	case registry.ErrCodeOperationUnknown, "NOT_FOUND":
		return http.StatusNotFound
	case "DRAFT_VERSION_CONFLICT", registry.ErrCodeChallengeReplay, registry.ErrCodeIdempotencyConflict, registry.ErrCodeStateChanged,
		registry.ErrCodeDeliveryConflict, registry.ErrCodeMaterialInvalid, registry.ErrCodeQuoteExpired, registry.ErrCodeAmountMismatch,
		registry.ErrCodeLinkStateConflict, registry.ErrCodeIdentityStateConflict, registry.ErrCodeTaskStateConflict,
		registry.ErrCodeLinkProposalMismatch, registry.ErrCodeGrantStateConflict, registry.ErrCodeInvalidState, registry.ErrCodeIDAlreadyUsed,
		registry.ErrCodeAlreadyRevoked, registry.ErrCodeMissingDependency,
		registry.ErrCodeEndorsementRejected, registry.ErrCodeCommitInvalid:
		return http.StatusConflict
	case registry.ErrCodePayloadTooLarge:
		return http.StatusRequestEntityTooLarge
	case registry.ErrCodeUnsupportedMediaType:
		return http.StatusUnsupportedMediaType
	case registry.ErrCodeStateUnavailable, registry.ErrCodeStateStale, registry.ErrCodeMaterialNotSynced,
		registry.ErrCodeContextStale, registry.ErrCodePriceUnavailable:
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}
