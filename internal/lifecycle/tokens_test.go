package lifecycle

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"grad/internal/framework"
	"grad/internal/procurement"
	"grad/internal/protocol"
	"grad/internal/store"
)

func TestOperatorCannotReadReplacementTokens(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	create := func() *App {
		t.Helper()
		i, err := m.reserve("reused", false)
		if err != nil {
			t.Fatal(err)
		}
		if err := m.issueTokens(i); err != nil {
			t.Fatal(err)
		}
		app, err := m.Open(t.Context(), i)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { app.Close() })
		return app
	}
	old := create()
	if err := os.Rename(old.dir(), filepath.Join(m.Root, "retired")); err != nil {
		t.Fatal(err)
	}
	current := create()
	if _, err := current.ConsoleURL(); err != nil {
		t.Fatal(err)
	}
	if token, err := old.Token("B1"); err == nil || token != "" {
		t.Fatal("stale client read a role token")
	}
	if url, err := old.ConsoleURL(); err == nil || url != "" {
		t.Fatal("stale client opened a replacement console session")
	}
}

// Each domain must remain independently startable after operator and other domain files are removed.
func TestDomainTokenFiles(t *testing.T) {
	for domain, want := range map[string][]string{"A": {"ADMIN", "A1"}, "B": {"ADMIN", "AUDIT_B", "B1", "B2"}, "C": {"ADMIN", "AUDIT_B"}, "T": {"ADMIN"}} {
		t.Run(domain, func(t *testing.T) {
			m := Manager{Root: t.TempDir()}
			i, err := m.reserve("tokens", false)
			if err != nil {
				t.Fatal(err)
			}
			app := App{domain: domain, manager: m, Instance: i}
			if err := m.issueTokens(i); err != nil {
				t.Fatal(err)
			}
			entries, err := os.ReadDir(app.dir())
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if e.Name() != "tokens-"+domain+".env" && e.Name() != "instance.json" {
					if err := os.Remove(filepath.Join(app.dir(), e.Name())); err != nil {
						t.Fatal(err)
					}
				}
			}
			keys, err := app.readTokens()
			if err != nil || len(keys) != len(want) {
				t.Fatalf("token set size %d: %v", len(keys), err)
			}
			for _, name := range want {
				if keys[name] == "" {
					t.Fatalf("missing local alias %s", name)
				}
			}
		})
	}
}

func TestExpiredRoleTokenRotatesWithoutRevivingRevokedToken(t *testing.T) {
	ctx := t.Context()
	m := Manager{Root: t.TempDir()}
	i, err := m.reserve("tokens", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.issueTokens(i); err != nil {
		t.Fatal(err)
	}
	operator, err := m.Open(ctx, i)
	if err != nil {
		t.Fatal(err)
	}
	defer operator.Close()
	db, err := store.OpenWallet(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	scene := &procurement.Scene{Local: framework.Node{Domain: "B", Wallet: db}, Ports: i.Ports(), Managers: map[string]protocol.Management{}}
	for _, name := range []string{"IB", "B0", "B1", "B2"} {
		scene.Managers[name] = protocol.Management{MSP: "BMsp", Fingerprint: protocol.DigestBytes([]byte(name))}
	}
	if _, _, err := scene.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	app := App{domain: "B", manager: m, Instance: i, wallet: db, Scene: scene}
	keys, err := app.readTokens()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	for _, name := range []string{"B1", "B2"} {
		if err := scene.IssueToken(ctx, name, keys[name], now-10); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE mcp_tokens SET revoked=1 WHERE hash=?", protocol.DigestBytes([]byte(keys["B2"])))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	publish, err := m.refreshRoleTokens(ctx, &app)
	if err != nil || !publish {
		t.Fatalf("rotation pending=%t err=%v", publish, err)
	}
	if err := m.SyncTokenConfig(i); err != nil {
		t.Fatal(err)
	}
	updated, err := app.readTokens()
	if err != nil || updated["B1"] == keys["B1"] || updated["B2"] != keys["B2"] {
		t.Fatal("only the expired B1 token should rotate")
	}
	if active, err := operator.Token("B1"); err != nil || active != updated["B1"] {
		t.Fatal("existing operator did not observe role token rotation")
	}
	for _, expired := range []string{keys["B1"], keys["B2"]} {
		if _, err := db.Token(ctx, expired, now); protocol.CodeOf(err) != protocol.Unauthorized {
			t.Fatalf("retired token accepted: %v", err)
		}
	}
	if _, err := scene.Authenticate(ctx, "B", updated["B1"], "buyer"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(app.dir(), "mcp.json"))
	var cfg mcpConfig
	if err != nil || json.Unmarshal(raw, &cfg) != nil ||
		cfg.Servers["grad-b1"].Headers["Authorization"] != "Bearer "+updated["B1"] {
		t.Fatal("MCP config did not pick up the new B1 token")
	}
	if again, err := m.refreshRoleTokens(ctx, &app); err != nil || again {
		t.Fatalf("unneeded rotation: %t %v", again, err)
	}
}
