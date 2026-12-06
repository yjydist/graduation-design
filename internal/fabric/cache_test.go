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
	await(t, cache.Live)
	if _, hit, err := cache.Verify(ctx, "G2", 10); err != nil || hit {
		t.Fatalf("first read: hit=%v err=%v", hit, err)
	}
	if _, hit, err := cache.Verify(ctx, "G2", 10); err != nil || !hit || queries.Load() != 1 {
		t.Fatalf("cached read: hit=%v err=%v calls=%d", hit, err, queries.Load())
	}
	revoked.Store(true)
	events <- &client.ChaincodeEvent{EventName: protocol.RegistryChanged, BlockNumber: 3, TransactionID: "tx",
		Payload: []byte(`{"changes":[{"kind":"grant","id":"G1","status":"REVOKED"}]}`)}
	select {
	case got := <-notices:
		if got.Change.ID != "G1" || got.Block != 3 {
			t.Fatalf("notice = %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("event was not processed")
	}
	if _, hit, err := cache.Verify(ctx, "G2", 10); protocol.CodeOf(err) != protocol.AncestorInactive || hit {
		t.Fatalf("revoked read: hit=%v err=%v", hit, err)
	}
	revoked.Store(false)
	if _, hit, err := cache.Verify(ctx, "G2", 10); err != nil || hit {
		t.Fatalf("refill: hit=%v err=%v", hit, err)
	}
	close(events)
	await(t, func() bool { return !cache.Live() })
	revoked.Store(true)
	if _, hit, err := cache.Verify(ctx, "G2", 10); protocol.CodeOf(err) != protocol.AncestorInactive || hit || resets.Load() < 3 {
		t.Fatalf("disconnected read: hit=%v err=%v resets=%d", hit, err, resets.Load())
	}
	cancel()
	<-stopped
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
	if _, hit, err := cache.Verify(t.Context(), "G2", 5); err != nil || hit || queries.Load() != 2 {
		t.Fatalf("cache refilled across invalidation: hit=%v err=%v calls=%d", hit, err, queries.Load())
	}
	if _, hit, _ := cache.Verify(t.Context(), "G2", 100); hit {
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
