package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"grad/internal/framework"
	"grad/internal/protocol"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDomainSchemas(t *testing.T) {
	for _, domain := range []struct {
		name string
		open func(string) (*DB, error)
		want []string
	}{
		{"wallet", OpenWallet, []string{"account_salts", "wallet_materials"}},
		{"gateway", Open, []string{"access_receipts", "account_salts", "challenges", "decisions", "risk_contexts", "wallet_materials"}},
	} {
		t.Run(domain.name, func(t *testing.T) {
			db, err := domain.open(":memory:")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { db.Close() })
			rows, err := db.conn.QueryContext(t.Context(), "SELECT name FROM sqlite_schema WHERE type='table' ORDER BY name")
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var tables []string
			for rows.Next() {
				var name string
				if err := rows.Scan(&name); err != nil {
					t.Fatal(err)
				}
				tables = append(tables, name)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(tables, domain.want) {
				t.Fatalf("tables = %v, want %v", tables, domain.want)
			}
		})
	}
}

func TestAccountOpeningSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wallet.db")
	wallet, err := OpenWallet(path)
	if err != nil {
		t.Fatal(err)
	}
	commitment, err := wallet.AccountCommitment(t.Context(), "team", "local")
	if err != nil {
		t.Fatal(err)
	}
	if err := wallet.Close(); err != nil {
		t.Fatal(err)
	}
	wallet, err = OpenWallet(path)
	if err != nil {
		t.Fatal(err)
	}
	defer wallet.Close()
	if got, err := wallet.AccountCommitment(t.Context(), "team", "local"); err != nil || got != commitment {
		t.Fatalf("account commitment changed: %v", err)
	}
}

