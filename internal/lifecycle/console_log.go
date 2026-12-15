package lifecycle

import (
	"bytes"
	"context"
	"crypto/subtle"
	"io"
	"log/slog"
	"net/http"
	"time"

	"grad/internal/procurement"
	"grad/internal/protocol"
	"grad/internal/web"
)

// consoleLogHandler forwards every record to the instance log. Only explicitly
// public fields from recognized activity records enter the console stream.
type consoleLogHandler struct {
	slog.Handler
	publish func(web.Activity)
}

func (h consoleLogHandler) Handle(ctx context.Context, record slog.Record) error {
	err := h.Handler.Handle(ctx, record)
	var source, action string
	switch record.Message {
	case "[FABRIC-EV]":
		source, action = "FABRIC-EV", "kind"
	case "[B-AGENT]":
		source, action = "B-AGENT", "action"
	case "[C-GATEWAY]":
		source, action = "C-GATEWAY", "action"
	default:
		return err
	}
	event := web.Activity{Time: record.Time, Source: source, Details: make(map[string]string)}
	record.Attrs(func(attr slog.Attr) bool {
		switch attr.Key {
		case action:
			event.Action = attr.Value.String()
		case "actor", "task", "code", "cache_hit", "state_ms", "crypto_ms", "txn_ms", "elapsed_ms", "total_cents", "risk",
			"tx", "block", "id", "status":
			event.Details[attr.Key] = attr.Value.String()
		}
		return true
	})
	h.publish(event)
	return err
}

func (h consoleLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return consoleLogHandler{Handler: h.Handler.WithAttrs(attrs), publish: h.publish}
}

func (h consoleLogHandler) WithGroup(name string) slog.Handler {
	return consoleLogHandler{Handler: h.Handler.WithGroup(name), publish: h.publish}
}

// remoteActivity bridges public run activity to the console owned by C.
func remoteActivity(endpoint, token string) func(web.Activity) {
	client := procurement.LocalHTTPClient()
	client.Timeout = time.Second
	return func(event web.Activity) {
		wire, err := protocol.MarshalCanonical(event)
		if err != nil {
			return
		}
		req, err := http.NewRequest(http.MethodPost, endpoint+"/internal/activity", bytes.NewReader(wire))
		if err != nil {
			return
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if resp, err := client.Do(req); err == nil {
			resp.Body.Close()
		}
	}
}

func validRemoteActivity(event web.Activity) bool {
	if event.Source == "B-AGENT" {
		for key := range event.Details {
			switch key {
			case "actor", "task", "id", "code":
			default:
				return false
			}
		}
		switch event.Action {
		case "start", "step", "completed", "failed", "cancelled", "timeout":
			return true
		}
	}
	return false
}

func consoleActivity(next http.Handler, hub *web.Hub, token string) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/", next)
	mux.HandleFunc("POST /internal/activity", func(w http.ResponseWriter, r *http.Request) {
		if token == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		wire, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
		var event web.Activity
		if err != nil || protocol.Decode(wire, &event) != nil || !validRemoteActivity(event) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		hub.Publish(event)
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}
