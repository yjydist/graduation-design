package api

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"grad/framework/gateway"
	"grad/framework/ledger"
	"grad/procurement/domain"
)

func TestBrowserEvidencePreservesObservedData(t *testing.T) {
	decided := time.Unix(1796100001, 0).UTC()
	probeSent := decided.Add(-time.Second)
	decision := gateway.DecisionRecord{DecisionID: "d1", TaskID: "t1", DecisionAt: decided, Outcome: "ALLOW",
		Action: domain.QuoteRead, ResultID: "q1", Fabric: &ledger.FabricCheckpoint{
			BlockNumber: 15, BlockHash: "hash", Probe: &ledger.ProbeLease{
				TxID: "probe-tx", SentAt: probeSent, Deadline: decided.Add(time.Second),
			},
		}}
	view := projectEvidence("deployment", domain.Evidence{
		Identity:    []domain.IdentityEvidence{{SubjectID: "did:web:b.local:b1", Kind: "AGENT", Status: "ACTIVE", KeyVersion: 1}},
		Disclosures: []domain.DisclosureEvidence{{SubjectID: "did:web:b.local:b1", DomainID: "B", Role: "broker-agent", CredentialID: "cred"}},
		Decisions:   []gateway.DecisionRecord{decision},
		Purchase:    domain.PurchaseEvidence{TaskID: "t1"},
	})
	got := view.Decisions[0]
	if got.QuoteID != "q1" || got.DecisionAt != decided.Unix() || *got.BlockNumber != 15 || *got.ProbeDeadline != decided.Unix()+1 {
		t.Fatalf("projected wrong decision observation: %+v", got)
	}
	if view.Identity[0].DID != "did:web:b.local:b1" || view.Disclosures[0].Disclosed["domain"] != "B" ||
		view.Purchase.Quotes == nil || view.Purchase.Orders == nil {
		t.Fatalf("incomplete browser evidence shape: %+v", view)
	}
	raw, err := json.Marshal(view)
	if err != nil || strings.Contains(string(raw), "leafPresentation") || strings.Contains(string(raw), "salt") {
		t.Fatal("raw identity proof material reached the browser")
	}
}
