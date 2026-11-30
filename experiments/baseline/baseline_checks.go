package baseline

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"slices"
	"time"

	"grad/experiments/harness"
	domgw "grad/platform/core/domain/gateway"
	"grad/protocol"
)

func unixTime(seconds int64) nullTime {
	if seconds == 0 {
		return nullTime{}
	}
	return someTime(time.Unix(seconds, 0))
}

func challengeMatches(row *RequestRow, challenge domgw.ChallengeObservation) bool {
	return challenge.ConsumedAt != nil &&
		row.DecisionID.Valid && row.DecisionID == harness.FromPointer(challenge.DecisionID) &&
		row.RequestHash.Valid && row.RequestHash.Value == challenge.RequestHash
}

func (r *baselineRun) decision(ctx context.Context, observer domgw.Observer, row *RequestRow) error {
	if !row.DecisionID.Valid {
		return fmt.Errorf("no decision returned")
	}
	decisions, err := observer.ListDecisions(ctx, row.TaskID.Value)
	if err != nil {
		return err
	}
	index := slices.IndexFunc(decisions, func(decision domgw.DecisionRecord) bool {
		return decision.DecisionID == row.DecisionID.Value
	})
	if index < 0 {
		return fmt.Errorf("decision %s missing from task observation", row.DecisionID.Value)
	}
	decision := decisions[index]
	row.StateSource = someString(decision.StateSource)
	if checkpoint := decision.CentralCheckpoint; checkpoint != nil {
		row.Revision = harness.FromPointer(checkpoint.Revision)
		row.StateReadAt = harness.FromPointer(checkpoint.StateReadAt)
	}
	if checkpoint := decision.FabricCheckpoint; checkpoint != nil {
		row.BlockNumber = someInt64(checkpoint.BlockNumber)
		row.BlockHash = someString(checkpoint.BlockHash)
		row.ProbeTxID = someString(checkpoint.ProbeTxID)
		row.ProbeBlock = someInt64(checkpoint.ProbeBlock)
		row.ProbeSentAt = unixTime(checkpoint.ProbeSentAt)
		row.ProbeDeadline = unixTime(checkpoint.ProbeDeadline)
		row.ProbeSentMonoNs = someInt64(checkpoint.ProbeSentMonoNs)
		row.ProbeDeadlineMonoNs = someInt64(checkpoint.ProbeDeadlineMonoNs)
	}
	row.ProbeCheckedMonoNs = harness.FromPointer(decision.ProbeCheckedMonoNs)
	row.ContextVersion = someInt64(decision.ContextVersion)
	row.ContextObservedAt = unixTime(decision.ContextObservedAt)
	row.ContextAccessDeadline = unixTime(decision.ContextAccessDeadline)
	row.DecisionAt = unixTime(decision.DecisionAt)
	row.EffectiveDeadline = unixTime(decision.EffectiveDeadline)
	row.StateRechecks = someInt64(int64(decision.StateRechecks))

	if row.RequestID != someString(decision.RequestID) ||
		row.ChallengeID != someString(decision.ChallengeID) ||
		row.TaskID != someString(decision.TaskID) ||
		row.Actor != someString(decision.Actor) ||
		row.IdempotencyKey != someString(decision.IdempotencyKey) ||
		row.Code != someString(decision.Code) {
		return fmt.Errorf("HTTP decision association mismatch")
	}
	if row.Disposition == "allowed" && decision.Outcome != domgw.DecisionAllow ||
		row.Disposition == "denied" && decision.Outcome != domgw.DecisionDeny {
		return fmt.Errorf("HTTP disposition differs from stored decision")
	}
	if row.Disposition == "allowed" &&
		(row.QuoteID != harness.FromPointer(decision.QuoteID) || row.OrderID != harness.FromPointer(decision.OrderID)) {
		return fmt.Errorf("HTTP resource IDs differ from stored decision")
	}

	challenges, err := observer.ListChallenges(ctx, row.TaskID.Value)
	if err != nil {
		return err
	}
	index = slices.IndexFunc(challenges, func(challenge domgw.ChallengeObservation) bool {
		return challenge.ChallengeID == row.ChallengeID.Value
	})
	if index < 0 || !challengeMatches(row, challenges[index]) {
		return fmt.Errorf("challenge and decision association mismatch")
	}
	return nil
}

