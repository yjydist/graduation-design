package procurement

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"grad/internal/framework"
	"grad/internal/protocol"
)

type observationStore struct {
	GatewayStore
	framework.WalletStore
	page     framework.TaskPage
	orders   []Order
	degraded bool
}

func (s observationStore) TaskPage(context.Context, int64, int) (framework.TaskPage, error) {
	return s.page, nil
}
func (s observationStore) Risk(context.Context, string) (string, error) {
	if s.degraded {
		return "", errors.New("offline")
	}
	return framework.Normal, nil
}
func (s observationStore) Orders(context.Context, string) ([]Order, error) { return s.orders, nil }
func (s observationStore) OrderHistory(_ context.Context, _ int64, n int) ([]Order, int64, error) {
	return s.orders[:min(n, len(s.orders))], 0, nil
}
func (s observationStore) DecisionHistory(context.Context, int64, int) ([]framework.Decision, int64, error) {
	if s.degraded {
		return []framework.Decision{{ID: "latest", Business: protocol.Attributes{"summary": strings.Repeat("x", 127<<10)}}}, 42, nil
	}
	return []framework.Decision{{ID: "latest"}}, 42, nil
}

type slowRegistry struct {
	Ledger
	inFlight, peak atomic.Int32
	degraded       bool
	stalled        string
}

func (r *slowRegistry) Read(ctx context.Context, key string) ([]byte, error) {
	n := r.inFlight.Add(1)
	defer r.inFlight.Add(-1)
	for high := r.peak.Load(); n > high && !r.peak.CompareAndSwap(high, n); high = r.peak.Load() {
	}
	if r.degraded {
		return nil, errors.New("ledger offline")
	}
	if key == r.stalled {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	select {
	case <-time.After(165 * time.Millisecond):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if task, ok := strings.CutPrefix(key, "task/"); ok {
		return json.Marshal(protocol.Task{ID: task, State: protocol.State{Status: protocol.Cancelled}})
	}
	return []byte("{}"), nil
}

func TestBoundedObservationReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, count := range []int{0, 1, 20} {
			s := observationStore{}
			for i := range count {
				s.page.Tasks = append(s.page.Tasks, framework.WalletTask{Task: protocol.Task{ID: fmt.Sprint(i)}})
			}
			r := &slowRegistry{}
			c := Scene{Ledger: r, Local: framework.Node{Domain: "C", Capabilities: DomainCapabilities("C"), Wallet: s}, GatewayStore: s}
			start := time.Now()
			view, err := c.Observe(t.Context(), "")
			if err != nil || len(view.Issues) > 0 || len(view.Tasks) != count || r.peak.Load() != 4 || time.Since(start) > 2*time.Second {
				t.Fatalf("%d tasks, peak %d, elapsed %s, issues %v, err %v", count, r.peak.Load(), time.Since(start), view.Issues, err)
			}
			for i, task := range view.Tasks {
				if task.ID != fmt.Sprint(i) || task.Status != protocol.Cancelled {
					t.Fatal(task)
				}
			}
			r.stalled = "domain/B"
			view, err = c.Observe(t.Context(), "")
			if err != nil || len(view.Issues) != 1 || view.Issues[0].ID != "B" || len(view.Decisions) != 1 || view.DecisionsBefore != "42" {
				t.Fatal(view.Issues, err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, err := c.Observe(ctx, ""); !errors.Is(err, context.Canceled) || r.inFlight.Load() != 0 {
				t.Fatal(err)
			}
		}
	})
}

func TestFullReadOnlyProjections(t *testing.T) {
	s := observationStore{degraded: true}
	var events []framework.EventNotice
	for i := range 256 {
		id := strings.Repeat("&", MaxTaskIDBytes-3) + fmt.Sprintf("%03d", i)
		events = append(events, framework.EventNotice{ID: id, Kind: "task", TxID: protocol.DigestBytes([]byte(id))})
		if i < 200 {
			s.orders = append(s.orders, Order{ID: protocol.GenerateNonce(), Actor: "B1", TaskID: id, QuoteID: protocol.GenerateNonce(), RequestHash: protocol.DigestBytes([]byte(id))})
		}
		if i < 20 {
			s.page.Tasks = append(s.page.Tasks, framework.WalletTask{Task: protocol.Task{ID: id}})
		}
	}
	peers := &DomainHTTP{Token: "test"}
	c := Scene{Peers: peers, Ledger: &slowRegistry{degraded: true}, Local: framework.Node{Domain: "C", Capabilities: DomainCapabilities("C"), Wallet: s}, GatewayStore: s}
	g := Gateway{Gateway: framework.Gateway{EventLog: eventLogFunc(func(context.Context) []framework.EventNotice { return events })}}
	server := httptest.NewServer(HTTPDomain("C", &c, &g, peers.Token))
	defer server.Close()
	peers.Base = map[string]string{"C": server.URL}
	peers.Client = server.Client()
	remote := Scene{Peers: peers}
	got, err := peers.Events(t.Context())
	if err != nil || len(got) != 256 || got[255] != events[255] {
		t.Fatal(len(got), err)
	}
	orders, err := remote.AuditOrders(t.Context())
	if err != nil || len(orders) != 200 || orders[199] != s.orders[199] {
		t.Fatal(len(orders), err)
	}
	view, err := remote.Observe(t.Context(), "")
	raw, _ := json.Marshal(view)
	if err != nil || len(raw) <= protocol.MaxJSONBytes || len(view.Issues) < 40 || len(view.Orders) != 40 || len(view.Decisions) != 1 {
		t.Fatal(len(raw), len(view.Issues), err)
	}
	req := httptest.NewRequest(http.MethodPost, "/events", nil)
	if readBudget(req) != protocol.MaxJSONBytes {
		t.Fatal("request budget expanded")
	}
}