func TestChallengeCleanupAndCommitDeadline(t *testing.T) {
	db, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	put := func(id string, start, end int64) protocol.Challenge {
		c := protocol.Challenge{ID: id, Window: protocol.Window{NotBefore: start, Expires: end}}
		if err := db.PutChallenge(ctx, c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	put("expired", 10, 40)
	live := put("live", 11, 41)
	put("fresh", 40, 70)
	for _, test := range []struct{ id, code string }{{"expired", protocol.Unauthorized}, {"live", "ALLOW"}, {"fresh", "ALLOW"}} {
		_, err := db.Challenge(ctx, test.id)
		if protocol.CodeOf(err) != test.code {
			t.Fatalf("%s: %v", test.id, err)
		}
	}
	access := db.WithBusiness("", func(*sql.Tx) framework.BusinessHandler {
		t.Fatal("expired grant bound business handler")
		return nil
	})
	atDeadline := func() time.Time { return time.Unix(40, 0) }
	out, err := access.CommitAccess(ctx, live, 40, framework.Decision{ID: "decision"}, atDeadline, "", func(framework.BusinessHandler, *framework.Decision) (json.RawMessage, error) {
		t.Fatal("expired grant executed")
		return nil, nil
	})
	if protocol.CodeOf(err) != protocol.GrantExpired || out.Decision.Allow {
		t.Fatalf("at deadline: %+v %v", out, err)
	}
	decision, err := db.DecisionByID(ctx, out.ID)
	if err != nil || decision.TransactionMillis != out.Decision.TransactionMillis ||
		out.CommittedTransactionMillis <= out.Decision.TransactionMillis {
		t.Fatalf("committed refusal and transaction timing: outcome %+v, audit %+v, error %v", out, decision, err)
	}
}

func TestOutstandingChallengeLimitsAndReplay(t *testing.T) {
	db, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	put := func(actor, id, want string) protocol.Challenge {
		t.Helper()
		c := protocol.Challenge{ID: id, ChallengeRequest: protocol.ChallengeRequest{Actor: actor}, Window: protocol.Window{NotBefore: 1, Expires: 31}}
		if err := db.PutChallenge(ctx, c); protocol.CodeOf(err) != want {
			t.Fatalf("%s: want %s, got %v", id, want, err)
		}
		return c
	}
	first := put("B1", "first", "ALLOW")
	for i := 1; i < 64; i++ {
		put("B1", fmt.Sprint(i), "ALLOW")
	}
	put("B1", "overflow", protocol.StateConflict)
	put("B2", "other", "ALLOW")
	for i := 65; i < 1024; i++ {
		put(fmt.Sprintf("buyer-%d", i/64), fmt.Sprint(i), "ALLOW")
	}
	put("B3", "global", protocol.StateConflict)
	_, err = db.WithBusiness("", nil).CommitAccess(ctx, first, 2, framework.Decision{ID: "denied"}, func() time.Time { return time.Unix(2, 0) }, "", nil)
	if protocol.CodeOf(err) != protocol.GrantExpired {
		t.Fatal(err)
	}
	put("B1", "reuse", "ALLOW")
	if _, err := db.Challenge(ctx, first.ID); protocol.CodeOf(err) != protocol.ChallengeReplay {
		t.Fatalf("replay marker: %v", err)
	}
	put("B2", "full", protocol.StateConflict)
}

func TestTaskDecisionsMaskUnverifiedActors(t *testing.T) {
	db, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	for _, d := range []framework.Decision{
		{ID: "legacy", TaskID: "selected", Actor: "B1", Code: protocol.Unauthorized, CreatedAt: 10},
		{ID: "verified", TaskID: "selected", Actor: "B2", Code: protocol.PolicyDenied, RequestHash: "hash", CreatedAt: 1},
		{ID: "allowed", TaskID: "selected", Actor: "B1", Allow: true, CreatedAt: 1},
	} {
		if err := db.RecordDecision(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := db.TaskDecisions(ctx, "selected")
	if err != nil || len(rows) != 3 || rows[0].ID != "allowed" || rows[0].Actor != "B1" ||
		rows[1].ID != "verified" || rows[1].Actor != "B2" || rows[2].ID != "legacy" || rows[2].Actor != "" {
		t.Fatalf("decisions in commit order: %+v, %v", rows, err)
	}
}

func TestGrantIndex(t *testing.T) {
	ctx := t.Context()
	db, err := OpenWallet(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for id, task := range map[string]string{"first": "task", "other": "unrelated", "second": "task", "third": "task"} {
		grant := protocol.GrantInput{Claims: protocol.GrantClaims{ID: id, TaskID: task}}
		raw, err := protocol.MarshalCanonical(grant)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.PutMaterial(ctx, "grant/"+id, raw); err != nil {
			t.Fatal(err)
		}
	}
	keys, err := db.GrantKeys(ctx, "task")
	if err != nil || !slices.Equal(keys, []string{"grant/first", "grant/second", "grant/third"}) {
		t.Fatalf("task grant keys: %v %v", keys, err)
	}
	if _, err := db.GrantKeys(ctx, ""); protocol.CodeOf(err) != protocol.InvalidSchema {
		t.Fatalf("unscoped grant query: %v", err)
	}
}

func TestBudgetOnlyTruncatesDisplayedDecisions(t *testing.T) {
	ctx := t.Context()
	db, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for i := 1; i <= 40; i++ {
		legacy := framework.Decision{ID: fmt.Sprint(i), TaskID: "selected", Actor: "B1", RequestHash: protocol.DigestBytes([]byte("request")), Action: strings.Repeat("old", 200),
			Business: protocol.Attributes{"note": strings.Repeat("a", 8192)}}
		raw, err := json.Marshal(legacy)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.conn.ExecContext(ctx, "INSERT INTO decisions VALUES(?, 'B1', 1, ?)", legacy.ID, raw); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := db.TaskDecisions(ctx, "selected")
	raw, marshalErr := json.Marshal(rows)
	if err != nil || marshalErr != nil || len(rows) == 0 || len(rows) >= 40 || len(raw) > protocol.MaxJSONBytes/2 {
		t.Fatalf("display has %d rows and %d bytes: %v, %v", len(rows), len(raw), err, marshalErr)
	}
	for i, decision := range rows {
		if decision.ID != fmt.Sprint(40-i) || decision.Action != "" || decision.Business["note"] == nil {
			t.Fatalf("wrong displayed decision %q", decision.ID)
		}
	}
	if earlier, err := db.DecisionByID(ctx, "1"); err != nil || earlier.ID != "1" || len(earlier.Action) != 600 {
		t.Fatalf("earlier raw record unavailable: %v", err)
	}
}

func TestRawDecisionRequiresMatchingIdentifier(t *testing.T) {
	ctx := t.Context()
	db, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.conn.Exec(`INSERT INTO decisions VALUES('wrong','',1,'{"decisionId":"another"}')`); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", "a/b", "missing", "wrong"} {
		if _, err := db.DecisionByID(ctx, id); err == nil {
			t.Fatalf("accepted invalid or unavailable audit key %q", id)
		}
	}
}

func TestOversizedAuditFieldsPreserveDecisionAndDigests(t *testing.T) {
	ctx := t.Context()
	db, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.RecordDecision(ctx, framework.Decision{ID: "older", TaskID: "selected"}); err != nil {
		t.Fatal(err)
	}
	large := strings.Repeat("a", protocol.MaxJSONBytes/2)
	d := framework.Decision{ID: "large", TaskID: "selected", Code: protocol.PolicyDenied, Actor: "B1", GrantID: "grant",
		RequestHash: protocol.DigestBytes([]byte("request")), ChainHash: protocol.DigestBytes([]byte("grants")),
		VerifiedDisclosures: []string{"role"}, Business: protocol.Attributes{"note": large}}
	if err := db.RecordDecision(ctx, d); err != nil {
		t.Fatal(err)
	}
	rows, err := db.TaskDecisions(ctx, "selected")
	if err != nil || len(rows) != 2 || rows[1].ID != "older" {
		t.Fatalf("read %d rows: %v", len(rows), err)
	}
	original, err := db.DecisionByID(ctx, d.ID)
	if err != nil || original.Business["note"] != large || !slices.Equal(original.VerifiedDisclosures, d.VerifiedDisclosures) {
		t.Fatalf("raw facts lost: %v", err)
	}
	got := rows[0]
	if got.ID != d.ID || got.Code != d.Code || got.Actor != d.Actor || got.GrantID != d.GrantID ||
		got.RequestHash != d.RequestHash || got.ChainHash != d.ChainHash || got.Business != nil || got.VerifiedDisclosures != nil {
		t.Fatal("oversized audit fields were retained or decision provenance was lost")
	}
}
