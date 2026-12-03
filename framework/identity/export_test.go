//go:build db

package identity

var (
	RecoveryMutationForTest     = recoveryMutation
	VerifyManagementCertForTest = verifyAuthorizedMgmtCert
)
