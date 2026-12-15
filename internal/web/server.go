package web

import (
	"context"
	"crypto/subtle"
	"embed"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"slices"

	"grad/internal/accesshttp"
	"grad/internal/demoagent"
	"grad/internal/framework"
	"grad/internal/procurement"
	"grad/internal/protocol"
)

// Console is the application surface used by the local demo operator.
type Console interface {
	Observe(context.Context, string) (procurement.Observation, error)
	ObserveTask(context.Context, string) (procurement.TaskSummary, error)
	AuditHistory(context.Context, string, string) (procurement.AuditPage, error)
	Quote(ctx context.Context, actor, task, product string, quantity int64) (procurement.Execution, error)
	Order(ctx context.Context, actor, task, quote string) (procurement.Execution, error)
	GrantStatus(context.Context, string, string) error
	CreatePath(ctx context.Context, task, mode string, limit int64, depth int, target string) (string, error)
	SetTaskRisk(context.Context, string, string) error
	SetDomainStatus(context.Context, string, string) error
	Rotate(context.Context, string) error
	ReissueIdentity(context.Context, string) error
}

// Agent is the remote buyer service. Model configuration stays in B.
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
	procurement.Observation
	Events   []framework.EventNotice `json:"events"`
	Activity []Activity              `json:"activity"`
}

// Only the browser projection needs JavaScript's exact integer range.
func validLimit(cents int64) bool {
	return cents > 0 && cents <= 1<<53-1
}

func consoleObservation(view procurement.Observation) procurement.Observation {
	view.Tasks = slices.Clone(view.Tasks)
	view.Issues = slices.Clip(view.Issues)
	for i, task := range view.Tasks {
		if task.MaxCents != nil && !validLimit(*task.MaxCents) {
			view.Tasks[i].MaxCents = nil
			view.Issues = append(view.Issues, procurement.ObservationIssue{
				Section: "maxCents", ID: task.ID, Code: protocol.InvalidSchema,
			})
		}
	}
	return view
}

func validTaskLimits(task procurement.TaskSummary) bool {
	valid := func(rights protocol.Rights) bool {
		limit := rights.Constraints["business.amount"].Max
		return limit == nil || validLimit(*limit)
	}
	if !valid(task.Rights) {
		return false
	}
	for _, grant := range task.Grants {
		if !valid(grant.Rights) {
			return false
		}
	}
	return true
}

//go:embed static
var embedded embed.FS

