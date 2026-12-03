package node

import (
	"context"
	"log/slog"
	"time"

	"grad/framework/gateway"
	"grad/protocol"
	"grad/protocol/registry"
)

// The scheduler's auditor identity exists only inside C. The mTLS
// listener accepts pinned transport peers, including C's distinct receipt service.
var reconciliationVerifier = gateway.CallerIdentity{
	DID: "did:web:c.local:services:reconciliation-verifier", Role: "C_RECONCILIATION_VERIFIER",
}

// runReconciliationAudits resumes registered cases from C's database. A failed
// or inconclusive check leaves the same case eligible after its retry delay.
func (rt *runtime) runReconciliationAudits(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := rt.auditNextReconciliation(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("scheduled reconciliation pending", "code", registry.CodeOf(err))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (rt *runtime) auditNextReconciliation(ctx context.Context) error {
	attempt, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	caseID, err := rt.gatewayStore.ClaimReconciliationAudit(attempt, 30*time.Second)
	if err != nil || caseID == "" {
		return err
	}
	_, err = rt.gateway.AuditReconciliation(attempt, reconciliationVerifier, protocol.AuditReconciliationRequest{CaseID: caseID})
	return err
}
