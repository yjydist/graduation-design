package web

import (
	"bufio"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHubRetainsRecentActivityAndDisconnectsSlowSubscribers(t *testing.T) {
	hub := NewHub()
	_, slow, cancel := hub.subscribe()
	defer cancel()
	fields := map[string]string{"task": "procurement"}
	for range activityCapacity + 6 {
		hub.Publish(Activity{Source: "CONSOLE", Details: fields})
	}
	fields["task"] = "changed"
	snapshot := hub.snapshot()
	if len(snapshot) != activityCapacity || snapshot[0].ID != 7 || snapshot[63].ID != 70 ||
		snapshot[63].Details["task"] != "procurement" {
		t.Fatalf("unexpected activity snapshot: %v", snapshot)
	}
	received := 0
	for range slow {
		received++
	}
	if received != activityCapacity {
		t.Fatalf("slow subscriber received %d events", received)
	}
}

func TestHubConcurrentPublishSubscribeAndClose(t *testing.T) {
	hub := NewHub()
	var running sync.WaitGroup
	start := make(chan struct{})
	for range 12 {
		running.Go(func() {
			<-start
			for range 200 {
				_, stream, cancel := hub.subscribe()
				hub.Publish(Activity{Source: "FABRIC-EV"})
				select {
				case <-stream:
				default:
				}
				cancel()
			}
		})
	}
	close(start)
	hub.Close()
	running.Wait()
	hub.Close()
	_, stream, cancel := hub.subscribe()
	defer cancel()
	if _, open := <-stream; open {
		t.Fatal("subscription remained open after close")
	}
}

func TestActivityStreamStreamsAndCloses(t *testing.T) {
	hub := NewHub()
	server := httptest.NewServer(http.HandlerFunc(hub.serveStream))
	defer server.Close()
	defer hub.Close()
	client := server.Client()
	client.Timeout = 3 * time.Second
	response, err := client.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	reader := bufio.NewReader(response.Body)
	if line, err := reader.ReadString('\n'); err != nil || line != ": connected\n" {
		t.Fatalf("initial frame %q: %v", line, err)
	}
	hub.Publish(Activity{Source: "B-AGENT", Action: "request_quote"})
	for _, expected := range []string{"\n", "id: 1\n", "event: activity\n", `"action":"request_quote"`, "\n"} {
		if line, err := reader.ReadString('\n'); err != nil || !strings.Contains(line, expected) {
			t.Fatalf("expected %q in %q: %v", expected, line, err)
		}
	}
	hub.Close()
	if _, err := reader.ReadByte(); err != io.EOF {
		t.Fatalf("expected EOF after close, got %v", err)
	}
}
