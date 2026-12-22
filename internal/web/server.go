package web

import (
	"context"
	"crypto/subtle"
	"embed"
	"io/fs"
	"mime"
	"net"
	"net/http"

	"grad/internal/accesshttp"
	"grad/internal/demoagent"
	"grad/internal/procurement"
	"grad/internal/protocol"
)

// Console is the application surface used by the local demo operator.
type Console interface {
	DemoState(context.Context) (procurement.DemoState, error)
	ObserveTask(context.Context, string) (procurement.TaskSummary, error)
	GrantStatus(context.Context, string, string) error
	CreatePath(ctx context.Context, task, mode string, limit int64, depth int, target string) (string, error)
	SetTaskRisk(context.Context, string, string) error
}

// Agent exposes the B1 runner without its wallet or model configuration.
type Agent interface {
	Status(context.Context) (demoagent.State, error)
	Start(context.Context, demoagent.Request) (demoagent.State, error)
	Cancel(context.Context, string) (demoagent.State, error)
}

// InstanceView contains connection metadata safe to share with the browser.
type InstanceView struct {
	Name    string         `json:"name"`
	Channel string         `json:"channel"`
	Ports   map[string]int `json:"ports"`
}

type stateView struct {
	Instance InstanceView              `json:"instance"`
	Catalog  []procurement.CatalogItem `json:"catalog"`
	procurement.DemoState
}

type taskView struct {
	procurement.TaskSummary
	Events []procurement.EventNotice `json:"events"`
}

// Only the browser projection needs JavaScript's exact integer range.
func validLimit(cents int64) bool {
	return cents > 0 && cents <= 1<<53-1
}

// The event log spans all tasks. Match both the object kind and its exact ID.
func taskDetails(ctx context.Context, id string, task procurement.TaskSummary, events procurement.EventLog) (taskView, error) {
	valid := func(rights protocol.Rights) bool {
		limit := rights.Constraints["business.amount"].Max
		return limit == nil || validLimit(*limit)
	}
	invalid := protocol.Reject(protocol.InvalidSchema, id)
	if task.ID != id || !valid(task.Rights) {
		return taskView{}, invalid
	}
	grants := make(map[string]bool, len(task.Grants))
	for _, grant := range task.Grants {
		if grant.TaskID != id || !valid(grant.Rights) {
			return taskView{}, invalid
		}
		grants[grant.ID] = true
	}
	for _, entry := range task.Evidence {
		if entry.TaskID != id || entry.Quote != nil {
			return taskView{}, invalid
		}
		if order := entry.Order; order != nil && (order.TaskID != id || !validLimit(order.Total)) {
			return taskView{}, invalid
		}
	}
	view := taskView{TaskSummary: task, Events: []procurement.EventNotice{}}
	if events != nil {
		recent, err := events.Events(ctx)
		if err != nil {
			return taskView{}, err
		}
		for _, event := range recent {
			if event.Kind == "task" && event.ID == id || event.Kind == "grant" && grants[event.ID] {
				view.Events = append(view.Events, event)
			}
		}
	}
	return view, nil
}

//go:embed static
var embedded embed.FS