func (r *baselineRun) orderCheck(ctx context.Context, observer domgw.Observer, planned Case, row *RequestRow, check *OrderCheckRow, before int64, quoteID string) error {
	check.QuoteID = someString(quoteID)
	check.ChallengeID = row.ChallengeID
	check.DecisionID = row.DecisionID

	facts, err := observer.ReadTask(ctx, row.TaskID.Value)
	if err != nil {
		return err
	}
	after := int64(len(facts.Orders))
	check.OrderRowsAfter = someInt64(after)

	var matchingKeys []domgw.BusinessKeyObservation
	for _, key := range facts.BusinessKeys {
		if key.Actor == row.Actor.Value && key.Action == protocol.ActionOrderCreate && key.IdempotencyKey == row.IdempotencyKey.Value {
			matchingKeys = append(matchingKeys, key)
		}
	}
	check.OrderKeyRows = someInt64(int64(len(matchingKeys)))

	quoteIndex := slices.IndexFunc(facts.Quotes, func(quote protocol.QuotePayload) bool {
		return quote.QuoteID == quoteID
	})
	if quoteIndex < 0 {
		return fmt.Errorf("quote %s missing from task observation", quoteID)
	}
	quote := facts.Quotes[quoteIndex]
	check.QuoteAmountMinor = someInt64(quote.TotalAmountMinor)

	challengeIndex := slices.IndexFunc(facts.Challenges, func(challenge domgw.ChallengeObservation) bool {
		return challenge.ChallengeID == row.ChallengeID.Value
	})
	if challengeIndex < 0 {
		return fmt.Errorf("challenge %s missing from task observation", row.ChallengeID.Value)
	}
	challenge := facts.Challenges[challengeIndex]
	check.ChallengeConsumed = someBool(challenge.ConsumedAt != nil)

	if !row.DecisionID.Valid && row.FailureStage == someString("execute") {
		check.Verdict = "FAIL"
		check.FailureReason = someString("order execution returned no decision")
		return nil
	}

	decisionIndex := slices.IndexFunc(facts.Decisions, func(decision domgw.DecisionRecord) bool {
		return decision.DecisionID == row.DecisionID.Value
	})
	if decisionIndex < 0 {
		return fmt.Errorf("decision %s missing from task observation", row.DecisionID.Value)
	}
	decision := facts.Decisions[decisionIndex]
	check.DecisionOutcome = someString(decision.Outcome)
	check.DecisionCode = someString(decision.Code)

	var matchingOrders []domgw.CommittedOrder
	for _, order := range facts.Orders {
		if order.Actor == row.Actor.Value && order.IdempotencyKey == row.IdempotencyKey.Value {
			matchingOrders = append(matchingOrders, order)
		}
	}

	httpOK := row.HTTPStatus == someInt64(int64(planned.ExpectedStatus)) &&
		row.Code == someString(planned.ExpectedCode) && !row.FailureStage.Valid
	primaryOK := quote.TotalAmountMinor == planned.AmountMinor &&
		row.Actor == someString(quote.Actor) && row.TaskID == someString(quote.TaskID) &&
		challengeMatches(row, challenge) && decision.Code == planned.ExpectedCode

	if planned.ExpectedStatus == http.StatusOK {
		var order domgw.CommittedOrder
		if len(matchingOrders) == 1 {
			order = matchingOrders[0]
			check.OrderID = someString(order.OrderID)
			check.OrderStatus = someString(order.Status)
			check.CreationDecisionID = someString(order.CreationDecisionID)
		}
		var key domgw.BusinessKeyObservation
		if len(matchingKeys) == 1 {
			key = matchingKeys[0]
			check.OrderKeyStatus = someString(key.Status)
		}
		httpOK = httpOK && order.OrderID != "" &&
			row.OrderID == someString(order.OrderID) && row.QuoteID == someString(quoteID) &&
			row.httpOrderStatus == someString(domgw.OrderCreated) &&
			row.httpOrderAmountMinor == someInt64(planned.AmountMinor)
		primaryOK = primaryOK && after == before+1 && len(matchingOrders) == 1 && len(matchingKeys) == 1 &&
			decision.Outcome == domgw.DecisionAllow && order.Status == domgw.OrderCreated &&
			order.CreationDecisionID == row.DecisionID.Value && order.QuoteID == quoteID &&
			order.TotalAmountMinor == planned.AmountMinor && key.Status == domgw.BusinessKeyCompleted &&
			harness.FromPointer(key.ResourceID) == someString(order.OrderID) &&
			harness.FromPointer(key.DecisionID) == someString(order.CreationDecisionID)
	} else {
		httpOK = httpOK && !row.OrderID.Valid
		primaryOK = primaryOK && after == before && len(matchingOrders) == 0 && len(matchingKeys) == 0 &&
			decision.Outcome == domgw.DecisionDeny
	}

	if httpOK && primaryOK {
		check.Verdict = "PASS"
		check.FailureReason = nullString{}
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
			q.Code.Valid && q.Code.Value == domgw.DecisionAllow &&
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
