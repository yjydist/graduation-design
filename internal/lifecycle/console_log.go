package lifecycle

import (
	"context"
	"log/slog"

	"grad/internal/web"
)

// consoleLogHandler forwards every record to the instance log. Only explicitly
// public fields from recognized activity records enter the console stream.
type consoleLogHandler struct {
	slog.Handler
	hub *web.Hub
}

func (h consoleLogHandler) Handle(ctx context.Context, record slog.Record) error {
	err := h.Handler.Handle(ctx, record)
	var source, action string
	switch record.Message {
	case "[FABRIC-EV]":
		source, action = "FABRIC-EV", "kind"
	case "[A-MCP]":
		source, action = "A-MCP", "tool"
	case "[B-MCP]":
		source, action = "B-MCP", "tool"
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
	h.hub.Publish(event)
	return err
}

func (h consoleLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return consoleLogHandler{Handler: h.Handler.WithAttrs(attrs), hub: h.hub}
}

func (h consoleLogHandler) WithGroup(name string) slog.Handler {
	return consoleLogHandler{Handler: h.Handler.WithGroup(name), hub: h.hub}
}
