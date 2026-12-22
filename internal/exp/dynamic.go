package exp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"grad/internal/lifecycle"
	"grad/internal/procurement"
	"grad/internal/protocol"
)

func checkStep(step, want, got string, err error) error {
	if got == want {
		return nil
	}
	return errors.Join(fmt.Errorf("%s expected %s, got %s", step, want, got), err)
}

func dynamic(ctx context.Context, app *lifecycle.App, out string, revocationRounds int) (_ suiteReport, runErr error) {
	events := &eventObserver{log: app.Gateway.EventLog}

	steps := [][]string{{"step", "actor", "expected", "observed"}}
	var rounds []revocationRound
	defer func() {
		latencies, distributions := revocationRows(rounds)
		runErr = errors.Join(runErr, saveCSV(out, "dynamic.csv", steps),
			saveCSV(out, "revocation.csv", latencies), saveCSV(out, "revocation_summary.csv", distributions))
	}()
	record := func(step, actor, want string, err error) error {
		got := protocol.CodeOf(err)
		steps = append(steps, []string{step, actor, want, got})
		return checkStep(step, want, got, err)
	}
	b1, err := app.Client.WalletView(ctx, "B1")
	if err != nil {
		return suiteReport{}, err
	}
	b2, err := app.Client.WalletView(ctx, "B2")
	if err != nil {
		return suiteReport{}, err
	}
	task := "dynamic-" + protocol.GenerateNonce()[:10]
	if _, err := app.Client.CreatePath(ctx, task, protocol.ResourcePreauth, 100000, 3, "B1"); err != nil {
		return suiteReport{}, err
	}
	parent := task + "-G1"
	for _, action := range []struct{ state, want string }{{protocol.Suspended, protocol.AncestorInactive}, {protocol.Active, "ALLOW"}} {
		if err := app.Client.GrantStatus(ctx, parent, action.state); err != nil {
			return suiteReport{}, err
		}
		if _, err := events.waitEvent(ctx, "grant", parent, action.state); err != nil {
			return suiteReport{}, err
		}
		quoted, err := app.Client.Quote(ctx, "B1", task, "P1", 1)
		if action.want == "ALLOW" {
			err = checkFunctionalQuote(b1.DID, task, "P1", quoted, err)
		}
		if err := record(action.state, "B1", action.want, err); err != nil {
			return suiteReport{}, err
		}
	}
	reassigned, err := app.Client.Replace(ctx, "A1", task, "B1", "B2", 100000, "dynamic-replace")
	if err != nil {
		return suiteReport{}, err
	}
	if _, err := events.waitEvent(ctx, "grant", reassigned, protocol.Active); err != nil {
		return suiteReport{}, err
	}
	_, err = app.Client.Quote(ctx, "B1", task, "P1", 1)
	if err := record("replaced-old", "B1", protocol.AncestorInactive, err); err != nil {
		return suiteReport{}, err
	}
	quote, err := app.Client.Quote(ctx, "B2", task, "P1", 1)
	if err := record("replaced-new", "B2", "ALLOW", checkFunctionalQuote(b2.DID, task, "P1", quote, err)); err != nil {
		return suiteReport{}, err
	}
	for _, risk := range []struct{ level, quoteCode, orderCode string }{
		{procurement.Elevated, "ALLOW", protocol.PolicyDenied},
		{procurement.Blocked, protocol.PolicyDenied, protocol.PolicyDenied},
		{procurement.Normal, "ALLOW", "ALLOW"},
	} {
		if err := app.Client.SetTaskRisk(ctx, task, risk.level); err != nil {
			return suiteReport{}, err
		}
		quoted, err := app.Client.Quote(ctx, "B2", task, "P1", 1)
		if risk.quoteCode == protocol.PolicyDenied {
			if failure := checkRiskDenial(risk.level, quoted, err); failure != nil {
				return suiteReport{}, failure
			}
		} else {
			err = checkFunctionalQuote(b2.DID, task, "P1", quoted, err)
		}
		if err := record(risk.level+"-quote", "B2", risk.quoteCode, err); err != nil {
			return suiteReport{}, err
		}
		ordered, err := app.Client.Order(ctx, "B2", task, quote.Quote.ID)
		if risk.orderCode == protocol.PolicyDenied {
			if failure := checkRiskDenial(risk.level, ordered, err); failure != nil {
				return suiteReport{}, failure
			}
		} else {
			err = checkFunctionalOrder("P1", quote.Quote, ordered, err)
		}
		if err := record(risk.level+"-order", "B2", risk.orderCode, err); err != nil {
			return suiteReport{}, err
		}
	}
	for i := range revocationRounds {
		round := i + 1
		id := fmt.Sprintf("revoke-%d-%s", round, protocol.GenerateNonce()[:8])
		if _, err := app.Client.CreatePath(ctx, id, protocol.ResourcePreauth, 100000, 3, "B1"); err != nil {
			return suiteReport{}, err
		}
		quote, err := app.Client.Quote(ctx, "B1", id, "P1", 1)
		if err := checkFunctionalQuote(b1.DID, id, "P1", quote, err); err != nil {
			return suiteReport{}, fmt.Errorf("revocation round %d: %w", round, err)
		}
		var warmErr error
		waitErr := waitUntilWithTimeout(ctx, 8*time.Second, func(ctx context.Context) bool {
			warm, err := app.Client.Quote(ctx, "B1", id, "P1", 1)
			if err != nil {
				return false
			}
			warmErr = checkFunctionalQuote(b1.DID, id, "P1", warm, nil)
			return warmErr != nil || warm.Decision.CacheHit
		})
		if err := errors.Join(waitErr, warmErr); err != nil {
			return suiteReport{}, fmt.Errorf("cache warmup: %w", err)
		}
		evidence, err := app.Client.Evidence(ctx, "B1", protocol.AccessRequest{TaskID: id, Action: procurement.OrderCreate,
			Attributes: map[string]any{"quoteId": quote.Quote.ID}, IdempotencyKey: "post-revoke"}, nil)
		if err != nil {
			return suiteReport{}, err
		}
		// The client starts timing before the management call forwards the request.
		requested := time.Now()
		if err := app.Client.GrantStatus(ctx, id+"-G1", protocol.Revoked); err != nil {
			return suiteReport{}, err
		}
		confirmed := time.Now()
		event, err := events.waitEvent(ctx, "grant", id+"-G1", protocol.Revoked)
		if err != nil {
			return suiteReport{}, err
		}
		access, resultErr := app.Client.Access.Execute(ctx, evidence)
		responded := time.Now()
		rounds = append(rounds, measureRevocation(requested, confirmed, responded, event))
		// An unexpected response may still hide a committed order. Audit outside the timed interval.
		orders, auditErr := taskOrders(ctx, app.Client, id)
		if err := rounds[i].checkResult(id, access, resultErr, orders, auditErr); err != nil {
			return suiteReport{}, fmt.Errorf("revocation round %d: %w", round, err)
		}
	}
	if err := grantExpiry(ctx, app.Client, events, b2.DID, out); err != nil {
		return suiteReport{}, fmt.Errorf("dynamic expiry: %w", err)
	}
	return suiteReport{Name: "Exp-3", Rows: len(steps) - 1 + len(rounds) + 1, Files: []string{"dynamic.csv", "revocation.csv", "revocation_summary.csv", "expiry.csv"}}, nil
}

