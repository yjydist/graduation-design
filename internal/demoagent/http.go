package demoagent

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"time"

	"grad/internal/accesshttp"
	"grad/internal/procurement"
	"grad/internal/protocol"
)

const control = "/internal/demo/"

// Handler adds B's control plane to its existing loopback server.
func (r *Runner) Handler(admin string, domain http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/", domain)
	ops := http.NewServeMux()
	ops.HandleFunc("GET "+control+"agent", func(w http.ResponseWriter, req *http.Request) {
		state, err := r.Status(req.Context())
		reply(w, state, err)
	})
	ops.HandleFunc("POST "+control+"runs", func(w http.ResponseWriter, req *http.Request) {
		var in Request
		if err := accesshttp.ReadJSON(w, req, &in); err != nil {
			accesshttp.WriteError(w, err)
			return
		}
		state, err := r.Start(req.Context(), in)
		reply(w, state, err)
	})
	ops.HandleFunc("POST "+control+"runs/{id}/cancel", func(w http.ResponseWriter, req *http.Request) {
		var body *struct{}
		if err := accesshttp.ReadJSON(w, req, &body); err != nil || body == nil {
			accesshttp.WriteError(w, protocol.Reject(protocol.InvalidSchema, ""))
			return
		}
		state, err := r.Cancel(req.Context(), req.PathValue("id"))
		reply(w, state, err)
	})
	mux.HandleFunc(control, func(w http.ResponseWriter, req *http.Request) {
		if admin == "" || r.opt.Allocation == "" || req.Header.Get("X-Grad-Allocation") != r.opt.Allocation ||
			subtle.ConstantTimeCompare([]byte(req.Header.Get("Authorization")), []byte("Bearer "+admin)) != 1 {
			accesshttp.WriteError(w, protocol.Reject(protocol.Unauthorized, ""))
			return
		}
		ops.ServeHTTP(w, req)
	})
	return mux
}

func reply(w http.ResponseWriter, state State, err error) {
	if err != nil {
		accesshttp.WriteError(w, err)
		return
	}
	accesshttp.WriteJSON(w, http.StatusOK, state)
}

// Client carries only the public state across the B/C process boundary.
// It never follows redirects or accepts a different allocation's response.
type Client struct {
	base, admin, allocation string
	http                    *http.Client
}

func NewClient(base, admin, allocation string) *Client {
	client := procurement.LocalHTTPClient()
	// Cancel waits for the in-flight order to finish before returning.
	client.Timeout = OrderTimeout + time.Second
	return &Client{base: base + control, admin: admin, allocation: allocation, http: client}
}

func (c *Client) Status(ctx context.Context) (State, error) {
	return c.exchange(ctx, "agent", nil)
}

func (c *Client) Start(ctx context.Context, in Request) (State, error) {
	return c.exchange(ctx, "runs", in)
}

func (c *Client) Cancel(ctx context.Context, id string) (State, error) {
	if protocol.ValidateNonce(id) != nil {
		return State{}, conflict()
	}
	return c.exchange(ctx, "runs/"+url.PathEscape(id)+"/cancel", struct{}{})
}

func (c *Client) exchange(ctx context.Context, route string, body any) (State, error) {
	method := http.MethodGet
	var buf bytes.Buffer
	if body != nil {
		method = http.MethodPost
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			return State{}, unavailable()
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+route, &buf)
	if err != nil {
		return State{}, unavailable()
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.admin)
	req.Header.Set("X-Grad-Allocation", c.allocation)
	resp, err := c.http.Do(req)
	if err != nil {
		return State{}, unavailable()
	}
	defer resp.Body.Close()
	if resp.Header.Get("X-Grad-Allocation") != c.allocation {
		return State{}, unavailable()
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, protocol.MaxJSONBytes+1))
	if err != nil {
		return State{}, unavailable()
	}
	if resp.StatusCode != http.StatusOK {
		var e protocol.Error
		if protocol.Decode(raw, &e) == nil && protocol.IsRejectionCode(e.Code) && accesshttp.Status(&e) == resp.StatusCode {
			return State{}, &e
		}
		return State{}, unavailable()
	}
	var state State
	if protocol.Decode(raw, &state) != nil || protocol.ValidateNonce(state.NextRunID) != nil {
		return State{}, unavailable()
	}
	return state, nil
}
