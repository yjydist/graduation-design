package exp

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"grad/internal/lifecycle"
	"grad/internal/protocol"
	"grad/internal/service"
)

func dynamic(ctx context.Context, app *lifecycle.App, out string) (suiteReport, error) {
	token, err := app.Token("ADMIN")
	if err != nil {
		return suiteReport{}, err
	}
	events := eventObserver{url: app.URL("C") + "/events", token: token, client: service.LocalHTTPClient()}
	defer events.client.CloseIdleConnections()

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
		if _, err := events.waitEvent(ctx, parent, action.state, submitted); err != nil {
			return suiteReport{}, err
		}
		_, err := app.Cluster.Quote(ctx, "B1", task, "P1", 1)
		if err := record(action.state, "B1", action.want, err); err != nil {
			return suiteReport{}, err
		}
	}
	submitted := time.Now()
	reassigned, err := app.Cluster.Replace(ctx, "A1", task, "B1", "B2", 100000)
	if err != nil {
		return suiteReport{}, err
	}
	if _, err := events.waitEvent(ctx, reassigned, protocol.Active, submitted); err != nil {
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
		if err := app.Cluster.GatewayStore.SetRisk(ctx, task, risk.level); err != nil {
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
		event, err := events.waitEvent(ctx, id+"-G1", protocol.Revoked, start)
		if err != nil {
			return suiteReport{}, err
		}
		access, err := app.Cluster.Access.Execute(ctx, evidence)
		denied := time.Now()
		if protocol.CodeOf(err) != protocol.AncestorInactive || access.Order != nil {
			return suiteReport{}, fmt.Errorf("unexpected post-event result %s: %w", access.Decision.Code, err)
		}
		observed := time.Unix(0, event.ObservedUnixNs)
		latencies = append(latencies, []string{strconv.Itoa(round), millis(committed.Sub(start)), millis(observed.Sub(start)),
			millis(observed.Sub(committed)), millis(denied.Sub(start)), access.Decision.Code, strconv.FormatUint(event.Block, 10), "0"})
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

type eventObserver struct {
	url    string
	token  string
	client *http.Client
}

// waitEvent returns C's observation of a change after submission began.
func (o eventObserver) waitEvent(ctx context.Context, id, status string, since time.Time) (service.EventNotice, error) {
	var found service.EventNotice
	var pollErr error
	err := waitUntilWithTimeout(ctx, 12*time.Second, func(wait context.Context) bool {
		var notices []service.EventNotice
		notices, pollErr = o.fetch(wait)
		if pollErr != nil {
			return false
		}
		for _, notice := range notices {
			if notice.Kind == "grant" && notice.ID == id && notice.Status == status && notice.ObservedUnixNs > since.UnixNano() {
				found = notice
				return true
			}
		}
		return false
	})
	if err != nil {
		if pollErr != nil {
			return found, fmt.Errorf("await %s %s event: %w (last GET /events: %v)", id, status, err, pollErr)
		}
		return found, fmt.Errorf("await %s %s event: %w", id, status, err)
	}
	return found, nil
}

func (o eventObserver) fetch(ctx context.Context) ([]service.EventNotice, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, o.url, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+o.token)
	response, err := o.client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET /events returned HTTP %d", response.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, protocol.MaxJSONBytes+1))
	if err != nil {
		return nil, err
	}
	var notices []service.EventNotice
	err = protocol.Decode(raw, &notices)
	return notices, err
}
