package store

import (
	"database/sql"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"grad/internal/framework"
	"grad/internal/protocol"
)

func TestRiskChangeAfterChallengeAppliesAtCommit(t *testing.T) {
	ctx := t.Context()
	db, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	access := db.WithBusiness("READY", func(*sql.Tx) framework.BusinessHandler { return nil })
	c := protocol.Challenge{ID: "c", ChallengeRequest: protocol.ChallengeRequest{TaskID: "task"}, Window: protocol.Window{NotBefore: 1, Expires: 30}}
	if err := access.PutChallenge(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := db.SetRisk(ctx, c.TaskID, "FROZEN"); err != nil {
		t.Fatal(err)
	}
	audit := framework.Decision{ID: "decision", TaskID: c.TaskID, Risk: "READY"}
	out, err := access.CommitAccess(ctx, c, 30, audit, func() time.Time { return time.Unix(10, 0) }, "",
		func(_ framework.BusinessHandler, d *framework.Decision) (json.RawMessage, error) {
			if d.Risk == "FROZEN" {
				return nil, protocol.Reject(protocol.PolicyDenied, d.TaskID)
			}
			return nil, nil
		})
	if protocol.CodeOf(err) != protocol.PolicyDenied || out.Allow || out.Risk != "FROZEN" {
		t.Fatalf("commit used stale risk: %+v, %v", out.Decision, err)
	}
	rows, err := db.TaskDecisions(ctx, c.TaskID)
	if err != nil || len(rows) != 1 || rows[0].Risk != "FROZEN" || rows[0].Code != protocol.PolicyDenied {
		t.Fatalf("audit after risk change: %+v, %v", rows, err)
	}
}

func TestOnlyCommittedReceiptsAreReturned(t *testing.T) {
	// This string fits only if the success code and elapsed time are omitted.
	pending := framework.Outcome{Decision: framework.Decision{ID: "decision", Actor: "a", TaskID: "t", Action: "do", RequestHash: "h", Risk: "READY", CreatedAt: 10}, Receipt: json.RawMessage(`""`)}
	raw, err := json.Marshal(pending)
	if err != nil {
		t.Fatal(err)
	}
	boundary := `"` + strings.Repeat("x", protocol.MaxJSONBytes-len(raw)) + `"`
	large := protocol.Attributes{"note": strings.Repeat("a", protocol.MaxJSONBytes)}
	valid := protocol.Attributes{"operation": "delivery"}
	for _, key := range []string{"", "idem"} {
		for _, test := range []struct {
			name, receipt, code string
			facts               protocol.Attributes
		}{
			{"empty", "", "ALLOW", nil},
			{"valid", `"ok"`, "ALLOW", valid},
			{"invalid", "unquoted", protocol.StateUnavailable, valid},
			{"success fields", boundary, protocol.StateUnavailable, nil},
			{"oversize", `"` + strings.Repeat("a", protocol.MaxJSONBytes) + `"`, protocol.StateUnavailable, nil},
			{"refused", `"partial"`, protocol.PolicyDenied, valid},
			{"oversize facts", `"ok"`, protocol.StateUnavailable, large},
			{"oversize facts without receipt", "", protocol.StateUnavailable, large},
			{"oversize facts on denial", `"partial"`, protocol.PolicyDenied, large},
			{"invalid facts", `"ok"`, protocol.StateUnavailable, protocol.Attributes{"value": math.NaN()}},
		} {
			t.Run(key+"/"+test.name, func(t *testing.T) {
				ctx := t.Context()
				db, err := Open(":memory:")
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				var tx *sql.Tx
				access := db.WithBusiness("READY", func(x *sql.Tx) framework.BusinessHandler { tx = x; return nil })
				c := protocol.Challenge{ID: "c", Window: protocol.Window{NotBefore: 1, Expires: 40}}
				if err := db.PutChallenge(ctx, c); err != nil {
					t.Fatal(err)
				}
				clock := func() time.Time { return time.Unix(10, 0) }
				audit := framework.Decision{ID: "decision", Actor: "a", TaskID: "t", Action: "do", RequestHash: "h"}
				out, err := access.CommitAccess(ctx, c, 40, audit, clock, key, func(_ framework.BusinessHandler, d *framework.Decision) (json.RawMessage, error) {
					if _, err := tx.Exec("INSERT INTO risk_contexts(task_id,risk) VALUES('side-effect','FROZEN')"); err != nil {
						return nil, err
					}
					d.Business = test.facts
					if test.code == protocol.PolicyDenied {
						return json.RawMessage(test.receipt), protocol.Deny("REFUSED", "t")
					}
					return json.RawMessage(test.receipt), nil
				})
				if protocol.CodeOf(err) != test.code || out.Code != test.code || out.Allow != (test.code == "ALLOW") {
					t.Fatalf("%+v, %v", out.Decision, err)
				}
				wantRisk, wantReceipt, wantRows := "", "", 0
				if out.Allow {
					wantRisk, wantReceipt = "FROZEN", test.receipt
					if key != "" {
						wantRows = 1
					}
				}
				if risk, err := db.Risk(ctx, "side-effect"); err != nil || risk != wantRisk || string(out.Receipt) != wantReceipt {
					t.Fatal(risk, len(out.Receipt), err)
				}
				var rows int
				if err := db.conn.QueryRow("SELECT count(*) FROM access_receipts").Scan(&rows); err != nil || rows != wantRows {
					t.Fatal(rows, err)
				}
				decisions, err := db.TaskDecisions(ctx, audit.TaskID)
				if err != nil || len(decisions) != 1 || decisions[0].Actor != audit.Actor || decisions[0].Code != test.code || decisions[0].Business["operation"] != test.facts["operation"] {
					t.Fatalf("audit mismatch: %d records, %v", len(decisions), err)
				}
				if _, err := protocol.MarshalCanonical(out); err != nil {
					t.Fatal("unencodable outcome", err)
				}
				if _, err := access.CommitAccess(ctx, c, 40, framework.Decision{ID: "again"}, clock, key, nil); protocol.CodeOf(err) != protocol.ChallengeReplay {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestInvalidStoredReceiptCannotAuthorizeOrRepeatBusiness(t *testing.T) {
	t.Run("receipt", func(t *testing.T) { checkInvalidStoredReceipt(t, "unfinished", "{}") })
	t.Run("facts", func(t *testing.T) { checkInvalidStoredReceipt(t, `"ok"`, "unfinished") })
}

func checkInvalidStoredReceipt(t *testing.T, receipt, facts string) {
	ctx := t.Context()
	db, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.conn.Exec(`INSERT INTO access_receipts(actor,task,action,idem,request_hash,receipt,facts)
		VALUES('a','t','do','key','h',?,?)`, receipt, facts)
	if err != nil {
		t.Fatal(err)
	}
	c := protocol.Challenge{ID: "c", Window: protocol.Window{NotBefore: 1, Expires: 40}}
	if err := db.PutChallenge(ctx, c); err != nil {
		t.Fatal(err)
	}
	clock := func() time.Time { return time.Unix(10, 0) }
	audit := framework.Decision{ID: "audit", Actor: "a", TaskID: "t", Action: "do", RequestHash: "h"}
	access := db.WithBusiness("READY", func(*sql.Tx) framework.BusinessHandler {
		t.Fatal("existing idempotency key executed business again")
		return nil
	})
	out, err := access.CommitAccess(ctx, c, 40, audit, clock, "key", nil)
	if protocol.CodeOf(err) != protocol.StateUnavailable || out.Allow || out.Reason != "INVALID_RECEIPT" || len(out.Receipt) != 0 {
		t.Fatalf("invalid stored receipt: %+v %v", out, err)
	}
	var savedReceipt, savedFacts string
	if err := db.conn.QueryRow("SELECT receipt,facts FROM access_receipts WHERE idem='key'").Scan(&savedReceipt, &savedFacts); err != nil || savedReceipt != receipt || savedFacts != facts {
		t.Fatal(savedReceipt, savedFacts, err)
	}
	if _, err := access.CommitAccess(ctx, c, 40, framework.Decision{ID: "again"}, clock, "key", nil); protocol.CodeOf(err) != protocol.ChallengeReplay {
		t.Fatal(err)
	}
}
