package lifecycle

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"grad/internal/web"
)

func TestOperatorCannotReadReplacementTokens(t *testing.T) {
	m := Manager{Root: t.TempDir()}
	create := func() *App {
		t.Helper()
		i, err := m.reserve(t.Context(), "demo", false)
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
	oldURL, err := old.ConsoleURL(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(old.dir(), filepath.Join(m.Root, "retired")); err != nil {
		t.Fatal(err)
	}
	current := create()
	currentURL, err := current.ConsoleURL(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if url, err := old.ConsoleURL(t.Context()); err == nil || url != "" {
		t.Fatal("stale client opened a replacement console session")
	}

	// A write can arrive before the browser observes a changed allocation.
	base, stale, _ := strings.Cut(oldURL, "#operator=")
	nextBase, fresh, _ := strings.Cut(currentURL, "#operator=")
	if base != nextBase || stale == "" || fresh == "" || stale == fresh {
		t.Fatal("expected a fresh session on the same port")
	}
	current.domain = "C"
	keys, err := current.readTokens(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	hub := web.NewHub()
	defer hub.Close()
	listeners, err := current.listenHTTP(keys, slog.New(slog.DiscardHandler), hub)
	if err != nil {
		t.Fatal(err)
	}
	for _, listener := range listeners {
		defer listener.Close()
	}
	// Empty task input reaches schema validation only in the current session.
	for token, want := range map[string]int{stale: http.StatusForbidden, fresh: http.StatusBadRequest} {
		req := httptest.NewRequest("POST", base+"api/tasks", strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		reply := httptest.NewRecorder()
		listeners[len(listeners)-1].server.Handler.ServeHTTP(reply, req)
		if reply.Code != want || reply.Header().Get("X-Grad-Allocation") != current.Instance.AllocationID() {
			t.Fatalf("replacement console returned %d, want %d", reply.Code, want)
		}
	}
}

// Each domain must remain independently startable after operator and other domain files are removed.
func TestDomainTokenFiles(t *testing.T) {
	for domain, want := range map[string][]string{"A": {"ADMIN"}, "B": {"ADMIN", "AUDIT_B"}, "C": {"ADMIN", "AUDIT_B"}, "T": {"ADMIN"}} {
		t.Run(domain, func(t *testing.T) {
			m := Manager{Root: t.TempDir()}
			i, err := m.reserve(t.Context(), "demo", false)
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
	i, err := m.reserve(t.Context(), "demo", false)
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
