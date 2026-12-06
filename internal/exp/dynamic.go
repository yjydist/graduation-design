package exp

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"grad/internal/lifecycle"
	"grad/internal/protocol"
	"grad/internal/service"
)

func dynamic(ctx context.Context, app *lifecycle.App, instanceDir, out string) (suiteReport, error) {
	steps := [][]string{{"step", "actor", "expected", "observed"}}
	record := func(step, actor, want string, err error) error {
		got := protocol.CodeOf(err)
		steps = append(steps, []string{step, actor, want, got})
		if got != want {
			return fmt.Errorf("%s expected %s, got %s: %w", step, want, got, err)
		}
		return nil
	}
	task := "dynamic-" + protocol.GenerateNonce()[:10]
	if _, err := app.Cluster.CreatePath(ctx, task, protocol.ResourcePreauth, 100000, 3, "B1"); err != nil {
		return suiteReport{}, err
	}
	parent := task + "-G1"
	for _, action := range []struct{ state, want string }{{protocol.Suspended, protocol.AncestorInactive}, {protocol.Active, "ALLOW"}} {
		submitted := time.Now()
		if err := app.Cluster.GrantStatus(ctx, parent, action.state); err != nil {
			return suiteReport{}, err
		}
		if _, err := waitEvent(ctx, instanceDir, parent, action.state, submitted); err != nil {
			return suiteReport{}, err
		}
		_, err := app.Cluster.Quote(ctx, "B1", task, "P1", 1)
		if err := record(action.state, "B1", action.want, err); err != nil {
			return suiteReport{}, err
		}
	}
	reassigned, err := app.Cluster.Replace(ctx, "A1", task, "B1", "B2", 100000)
	if err != nil {
		return suiteReport{}, err
	}
	if _, err := waitEvent(ctx, instanceDir, reassigned, protocol.Active, time.Time{}); err != nil {
		return suiteReport{}, err
	}
	_, err = app.Cluster.Quote(ctx, "B1", task, "P1", 1)
	if err := record("replaced-old", "B1", protocol.AncestorInactive, err); err != nil {
		return suiteReport{}, err
	}
	quote, err := app.Cluster.Quote(ctx, "B2", task, "P1", 1)
	if err := record("replaced-new", "B2", "ALLOW", err); err != nil {
		return suiteReport{}, err
	}
	for _, risk := range []struct{ level, quoteCode, orderCode string }{
		{service.Elevated, "ALLOW", protocol.PolicyDenied},
		{service.Blocked, protocol.PolicyDenied, protocol.PolicyDenied},
		{service.Normal, "ALLOW", "ALLOW"},
	} {
		if err := app.Cluster.Stores["C"].SetRisk(ctx, task, risk.level); err != nil {
			return suiteReport{}, err
		}
		_, err := app.Cluster.Quote(ctx, "B2", task, "P1", 1)
		if err := record(risk.level+"-quote", "B2", risk.quoteCode, err); err != nil {
			return suiteReport{}, err
		}
		_, err = app.Cluster.Order(ctx, "B2", task, quote.Quote.ID)
		if err := record(risk.level+"-order", "B2", risk.orderCode, err); err != nil {
			return suiteReport{}, err
		}
	}
	latencies := [][]string{{"round", "commit_ms", "event_ms", "event_after_commit_ms", "deny_ms", "code", "block", "allowed_after_event"}}
	for round := 1; round <= 3; round++ {
		id := fmt.Sprintf("revoke-%d-%s", round, protocol.GenerateNonce()[:8])
		if _, err := app.Cluster.CreatePath(ctx, id, protocol.ResourcePreauth, 100000, 3, "B1"); err != nil {
			return suiteReport{}, err
		}
		quote, err := app.Cluster.Quote(ctx, "B1", id, "P1", 1)
		if err != nil {
			return suiteReport{}, err
		}
		if err := waitUntilWithTimeout(ctx, 8*time.Second, func(ctx context.Context) bool {
			warm, warmErr := app.Cluster.Quote(ctx, "B1", id, "P1", 1)
			return warmErr == nil && warm.Decision.CacheHit
		}); err != nil {
			return suiteReport{}, fmt.Errorf("cache warmup: %w", err)
		}
		evidence, err := app.Cluster.Evidence(ctx, "B1", protocol.AccessRequest{TaskID: id, Action: protocol.OrderCreate,
			QuoteID: quote.Quote.ID, IdempotencyKey: "post-revoke"}, nil)
		if err != nil {
			return suiteReport{}, err
		}
		start := time.Now()
		if err := app.Cluster.GrantStatus(ctx, id+"-G1", protocol.Revoked); err != nil {
			return suiteReport{}, err
		}
		committed := time.Now()
		event, err := waitEvent(ctx, instanceDir, id+"-G1", protocol.Revoked, start)
		if err != nil {
			return suiteReport{}, err
		}
		access, err := app.Cluster.Access.Execute(ctx, evidence)
		denied := time.Now()
		if protocol.CodeOf(err) != protocol.AncestorInactive || access.Order != nil {
			return suiteReport{}, fmt.Errorf("unexpected post-event result %s: %w", access.Decision.Code, err)
		}
		latencies = append(latencies, []string{strconv.Itoa(round), millis(committed.Sub(start)), millis(event.at.Sub(start)),
			millis(event.at.Sub(committed)), millis(denied.Sub(start)), access.Decision.Code, strconv.FormatUint(event.block, 10), "0"})
	}
	if err := saveCSV(out, "dynamic.csv", steps); err != nil {
		return suiteReport{}, err
	}
	if err := saveCSV(out, "revocation.csv", latencies); err != nil {
		return suiteReport{}, err
	}
	return suiteReport{"Exp-3", len(steps) + len(latencies) - 2, []string{"dynamic.csv", "revocation.csv"}}, nil
}

func millis(value time.Duration) string {
	return strconv.FormatFloat(float64(value)/float64(time.Millisecond), 'f', 3, 64)
}

func waitUntilWithTimeout(ctx context.Context, timeout time.Duration, check func(context.Context) bool) error {
	wait, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return waitUntil(wait, func() bool { return check(wait) })
}

type committedEvent struct {
	at    time.Time
	block uint64
}

func waitEvent(ctx context.Context, dir, id, status string, since time.Time) (committedEvent, error) {
	var found committedEvent
	err := waitUntilWithTimeout(ctx, 12*time.Second, func(context.Context) bool {
		raw, err := os.ReadFile(filepath.Join(dir, "serve.log"))
		if err != nil {
			return false
		}
		for _, line := range strings.Split(string(raw), "\n") {
			if !strings.Contains(line, "[FABRIC-EV]") || !strings.Contains(line, " id="+id+" status="+status+" ") {
				continue
			}
			var block uint64
			var clock int64
			for _, field := range strings.Fields(line) {
				if v, ok := strings.CutPrefix(field, "block="); ok {
					block, _ = strconv.ParseUint(v, 10, 64)
				}
				if v, ok := strings.CutPrefix(field, "observed_unix_ns="); ok {
					clock, _ = strconv.ParseInt(v, 10, 64)
				}
			}
			timestamp := time.Unix(0, clock)
			if clock > 0 && timestamp.After(since) {
				found = committedEvent{timestamp, block}
				return true
			}
		}
		return false
	})
	if err != nil {
		return found, fmt.Errorf("await %s %s event: %w", id, status, err)
	}
	return found, nil
}
