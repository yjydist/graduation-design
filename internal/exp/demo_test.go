package exp

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"grad/internal/procurement"
	"grad/internal/protocol"
)

type scenarioWallet struct {
	functionalWallet
	revoked string
}

func (w *scenarioWallet) WalletView(_ context.Context, actor string) (procurement.WalletView, error) {
	return procurement.WalletView{Actor: actor, DID: "did:" + actor}, nil
}

func (w *scenarioWallet) GrantStatus(_ context.Context, id, status string) error {
	if len(w.paths) == 0 || id != w.paths[len(w.paths)-1]+"-G1" || status != protocol.Revoked {
		return fmt.Errorf("unexpected revocation %s %s", id, status)
	}
	w.revoked = id
	return nil
}

func (w *scenarioWallet) Quote(ctx context.Context, actor, task, product string, qty int64) (procurement.Execution, error) {
	if task+"-G1" == w.revoked {
		return procurement.Execution{}, protocol.Reject(protocol.AncestorInactive, w.revoked)
	}
	return w.functionalWallet.Quote(ctx, actor, task, product, qty)
}

func TestScenarioRunCreatesBothPathsFromAnEmptyWallet(t *testing.T) {
	var w scenarioWallet
	var out strings.Builder
	if err := Demonstrate(t.Context(), &w, &out); err != nil {
		t.Fatal(err)
	}
	if len(w.paths) != 2 || len(w.calls) != 8 {
		t.Fatalf("paths %v, purchase calls %v", w.paths, w.calls)
	}
	for i, mode := range []string{protocol.ResourcePreauth, protocol.DomainAuthority} {
		for _, result := range []string{"task=" + w.paths[i] + "\n", "P1 80000 分 ALLOW", "P2 120000 分 POLICY_DENIED", w.paths[i] + "-G1 ANCESTOR_INACTIVE"} {
			if !strings.Contains(out.String(), mode+" "+result) {
				t.Errorf("missing %s %s in %q", mode, result, out.String())
			}
		}
	}
}

func TestDemonstrateRejectsMissingWalletDigest(t *testing.T) {
	var w scenarioWallet
	w.editReceipt = func(e *procurement.Execution) { e.SubmittedHash = "" }
	var out strings.Builder
	if err := Demonstrate(t.Context(), &w, &out); err == nil || len(w.calls) != 2 || strings.Contains(out.String(), "ALLOW") {
		t.Fatalf("accepted an uncorroborated order: %q, %v", out.String(), err)
	}
}
