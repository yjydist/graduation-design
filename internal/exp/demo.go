// Package exp drives repeatable experiments against isolated procurement fixtures.
package exp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"grad/internal/demoagent"
	"grad/internal/fabric"
	"grad/internal/lifecycle"
	"grad/internal/procurement"
	"grad/internal/protocol"
)

var modes = []string{protocol.ResourcePreauth, protocol.DomainAuthority}

// A write failure does not undo a completed purchase or a probe transaction.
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

type purchaseScene interface {
	demoagent.BuyerWallet
	CreatePath(context.Context, string, string, int64, int, string) (string, error)
}

type actorDirectory interface {
	WalletView(context.Context, string) (procurement.WalletView, error)
}

type scenarioScene interface {
	purchaseScene
	actorDirectory
	GrantStatus(context.Context, string, string) error
}

// Demonstrate creates a fresh delegation for each root mode before testing
// purchases and revocation. It never reuses a task from an earlier run.
func Demonstrate(ctx context.Context, scene scenarioScene, out io.Writer) error {
	buyer, err := scene.WalletView(ctx, "B1")
	if err != nil {
		return err
	}
	for _, mode := range modes {
		task := "scenario-" + protocol.GenerateNonce()[:10]
		if _, err := scene.CreatePath(ctx, task, mode, 100000, 3, "B1"); err != nil {
			return err
		}
		for _, product := range []string{"P1", "P2"} {
			quote, err := scene.Quote(ctx, "B1", task, product, 1)
			if err := checkFunctionalQuote(buyer.DID, task, product, quote, err); err != nil {
				return fmt.Errorf("%s: %w", mode, err)
			}
			order, err := scene.Order(ctx, "B1", task, quote.Quote.ID)
			if err := checkFunctionalOrder(product, quote.Quote, order, err); err != nil {
				return fmt.Errorf("%s: %w", mode, err)
			}
			if err := reportResult(out, "%s %s %d 分 %s\n", mode, product, quote.Quote.Total, order.Code); err != nil {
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

// FaultTolerance verifies 4-node SmartBFT consensus under single-orderer loss,
// dual-orderer quorum stall, and automatic recovery upon restart.
func FaultTolerance(ctx context.Context, manager lifecycle.Manager, app *lifecycle.App, out io.Writer) error {
	return manager.WithFaultProbe(ctx, app.Instance, func(probe *fabric.Client, compose func(context.Context, ...string) error) error {
		return faultTolerance(ctx, probe, app.Scene, compose, out)
	})
}

// The drill receives only the public actor directory and a ledger client.
// Its registrations bypass business task reservation and wallet delivery.
type faultLedger interface {
	Read(context.Context, string) ([]byte, error)
	Submit(context.Context, string, any) ([]byte, error)
	Height(context.Context) (uint64, error)
}

// Check the registration before taking any orderer offline. Resource
// preauthorization uses C's authority and A's delegate independently of A0.
func faultTask(ctx context.Context, probe faultLedger, actors actorDirectory) (protocol.Task, error) {
	read := func(key string) ([]byte, error) { return probe.Read(ctx, key) }
	activeDomain := func(id string) (protocol.Domain, error) {
		record, err := protocol.ReadRecord[protocol.Domain](read, "domain/"+id)
		if err != nil {
			return protocol.Domain{}, err
		}
		if record.ID != id || record.Status != protocol.Active {
			return protocol.Domain{}, fmt.Errorf("missing active domain %s", id)
		}
		return record, nil
	}
	if _, err := activeDomain("A"); err != nil {
		return protocol.Task{}, err
	}
	delegate, err := actors.WalletView(ctx, "A1")
	if err != nil {
		return protocol.Task{}, err
	}
	identity, err := protocol.ReadRecord[protocol.Identity](read, "identity/"+delegate.DID)
	if err != nil {
		return protocol.Task{}, fmt.Errorf("read A1 registration: %w", err)
	}
	if delegate.DID == "" || identity.DID != delegate.DID || identity.Domain != "A" || identity.Status != protocol.Active {
		return protocol.Task{}, fmt.Errorf("missing active A1 registration in domain A for %s", delegate.DID)
	}
	resource, err := activeDomain("C")
	if err != nil {
		return protocol.Task{}, err
	}
	owner := resource.Authorities[procurement.PurchaseScope]
	if owner == "" {
		return protocol.Task{}, errors.New("missing procurement authority for domain C")
	}
	now := time.Now()
	return protocol.Task{
		Mode: protocol.ResourcePreauth, PrincipalDomain: "A", Delegate: delegate.DID,
		ResourceDomain: "C", ResourceOwner: owner, AuthorityScope: procurement.PurchaseScope,
		Window: protocol.Window{NotBefore: now.Unix() - 1, Expires: now.Add(time.Hour).Unix()},
		Rights: protocol.Rights{Resources: []string{procurement.Catalog}, Actions: []string{procurement.QuoteRead}, Audiences: []string{"C"}},
	}, nil
}

func faultTolerance(ctx context.Context, probe faultLedger, actors actorDirectory, compose func(context.Context, ...string) error, out io.Writer) (runErr error) {
	fixture, err := faultTask(ctx, probe, actors)
	if err != nil {
		return err
	}
	submit := func(ctx context.Context, id string) error {
		task := fixture
		task.ID = id
		_, err := probe.Submit(ctx, "RegisterTask", task)
		return err
	}
	commit := func(id string, timeout time.Duration) error {
		return commitWithRetry(ctx, timeout, func(attempt context.Context) error {
			if _, err := probe.Read(attempt, "task/"+id); err == nil {
				return nil
			} else if protocol.CodeOf(err) != protocol.PathInvalid {
				return err
			}
			return submit(attempt, id)
		})
	}
	stopped := []string{"start", "orderer-d"}
	defer func() {
		if len(stopped) <= 1 {
			return
		}
		restore, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		runErr = errors.Join(runErr, compose(restore, stopped...))
	}()

	if err := compose(ctx, "stop", "orderer-d"); err != nil {
		return err
	}
	singleTask := "bft-single-" + protocol.GenerateNonce()[:8]
	if err := commit(singleTask, 25*time.Second); err != nil {
		return fmt.Errorf("commit with 1 orderer stopped: %w", err)
	}
	if err := reportResult(out, "orderer-d stopped: commit ALLOW %s (链上探针, 用 Read(task/<id>) 核对, 不进入钱包)\n", singleTask); err != nil {
		return err
	}

	stopped = append(stopped, "orderer-c")
	if err := compose(ctx, "stop", "orderer-c"); err != nil {
		return err
	}
	startHeight, err := probe.Height(ctx)
	if err != nil {
		return err
	}
	stalledTask := "bft-stall-" + protocol.GenerateNonce()[:8]
	stallCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	stallErr := submit(stallCtx, stalledTask)
	cancel()
	endHeight, err := probe.Height(ctx)
	if err != nil {
		return err
	}
	if err := verifyPause(stallErr, startHeight, endHeight); err != nil {
		return err
	}
	if err := reportResult(out, "orderer-c+d stopped: quorum paused at height %d (%s)\n", endHeight, stalledTask); err != nil {
		return err
	}

	if err := compose(ctx, stopped...); err != nil {
		return err
	}
	stopped = nil
	recoveredTask := "bft-recover-" + protocol.GenerateNonce()[:8]
	if err := commit(recoveredTask, 35*time.Second); err != nil {
		return fmt.Errorf("commit after orderer recovery: %w", err)
	}
	recoveredHeight, err := probe.Height(ctx)
	if err != nil {
		return err
	}
	if recoveredHeight <= endHeight {
		return fmt.Errorf("peer height did not advance after recovery: %d -> %d", endHeight, recoveredHeight)
	}
	if err := reportResult(out, "orderers restored: commit ALLOW %s at height %d\n", recoveredTask, recoveredHeight); err != nil {
		return err
	}
	return nil
}

func verifyPause(submission error, before, after uint64) error {
	if !fabric.OrderingStalled(submission) {
		return fmt.Errorf("expected ordering to report a quorum refusal or a commit timeout, got %v", submission)
	}
	if before != after {
		return fmt.Errorf("peer height changed during outage: %d -> %d", before, after)
	}
	return nil
}

func commitWithRetry(ctx context.Context, timeout time.Duration, fn func(context.Context) error) error {
	deadline, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var last error
	for deadline.Err() == nil {
		attempt, stop := context.WithTimeout(deadline, 10*time.Second)
		last = fn(attempt)
		stop()
		if last == nil {
			return nil
		}
		timer := time.NewTimer(500 * time.Millisecond)
		select {
		case <-deadline.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
	return errors.Join(last, deadline.Err())
}
