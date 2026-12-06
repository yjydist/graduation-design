package web

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"sync"
	"time"
)

const (
	activityCapacity = 64
	heartbeat        = 20 * time.Second
)

// Activity carries only public metadata about a committed change or observed call.
type Activity struct {
	ID      uint64            `json:"id"`
	Time    time.Time         `json:"time"`
	Source  string            `json:"source"`
	Action  string            `json:"action"`
	Details map[string]string `json:"details,omitempty"`
}

// Hub retains recent activity and distributes it to active SSE streams.
// A slow stream is disconnected so it can reconnect with a fresh snapshot.
type Hub struct {
	mu          sync.Mutex
	recent      [activityCapacity]Activity
	published   uint64
	subscribers map[chan Activity]struct{}
	done        chan struct{}
	closed      bool
}

func NewHub() *Hub {
	return &Hub{subscribers: make(map[chan Activity]struct{}), done: make(chan struct{})}
}

// Publish takes ownership of a copy of the activity and never waits for clients.
func (h *Hub) Publish(activity Activity) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.published++
	activity.ID = h.published
	if activity.Time.IsZero() {
		activity.Time = time.Now()
	}
	activity.Details = maps.Clone(activity.Details)
	h.recent[(activity.ID-1)%activityCapacity] = activity
	for stream := range h.subscribers {
		select {
		case stream <- activity:
		default:
			delete(h.subscribers, stream)
			close(stream)
		}
	}
}

// Close is idempotent and wakes every active stream before server shutdown.
func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.closed = true
	close(h.done)
	for stream := range h.subscribers {
		close(stream)
	}
	clear(h.subscribers)
}

func (h *Hub) snapshot() []Activity {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.recentLocked()
}

func (h *Hub) recentLocked() []Activity {
	count := min(h.published, activityCapacity)
	events := make([]Activity, 0, count)
	for offset := h.published - count; offset < h.published; offset++ {
		events = append(events, h.recent[offset%activityCapacity])
	}
	return events
}

func (h *Hub) subscribe() ([]Activity, chan Activity, func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	stream := make(chan Activity, activityCapacity)
	if h.closed {
		close(stream)
	} else {
		h.subscribers[stream] = struct{}{}
	}
	return h.recentLocked(), stream, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.subscribers, stream)
	}
}

func (h *Hub) serveStream(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodHead {
		return
	}
	if _, ok := w.(http.Flusher); !ok {
		http.Error(w, "streaming unavailable", http.StatusServiceUnavailable)
		return
	}
	recent, stream, unsubscribe := h.subscribe()
	defer unsubscribe()
	controller := http.NewResponseController(w)
	send := func(payload []byte) bool {
		// Bound individual writes while keeping the idle stream open indefinitely.
		controller.SetWriteDeadline(time.Now().Add(2 * time.Second))
		defer controller.SetWriteDeadline(time.Time{})
		if _, err := w.Write(payload); err != nil {
			return false
		}
		return controller.Flush() == nil
	}
	sendActivity := func(activity Activity) bool {
		if r.Context().Err() != nil {
			return false
		}
		select {
		case <-h.done:
			return false
		default:
		}
		var frame bytes.Buffer
		fmt.Fprintf(&frame, "id: %d\nevent: activity\ndata: ", activity.ID)
		if err := json.NewEncoder(&frame).Encode(activity); err != nil {
			return false
		}
		frame.WriteByte('\n')
		return send(frame.Bytes())
	}
	if !send([]byte(": connected\n\n")) {
		return
	}
	for _, activity := range recent {
		if !sendActivity(activity) {
			return
		}
	}

	ticker := time.NewTicker(heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-h.done:
			return
		case activity, ok := <-stream:
			if !ok || !sendActivity(activity) {
				return
			}
		case <-ticker.C:
			if !send([]byte(": ping\n\n")) {
				return
			}
		}
	}
}
