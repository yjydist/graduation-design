package exp

import (
	"context"
	"errors"
	"fmt"
	"time"

	"grad/internal/procurement"
	"grad/internal/protocol"
)

// Probe a fresh handover outside the revocation measurements. Both accesses
// use a new challenge and identical input under normal risk.
func grantExpiry(ctx context.Context, c *procurement.Client, events *eventObserver, buyer, out string) error {
	task := "expiry-" + protocol.GenerateNonce()[:10]
	if _, err := c.CreatePath(ctx, task, protocol.ResourcePreauth, 100000, 3, "B1"); err != nil {
		return err
	}
	old, err := c.ActiveGrant(ctx, task+"-G1", time.Now().Unix())
	if err != nil {
		return err
	}
	if err := c.SetTaskRisk(ctx, task, procurement.Elevated); err != nil {
		return err
	}
	id, err := c.Replace(ctx, "A1", task, "B1", "B2", 90000, "short")
	if err != nil {
		return err
	}
	if _, err := events.waitEvent(ctx, "grant", id, protocol.Active); err != nil {
		return err
	}
	if err := c.SetTaskRisk(ctx, task, procurement.Normal); err != nil {
		return err
	}
	before, err := c.Quote(ctx, "B2", task, "P1", 1)
	if err := checkFunctionalQuote(buyer, task, "P1", before, err); err != nil {
		return err
	}
	child, err := c.ActiveGrant(ctx, id, before.CreatedAt)
	if err != nil {
		return err
	}
	if before.GrantID != id || before.Risk != procurement.Normal || child.ParentID != old.ParentID ||
		child.Subject != buyer || child.Expires >= old.Expires || !child.Window.Current(before.CreatedAt) ||
		child.Expires-child.NotBefore != int64(procurement.RestrictedGrantLifetime/time.Second) {
		return errors.New("replacement did not acquire the expected shorter window")
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Until(time.Unix(child.Expires, 0))):
	}
	after, refusal := c.Quote(ctx, "B2", task, "P1", 1)
	if !expiredAtGateway(child, after, refusal) {
		return fmt.Errorf("expected C to reject the expired replacement, got %s (%v)", after.Code, refusal)
	}
	parent, err := c.ActiveGrant(ctx, child.ParentID, after.CreatedAt)
	if err != nil {
		return fmt.Errorf("parent no longer valid: %w", err)
	}
	if parent.TaskID != task || !parent.Window.Current(after.CreatedAt) || !child.Window.Within(parent.Window) {
		return errors.New("parent window inconsistent with the probe")
	}
	return saveCSV(out, "expiry.csv", [][]string{
		{"at_issue_risk", "before_risk", "old_exp", "parent_exp", "new_nbf", "new_exp", "before_at", "before_code", "after_at", "after_code", "parent_status"},
		{procurement.Elevated, before.Risk, fmt.Sprint(old.Expires), fmt.Sprint(parent.Expires), fmt.Sprint(child.NotBefore), fmt.Sprint(child.Expires),
			fmt.Sprint(before.CreatedAt), before.Code, fmt.Sprint(after.CreatedAt), after.Code, parent.Status},
	})
}

func expiredAtGateway(grant protocol.Grant, result procurement.Execution, err error) bool {
	return protocol.CodeOf(err) == protocol.GrantExpired && result.Code == protocol.GrantExpired &&
		result.HasDecision() && !result.Allow && result.Order == nil && result.Quote == nil &&
		result.TaskID == grant.TaskID && result.Action == procurement.QuoteRead && result.FailedObject == grant.ID &&
		result.CreatedAt >= grant.Expires && result.StateRead != nil && *result.StateRead
}
