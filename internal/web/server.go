package web

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"

	"grad/internal/protocol"
	"grad/internal/service"
)

// Console is the application surface used by the local demo operator.
type Console interface {
	Observe(context.Context) (service.Observation, error)
	GrantStatus(context.Context, string, string) error
	Replace(ctx context.Context, actor, task, oldActor, target string, limit int64) (string, error)
	CreatePath(ctx context.Context, task, mode string, limit int64, depth int, target string) (string, error)
	SetTaskRisk(context.Context, string, string) error
	SetDomainStatus(context.Context, string, string) error
	Rotate(context.Context, string) error
}

// InstanceView contains connection metadata safe to share with the browser.
type InstanceView struct {
	Name      string            `json:"name"`
	Channel   string            `json:"channel"`
	Ports     map[string]int    `json:"ports"`
	MCPConfig string            `json:"mcpConfig"`
	Endpoints map[string]string `json:"endpoints"`
}

type stateView struct {
	Instance InstanceView `json:"instance"`
	service.Observation
	Events   []service.EventNotice `json:"events"`
	Activity []Activity            `json:"activity"`
}

//go:embed static
var embedded embed.FS

// Handler serves the embedded console and public snapshot. Its caller binds to
// IPv4 loopback and owns Hub closure before shutting down the HTTP server.
func Handler(console Console, instance InstanceView, events service.EventLog, hub *Hub) http.Handler {
	mux := http.NewServeMux()
	assets, err := fs.Sub(embedded, "static")
	if err != nil {
		panic(err)
	}
	files := http.FileServerFS(assets)
	mux.Handle("GET /{$}", files)
	mux.Handle("GET /static/{asset}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.PathValue("asset") {
		case "app.css":
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
		case "app.js":
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		default:
			http.NotFound(w, r)
			return
		}
		http.StripPrefix("/static", files).ServeHTTP(w, r)
	}))
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"instance": instance.Name})
	})
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		observation, err := console.Observe(r.Context())
		if err != nil {
			writeError(w, err)
			return
		}
		notices := []service.EventNotice{}
		if events != nil {
			notices = append(notices, events.Events(r.Context())...)
		}
		writeJSON(w, http.StatusOK, stateView{
			Instance: instance, Observation: observation, Events: notices, Activity: hub.snapshot(),
		})
	})
	mux.HandleFunc("GET /api/stream", hub.serveStream)

	mux.HandleFunc("POST /api/grants/{id}/status", mutation(hub, "grant.status",
		func(ctx context.Context, id string, body statusInput) (string, error) {
			return "", console.GrantStatus(ctx, id, body.Status)
		}))
	mux.HandleFunc("POST /api/tasks/{id}/replace", mutation(hub, "task.replace",
		func(ctx context.Context, id string, body replaceInput) (string, error) {
			return console.Replace(ctx, "A1", id, body.OldActor, body.Target, body.MaxCents)
		}))
	mux.HandleFunc("POST /api/tasks", mutation(hub, "task.create",
		func(ctx context.Context, _ string, body taskInput) (string, error) {
			if body.Mode != protocol.ResourcePreauth && body.Mode != protocol.DomainAuthority {
				return "", protocol.Reject(protocol.InvalidSchema, body.ID)
			}
			return console.CreatePath(ctx, body.ID, body.Mode, body.MaxCents, body.Depth, body.Target)
		}))
	mux.HandleFunc("POST /api/tasks/{id}/risk", mutation(hub, "task.risk",
		func(ctx context.Context, id string, body riskInput) (string, error) {
			return "", console.SetTaskRisk(ctx, id, body.Risk)
		}))
	mux.HandleFunc("POST /api/domains/{id}/status", mutation(hub, "domain.status",
		func(ctx context.Context, id string, body statusInput) (string, error) {
			return "", console.SetDomainStatus(ctx, id, body.Status)
		}))
	mux.HandleFunc("POST /api/actors/{id}/rotate", mutation(hub, "actor.rotate",
		func(ctx context.Context, id string, _ struct{}) (string, error) {
			return "", console.Rotate(ctx, id)
		}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Grad-Instance", instance.Name)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		w.Header().Set("Cache-Control", "no-store")
		if !loopbackHost(r.Host) || r.Method == http.MethodPost && !sameOrigin(r) {
			writeError(w, protocol.Reject(protocol.Unauthorized, ""))
			return
		}
		mux.ServeHTTP(w, r)
	})
}

type statusInput struct {
	Status string `json:"status"`
}

type riskInput struct {
	Risk string `json:"risk"`
}

type replaceInput struct {
	OldActor string `json:"oldActor"`
	Target   string `json:"target"`
	MaxCents int64  `json:"maxCents"`
}

type taskInput struct {
	ID       string `json:"id"`
	Mode     string `json:"mode"`
	MaxCents int64  `json:"maxCents"`
	Depth    int    `json:"depth"`
	Target   string `json:"target"`
}

type mutationReply struct {
	Code    string `json:"code"`
	GrantID string `json:"grantId,omitempty"`
}

func mutation[T any](hub *Hub, action string, apply func(context.Context, string, T) (string, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/json" || len(r.Header.Values("Content-Type")) != 1 {
			writeError(w, protocol.Reject(protocol.InvalidSchema, ""))
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, protocol.MaxJSONBytes))
		var body *T
		if err != nil || protocol.Decode(raw, &body) != nil || body == nil {
			writeError(w, protocol.Reject(protocol.InvalidSchema, ""))
			return
		}
		id := r.PathValue("id")
		if id != "" && !protocol.ValidRecordID(id) {
			writeError(w, protocol.Reject(protocol.InvalidSchema, ""))
			return
		}
		grantID, err := apply(r.Context(), id, *body)
		if err != nil {
			writeError(w, err)
			return
		}
		if id == "" {
			id = grantID
		}
		hub.Publish(Activity{Source: "CONSOLE", Action: action, Details: map[string]string{"id": id}})
		writeJSON(w, http.StatusOK, mutationReply{Code: "ALLOW", GrantID: grantID})
	}
}

func loopbackHost(host string) bool {
	name, _, err := net.SplitHostPort(host)
	if err != nil {
		name = host
	}
	return name == "127.0.0.1" || name == "localhost"
}

func sameOrigin(r *http.Request) bool {
	matches := func(name, expected string) bool {
		values := r.Header.Values(name)
		return len(values) == 0 || len(values) == 1 && values[0] == expected
	}
	return matches("Origin", "http://"+r.Host) && matches("Sec-Fetch-Site", "same-origin")
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, err error) {
	rejection := protocol.Error{Code: protocol.CodeOf(err)}
	var public *protocol.Error
	if errors.As(err, &public) {
		rejection.Object = public.Object
	}
	status := http.StatusUnprocessableEntity
	switch rejection.Code {
	case protocol.InvalidSchema:
		status = http.StatusBadRequest
	case protocol.Unauthorized:
		status = http.StatusForbidden
	case protocol.StateConflict, protocol.ChallengeReplay, protocol.IdempotencyConflict:
		status = http.StatusConflict
	case protocol.StateUnavailable:
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, rejection)
}