// Handler serves the embedded console and public snapshot. Its caller binds to
// IPv4 loopback and owns Hub closure before shutting down the HTTP server.
func Handler(console Console, instance InstanceView, events framework.EventLog, hub *Hub, operatorToken string, agent Agent) http.Handler {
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
		observation, err := console.Observe(r.Context(), r.URL.Query().Get("before"))
		if err != nil {
			accesshttp.WriteError(w, err)
			return
		}
		observation = consoleObservation(observation)
		notices := []framework.EventNotice{}
		if events != nil {
			recent, err := events.Events(r.Context())
			if err != nil {
				observation.Issues = append(observation.Issues, procurement.ObservationIssue{Section: "events", Code: protocol.CodeOf(err)})
			} else {
				notices = append(notices, recent...)
			}
		}
		accesshttp.WriteJSON(w, http.StatusOK, stateView{
			Instance: instance, Catalog: procurement.CatalogItems(),
			Observation: observation, Events: notices, Activity: hub.snapshot(),
		})
	})
	mux.HandleFunc("GET /api/stream", hub.serveStream)
	mux.HandleFunc("GET /api/history/{section}", func(w http.ResponseWriter, r *http.Request) {
		page, err := console.AuditHistory(r.Context(), r.PathValue("section"), r.URL.Query().Get("before"))
		if err != nil {
			accesshttp.WriteError(w, err)
			return
		}
		accesshttp.WriteJSON(w, http.StatusOK, page)
	})

	taskDetails := func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if id == "" {
			id = r.URL.Query().Get("taskId")
		}
		task, err := console.ObserveTask(r.Context(), id)
		if err != nil {
			accesshttp.WriteError(w, err)
			return
		}
		if !validTaskLimits(task) {
			accesshttp.WriteError(w, protocol.Reject(protocol.InvalidSchema, id))
			return
		}
		accesshttp.WriteJSON(w, http.StatusOK, task)
	}
	mux.HandleFunc("GET /api/tasks/{id}", taskDetails)
	mux.HandleFunc("GET /api/tasks", taskDetails)

	mux.HandleFunc("POST /api/grants/{id}/status", mutation(hub, "grant.status",
		func(ctx context.Context, id string, body statusInput) (string, error) {
			return "", console.GrantStatus(ctx, id, body.Status)
		}))
	mux.HandleFunc("POST /api/tasks", mutation(hub, "task.create",
		func(ctx context.Context, _ string, body taskInput) (string, error) {
			if !validLimit(body.MaxCents) || (body.Mode != protocol.ResourcePreauth && body.Mode != protocol.DomainAuthority) {
				return "", protocol.Reject(protocol.InvalidSchema, body.ID)
			}
			return console.CreatePath(ctx, body.ID, body.Mode, body.MaxCents, 3, demoBuyer)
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
	mux.HandleFunc("POST /api/actors/{id}/reissue", mutation(hub, "actor.reissue",
		func(ctx context.Context, id string, _ struct{}) (string, error) {
			return "", console.ReissueIdentity(ctx, id)
		}))
	mux.HandleFunc("GET /api/demo/agent", func(w http.ResponseWriter, req *http.Request) {
		if agent == nil {
			accesshttp.WriteError(w, protocol.Reject(protocol.StateUnavailable, ""))
			return
		}
		state, err := agent.Status(req.Context())
		writeAgent(w, state, err)
	})
	mux.HandleFunc("POST /api/demo/runs", jsonPost(func(w http.ResponseWriter, ctx context.Context, _ string, in demoagent.Request) {
		if agent == nil {
			accesshttp.WriteError(w, protocol.Reject(protocol.StateUnavailable, ""))
			return
		}
		state, err := agent.Start(ctx, in)
		writeAgent(w, state, err)
	}))
	mux.HandleFunc("POST /api/demo/runs/{id}/cancel", jsonPost(func(w http.ResponseWriter, ctx context.Context, id string, _ struct{}) {
		if agent == nil {
			accesshttp.WriteError(w, protocol.Reject(protocol.StateUnavailable, ""))
			return
		}
		state, err := agent.Cancel(ctx, id)
		writeAgent(w, state, err)
	}))
	mux.HandleFunc("POST /api/demo/quote", jsonPost(func(w http.ResponseWriter, ctx context.Context, _ string, body quoteInput) {
		if !protocol.ValidRecordID(body.Task) || !protocol.ValidRecordID(body.Product) {
			accesshttp.WriteError(w, protocol.Reject(protocol.InvalidSchema, ""))
			return
		}
		out, err := console.Quote(ctx, demoBuyer, body.Task, body.Product, 1)
		writeExecution(w, hub, out, err)
	}))
	mux.HandleFunc("POST /api/demo/order", jsonPost(func(w http.ResponseWriter, ctx context.Context, _ string, body orderInput) {
		if !protocol.ValidRecordID(body.Task) || !protocol.ValidRecordID(body.Quote) {
			accesshttp.WriteError(w, protocol.Reject(protocol.InvalidSchema, ""))
			return
		}
		out, err := console.Order(ctx, demoBuyer, body.Task, body.Quote)
		writeExecution(w, hub, out, err)
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Grad-Instance", instance.Name)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		w.Header().Set("Cache-Control", "no-store")
		if !loopbackHost(r.Host) || r.Method == http.MethodPost && !sameOrigin(r) {
			accesshttp.WriteError(w, protocol.Reject(protocol.Unauthorized, ""))
			return
		}
		if r.Method == http.MethodPost && (operatorToken == "" ||
			subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+operatorToken)) != 1) {
			accesshttp.WriteError(w, &protocol.Error{Code: protocol.Unauthorized, Reason: "CONSOLE_OPERATOR_REQUIRED"})
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func writeAgent(w http.ResponseWriter, state demoagent.State, err error) {
	if err != nil {
		accesshttp.WriteError(w, err)
		return
	}
	accesshttp.WriteJSON(w, http.StatusOK, state)
}

type statusInput struct {
	Status string `json:"status"`
}

type riskInput struct {
	Risk string `json:"risk"`
}

// The demo has a single procurement agent. Only experiment fixtures select another buyer.
const demoBuyer = "B1"

type taskInput struct {
	ID       string `json:"id"`
	Mode     string `json:"mode"`
	MaxCents int64  `json:"maxCents"`
}

type quoteInput struct {
	Task    string `json:"taskId"`
	Product string `json:"productId"`
}

type orderInput struct {
	Task  string `json:"taskId"`
	Quote string `json:"quoteId"`
}

type mutationReply struct {
	Code    string `json:"code"`
	GrantID string `json:"grantId,omitempty"`
}

func mutation[T any](hub *Hub, action string, apply func(context.Context, string, T) (string, error)) http.HandlerFunc {
	return jsonPost(func(w http.ResponseWriter, ctx context.Context, id string, body T) {
		grantID, err := apply(ctx, id, body)
		if err != nil {
			accesshttp.WriteError(w, err)
			return
		}
		if id == "" {
			id = grantID
		}
		hub.Publish(Activity{Source: "CONSOLE", Action: action, Details: map[string]string{"id": id}})
		accesshttp.WriteJSON(w, http.StatusOK, mutationReply{Code: "ALLOW", GrantID: grantID})
	})
}

func jsonPost[T any](serve func(http.ResponseWriter, context.Context, string, T)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mediaType != "application/json" || len(r.Header.Values("Content-Type")) != 1 {
			accesshttp.WriteError(w, protocol.Reject(protocol.InvalidSchema, ""))
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, protocol.MaxJSONBytes))
		var body *T
		if err != nil || protocol.Decode(raw, &body) != nil || body == nil {
			accesshttp.WriteError(w, protocol.Reject(protocol.InvalidSchema, ""))
			return
		}
		id := r.PathValue("id")
		if id != "" && !protocol.ValidRecordID(id) {
			accesshttp.WriteError(w, protocol.Reject(protocol.InvalidSchema, ""))
			return
		}
		serve(w, r.Context(), id, *body)
	}
}

// A refusal committed by C carries the same audit evidence as an approved request.
func writeExecution(w http.ResponseWriter, hub *Hub, out procurement.Execution, err error) {
	if err != nil && !out.HasDecision() {
		accesshttp.WriteError(w, err)
		return
	}
	hub.Publish(Activity{Source: "CONSOLE", Action: out.Action, Details: map[string]string{"task": out.TaskID, "code": out.Code}})
	accesshttp.WriteJSON(w, accesshttp.Status(err), out)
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
