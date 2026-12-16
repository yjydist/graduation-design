package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"grad/internal/framework"
	"grad/internal/protocol"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestInspectLiveWalletReadOnly(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "wallet #1.db")
	writer, err := OpenWallet(path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if err := writer.PutMaterial(ctx, "key", []byte("1")); err != nil {
		t.Fatal(err)
	}
	reader, err := OpenWalletReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if got, err := reader.Material(ctx, "key"); err != nil || string(got) != "1" {
		t.Fatalf("live read: %s, %v", got, err)
	}
	if err := reader.PutMaterial(ctx, "key", []byte("2")); err == nil {
		t.Fatal("inspection allowed a write")
	}
}

func TestDomainSchemas(t *testing.T) {
	for _, domain := range []struct {
		name string
		open func(string) (*DB, error)
		want []string
	}{
		{"wallet", OpenWallet, []string{"account_salts", "tasks_local", "wallet_materials"}},
		{"gateway", Open, []string{"access_receipts", "account_salts", "challenges", "decisions", "risk_contexts", "tasks_local", "wallet_materials"}},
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
	for _, test := range []struct {
		digest  string
		matches bool
	}{{commitment, true}, {"wrong", false}} {
		matches, err := wallet.VerifyAccountCommitment(t.Context(), "team", "local", test.digest)
		if err != nil || matches != test.matches {
			t.Fatalf("verify = %t, %v", matches, err)
		}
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
	access := db.WithBusiness(func(*sql.Tx) framework.BusinessHandler {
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
	decisions, err := access.Decisions(ctx, "")
	if err != nil || len(decisions) != 1 || decisions[0].TransactionMillis != out.Decision.TransactionMillis ||
		out.CommittedTransactionMillis <= out.Decision.TransactionMillis {
		t.Fatalf("committed refusal and transaction timing: outcome %+v, audit %+v, error %v", out, decisions, err)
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
	_, err = db.WithBusiness(nil).CommitAccess(ctx, first, 2, framework.Decision{ID: "denied"}, func() time.Time { return time.Unix(2, 0) }, "", nil)
	if protocol.CodeOf(err) != protocol.GrantExpired {
		t.Fatal(err)
	}
	put("B1", "reuse", "ALLOW")
	if _, err := db.Challenge(ctx, first.ID); protocol.CodeOf(err) != protocol.ChallengeReplay {
		t.Fatalf("replay marker: %v", err)
	}
	put("B2", "full", protocol.StateConflict)
}

func TestBuyerAuditUsesIndexAndExcludesUnverifiedHistory(t *testing.T) {
	db, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	if err := db.RecordDecision(ctx, framework.Decision{ID: "legacy", Actor: "B1", Code: protocol.Unauthorized}); err != nil {
		t.Fatal(err)
	}
	if rows, err := db.Decisions(ctx, "B1"); err != nil || len(rows) != 0 {
		t.Fatalf("buyer audit: %+v, %v", rows, err)
	}
	if rows, err := db.Decisions(ctx, ""); err != nil || len(rows) != 1 || rows[0].Actor != "" {
		t.Fatalf("operator audit: %+v, %v", rows, err)
	}
	for _, id := range []string{"first", "second"} {
		if err := db.RecordDecision(ctx, framework.Decision{ID: id, Actor: "B1", Allow: true, CreatedAt: 1}); err != nil {
			t.Fatal(err)
		}
	}
	if rows, err := db.Decisions(ctx, "B1"); err != nil || len(rows) != 2 || rows[0].ID != "second" || rows[1].ID != "first" {
		t.Fatalf("same-second decisions: %+v, %v", rows, err)
	}
	plan, err := db.conn.QueryContext(ctx, "EXPLAIN QUERY PLAN "+actorDecisions, "B1")
	if err != nil {
		t.Fatal(err)
	}
	defer plan.Close()
	var details []string
	for plan.Next() {
		var id, parent, unused int
		var detail string
		if err := plan.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		details = append(details, detail)
	}
	if err := plan.Err(); err != nil || !strings.Contains(strings.Join(details, " "), "SEARCH decisions USING INDEX decisions_by_actor_time") || strings.Contains(strings.Join(details, " "), "TEMP B-TREE") {
		t.Fatalf("query plan: %v, %v", details, err)
	}
}

func TestReplaceWalletMaterialRejectsStaleWriter(t *testing.T) {
	db, err := OpenWallet(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	old, staged, active := json.RawMessage(`"old"`), json.RawMessage(`"staged"`), json.RawMessage(`"active"`)
	if err := db.PutMaterial(ctx, "actor", old); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ before, after json.RawMessage }{{old, staged}, {staged, active}, {staged, active}} {
		if err := db.ReplaceMaterial(ctx, "actor", step.before, step.after); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.ReplaceMaterial(ctx, "actor", old, staged); protocol.CodeOf(err) != protocol.StateConflict {
		t.Fatal(err)
	}
	saved, err := db.Material(ctx, "actor")
	if err != nil || string(saved) != string(active) {
		t.Fatalf("stale write changed active material: %v", err)
	}
}

func TestTaskPagesAndGrantIndex(t *testing.T) {
	ctx := t.Context()
	db, err := OpenWallet(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, id := range []string{"older", "first", "second"} {
		if err := db.PutTask(ctx, protocol.Task{ID: id}); err != nil {
			t.Fatal(err)
		}
		grant := protocol.GrantInput{Claims: protocol.GrantClaims{ID: id, TaskID: id}}
		raw, err := protocol.MarshalCanonical(grant)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.PutMaterial(ctx, "grant/"+id, raw); err != nil {
			t.Fatal(err)
		}
	}
	page, err := db.TaskPage(ctx, 1<<63-1, 2)
	if err != nil || len(page.Tasks) != 2 || page.Tasks[0].ID != "second" || page.Before == 0 {
		t.Fatalf("first page: %+v %v", page, err)
	}
	if err := db.PutTask(ctx, protocol.Task{ID: "newer"}); err != nil {
		t.Fatal(err)
	}
	older, err := db.TaskPage(ctx, page.Before, 2)
	if err != nil || len(older.Tasks) != 1 || older.Tasks[0].ID != "older" || older.Before != 0 {
		t.Fatalf("older page: %+v %v", older, err)
	}
	keys, err := db.GrantKeys(ctx, "", "", "first", 1)
	if err != nil || len(keys) != 1 || keys[0] != "grant/older" {
		t.Fatalf("grant cursor: %v %v", keys, err)
	}
	keys, err = db.GrantKeys(ctx, "first", "", "", 0)
	if err != nil || len(keys) != 1 || keys[0] != "grant/first" {
		t.Fatalf("task grant keys: %v %v", keys, err)
	}
}

func TestDecisionHistoryBoundsPageAndPreservesCursor(t *testing.T) {
	ctx := t.Context()
	db, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for i := 1; i <= 40; i++ {
		legacy := framework.Decision{ID: fmt.Sprint(i), Actor: "B1", RequestHash: protocol.DigestBytes([]byte("request")), Action: strings.Repeat("old", 200),
			Business: protocol.Attributes{"note": strings.Repeat("a", 8192)}}
		raw, err := json.Marshal(legacy)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.conn.ExecContext(ctx, "INSERT INTO decisions VALUES(?, 'B1', 1, ?)", legacy.ID, raw); err != nil {
			t.Fatal(err)
		}
	}
	want := 40
	for before := int64(math.MaxInt64); before > 0; {
		rows, next, err := db.DecisionHistory(ctx, before, 40)
		raw, marshalErr := json.Marshal(rows)
		if err != nil || marshalErr != nil || len(rows) == 0 || len(rows) == 40 || len(raw) > protocol.MaxJSONBytes/2 {
			t.Fatalf("page has %d rows and %d bytes: %v, %v", len(rows), len(raw), err, marshalErr)
		}
		for _, decision := range rows {
			if decision.ID != fmt.Sprint(want) || decision.Action != "" || decision.Business["note"] == nil {
				t.Fatalf("wrong historical decision %q, expected %d", decision.ID, want)
			}
			want--
		}
		before = next
	}
	if want != 0 {
		t.Fatalf("missing %d audit rows", want)
	}
	rows, err := db.Decisions(ctx, "B1")
	if err != nil || len(rows) == 0 || len(rows) >= 40 {
		t.Fatalf("unexpected bounded list with %d rows: %v", len(rows), err)
	}
}
