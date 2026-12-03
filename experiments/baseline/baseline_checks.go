package baseline

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"time"

	"grad/experiments/harness"
	"grad/framework/gateway"
	"grad/framework/storage/postgres"
	"grad/procurement/domain"
	appdb "grad/procurement/storage/postgres"
)

func unixTime(seconds int64) nullTime {
	if seconds == 0 {
		return nullTime{}
	}
	return someTime(time.Unix(seconds, 0))
}

// caseObserver exposes decision, challenge, and business-row observations
// through supported project APIs rather than querying the experiment database.
type caseObserver struct {
	gateway *gateway.AuthGateway
	store   *postgres.GatewayStore
	actions actionObservationStore
}

type actionObservationStore interface {
	Quote(context.Context, string) (domain.Quote, error)
	Orders(context.Context, string) ([]appdb.OrderObservation, error)
	SetCatalogPrice(context.Context, string, int64) error
}

func challengeMatches(row *RequestRow, challenge gateway.ChallengeObservation) bool {
	return challenge.ConsumedAt != nil && row.Actor == someString(challenge.Actor) && row.TaskID == someString(challenge.TaskID) &&
		row.DecisionID.Valid && row.DecisionID == harness.FromPointer(challenge.DecisionID) &&
		row.RequestHash.Valid && row.RequestHash.Value == challenge.RequestHash
}

func (r *baselineRun) decision(ctx context.Context, observer caseObserver, row *RequestRow) error {
	if !row.DecisionID.Valid {
		return fmt.Errorf("no decision returned")
	}
	decision, err := observer.gateway.GetDecision(ctx, row.DecisionID.Value, gateway.CallerIdentity{DID: row.Actor.Value})
	if err != nil {
		return err
	}
	row.StateSource = someString(decision.StateSource)
	if checkpoint := decision.Centralized; checkpoint != nil {
		row.Revision, row.StateReadAt = someInt64(checkpoint.Revision), someTime(checkpoint.StateReadAt)
	}
	if checkpoint := decision.Fabric; checkpoint != nil {
		row.BlockNumber, row.BlockHash = someInt64(checkpoint.BlockNumber), someString(checkpoint.BlockHash)
		if probe := checkpoint.Probe; probe != nil {
			row.ProbeTxID, row.ProbeBlock = someString(probe.TxID), someInt64(int64(probe.ProbeBlock))
			row.ProbeSentAt, row.ProbeDeadline = someTime(probe.SentAt), someTime(probe.Deadline)
			row.ProbeSentMonoNs, row.ProbeDeadlineMonoNs = someInt64(probe.SentMonoNs), someInt64(probe.DeadlineMonoNs)
			row.ProbeCheckedMonoNs = someInt64(probe.CheckedMonoNs)
		}
	}
	row.ContextVersion = someInt64(decision.Context.ContextVersion)
	row.ContextObservedAt = unixTime(decision.Context.ObservedAt)
	row.ContextAccessDeadline = unixTime(decision.Context.AccessDeadline)
	row.DecisionAt = someTime(decision.DecisionAt)
	row.EffectiveDeadline = unixTime(decision.EffectiveDeadline)

	if row.RequestID != someString(decision.RequestID) ||
		row.ChallengeID != someString(decision.ChallengeID) ||
		row.TaskID != someString(decision.TaskID) || row.Actor != someString(decision.Actor) ||
		row.IdempotencyKey != someString(decision.IdempotencyKey) || row.Code != someString(decision.Code) ||
		row.Action != decision.Action || row.RequestHash != someString(decision.RequestHash) {
		return fmt.Errorf("HTTP decision association mismatch")
	}
	switch row.Disposition {
	case "allowed":
		resultID := row.QuoteID
		if row.Action == domain.OrderCreate {
			resultID = row.OrderID
		}
		if decision.Outcome != gateway.DecisionAllow || resultID != someString(decision.ResultID) {
			return fmt.Errorf("HTTP allow result differs from stored decision")
		}
	case "denied":
		if decision.Outcome != gateway.DecisionDeny || decision.ResultID != "" {
			return fmt.Errorf("HTTP denial differs from stored decision")
		}
	}
	challenge, err := observer.gateway.ObserveChallenge(ctx, row.ChallengeID.Value)
	if err != nil {
		return err
	}
	if !challengeMatches(row, challenge) {
		return fmt.Errorf("challenge and decision association mismatch")
	}
	return nil
}

