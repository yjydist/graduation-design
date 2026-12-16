package demoagent

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"grad/internal/protocol"
)

type Options struct {
	Root, Allocation string
	Wallet           interface {
		BuyerWallet
		BuyerAssignment(context.Context, string, string) (string, int64, error)
	}
	Logger *slog.Logger
}

type Request struct {
	RunID  string `json:"runId"`
	TaskID string `json:"taskId"`
	Goal   string `json:"goal"`
}

// State separates the model run status from authenticated procurement steps.
// Neither the goal nor any model output is part of the browser projection.
type State struct {
	Capability
	NextRunID string `json:"nextRunId"`
	Run       *Run   `json:"run,omitempty"`
}

type Run struct {
	RunID  string `json:"runId"`
	TaskID string `json:"taskId"`
	Actor  string `json:"actor"`
	Status string `json:"status"`
	Stage  string `json:"stage,omitempty"`
	Steps  []Step `json:"steps"`
}

type session struct {
	request Request
	run     Run
	cancel  context.CancelFunc
	done    chan struct{}
}

// The run is read under the runner lock or after done has closed.
func (s *session) snapshot() *Run {
	if s == nil {
		return nil
	}
	run := s.run
	run.Steps = slices.Clone(run.Steps)
	return &run
}

// Runner owns one allocation. Only the current or latest request can be
// replayed. Earlier identifiers and identifiers from another service conflict.
type Runner struct {
	opt     Options
	config  config
	timeout time.Duration
	mu      sync.Mutex
	workers sync.WaitGroup
	closed  bool
	next    string
	current *session
}

func New(opt Options) *Runner {
	return &Runner{opt: opt, config: readConfig(opt.Root), timeout: maxDuration, next: protocol.GenerateNonce()}
}

func (r *Runner) snapshot() State {
	return State{Capability: r.config.Capability, NextRunID: r.next, Run: r.current.snapshot()}
}

func (r *Runner) Status(context.Context) (State, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return State{}, unavailable()
	}
	return r.snapshot(), nil
}

func unavailable() error {
	return &protocol.Error{Code: protocol.StateUnavailable, Reason: "AGENT_UNAVAILABLE"}
}

func conflict() error {
	return &protocol.Error{Code: protocol.StateConflict, Reason: "RUN_CONFLICT"}
}

// Start binds the input and consumes nextRunId in the same critical section.
// The caller's HTTP lifetime only governs admission, never the accepted run.
func (r *Runner) Start(ctx context.Context, in Request) (State, error) {
	if !protocol.ValidRecordID(in.TaskID) ||
		strings.TrimSpace(in.Goal) == "" || utf8.RuneCountInString(in.Goal) > 300 || in.RunID == "" {
		return State{}, protocol.Reject(protocol.InvalidSchema, "")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || !r.config.Available {
		return State{}, unavailable()
	}
	if r.current != nil && r.current.request == in {
		return r.snapshot(), nil
	}
	if in.RunID != r.next {
		return State{}, conflict()
	}
	if r.current != nil && r.current.run.Status == "running" {
		return State{}, &protocol.Error{Code: protocol.StateConflict, Reason: "RUN_BUSY"}
	}
	admission, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	did, limit, err := r.opt.Wallet.BuyerAssignment(admission, "B1", in.TaskID)
	if admission.Err() != nil {
		return State{}, unavailable()
	}
	if err != nil || did == "" || limit <= 0 {
		code := protocol.CodeOf(err)
		if err == nil {
			code = protocol.PathInvalid
		}
		return State{}, &protocol.Error{Code: code, Reason: "BUYER_UNAVAILABLE"}
	}
	runCtx, cancel := context.WithTimeout(context.Background(), r.timeout)
	s := &session{request: in, run: Run{RunID: in.RunID, TaskID: in.TaskID, Actor: "B1", Status: "running", Steps: []Step{}},
		cancel: cancel, done: make(chan struct{})}
	r.current, r.next = s, protocol.GenerateNonce()
	r.workers.Go(func() { r.execute(runCtx, s, NewRound(r.opt.Wallet, in.TaskID, did), limit) })
	return r.snapshot(), nil
}

func (r *Runner) activity(in Request, action, code string) {
	if logger := r.opt.Logger; logger != nil {
		logger.Info("[B-AGENT]", "action", action, "actor", "B1", "task", in.TaskID, "id", in.RunID, "code", code)
	}
}

func (r *Runner) execute(ctx context.Context, s *session, round *Round, limit int64) {
	defer s.cancel()
	in := s.request
	r.activity(in, "start", "")
	model := Model{Endpoint: r.config.base + "/chat/completions", Name: r.config.Model, APIKey: r.config.key}
	var orderCode string
	err := model.Procure(ctx, round, Goal{Text: in.Goal, MaxCents: limit}, func(step Step) {
		r.mu.Lock()
		s.run.Steps = append(s.run.Steps, step)
		r.mu.Unlock()
		// The order always ends the round. Forward both final activities
		// only after cancellation can return the immutable receipt.
		if step.Tool == "create_order" {
			orderCode = step.Code
			return
		}
		r.activity(in, "step", step.Code)
	})
	r.mu.Lock()
	status, stage := "completed", ""
	switch {
	case ctx.Err() == context.Canceled:
		status = "cancelled"
	case ctx.Err() == context.DeadlineExceeded:
		status = "timeout"
	case err == errLimit:
		status, stage = "failed", "tool_limit"
	case err == errTool:
		status, stage = "failed", "tools"
	case err != nil:
		status, stage = "failed", "model"
	}
	s.run.Status, s.run.Stage = status, stage
	close(s.done)
	r.mu.Unlock()
	if orderCode != "" {
		r.activity(in, "step", orderCode)
	}
	r.activity(in, status, stage)
}

// Cancel binds the reply to the accepted session and its next ID. An admitted
// order can finish while cancelling, and a new session can start before we reply.
func (r *Runner) Cancel(ctx context.Context, id string) (State, error) {
	r.mu.Lock()
	s := r.current
	if r.closed || s == nil || s.run.RunID != id {
		r.mu.Unlock()
		return State{}, conflict()
	}
	reply := State{Capability: r.config.Capability, NextRunID: r.next}
	s.cancel()
	r.mu.Unlock()
	select {
	case <-ctx.Done():
		return State{}, unavailable()
	case <-s.done:
		reply.Run = s.snapshot()
		return reply, nil
	}
}

// Close drains orders and outstanding activity reports from all accepted runs.
func (r *Runner) Close() {
	r.mu.Lock()
	r.closed = true
	s := r.current
	if s != nil {
		s.cancel()
	}
	r.mu.Unlock()
	r.workers.Wait()
}