// Handler serves a single-task console on the caller's loopback listener.
func Handler(console Console, instance InstanceView, events procurement.EventLog, operatorToken string, agent Agent) http.Handler {
	mux := http.NewServeMux()
	assets, err := fs.Sub(embedded, "static")
	if err != nil {
		panic(err)
	}
	files := http.FileServerFS(assets)
	mux.Handle("GET /{$}", files)
	mux.Handle("GET /static/{asset}", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.PathValue("asset") {
		case "ibm-plex-sans.woff2":
			w.Header().Set("Content-Type", "font/woff2")
		case "ibm-plex-sans-LICENSE.txt":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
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
		accesshttp.WriteJSON(w, http.StatusOK, map[string]string{"instance": instance.Name})
	})
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		state, err := console.DemoState(r.Context())
		if err != nil {
			accesshttp.WriteError(w, err)
			return
		}
		accesshttp.WriteJSON(w, http.StatusOK, stateView{
			Instance: instance, Catalog: procurement.CatalogItems(), DemoState: state,
		})
	})
	mux.HandleFunc("GET /api/tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !validID(id) {
			accesshttp.WriteError(w, protocol.Reject(protocol.InvalidSchema, ""))
			return
		}
		task, err := console.ObserveTask(r.Context(), id)
		if err != nil {
			accesshttp.WriteError(w, err)
			return
		}
		view, err := taskDetails(r.Context(), id, task, events)
		if err != nil {
			accesshttp.WriteError(w, err)
			return
		}
		accesshttp.WriteJSON(w, http.StatusOK, view)
	})

	mux.HandleFunc("POST /api/grants/{id}/status", mutation(func(ctx context.Context, id string, body statusInput) (string, error) {
		return "", console.GrantStatus(ctx, id, body.Status)
	}))
	mux.HandleFunc("POST /api/tasks", mutation(func(ctx context.Context, _ string, body taskInput) (string, error) {
		if !validID(body.ID) || len(body.ID) > procurement.MaxTaskIDBytes {
			return "", protocol.Reject(protocol.InvalidSchema, "")
		}
		if !validLimit(body.MaxCents) || (body.Mode != protocol.ResourcePreauth && body.Mode != protocol.DomainAuthority) {
			return "", protocol.Reject(protocol.InvalidSchema, body.ID)
		}
		return console.CreatePath(ctx, body.ID, body.Mode, body.MaxCents, 3, "B1")
	}))
	mux.HandleFunc("POST /api/tasks/{id}/risk", mutation(func(ctx context.Context, id string, body riskInput) (string, error) {
		return "", console.SetTaskRisk(ctx, id, body.Risk)
	}))
	if agent != nil {
		writeAgent := func(w http.ResponseWriter, ctx context.Context, state demoagent.State, err error) {
			if err != nil {
				accesshttp.WriteError(w, err)
				return
			}
			if run := state.Run; run != nil && run.Result != nil && run.Result.State == "pending" {
				if task, err := console.ObserveTask(ctx, run.TaskID); err == nil && task.ID == run.TaskID {
					state.Run = run.Reconcile(task.Evidence)
				}
			}
			accesshttp.WriteJSON(w, http.StatusOK, state)
		}
		mux.HandleFunc("GET /api/demo/agent", func(w http.ResponseWriter, req *http.Request) {
			state, err := agent.Status(req.Context())
			writeAgent(w, req.Context(), state, err)
		})
		mux.HandleFunc("POST /api/demo/runs", jsonPost(func(w http.ResponseWriter, ctx context.Context, _ string, in demoagent.Request) {
			state, err := agent.Start(ctx, in)
			writeAgent(w, ctx, state, err)
		}))
		mux.HandleFunc("POST /api/demo/runs/{id}/cancel", jsonPost(func(w http.ResponseWriter, ctx context.Context, id string, _ struct{}) {
			state, err := agent.Cancel(ctx, id)
			writeAgent(w, ctx, state, err)
		}))
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Grad-Instance", instance.Name)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		w.Header().Set("Cache-Control", "no-store")
		if !loopbackHost(r.Host) || r.Method == http.MethodPost && !sameOrigin(r) {
			accesshttp.WriteError(w, protocol.Reject(protocol.Unauthorized, ""))
			return
		}
		if r.Method == http.MethodPost && (operatorToken == "" || len(r.Header.Values("Authorization")) != 1 ||
			subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+operatorToken)) != 1) {
			accesshttp.WriteError(w, &protocol.Error{Code: protocol.Unauthorized, Reason: "CONSOLE_OPERATOR_REQUIRED"})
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

type taskInput struct {
	ID       string `json:"id"`
	Mode     string `json:"mode"`
	MaxCents int64  `json:"maxCents"`
}

type mutationReply struct {
	Code    string `json:"code"`
	GrantID string `json:"grantId,omitempty"`
}

func mutation[T any](apply func(context.Context, string, T) (string, error)) http.HandlerFunc {
	return jsonPost(func(w http.ResponseWriter, ctx context.Context, id string, body T) {
		grantID, err := apply(ctx, id, body)
		if err != nil {
			accesshttp.WriteError(w, err)
			return
		}
		accesshttp.WriteJSON(w, http.StatusOK, mutationReply{Code: "ALLOW", GrantID: grantID})
	})
}

func validID(id string) bool {
	return id != "." && id != ".." && protocol.ValidRecordID(id)
}

func jsonPost[T any](serve func(http.ResponseWriter, context.Context, string, T)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/json" || len(r.Header.Values("Content-Type")) != 1 {
			accesshttp.WriteError(w, protocol.Reject(protocol.InvalidSchema, ""))
			return
		}
		var body *T
		if accesshttp.ReadJSON(w, r, &body) != nil || body == nil {
			accesshttp.WriteError(w, protocol.Reject(protocol.InvalidSchema, ""))
			return
		}
		id := r.PathValue("id")
		if id != "" && !validID(id) {
			accesshttp.WriteError(w, protocol.Reject(protocol.InvalidSchema, ""))
			return
		}
		serve(w, r.Context(), id, *body)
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
