package registry

import (
	"context"
	"grad/platform/core/domain/wallet"
	"grad/platform/core/ledger/fabric"
	"grad/platform/internal/registrymodel"
	"grad/protocol"
	preg "grad/protocol/registry"
	"time"
)

// GrantRecipient identifies the intended recipient DID and credential ID.
type GrantRecipient struct {
	DID          string `json:"did"`
	CredentialID string `json:"credentialId"`
}

// RootGrantRequest requests issuance of a root grant G0 for a confirmed task.
type RootGrantRequest struct {
	GrantID        string            `json:"grantId"`
	TaskID         string            `json:"taskId"`
	Recipient      GrantRecipient    `json:"recipient"`
	TaskSpec       protocol.TaskSpec `json:"taskSpec"`
	MaxAmountMinor int64             `json:"maxAmountMinor"`
	Depth          int               `json:"depth"`
}

// GrantDelivery travels on the authenticated inter-domain channel with the confirmed operation,
// signed grant package, and verified package digest.
type GrantDelivery struct {
	Operation OperationView        `json:"operation"`
	Package   GrantDeliveryPackage `json:"package"`
	Digest    string               `json:"digest"`
}

// RootGrantResponse is the inter-domain reply from Domain C's root issuance endpoint.
type RootGrantResponse struct {
	Operation *OperationView `json:"operation,omitempty"`
	Delivery  *GrantDelivery `json:"delivery,omitempty"`
	Code      string         `json:"code,omitempty"`
}

// RootGrantReceipt acknowledges recipient-side receipt of a delivered root grant.
type RootGrantReceipt struct {
	GrantID string `json:"grantId"`
	Digest  string `json:"digest"`
}

// IssuanceStore retains the original signed request across ambiguous outcomes.
type IssuanceStore interface {
	SaveIssuance(context.Context, registrymodel.GrantIssuance) error
	Issuance(context.Context, string) (*registrymodel.GrantIssuance, error)
}

// GrantLedger reads the locally applied registry and original commit evidence.
type GrantLedger interface {
	ReadRecords(context.Context, []string) (*fabric.RegistryReadback, error)
	GrantSnapshot(context.Context, string, time.Time) (*protocol.SnapshotView, error)
	AppliedVersionValue(context.Context, string, string, int64, string, int) ([]byte, bool, error)
	FirstVersionCommit(context.Context, string, uint64) (string, int64, bool, error)
}

// GrantActor is one locally configured grant issuer with its wallet signer and Fabric management identity.
type GrantActor struct {
	Signer     wallet.Signer
	Management preg.Management
}
