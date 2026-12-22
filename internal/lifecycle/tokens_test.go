package lifecycle

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"grad/internal/procurement"
	"grad/internal/protocol"
)

func TestOperatorTokenIsLimitedToOneSession(t *testing.T) {
	instance := consoleInstance(t, true)
	current := &App{Instance: instance, node: instance.newDomain("C")}
	current.admin = protocol.GenerateNonce()
	defer current.Close()
	old := &App{Instance: instance, admin: protocol.GenerateNonce()}
	base, stale, _ := strings.Cut(old.ConsoleURL(), "#operator=")
	nextBase, fresh, _ := strings.Cut(current.ConsoleURL(), "#operator=")
	if base != nextBase || fresh == stale {
		t.Fatal("expected a fresh session on the same port")
	}
	challenge := procurement.ChallengeTokens(current.admin)
	seen := map[string]bool{"": true}
	for _, token := range []string{current.admin, fresh, challenge("B1"), challenge("B2")} {
		if seen[token] {
			t.Fatal("missing or shared credentials across scopes")
		}
		seen[token] = true
	}
	listeners, err := current.listenHTTP([]*App{current}, testRunner(t))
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
		if reply.Code != want || reply.Header().Get("X-Grad-Allocation") != instance.Allocation {
			t.Fatalf("replacement console returned %d, want %d", reply.Code, want)
		}
	}
}
