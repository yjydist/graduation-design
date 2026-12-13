package fabric

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"grad/internal/protocol"

	"github.com/hyperledger/fabric-gateway/pkg/client"
)

type sourceFunc func(context.Context, string, int64) (protocol.VerifiedChainSnapshot, error)

func (f sourceFunc) Snapshot(ctx context.Context, leaf string, now int64) (protocol.VerifiedChainSnapshot, error) {
	return f(ctx, leaf, now)
}

func TestEventInvalidationAndDisconnect(t *testing.T) {
	var queries atomic.Int32
	var resets atomic.Int32
	var revoked atomic.Bool
	source := sourceFunc(func(context.Context, string, int64) (protocol.VerifiedChainSnapshot, error) {
		queries.Add(1)
		if revoked.Load() {
			return protocol.VerifiedChainSnapshot{}, protocol.Reject(protocol.AncestorInactive, "G1")
		}
		return protocol.VerifiedChainSnapshot{ValidFrom: 10, ValidUntil: 30}, nil
	})
	cache := NewCachedRegistry(source, 1, func() { resets.Add(1) })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	events := make(chan *client.ChaincodeEvent)
	notices := make(chan ChangeNotice, 1)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		cache.listen(ctx, func(_ context.Context, from uint64) (<-chan *client.ChaincodeEvent, error) {
			if from != 0 {
				return nil, errors.New("peer disconnected")
			}
			return events, nil
		}, func(change ChangeNotice) { notices <- change }, time.Millisecond)
	}()
	events <- &client.ChaincodeEvent{EventName: protocol.RegistryChanged, Payload: []byte(`{"changes":[]}`)}
	await(t, cache.Live)
	if verification, err := cache.Verify(ctx, "G2", 10); err != nil || verification.CacheHit {
		t.Fatalf("first read: hit=%v err=%v", verification.CacheHit, err)
	}
	if verification, err := cache.Verify(ctx, "G2", 10); err != nil || !verification.CacheHit || queries.Load() != 1 {
		t.Fatalf("cached read: hit=%v err=%v calls=%d", verification.CacheHit, err, queries.Load())
	}
	revoked.Store(true)
	events <- &client.ChaincodeEvent{EventName: protocol.RegistryChanged, BlockNumber: 3, TransactionID: "tx",
		Payload: []byte(`{"changes":[{"kind":"grant","id":"G1","status":"REVOKED"}]}`)}
	select {
	case got := <-notices:
		if got.Change.ID != "G1" || got.Block != 3 {
			t.Fatalf("notice = %+v", got)
		}
		if recent := cache.Events(); len(recent) != 1 || recent[0] != got {
			t.Fatalf("event not published with invalidation: %+v", recent)
		}
	case <-time.After(time.Second):
		t.Fatal("event was not processed")
	}
	if verification, err := cache.Verify(ctx, "G2", 10); protocol.CodeOf(err) != protocol.AncestorInactive || verification.CacheHit || verification.ObservedBlock != 3 {
		t.Fatalf("revoked read: hit=%v err=%v", verification.CacheHit, err)
	}
	revoked.Store(false)
	if verification, err := cache.Verify(ctx, "G2", 10); err != nil || verification.CacheHit {
		t.Fatalf("refill: hit=%v err=%v", verification.CacheHit, err)
	}
	close(events)
	await(t, func() bool { return !cache.Live() })
	if len(cache.Events()) != 1 {
		t.Fatal("disconnect discarded event observations")
	}
	revoked.Store(true)
	if verification, err := cache.Verify(ctx, "G2", 10); protocol.CodeOf(err) != protocol.AncestorInactive || verification.CacheHit || resets.Load() < 3 {
		t.Fatalf("disconnected read: hit=%v err=%v resets=%d", verification.CacheHit, err, resets.Load())
	}
	cancel()
	<-stopped
}

func TestRecentChangesAreBoundedSnapshots(t *testing.T) {
	cache := NewCachedRegistry(nil, 1, nil)
	for block := uint64(1); block <= recentChangeLimit+2; block++ {
		cache.observe(&client.ChaincodeEvent{BlockNumber: block, TransactionID: "tx",
			Payload: []byte(`{"changes":[{"kind":"grant","id":"G1","status":"REVOKED"}]}`)})
	}
	notices := cache.Events()
	if len(notices) != recentChangeLimit {
		t.Fatalf("retained %d notices, want %d", len(notices), recentChangeLimit)
	}
	for i, notice := range notices {
		if notice.Block != uint64(i+3) || notice.Received.IsZero() {
			t.Fatalf("notice %d = %+v", i, notice)
		}
	}
	notices[0].Block = 0
	if cache.Events()[0].Block != 3 {
		t.Fatal("mutating a snapshot changed the event log")
	}
}

func TestInvalidationDuringSnapshotDoesNotRefillCache(t *testing.T) {
	var queries atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	source := sourceFunc(func(context.Context, string, int64) (protocol.VerifiedChainSnapshot, error) {
		if queries.Add(1) == 1 {
			close(entered)
			<-release
		}
		return protocol.VerifiedChainSnapshot{ValidUntil: 100}, nil
	})
	cache := NewCachedRegistry(source, 1, nil)
	cache.reset(true)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		cache.Verify(t.Context(), "G2", 5)
	}()
	<-entered
	cache.reset(true)
	close(release)
	<-finished
	if verification, err := cache.Verify(t.Context(), "G2", 5); err != nil || verification.CacheHit || queries.Load() != 2 {
		t.Fatalf("cache refilled across invalidation: hit=%v err=%v calls=%d", verification.CacheHit, err, queries.Load())
	}
	if verification, _ := cache.Verify(t.Context(), "G2", 100); verification.CacheHit {
		t.Fatal("snapshot hit at its expiration")
	}
}

func await(t *testing.T, ready func() bool) {
	t.Helper()
	until := time.Now().Add(time.Second)
	for !ready() {
		if time.Now().After(until) {
			t.Fatal("cache did not enter expected state")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestLRUAfterReconnect(t *testing.T) {
	source := sourceFunc(func(context.Context, string, int64) (protocol.VerifiedChainSnapshot, error) {
		return protocol.VerifiedChainSnapshot{ValidUntil: 99}, nil
	})
	cache := NewCachedRegistry(source, 2, nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var attempts atomic.Int32
	live := make(chan *client.ChaincodeEvent)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		cache.listen(ctx, func(context.Context, uint64) (<-chan *client.ChaincodeEvent, error) {
			if attempts.Add(1) == 1 {
				dead := make(chan *client.ChaincodeEvent)
				close(dead)
				return dead, nil
			}
			return live, nil
		}, nil, time.Millisecond)
	}()
	await(t, func() bool { return attempts.Load() > 1 })
	if cache.Live() {
		t.Fatal("empty stream became live")
	}
	live <- &client.ChaincodeEvent{EventName: protocol.RegistryChanged, Payload: []byte(`{"changes":[]}`)}
	await(t, cache.Live)
	for _, step := range []struct {
		id  string
		hit bool
	}{{"a", false}, {"b", false}, {"a", true}, {"c", false}, {"b", false}} {
		read, err := cache.Verify(ctx, step.id, 10)
		if err != nil || read.CacheHit != step.hit {
			t.Fatalf("lookup %s: hit=%v err=%v", step.id, read.CacheHit, err)
		}
	}
	cancel()
	<-finished
}
