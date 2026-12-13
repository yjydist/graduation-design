// Package framework defines the domain node's authorization contracts.
package framework

import (
	"context"

	"grad/internal/protocol"
)

// Ledger is a connection bound to one local signing identity. Reads and
// snapshots use its configured peer. Submit waits for transaction commitment.
type Ledger interface {
	Read(context.Context, string) ([]byte, error)
	Submit(context.Context, string, any) ([]byte, error)
	Snapshot(context.Context, string, int64) (protocol.VerifiedChainSnapshot, error)
}
