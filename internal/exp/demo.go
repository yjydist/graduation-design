// Package exp drives repeatable experiments against isolated procurement fixtures.
package exp

import (
	"context"
	"fmt"
	"io"
	"time"

	"grad/internal/demoagent"
	"grad/internal/procurement"
	"grad/internal/protocol"
)

var modes = []string{protocol.ResourcePreauth, protocol.DomainAuthority}

// A write failure does not undo a purchase or revocation.
func reportResult(out io.Writer, format string, args ...any) error {
	line := fmt.Sprintf(format, args...)
	n, err := io.WriteString(out, line)
	if err == nil && n < len(line) {
		err = io.ErrShortWrite
	}
	if err != nil {
		return fmt.Errorf("演练已产生操作, 输出失败, 请核对审计或链上记录: %w", err)
	}
	return nil
}

type purchaseClient interface {
	demoagent.BuyerWallet
	CreatePath(context.Context, string, string, int64, int, string) (string, error)
}

type scenarioClient interface {
	purchaseClient
	WalletView(context.Context, string) (procurement.WalletView, error)
	GrantStatus(context.Context, string, string) error
}

// Demonstrate creates a fresh delegation for each root mode before testing
// purchases and revocation. It never reuses a task from an earlier run.
func Demonstrate(ctx context.Context, scene scenarioClient, out io.Writer) error {
	buyer, err := scene.WalletView(ctx, "B1")
	if err != nil {
		return err
	}
	for _, mode := range modes {
		task := "scenario-" + protocol.GenerateNonce()[:10]
		if _, err := scene.CreatePath(ctx, task, mode, 100000, 3, "B1"); err != nil {
			return err
		}
		if err := reportResult(out, "%s task=%s\n", mode, task); err != nil {
			return err
		}
		for _, product := range []string{"P1", "P2"} {
			quote, order, err := functionalPurchase(ctx, scene, buyer.DID, task, product, demoagent.Model{})
			if err != nil {
				return fmt.Errorf("%s %s: %w", mode, product, err)
			}
			if err := reportResult(out, "%s %s %d 分 %s\n", mode, product, quote.Total, order.Code); err != nil {
				return err
			}
		}
		if err := scene.GrantStatus(ctx, task+"-G1", protocol.Revoked); err != nil {
			return err
		}
		start := time.Now()
		wait, cancel := context.WithTimeout(ctx, 8*time.Second)
		err := waitUntil(wait, func() bool {
			_, err := scene.Quote(wait, "B1", task, "P1", 1)
			return protocol.CodeOf(err) == protocol.AncestorInactive
		})
		cancel()
		if err != nil {
			return err
		}
		if err := reportResult(out, "%s %s ANCESTOR_INACTIVE %s\n", mode, task+"-G1", time.Since(start).Round(time.Millisecond)); err != nil {
			return err
		}
	}
	return nil
}

func expected(product string) string {
	if product == "P2" {
		return protocol.PolicyDenied
	}
	return "ALLOW"
}

func waitUntil(ctx context.Context, condition func() bool) error {
	ticker := time.NewTicker(40 * time.Millisecond)
	defer ticker.Stop()
	for !condition() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
	return nil
}