func (r *baselineRun) orderCheck(ctx context.Context, observer caseObserver, planned Case, row *RequestRow, check *OrderCheckRow, before int64, quoteID string) error {
	check.QuoteID = someString(quoteID)
	check.ChallengeID, check.DecisionID = row.ChallengeID, row.DecisionID

	rows, err := observer.actions.Orders(ctx, row.TaskID.Value)
	if err != nil {
		return err
	}
	after := int64(len(rows))
	check.OrderRowsAfter = someInt64(after)

	key, err := observer.store.BusinessKey(ctx, gateway.ActionKey{
		Actor: row.Actor.Value, TaskID: row.TaskID.Value, Action: domain.OrderCreate, IdempotencyKey: row.IdempotencyKey.Value,
	})
	if err != nil && !errors.Is(err, gateway.ErrNotFound) {
		return err
	}
	hasKey := err == nil
	check.OrderKeyRows = someInt64(0)
	if hasKey {
		check.OrderKeyRows = someInt64(1)
		if key.Result.ID != "" && key.DecisionID != "" {
			check.OrderKeyStatus = someString("COMPLETED")
		}
	}

	quote, err := observer.actions.Quote(ctx, quoteID)
	if err != nil {
		return err
	}
	check.QuoteAmountMinor = someInt64(quote.TotalAmountMinor)
	challenge, err := observer.gateway.ObserveChallenge(ctx, row.ChallengeID.Value)
	if err != nil {
		return err
	}
	check.ChallengeConsumed = someBool(challenge.ConsumedAt != nil)
	if !row.DecisionID.Valid {
		check.Verdict = "FAIL"
		check.FailureReason = someString("order execution returned no decision")
		return nil
	}
	decision, err := observer.gateway.GetDecision(ctx, row.DecisionID.Value, gateway.CallerIdentity{DID: row.Actor.Value})
	if err != nil {
		return err
	}
	check.DecisionOutcome, check.DecisionCode = someString(decision.Outcome), someString(decision.Code)
	var matching []appdb.OrderObservation
	for _, order := range rows {
		if order.Order.Actor == row.Actor.Value && order.Order.IdempotencyKey == row.IdempotencyKey.Value {
			matching = append(matching, order)
		}
	}
	httpOK := row.HTTPStatus == someInt64(int64(planned.ExpectedStatus)) && row.Code == someString(planned.ExpectedCode) && !row.FailureStage.Valid
	primaryOK := quote.TotalAmountMinor == planned.AmountMinor && row.Actor == someString(quote.Actor) &&
		row.TaskID == someString(quote.TaskID) && challengeMatches(row, challenge) && decision.Code == planned.ExpectedCode
	if planned.ExpectedStatus == http.StatusOK {
		var observed appdb.OrderObservation
		if len(matching) == 1 {
			observed = matching[0]
			check.OrderID, check.OrderStatus = someString(observed.Order.OrderID), someString(observed.Order.Status)
			check.CreationDecisionID = someString(observed.DecisionID)
		}
		order := observed.Order
		httpOK = httpOK && order.OrderID != "" && row.OrderID == someString(order.OrderID) && row.QuoteID == someString(quoteID) &&
			row.httpOrderStatus == someString("CREATED") && row.httpOrderAmountMinor == someInt64(planned.AmountMinor)
		primaryOK = primaryOK && after == before+1 && len(matching) == 1 && hasKey && decision.Outcome == gateway.DecisionAllow &&
			order.Status == "CREATED" && observed.DecisionID == row.DecisionID.Value && order.QuoteID == quoteID &&
			order.TotalAmountMinor == planned.AmountMinor && check.OrderKeyStatus == someString("COMPLETED") &&
			key.Result.ID == order.OrderID && key.DecisionID == observed.DecisionID && key.RequestHash == row.RequestHash.Value
	} else {
		httpOK = httpOK && !row.OrderID.Valid
		primaryOK = primaryOK && after == before && len(matching) == 0 && !hasKey && decision.Outcome == gateway.DecisionDeny
	}
	if httpOK && primaryOK {
		check.Verdict, check.FailureReason = "PASS", nullString{}
	} else {
		check.Verdict = "FAIL"
		check.FailureReason = someString("HTTP and primary database facts did not meet the paired case expectation")
	}
	return nil
}

