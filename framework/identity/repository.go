package identity

import (
	"context"
	"crypto/x509"

	"grad/protocol"
	preg "grad/protocol/registry"
)

// OperationStore keeps short management writes atomic. All calls inside the
// callback use its context and complete before the backend is invoked.
type OperationStore interface {
	WriteOperation(context.Context, string, func(context.Context) error) error
	OperationByKey(context.Context, OperationScope) (*AcceptedOperation, error)
	InsertOperation(context.Context, OperationRequest, string) error
	Operation(context.Context, string, string) (*OperationView, error)
	OperationOwner(context.Context, string, string) (preg.Management, error)
	LockOperationStatus(context.Context, string, string) (string, error)
	MarkOperationDelivered(context.Context, string, string) error
	UpdateOperation(context.Context, string, OperationView) error
	PendingOperations(context.Context, string) ([]PendingOperation, error)
	LockRecoveryChallenge(context.Context, string, string) (RecoveryChallenge, error)
	ConsumeRecoveryChallenge(context.Context, string, string, string, int64) error
	RecoveryApproval(context.Context, OperationScope, string) ([]byte, error)
}

// CertAuthorityReader supplies trusted, host-configured MSP certificates.
type CertAuthorityReader interface {
	ManagementAuthorities(context.Context, string) ([]*x509.Certificate, error)
}

type ChallengeStore interface {
	WriteOperation(context.Context, string, func(context.Context) error) error
	InsertRegistrationChallenge(context.Context, protocol.RegistrationChallenge, string, []byte) error
	InsertRecoveryChallenge(context.Context, protocol.RecoveryChallenge, string, []byte) error
	LockRegistrationChallenge(context.Context, string) (RegistrationChallenge, error)
	RegistrationRecorded(context.Context, string, string, string) (bool, error)
	ClaimRegistration(context.Context, string, OperationRequest) (string, error)
	ReleaseRegistration(context.Context, string, string) error

	FinishRegistration(context.Context, string, OperationRequest, string, OperationView, int64) error
}
