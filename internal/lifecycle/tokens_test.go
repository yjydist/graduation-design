package lifecycle

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOperatorCannotReadReplacementTokens(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	create := func() *App {
		t.Helper()
		i, err := m.reserve(t.Context(), "reused", false)
		if err != nil {
			t.Fatal(err)
		}
		if err := m.issueTokens(t.Context(), i); err != nil {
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
	if _, err := current.ConsoleURL(t.Context()); err != nil {
		t.Fatal(err)
	}
	if url, err := old.ConsoleURL(t.Context()); err == nil || url != "" {
		t.Fatal("stale client opened a replacement console session")
	}
}

// Each domain must remain independently startable after operator and other domain files are removed.
func TestDomainTokenFiles(t *testing.T) {
	for domain, want := range map[string][]string{"A": {"ADMIN"}, "B": {"ADMIN", "AUDIT_B"}, "C": {"ADMIN", "AUDIT_B"}, "T": {"ADMIN"}} {
		t.Run(domain, func(t *testing.T) {
			m := Manager{Root: t.TempDir()}
			i, err := m.reserve(t.Context(), "tokens", false)
			if err != nil {
				t.Fatal(err)
			}
			app := App{domain: domain, manager: m, Instance: i}
			if err := m.issueTokens(t.Context(), i); err != nil {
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
			keys, err := app.readTokens(t.Context())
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

func TestFreshAllocationHasOnlyScopedControlCredentials(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	i, err := m.reserve(t.Context(), "tokens", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.issueTokens(t.Context(), i); err != nil {
		t.Fatal(err)
	}
	app := App{Instance: i, manager: m}
	keys, err := app.readTokens(t.Context())
	if err != nil || len(keys) != 2 || keys["ADMIN"] == keys["AUDIT_B"] || keys["AUDIT_B"] == consoleToken(keys["ADMIN"]) {
		t.Fatalf("invalid operator credentials: %v", err)
	}
	entries, err := os.ReadDir(app.dir())
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		switch entry.Name() {
		case "instance.json", "tokens.env", "tokens-T.env", "tokens-A.env", "tokens-B.env", "tokens-C.env":
		default:
			t.Errorf("unexpected client configuration %q", entry.Name())
		}
	}
	if err := os.Remove(filepath.Join(app.dir(), "tokens-B.env")); err != nil {
		t.Fatal(err)
	}
	if err := m.issueTokens(t.Context(), i); err != nil {
		t.Fatal(err)
	}
	app.domain = "B"
	restored, err := app.readTokens(t.Context())
	if err != nil || restored["ADMIN"] != keys["ADMIN"] || restored["AUDIT_B"] != keys["AUDIT_B"] {
		t.Fatalf("credential recovery broke domain coordination: %v", err)
	}
}
