package exp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"grad/internal/framework"
	"grad/internal/lifecycle"
	"grad/internal/procurement"
	"grad/internal/protocol"
)

// A refusal counts only when the intended risk rule produced it. Expiry uses the same code.
func checkRiskDenial(risk string, execution procurement.Execution, err error) error {
	want := "TASK_RISK_" + risk
	var refusal *protocol.Error
	if !errors.As(err, &refusal) || refusal.Code != protocol.PolicyDenied || refusal.Reason != want ||
		execution.Risk != risk || execution.Allow || execution.Code != protocol.PolicyDenied || execution.Reason != want || execution.Order != nil || execution.Quote != nil {
		return fmt.Errorf("expected %s without receipt, got %s/%s at risk %s (%v)", want, execution.Code, execution.Reason, execution.Risk, err)
	}
	return nil
}

func security(ctx context.Context, app *lifecycle.App, out string) (suiteReport, error) {
	events := &eventObserver{log: app.Gateway.EventLog}

	cluster := app.Client
	buyer, err := cluster.WalletView(ctx, "B1")
	if err != nil {
		return suiteReport{}, err
	}
	gateway := cluster.Access
	testID := "security-" + protocol.GenerateNonce()[:9]
	if _, err := cluster.CreatePath(ctx, testID, protocol.ResourcePreauth, 100000, 3, "B1"); err != nil {
		return suiteReport{}, err
	}
	expiryID := testID + "-expiry"
	if _, err := cluster.CreatePath(ctx, expiryID, protocol.ResourcePreauth, 100000, 3, "B1"); err != nil {
		return suiteReport{}, err
	}
	expiring, err := cluster.Quote(ctx, "B1", expiryID, "P1", 1)
	if err := checkFunctionalQuote(buyer.DID, expiryID, "P1", expiring, err); err != nil {
		return suiteReport{}, err
	}

	// Keep the expiry probe independent of whether a quote has already been consumed.
	seedQuote, err := cluster.Quote(ctx, "B1", expiryID, "P1", 1)
	if err := checkFunctionalQuote(buyer.DID, expiryID, "P1", seedQuote, err); err != nil {
		return suiteReport{}, err
	}
	// Seed one authorized order so the conflict case has an existing
	// business key. The zero-side-effect counter starts after that setup.
	orderRequest := protocol.AccessRequest{TaskID: expiryID, Action: procurement.OrderCreate,
		Attributes: map[string]any{"quoteId": seedQuote.Quote.ID}, IdempotencyKey: "security-idempotency"}
	orderProof, err := cluster.Evidence(ctx, "B1", orderRequest, nil)
	if err != nil {
		return suiteReport{}, err
	}
	seed, err := gateway.Execute(ctx, orderProof)
	if err := checkFunctionalOrder("P1", seedQuote.Quote, seed, err); err != nil {
		return suiteReport{}, fmt.Errorf("seed idempotency: %w", err)
	}
	initial, err := cluster.OrderCount(ctx)
	if err != nil {
		return suiteReport{}, err
	}
	if initial < 1 {
		return suiteReport{}, errors.New("order audit missed the committed seed order")
	}

	rows := [][]string{{"goal", "case", "expected", "observed", "unexpected_orders"}}
	record := func(goal, label, want string, err error) error {
		got := protocol.CodeOf(err)
		current, queryErr := cluster.OrderCount(ctx)
		if queryErr != nil {
			return queryErr
		}
		delta := current - initial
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
	if err := checkFunctionalOrder("P1", seedQuote.Quote, repeated, err); err != nil {
		return suiteReport{}, fmt.Errorf("order retry: %w", err)
	}
	if repeated.Order.ID != seed.Order.ID {
		return suiteReport{}, fmt.Errorf("order retry did not preserve the original order")
	}
	if err := record("SG6", "idempotent-retry", "ALLOW", err); err != nil {
		return suiteReport{}, err
	}
	secondKey := orderRequest
	secondKey.IdempotencyKey = "second-key"
	duplicate, err := cluster.Evidence(ctx, "B1", secondKey, nil)
	if err != nil {
		return suiteReport{}, err
	}
	_, err = gateway.Execute(ctx, duplicate)
	if err := record("SG6", "quote-consumed", protocol.StateConflict, err); err != nil {
		return suiteReport{}, err
	}
	other, err := cluster.Quote(ctx, "B1", expiryID, "P2", 1)
	if err := checkFunctionalQuote(buyer.DID, expiryID, "P2", other, err); err != nil {
		return suiteReport{}, err
	}
	overLimit, err := cluster.Order(ctx, "B1", expiryID, other.Quote.ID)
	if err := record("SG5", "amount-limit-order", protocol.PolicyDenied, err); err != nil {
		return suiteReport{}, err
	}
	if overLimit.Decision.Reason != procurement.AmountLimitExceeded {
		return suiteReport{}, fmt.Errorf("amount-limit-order expected reason %s, got %q", procurement.AmountLimitExceeded, overLimit.Decision.Reason)
	}
	orderRequest.Attributes["quoteId"] = other.Quote.ID
	conflict, err := cluster.Evidence(ctx, "B1", orderRequest, nil)
	if err != nil {
		return suiteReport{}, err
	}
	_, err = gateway.Execute(ctx, conflict)
	if err := record("SG6", "idempotency-conflict", protocol.IdempotencyConflict, err); err != nil {
		return suiteReport{}, err
	}
	if err := securityAuthority(ctx, cluster, events, testID+"-authority", buyer.DID, record); err != nil {
		return suiteReport{}, err
	}
	if err := securityResourceAuthority(ctx, cluster, events, testID+"-resource", buyer.DID, record); err != nil {
		return suiteReport{}, err
	}
	if err := securityDisclosures(ctx, cluster, testID+"-disclosure", buyer.DID, record); err != nil {
		return suiteReport{}, err
	}
	if err := checkDelegateRoles(ctx, cluster, testID, record); err != nil {
		return suiteReport{}, err
	}

	request := protocol.AccessRequest{TaskID: testID, Action: procurement.QuoteRead, Attributes: map[string]any{"productId": "P1", "quantity": 1}}
	evidence := func(name string, claims ...string) (protocol.AccessEvidence, error) {
		return cluster.Evidence(ctx, name, request, claims)
	}
	for _, tc := range []struct {
		goal, name, want string
		edit             func(*protocol.AccessEvidence)
	}{
		{"SG1", "credential-digest-mismatch", protocol.Unauthorized, func(e *protocol.AccessEvidence) {
			e.LeafPresentation = "changed-" + e.LeafPresentation
		}},
		{"SG2", "request-binding", protocol.Unauthorized, func(e *protocol.AccessEvidence) { e.Request.Attributes["quantity"] = 2 }},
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
	_, err = cluster.Delegate(ctx, "A1", testID, "B2", 120000, "over-limit")
	if err := record("SG3", "amount-expansion", protocol.DelegationExpansion, err); err != nil {
		return suiteReport{}, err
	}

	now := time.Now()
	window := protocol.Window{NotBefore: now.Unix() - 1, Expires: now.Add(6 * time.Hour).Unix()}
	certification := testID + "-narrow"
	if err := cluster.Certify(ctx, "B", certification, window, []string{"domain", "role"}); err != nil {
		return suiteReport{}, err
	}
	if _, err := events.waitEvent(ctx, "certification", certification, protocol.Active); err != nil {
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
	minimal, err := cluster.Quote(ctx, "B1", testID, "P1", 1)
	if err := record("SG1", "minimal-disclosure", "ALLOW", checkFunctionalQuote(buyer.DID, testID, "P1", minimal, err)); err != nil {
		return suiteReport{}, err
	}
	if err := cluster.SetDomainStatus(ctx, "B", protocol.Suspended); err != nil {
		return suiteReport{}, err
	}
	if _, err := events.waitEvent(ctx, "domain", "B", protocol.Suspended); err != nil {
		return suiteReport{}, err
	}
	_, err = cluster.Quote(ctx, "B1", testID, "P1", 1)
	if err := record("SG1", "suspended-domain", protocol.DomainInactive, err); err != nil {
		return suiteReport{}, err
	}
	if err := cluster.SetDomainStatus(ctx, "B", protocol.Active); err != nil {
		return suiteReport{}, err
	}
	if _, err := events.waitEvent(ctx, "domain", "B", protocol.Active); err != nil {
		return suiteReport{}, err
	}

	proof, err = evidence("B1")
	if err != nil {
		return suiteReport{}, err
	}
	accepted, err := gateway.Execute(ctx, proof)
	if err := checkFunctionalQuote(buyer.DID, testID, "P1", accepted, err); err != nil {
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
	if _, err := events.waitEvent(ctx, "grant", parent, protocol.Suspended); err != nil {
		return suiteReport{}, err
	}
	_, err = cluster.Quote(ctx, "B1", testID, "P1", 1)
	if err := record("SG4", "ancestor-suspension", protocol.AncestorInactive, err); err != nil {
		return suiteReport{}, err
	}
	if err := cluster.GrantStatus(ctx, parent, protocol.Active); err != nil {
		return suiteReport{}, err
	}
	if _, err := events.waitEvent(ctx, "grant", parent, protocol.Active); err != nil {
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
	riskQuote, err := cluster.Quote(ctx, "B1", testID, "P1", 1)
	if err := checkFunctionalQuote(buyer.DID, testID, "P1", riskQuote, err); err != nil {
		return suiteReport{}, err
	}
	for _, risk := range []string{procurement.Elevated, procurement.Blocked} {
		if err := cluster.SetTaskRisk(ctx, testID, risk); err != nil {
			return suiteReport{}, err
		}
		denied, err := cluster.Order(ctx, "B1", testID, riskQuote.Quote.ID)
		if failure := checkRiskDenial(risk, denied, err); failure != nil {
			return suiteReport{}, failure
		}
		if err := record("SG5", risk+"-order", protocol.PolicyDenied, err); err != nil {
			return suiteReport{}, err
		}
	}
	blocked, err := cluster.Quote(ctx, "B1", testID, "P1", 1)
	if failure := checkRiskDenial(procurement.Blocked, blocked, err); failure != nil {
		return suiteReport{}, failure
	}
	if err := record("SG5", "blocked-quote", protocol.PolicyDenied, err); err != nil {
		return suiteReport{}, err
	}
	if err := cluster.GrantStatus(ctx, parent, protocol.Revoked); err != nil {
		return suiteReport{}, err
	}
	if _, err := events.waitEvent(ctx, "grant", parent, protocol.Revoked); err != nil {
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
	expired, err := cluster.Order(ctx, "B1", expiryID, expiring.Quote.ID)
	if err := record("SG5", "expired-quote", protocol.PolicyDenied, err); err != nil {
		return suiteReport{}, err
	}
	if expired.Decision.Reason != procurement.QuoteExpired {
		return suiteReport{}, fmt.Errorf("expired-quote expected reason %s, got %q", procurement.QuoteExpired, expired.Decision.Reason)
	}
	fresh, err := evidenceFor(ctx, cluster, expiryID)
	if err != nil {
		return suiteReport{}, err
	}
	if err := cluster.Rotate(ctx, "B1"); err != nil {
		return suiteReport{}, err
	}
	if _, err := events.waitEvent(ctx, "identity", buyer.DID, protocol.Active); err != nil {
		return suiteReport{}, err
	}
	_, err = gateway.Execute(ctx, fresh)
	if err := record("SG4", "rotated-key", protocol.KeyVersionStale, err); err != nil {
		return suiteReport{}, err
	}
	if err := cluster.IssueIdentity(ctx, "B1", window); err != nil {
		return suiteReport{}, err
	}
	auditErr := checkSecurityAudit(ctx, cluster.DecisionByID, accepted.Decision, expired.Decision, overLimit.Decision)
	if err := record("SG6", "decision-audit", "ALLOW", auditErr); err != nil {
		return suiteReport{}, errors.Join(err, auditErr)
	}

	file := "security.csv"
	return suiteReport{Name: "Exp-2", Rows: len(rows) - 1, Files: []string{file}}, saveCSV(out, file, rows)
}

type securityRecorder func(goal, label, code string, err error) error

func securityAuthority(ctx context.Context, scene *procurement.Client, events *eventObserver, task, did string, record securityRecorder) (runErr error) {
	leaf, err := scene.CreatePath(ctx, task, protocol.DomainAuthority, 100000, 3, "B1")
	if err != nil {
		return err
	}
	quote, err := scene.Quote(ctx, "B1", task, "P1", 1)
	if err := record("SG1", "authority-root-allow", "ALLOW", checkFunctionalQuote(did, task, "P1", quote, err)); err != nil {
		return err
	}
	// Authority updates keep the domain ACTIVE, so anchor the wait to this fixture's grant.
	if _, err := events.waitEvent(ctx, "grant", leaf, protocol.Active); err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		runErr = errors.Join(runErr, scene.SetDomainAuthority(cleanup, "A", "A0"))
	}()
	if err := scene.SetDomainAuthority(ctx, "A", "A1"); err != nil {
		return err
	}
	if _, err := events.waitEvent(ctx, "domain", "A", protocol.Active); err != nil {
		return err
	}
	_, err = scene.Quote(ctx, "B1", task, "P1", 1)
	if err := record("SG4", "authority-replaced-path", protocol.PathInvalid, err); err != nil {
		return err
	}
	// The fixture's original signer A0 can no longer anchor a new root grant.
	err = scene.IssueRootGrant(ctx, task, task+"-untrusted", "A0", "A1", 2)
	return record("SG1", "authority-root-issuance-denied", protocol.PathInvalid, err)
}

// securityResourceAuthority isolates a resource authority change from the buyer's grant and identity state.
func securityResourceAuthority(ctx context.Context, scene *procurement.Client, events *eventObserver, task, did string, record securityRecorder) (runErr error) {
	leaf, err := scene.CreatePath(ctx, task, protocol.ResourcePreauth, 100000, 3, "B1")
	if err != nil {
		return err
	}
	quote, err := scene.Quote(ctx, "B1", task, "P1", 1)
	if err := record("SG1", "resource-root-allow", "ALLOW", checkFunctionalQuote(did, task, "P1", quote, err)); err != nil {
		return err
	}
	// Both authority changes emit ACTIVE events. Anchor the first wait to the new grant.
	if _, err := events.waitEvent(ctx, "grant", leaf, protocol.Active); err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		err := scene.SetDomainAuthority(cleanup, "C", "C0")
		if err == nil {
			_, err = events.waitEvent(cleanup, "domain", "C", protocol.Active)
		}
		runErr = errors.Join(runErr, err)
		if runErr == nil {
			restored, err := scene.Quote(cleanup, "B1", task, "P1", 1)
			runErr = record("SG4", "resource-authority-restored", "ALLOW", checkFunctionalQuote(did, task, "P1", restored, err))
		}
	}()
	if err := scene.SetDomainAuthority(ctx, "C", ""); err != nil {
		return err
	}
	if _, err := events.waitEvent(ctx, "domain", "C", protocol.Active); err != nil {
		return err
	}
	_, err = scene.Quote(ctx, "B1", task, "P1", 1)
	if err := record("SG4", "resource-authority-withdrawn-path", protocol.PathInvalid, err); err != nil {
		return err
	}
	// Submit against an existing task so task registration cannot mask a root grant rejection.
	err = scene.IssueRootGrant(ctx, task, task+"-withdrawn-root", "C0", "A1", 2)
	return record("SG1", "resource-root-issuance-denied", protocol.PathInvalid, err)
}

func securityDisclosures(ctx context.Context, scene *procurement.Client, prefix, did string, record securityRecorder) error {
	for _, required := range []string{"procurement", "research"} {
		constraints := map[string]protocol.Constraint{"disclosed.department": {Equal: &required}}
		if _, err := scene.CreateConstrainedPath(ctx, prefix+"-"+required, protocol.ResourcePreauth, 100000, 3, "B1", constraints); err != nil {
			return err
		}
	}
	for _, tc := range []struct {
		department, label, code string
		fields                  []string
	}{
		{"procurement", "department-match", "ALLOW", []string{"department", "domain", "role"}},
		{"procurement", "department-hidden", protocol.PolicyDenied, []string{"domain", "role"}},
		{"research", "department-mismatch", protocol.PolicyDenied, []string{"department", "domain", "role"}},
	} {
		request := protocol.AccessRequest{TaskID: prefix + "-" + tc.department, Action: procurement.QuoteRead, Attributes: map[string]any{"productId": "P1", "quantity": 1}}
		proof, err := scene.Evidence(ctx, "B1", request, tc.fields)
		if err != nil {
			return err
		}
		access, err := scene.Access.Execute(ctx, proof)
		if tc.code == "ALLOW" {
			err = checkFunctionalQuote(did, request.TaskID, "P1", access, err)
		}
		if err := record("SG3", tc.label, tc.code, err); err != nil {
			return err
		}
		if (access.Quote != nil) != (tc.code == "ALLOW") || !slices.Equal(access.Decision.VerifiedDisclosures, tc.fields) {
			return fmt.Errorf("%s: unexpected quote or verified disclosure fields", tc.label)
		}
	}
	return nil
}

type delegationScene interface {
	GrantTree(context.Context, string) ([]protocol.Grant, error)
	Delegate(context.Context, string, string, string, int64, string) (string, error)
	WalletView(context.Context, string) (procurement.WalletView, error)
}

// A generic failure is not proof that A refused B1 as a signer.
func checkDelegateRoles(ctx context.Context, scene delegationScene, task string, record securityRecorder) error {
	before, err := scene.GrantTree(ctx, task)
	if err != nil {
		return err
	}
	id, rejected := scene.Delegate(ctx, "B1", task, "B2", 100000, "wrong-role")
	var failure *protocol.Error
	if id != "" || !errors.As(rejected, &failure) || failure.Code != protocol.Unauthorized || failure.Object != "B1" {
		return fmt.Errorf("expected A to refuse B1 as issuer, got %v", rejected)
	}
	after, err := scene.GrantTree(ctx, task)
	if err != nil {
		return err
	}
	if len(before) == 0 || !slices.EqualFunc(before, after, func(a, b protocol.Grant) bool {
		return a.ID == b.ID && a.Digest == b.Digest && a.State == b.State
	}) {
		return errors.New("missing or changed grant tree after refused delegation")
	}
	if err := record("SG2", "delegate-cross-role", protocol.Unauthorized, rejected); err != nil {
		return err
	}
	issuer, err := scene.WalletView(ctx, "A1")
	if err != nil {
		return err
	}
	buyer, err := scene.WalletView(ctx, "B2")
	if err != nil {
		return err
	}
	id, err = scene.Delegate(ctx, "A1", task, "B2", 100000, "within-limit")
	if err != nil {
		return err
	}
	grants, err := scene.GrantTree(ctx, task)
	if err != nil {
		return err
	}
	if !protocol.ValidRecordID(id) || len(grants) != len(before)+1 || !slices.ContainsFunc(grants, func(g protocol.Grant) bool {
		max := g.Rights.Constraints["business.amount"].Max
		return g.ID == id && g.TaskID == task && g.Issuer == issuer.DID && g.Subject == buyer.DID &&
			g.Status == protocol.Active && max != nil && *max == 100000
	}) {
		return errors.New("expected a new active grant from A1 to B2")
	}
	return nil
}

func checkSecurityAudit(ctx context.Context, read func(context.Context, string) (framework.Decision, error), receipts ...framework.Decision) error {
	for _, receipt := range receipts {
		if !protocol.ValidRecordID(receipt.ID) || !protocol.ValidDigest(receipt.RequestHash) || !protocol.ValidDigest(receipt.ChainHash) {
			return errors.New("invalid decision identifier or digest")
		}
		row, err := read(ctx, receipt.ID)
		if err != nil {
			return fmt.Errorf("read decision %s: %w", receipt.ID, err)
		}
		if row.ID != receipt.ID || row.Allow != receipt.Allow || row.Allow != (receipt.Code == "ALLOW") || row.Code != receipt.Code ||
			row.TaskID != receipt.TaskID || row.Actor != receipt.Actor || row.Action != receipt.Action ||
			row.Risk != procurement.Normal || row.GrantID != receipt.GrantID || row.Reason != receipt.Reason ||
			row.RequestHash != receipt.RequestHash || row.ChainHash != receipt.ChainHash {
			return fmt.Errorf("missing verifiable %s audit record for decision %s", receipt.Code, receipt.ID)
		}
	}
	return nil
}

func evidenceFor(ctx context.Context, cluster *procurement.Client, task string) (protocol.AccessEvidence, error) {
	return cluster.Evidence(ctx, "B1", protocol.AccessRequest{TaskID: task, Action: procurement.QuoteRead, Attributes: map[string]any{"productId": "P1", "quantity": 1}}, nil)
}