type revocationRound struct {
	confirmation, event, eventAfterConfirmation, response time.Duration
	code                                                  string
	block                                                 uint64
	allowed, auditFailed                                  bool
}

// A committed order counts as a leak even if the gateway reported a refusal.
func (r *revocationRound) checkResult(task string, access procurement.Execution, resultErr error, orders []procurement.Order, auditErr error) error {
	r.auditFailed = auditErr != nil
	code := protocol.CodeOf(resultErr)
	r.code = access.Decision.Code
	if r.code == "" {
		r.code = code
		if resultErr == nil {
			r.code = protocol.StateUnavailable
		}
	}
	committed := slices.ContainsFunc(orders, func(order procurement.Order) bool { return order.TaskID == task })
	r.allowed = committed || access.Decision.Allow || access.Order != nil || access.Decision.Code == "ALLOW"
	if code != protocol.AncestorInactive || access.Decision.Code != protocol.AncestorInactive || access.Decision.Allow ||
		access.TaskID != task || access.Action != procurement.OrderCreate || access.Order != nil || access.Quote != nil {
		return errors.Join(fmt.Errorf("unexpected post-event result %s (%v)", r.code, resultErr), auditErr)
	}
	if committed {
		return errors.Join(errors.New("order produced after invalidation"), auditErr)
	}
	return auditErr
}

