package accesshttp

import (
	"encoding/json"
	"grad/internal/protocol"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWriteJSONEncodesBeforeSendingStatus(t *testing.T) {
	w := httptest.NewRecorder()
	WriteJSON(w, http.StatusOK, json.RawMessage("invalid"))
	var problem protocol.Error
	if err := protocol.Decode(w.Body.Bytes(), &problem); err != nil || w.Code != http.StatusServiceUnavailable || problem.Code != protocol.StateUnavailable {
		t.Fatalf("status %d body %q: %v", w.Code, w.Body, err)
	}
}

func TestResponseUsesTheExactLimit(t *testing.T) {
	for _, n := range []int{10, 11} {
		w := httptest.NewRecorder()
		WriteLimitedJSON(w, http.StatusOK, strings.Repeat("x", n-2), 10)
		if n == 10 && (w.Code != http.StatusOK || w.Body.Len() != 10) || n > 10 && w.Code != http.StatusServiceUnavailable {
			t.Fatal(w.Code, w.Body)
		}
	}
}
