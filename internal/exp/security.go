package exp

import (
	"context"
	"fmt"
	"time"

	"grad/internal/lifecycle"
	"grad/internal/protocol"
	"grad/internal/service"
)

func security(ctx context.Context, app *lifecycle.App, out string) (suiteReport, error) {
	initialOrders, err := app.Cluster.GatewayStore.Orders(ctx, "")
	if err != nil {
		return suiteReport{}, err
	}
	cluster := *app.Cluster
	gateway := app.Gateway
	gateway.State = uncached{app.Registry}
	cluster.Access = gateway
	testID := "security-" + protocol.GenerateNonce()[:9]
	if _, err := cluster.CreatePath(ctx, testID, protocol.ResourcePreauth, 100000, 3, "B1"); err != nil {
		return suiteReport{}, err
	}
	expiryID := testID + "-expiry"
	if _, err := cluster.CreatePath(ctx, expiryID, protocol.ResourcePreauth, 100000, 3, "B1"); err != nil {
		return suiteReport{}, err
	}
	expiring, err := cluster.Quote(ctx, "B1", expiryID, "P1", 1)
	if err != nil {
		return suiteReport{}, err
	}

	// Seed one authorized order so the conflict case has an existing
	// business key. The zero-side-effect counter starts after that setup.
	orderRequest := protocol.AccessRequest{TaskID: expiryID, Action: protocol.OrderCreate,
		QuoteID: expiring.Quote.ID, IdempotencyKey: "security-idempotency"}
	orderProof, err := cluster.Evidence(ctx, "B1", orderRequest, nil)
	if err != nil {
		return suiteReport{}, err
	}
	seed, err := gateway.Execute(ctx, orderProof)
	if err != nil || seed.Order == nil {
		return suiteReport{}, fmt.Errorf("seed idempotency: %v", err)
	}
	initialOrders, err = cluster.GatewayStore.Orders(ctx, "")
	if err != nil {
		return suiteReport{}, err
	}

	rows := [][]string{{"goal", "case", "expected", "observed", "unexpected_orders"}}
	record := func(goal, label, want string, err error) error {
		got := protocol.CodeOf(err)
		orders, queryErr := cluster.GatewayStore.Orders(ctx, "")
		if queryErr != nil {
			return queryErr
		}
		delta := len(orders) - len(initialOrders)
		rows = append(rows, []string{goal, label, want, got, fmt.Sprint(delta)})
		if got != want || delta != 0 {
			return fmt.Errorf("%s %s expected %s, got %s (%v); unexpected orders=%d", goal, label, want, got, err, delta)
		}
		return nil
	}
	retry, err := cluster.Evidence(ctx, "B1", orderRequest, nil)
	if err != nil {
		return suiteReport{}, err
	}
	repeated, err := gateway.Execute(ctx, retry)
	if err != nil || repeated.Order == nil || repeated.Order.ID != seed.Order.ID {
		return suiteReport{}, fmt.Errorf("order retry did not preserve the original order: %v", err)
	}
	if err := record("SG6", "idempotent-retry", "ALLOW", err); err != nil {
		return suiteReport{}, err
	}
	other, err := cluster.Quote(ctx, "B1", expiryID, "P2", 1)
	if err != nil {
		return suiteReport{}, err
	}
	orderRequest.QuoteID = other.Quote.ID
	conflict, err := cluster.Evidence(ctx, "B1", orderRequest, nil)
	if err != nil {
		return suiteReport{}, err
	}
	_, err = gateway.Execute(ctx, conflict)
	if err := record("SG6", "idempotency-conflict", protocol.IdempotencyConflict, err); err != nil {
		return suiteReport{}, err
	}

	request := protocol.AccessRequest{TaskID: testID, Action: protocol.QuoteRead, Product: "P1", Quantity: 1}
	evidence := func(name string, claims ...string) (protocol.AccessEvidence, error) {
		return cluster.Evidence(ctx, name, request, claims)
	}
	for _, tc := range []struct {
		goal, name, want string
		edit             func(*protocol.AccessEvidence)
	}{
		{"SG1", "issuer-signature", protocol.Unauthorized, func(e *protocol.AccessEvidence) {
			last := len(e.LeafPresentation) / 4
			e.LeafPresentation = e.LeafPresentation[:last] + "?" + e.LeafPresentation[last+1:]
		}},
		{"SG2", "request-binding", protocol.Unauthorized, func(e *protocol.AccessEvidence) { e.Request.Quantity = 2 }},
		{"SG2", "audience-binding", protocol.Unauthorized, func(e *protocol.AccessEvidence) { e.Request.Audience = "other" }},
		{"SG3", "ordered-path", protocol.PathInvalid, func(e *protocol.AccessEvidence) { e.Grants[0], e.Grants[1] = e.Grants[1], e.Grants[0] }},
		{"SG3", "task-binding", protocol.PathInvalid, func(e *protocol.AccessEvidence) { e.Task.Mode = protocol.DomainAuthority }},
	} {
		proof, err := evidence("B1")
		if err != nil {
			return suiteReport{}, err
		}
		tc.edit(&proof)
		_, err = gateway.Execute(ctx, proof)
		if err := record(tc.goal, tc.name, tc.want, err); err != nil {
			return suiteReport{}, err
		}
	}

	if _, err := cluster.Delegate(ctx, "A1", testID, "B2", 100000); err != nil {
		return suiteReport{}, err
	}
	a, err := evidence("B1")
	if err != nil {
		return suiteReport{}, err
	}
	b, err := evidence("B2")
	if err != nil {
		return suiteReport{}, err
	}
	a.LeafPresentation = b.LeafPresentation
	_, err = gateway.Execute(ctx, a)
	if err := record("SG2", "holder-mismatch", protocol.Unauthorized, err); err != nil {
		return suiteReport{}, err
	}
	_, err = cluster.Delegate(ctx, "A1", testID, "B2", 120000)
	if err := record("SG3", "amount-expansion", protocol.DelegationExpansion, err); err != nil {
		return suiteReport{}, err
	}

	now := time.Now()
	window := protocol.Window{NotBefore: now.Unix() - 1, Expires: now.Add(6 * time.Hour).Unix()}
	if err := cluster.Certify(ctx, "B", testID+"-narrow", window, []string{"domain", "role"}); err != nil {
		return suiteReport{}, err
	}
	proof, err := evidence("B1", "domain", "role", "department")
	if err != nil {
		return suiteReport{}, err
	}
	_, err = gateway.Execute(ctx, proof)
	if err := record("SG1", "narrowed-domain-disclosure", protocol.IssuerScopeInvalid, err); err != nil {
		return suiteReport{}, err
	}
	_, err = cluster.Quote(ctx, "B1", testID, "P1", 1)
	if err := record("SG1", "minimal-disclosure", "ALLOW", err); err != nil {
		return suiteReport{}, err
	}
	if err := cluster.SetDomainStatus(ctx, "B", protocol.Suspended); err != nil {
		return suiteReport{}, err
	}
	_, err = cluster.Quote(ctx, "B1", testID, "P1", 1)
	if err := record("SG1", "suspended-domain", protocol.DomainInactive, err); err != nil {
		return suiteReport{}, err
	}
	if err := cluster.SetDomainStatus(ctx, "B", protocol.Active); err != nil {
		return suiteReport{}, err
	}

	proof, err = evidence("B1")
	if err != nil {
		return suiteReport{}, err
	}
	accepted, err := gateway.Execute(ctx, proof)
	if err != nil {
		return suiteReport{}, err
	}
	_, err = gateway.Execute(ctx, proof)
	if err := record("SG2", "challenge-replay", protocol.ChallengeReplay, err); err != nil {
		return suiteReport{}, err
	}

	parent := testID + "-G1"
	if err := cluster.GrantStatus(ctx, parent, protocol.Suspended); err != nil {
		return suiteReport{}, err
	}
	_, err = cluster.Quote(ctx, "B1", testID, "P1", 1)
	if err := record("SG4", "ancestor-suspension", protocol.AncestorInactive, err); err != nil {
		return suiteReport{}, err
	}
	if err := cluster.GrantStatus(ctx, parent, protocol.Active); err != nil {
		return suiteReport{}, err
	}

	_, err = cluster.Order(ctx, "B1", testID, "changed")
	if err := record("SG5", "unknown-quote", protocol.Unauthorized, err); err != nil {
		return suiteReport{}, err
	}
	_, err = cluster.Order(ctx, "B2", testID, accepted.Quote.ID)
	if err := record("SG5", "quote-holder-binding", protocol.Unauthorized, err); err != nil {
		return suiteReport{}, err
	}
	for _, risk := range []string{service.Elevated, service.Blocked} {
		if err := cluster.GatewayStore.SetRisk(ctx, testID, risk); err != nil {
			return suiteReport{}, err
		}
		_, err := cluster.Order(ctx, "B1", testID, accepted.Quote.ID)
		if err := record("SG5", risk+"-order", protocol.PolicyDenied, err); err != nil {
			return suiteReport{}, err
		}
	}
	_, err = cluster.Quote(ctx, "B1", testID, "P1", 1)
	if err := record("SG5", "blocked-quote", protocol.PolicyDenied, err); err != nil {
		return suiteReport{}, err
	}
	if err := cluster.GrantStatus(ctx, parent, protocol.Revoked); err != nil {
		return suiteReport{}, err
	}
	_, err = cluster.Quote(ctx, "B1", testID, "P1", 1)
	if err := record("SG4", "ancestor-revocation", protocol.AncestorInactive, err); err != nil {
		return suiteReport{}, err
	}
	wait := time.Until(time.Unix(expiring.Quote.Expires, 0))
	if wait > 0 {
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return suiteReport{}, ctx.Err()
		}
	}
	_, err = cluster.Order(ctx, "B1", expiryID, expiring.Quote.ID)
	if err := record("SG5", "expired-quote", protocol.QuoteExpired, err); err != nil {
		return suiteReport{}, err
	}
	fresh, err := evidenceFor(ctx, &cluster, expiryID)
	if err != nil {
		return suiteReport{}, err
	}
	if err := cluster.Rotate(ctx, "B1"); err != nil {
		return suiteReport{}, err
	}
	_, err = gateway.Execute(ctx, fresh)
	if err := record("SG4", "rotated-key", protocol.KeyVersionStale, err); err != nil {
		return suiteReport{}, err
	}
	if err := cluster.IssueIdentity(ctx, "B1", window); err != nil {
		return suiteReport{}, err
	}
	audit, err := cluster.GatewayStore.Decisions(ctx, accepted.Decision.Actor)
	if err != nil {
		return suiteReport{}, err
	}
	var audited bool
	for _, row := range audit {
		if row.ID == accepted.Decision.ID {
			audited = row.Allow && row.GrantID == accepted.Decision.GrantID && row.Risk == service.Normal &&
				protocol.ValidDigest(row.RequestHash) && protocol.ValidDigest(row.ChainHash)
		}
	}
	if !audited {
		return suiteReport{}, fmt.Errorf("missing verifiable audit record")
	}
	if err := record("SG6", "decision-audit", "ALLOW", nil); err != nil {
		return suiteReport{}, err
	}

	file := "security.csv"
	return suiteReport{"Exp-2", len(rows) - 1, []string{file}}, saveCSV(out, file, rows)
}

func evidenceFor(ctx context.Context, cluster *service.Cluster, task string) (protocol.AccessEvidence, error) {
	return cluster.Evidence(ctx, "B1", protocol.AccessRequest{TaskID: task, Action: protocol.QuoteRead, Product: "P1", Quantity: 1}, nil)
}