func measureRevocation(requested, confirmed, responded time.Time, event procurement.EventNotice) revocationRound {
	observed := time.Unix(0, event.ObservedUnixNs)
	// Only the client-side timestamps share a monotonic clock.
	return revocationRound{
		confirmation: confirmed.Sub(requested), event: max(0, observed.Sub(requested)),
		eventAfterConfirmation: max(0, observed.Sub(confirmed)), response: responded.Sub(requested),
		block: event.Block,
	}
}

// revocationRows includes every observed round, even when its outcome fails the trial.
func revocationRows(rounds []revocationRound) (details, distributions [][]string) {
	metrics := []struct {
		name     string
		duration func(revocationRound) time.Duration
	}{
		{"request_to_confirmation_ms", func(r revocationRound) time.Duration { return r.confirmation }},
		{"request_to_event_ms", func(r revocationRound) time.Duration { return r.event }},
		{"event_after_confirmation_ms", func(r revocationRound) time.Duration { return r.eventAfterConfirmation }},
		{"request_to_result_ms", func(r revocationRound) time.Duration { return r.response }},
	}
	details = [][]string{{"round"}}
	distributions = [][]string{{"metric", "rounds", "mean_ms", "p50_ms", "p95_ms", "max_ms", "allowed_after_event", "unconfirmed"}}
	var allowed, unconfirmed int
	for i, round := range rounds {
		details = append(details, []string{strconv.Itoa(i + 1)})
		if round.allowed {
			allowed++
		} else if round.auditFailed {
			unconfirmed++
		}
	}
	for _, metric := range metrics {
		details[0] = append(details[0], metric.name)
		if len(rounds) == 0 {
			continue
		}
		values := make([]float64, len(rounds))
		for i, round := range rounds {
			values[i] = float64(metric.duration(round)) / float64(time.Millisecond)
			details[i+1] = append(details[i+1], format(values[i]))
		}
		mean, p50, p95 := stats(values)
		distributions = append(distributions, []string{metric.name, strconv.Itoa(len(rounds)), format(mean),
			format(p50), format(p95), format(slices.Max(values)), strconv.Itoa(allowed), strconv.Itoa(unconfirmed)})
	}
	details[0] = append(details[0], "code", "block", "allowed_after_event", "order_check")
	for i, round := range rounds {
		allowCount, check := "0", "OK"
		if round.auditFailed {
			allowCount, check = "", "ERROR"
		}
		if round.allowed {
			allowCount = "1"
		}
		details[i+1] = append(details[i+1], round.code, strconv.FormatUint(round.block, 10), allowCount, check)
	}
	return details, distributions
}

func waitUntilWithTimeout(ctx context.Context, timeout time.Duration, check func(context.Context) bool) error {
	wait, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return waitUntil(wait, func() bool { return check(wait) })
}

type eventObserver struct {
	log       procurement.EventLog
	lastBlock uint64
}

// waitEvent follows sequential writes, using the last matched block to exclude old transitions.
func (o *eventObserver) waitEvent(ctx context.Context, kind, id, status string) (procurement.EventNotice, error) {
	var found procurement.EventNotice
	var pollErr error
	err := waitUntilWithTimeout(ctx, 12*time.Second, func(wait context.Context) bool {
		var notices []procurement.EventNotice
		notices, pollErr = o.log.Events(wait)
		if pollErr != nil {
			return false
		}
		for _, notice := range notices {
			if notice.Kind == kind && notice.ID == id && notice.Status == status && notice.Block > o.lastBlock && notice.ObservedUnixNs > 0 {
				found = notice
				return true
			}
		}
		return false
	})
	if err != nil {
		if pollErr != nil {
			return found, fmt.Errorf("await %s %s %s event after block %d: %w (last read: %v)", kind, id, status, o.lastBlock, err, pollErr)
		}
		return found, fmt.Errorf("await %s %s %s event after block %d: %w", kind, id, status, o.lastBlock, err)
	}
	o.lastBlock = found.Block
	return found, nil
}