func (r *baselineRun) compare() bool {
	caseResults := make([]CaseResult, 0, len(r.inputs.Cases))
	pairResults := make([]PairResult, 0, 4)
	by := map[string]GroupSummary{}
	passed := len(r.evidence.Summary.Failures) == 0
	seenChallenges := map[string]bool{}

	for n, c := range r.inputs.Cases {
		q := &r.evidence.Requests[2*n]
		o := &r.evidence.Requests[2*n+1]
		check := &r.evidence.Orders[n]
		profile, _ := BaselineConfiguration(c.Configuration)

		ok := check.Verdict == "PASS" &&
			q.HTTPStatus.Valid && q.HTTPStatus.Value == http.StatusOK &&
			q.Code.Valid && q.Code.Value == gateway.DecisionAllow &&
			!q.FailureStage.Valid

		for _, row := range []*RequestRow{q, o} {
			if !row.ChallengeID.Valid || row.ChallengeID.Value == "" || seenChallenges[row.ChallengeID.Value] {
				ok = false
			}
			if row.ChallengeID.Valid {
				seenChallenges[row.ChallengeID.Value] = true
			}
			if !row.StateSource.Valid || row.StateSource.Value != profile.StateSource {
				ok = false
			}
			if c.Configuration == "C0" {
				if !row.Revision.Valid || !row.StateReadAt.Valid || row.BlockNumber.Valid || row.ProbeTxID.Valid {
					ok = false
				}
			} else {
				if row.Revision.Valid || row.StateReadAt.Valid || !validBaselineFabricEvidence(row) {
					ok = false
				}
			}
			if c.Configuration != "B1" && (!row.SignatureCacheHits.Valid || row.SignatureCacheHits.Value != 0) {
				ok = false
			}
		}

		if !ok {
			passed = false
		}
		key := c.Configuration + "/" + c.Mode
		grp := by[key]
		grp.Cases++
		if ok {
			grp.Passed++
		} else {
			grp.Failed++
		}
		by[key] = grp

		caseResults = append(caseResults, CaseResult{
			Configuration:  c.Configuration,
			CaseID:         c.CaseID,
			Mode:           c.Mode,
			AmountMinor:    c.AmountMinor,
			ExpectedStatus: c.ExpectedStatus,
			ExpectedCode:   c.ExpectedCode,
			ActualStatus:   intPointer(o.HTTPStatus),
			ActualCode:     o.Code.Pointer(),
			OrderDelta:     orderDelta(check),
			OrderKeyRows:   check.OrderKeyRows.Pointer(),
			Passed:         ok,
		})
	}

	for n := 0; n < 4; n++ {
		ok := true
		for _, offset := range []int{4, 8} {
			a := &r.evidence.Requests[2*n+1]
			b := &r.evidence.Requests[2*(n+offset)+1]
			x := &r.evidence.Orders[n]
			y := &r.evidence.Orders[n+offset]
			if a.HTTPStatus != b.HTTPStatus || a.Code != b.Code ||
				x.Verdict != "PASS" || y.Verdict != "PASS" ||
				!equalInt64Ptr(orderDelta(x), orderDelta(y)) ||
				x.OrderKeyRows != y.OrderKeyRows {
				ok = false
			}
		}
		if !ok {
			passed = false
		}
		pairResults = append(pairResults, PairResult{
			Seed:        r.inputs.Seed,
			CaseID:      r.inputs.Cases[n].CaseID,
			Mode:        r.inputs.Cases[n].Mode,
			AmountMinor: r.inputs.Cases[n].AmountMinor,
			Passed:      ok,
		})
	}

	var hits int64
	for i := range r.evidence.Requests {
		row := &r.evidence.Requests[i]
		if row.Configuration == "B1" && row.SignatureCacheHits.Valid {
			hits += row.SignatureCacheHits.Value
		}
	}
	if hits == 0 {
		passed = false
	}

	r.evidence.Summary.B1SignatureCacheHits = hits
	r.evidence.Summary.ByConfigurationAndMode = by
	r.evidence.Summary.CaseResults = caseResults
	r.evidence.Summary.PairResults = pairResults
	return passed
}

func validBaselineFabricEvidence(row *RequestRow) bool {
	if !row.BlockHash.Valid || !row.ProbeTxID.Valid || row.ProbeTxID.Value == "" {
		return false
	}
	hash, err := hex.DecodeString(row.BlockHash.Value)
	if err != nil || len(hash) != sha256.Size {
		return false
	}
	if !row.ProbeSentAt.Valid || !row.ProbeDeadline.Valid || !row.ProbeSentAt.Value.Before(row.ProbeDeadline.Value) {
		return false
	}
	if !row.BlockNumber.Valid || !row.ProbeBlock.Valid ||
		!row.ProbeSentMonoNs.Valid || !row.ProbeDeadlineMonoNs.Valid || !row.ProbeCheckedMonoNs.Valid {
		return false
	}
	return row.ProbeBlock.Value >= 0 &&
		row.ProbeBlock.Value <= row.BlockNumber.Value &&
		row.ProbeSentMonoNs.Value >= 0 &&
		row.ProbeSentMonoNs.Value <= row.ProbeCheckedMonoNs.Value &&
		row.ProbeCheckedMonoNs.Value < row.ProbeDeadlineMonoNs.Value
}

func orderDelta(check *OrderCheckRow) *int64 {
	if !check.OrderRowsAfter.Valid || !check.OrderRowsBefore.Valid {
		return nil
	}
	v := check.OrderRowsAfter.Value - check.OrderRowsBefore.Value
	return &v
}

func equalInt64Ptr(a, b *int64) bool {
	if a == nil && b == nil {
		return true
	}
	if a != nil && b != nil {
		return *a == *b
	}
	return false
}
