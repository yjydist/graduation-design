// Package accesshttp serves the challenge and execution protocol for any configured gateway.
package accesshttp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"grad/internal/protocol"
)

// Register mounts the gateway routes. Audited refusals keep the endpoint's response format.
func Register[T interface{ HasDecision() bool }](mux *http.ServeMux, endpoint interface {
	Challenge(context.Context, protocol.ChallengeRequest) (protocol.Challenge, error)
	Execute(context.Context, protocol.AccessEvidence) (T, error)
}, authorizeChallenge func(*http.Request, string) bool) {
	mux.HandleFunc("POST /auth/challenges", func(w http.ResponseWriter, r *http.Request) {
		var request protocol.ChallengeRequest
		if err := ReadJSON(w, r, &request); err != nil {
			WriteError(w, err)
			return
		}
		if authorizeChallenge == nil || !authorizeChallenge(r, request.Actor) {
			WriteError(w, protocol.Reject(protocol.Unauthorized, ""))
			return
		}
		challenge, err := endpoint.Challenge(r.Context(), request)
		if err != nil {
			WriteError(w, err)
			return
		}
		WriteJSON(w, http.StatusCreated, challenge)
	})
	mux.HandleFunc("POST /access/execute", func(w http.ResponseWriter, r *http.Request) {
		var evidence protocol.AccessEvidence
		if err := ReadJSON(w, r, &evidence); err != nil {
			WriteError(w, err)
			return
		}
		execution, err := endpoint.Execute(r.Context(), evidence)
		if err != nil && !execution.HasDecision() {
			WriteError(w, err)
			return
		}
		WriteLimitedJSON(w, Status(err), execution, protocol.MaxJSONBytes)
	})
}

// ReadJSON enforces the protocol size and schema limits before dispatch.
func ReadJSON(w http.ResponseWriter, r *http.Request, target any) error {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, protocol.MaxJSONBytes))
	if err != nil {
		return protocol.Reject(protocol.InvalidSchema, "")
	}
	return protocol.Decode(raw, target)
}

// WriteJSON sends a protocol response with the supplied HTTP status.
func WriteJSON(w http.ResponseWriter, status int, value any) {
	WriteLimitedJSON(w, status, value, 0)
}

// WriteLimitedJSON checks the encoded body before publishing a successful
// response. A zero limit leaves sizing to the caller.
func WriteLimitedJSON(w http.ResponseWriter, status int, value any, limit int) {
	raw, err := json.Marshal(value)
	if err != nil || limit > 0 && len(raw) > limit {
		// No headers have been sent yet. A caller may need to reconcile
		// an already committed operation against its audit record.
		status = http.StatusServiceUnavailable
		raw = []byte(`{"code":"STATE_UNAVAILABLE","reason":"RESPONSE_ENCODING_FAILED"}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if len(raw) != limit {
		raw = append(raw, '\n')
	}
	w.Write(raw)
}

// WriteError exposes only the public protocol error fields.
func WriteError(w http.ResponseWriter, err error) {
	public := &protocol.Error{Code: protocol.CodeOf(err)}
	var rejection *protocol.Error
	if errors.As(err, &rejection) {
		public.Object, public.Reason = rejection.Object, rejection.Reason
	}
	WriteJSON(w, Status(err), public)
}

// Status maps a protocol result to the HTTP response status.
func Status(err error) int {
	switch protocol.CodeOf(err) {
	case "ALLOW":
		return http.StatusOK
	case protocol.InvalidSchema:
		return http.StatusBadRequest
	case protocol.Unauthorized:
		return http.StatusForbidden
	case protocol.StateConflict, protocol.IdempotencyConflict, protocol.ChallengeReplay:
		return http.StatusConflict
	case protocol.StateUnavailable, protocol.DeliveryPending:
		return http.StatusServiceUnavailable
	default:
		return http.StatusUnprocessableEntity
	}
}
