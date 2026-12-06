// Package exp drives repeatable experiments against isolated procurement fixtures.
package exp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"grad/internal/lifecycle"
	"grad/internal/protocol"
)

var modes = []string{protocol.ResourcePreauth, protocol.DomainAuthority}

func Demonstrate(ctx context.Context, app *lifecycle.App, out io.Writer) error {
	for _, mode := range modes {
		task := "scenario-" + protocol.GenerateNonce()[:10]
		if _, err := app.Cluster.CreatePath(ctx, task, mode, 100000, 3, "B1"); err != nil {
			return err
		}
		for _, product := range []string{"P1", "P2"} {
			quote, err := app.Cluster.Quote(ctx, "B1", task, product, 1)
			if err != nil {
				return err
			}
			order, err := app.Cluster.Order(ctx, "B1", task, quote.Quote.ID)
			want := expected(product)
			if protocol.CodeOf(err) != want || order.Decision.Code != want {
				return fmt.Errorf("%s %s: expected %s, got %s (%v)", mode, product, want, order.Decision.Code, err)
			}
			fmt.Fprintf(out, "%s %s %d 分 %s\n", mode, product, quote.Quote.Total, want)
		}
		if err := app.Cluster.GrantStatus(ctx, task+"-G1", protocol.Revoked); err != nil {
			return err
		}
		start := time.Now()
		wait, cancel := context.WithTimeout(ctx, 8*time.Second)
		err := waitUntil(wait, func() bool {
			_, err := app.Cluster.Quote(wait, "B1", task, "P1", 1)
			return protocol.CodeOf(err) == protocol.AncestorInactive
		})
		cancel()
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "%s %s ANCESTOR_INACTIVE %s\n", mode, task+"-G1", time.Since(start).Round(time.Millisecond))
	}
	return nil
}

func expected(product string) string {
	if product == "P2" {
		return protocol.AmountLimitExceeded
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
func FaultTolerance(ctx context.Context, manager lifecycle.Manager, app *lifecycle.App, out io.Writer) (runErr error) {
	name := app.Instance.Name
	defer func() {
		restore, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		runErr = errors.Join(runErr, manager.Compose(restore, name, "start", "orderer-c", "orderer-d"))
	}()

	if err := manager.Compose(ctx, name, "stop", "orderer-d"); err != nil {
		return err
	}
	singleTask := "bft-single-" + protocol.GenerateNonce()[:8]
	if err := commitWithRetry(ctx, 25*time.Second, func(attempt context.Context) error {
		_, err := app.Cluster.CreatePath(attempt, singleTask, protocol.ResourcePreauth, 100000, 2, "B1")
		return err
	}); err != nil {
		return fmt.Errorf("commit with 1 orderer stopped: %w", err)
	}
	fmt.Fprintf(out, "orderer-d stopped: commit ALLOW %s\n", singleTask)

	if err := manager.Compose(ctx, name, "stop", "orderer-c"); err != nil {
		return err
	}
	stalledTask := "bft-stall-" + protocol.GenerateNonce()[:8]
	stallCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	_, stallErr := app.Cluster.CreatePath(stallCtx, stalledTask, protocol.ResourcePreauth, 100000, 2, "B1")
	cancel()
	if stallErr == nil {
		return fmt.Errorf("expected consensus pause with 2 orderers stopped, but %s committed", stalledTask)
	}
	fmt.Fprintf(out, "orderer-c+d stopped: quorum paused (%s)\n", stalledTask)

	if err := manager.Compose(ctx, name, "start", "orderer-c", "orderer-d"); err != nil {
		return err
	}
	recoveredTask := "bft-recover-" + protocol.GenerateNonce()[:8]
	if err := commitWithRetry(ctx, 35*time.Second, func(attempt context.Context) error {
		_, err := app.Cluster.CreatePath(attempt, recoveredTask, protocol.ResourcePreauth, 100000, 2, "B1")
		return err
	}); err != nil {
		return fmt.Errorf("commit after orderer recovery: %w", err)
	}
	fmt.Fprintf(out, "orderers restored: commit ALLOW %s\n", recoveredTask)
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
