package fabric

import (
	"container/list"
	"context"
	"sync"
	"time"

	"grad/internal/protocol"

	"github.com/hyperledger/fabric-gateway/pkg/client"
)

type SnapshotSource interface {
	Snapshot(context.Context, string, int64) (protocol.VerifiedChainSnapshot, error)
}

type ChangeNotice struct {
	TxID     string
	Block    uint64
	Received time.Time
	Change   protocol.RegistryChange
}

type cachedSnapshot struct {
	leaf string
	view protocol.VerifiedChainSnapshot
}

type CachedRegistry struct {
	source     SnapshotSource
	capacity   int
	mu         sync.Mutex
	live       bool
	generation uint64
	block      uint64
	items      map[string]*list.Element
	order      list.List
	onReset    func()
}

func NewCachedRegistry(source SnapshotSource, capacity int, onReset func()) *CachedRegistry {
	return &CachedRegistry{source: source, capacity: capacity, items: make(map[string]*list.Element), onReset: onReset}
}

// Verify serves immutable snapshots only while subscribed and within the
// ledger-derived validity window. The boolean reports a snapshot cache hit.
func (c *CachedRegistry) Verify(ctx context.Context, leaf string, now int64) (protocol.VerifiedChainSnapshot, bool, error) {
	c.mu.Lock()
	generation := c.generation
	if entry := c.items[leaf]; c.live && entry != nil {
		view := entry.Value.(cachedSnapshot).view
		if now >= view.ValidFrom && now < view.ValidUntil {
			c.order.MoveToFront(entry)
			c.mu.Unlock()
			return view, true, nil
		}
		delete(c.items, leaf)
		c.order.Remove(entry)
	}
	c.mu.Unlock()

	view, err := c.source.Snapshot(ctx, leaf, now)
	if err != nil {
		return view, false, err
	}
	c.mu.Lock()
	if c.live && generation == c.generation && c.capacity > 0 {
		if entry := c.items[leaf]; entry == nil {
			c.items[leaf] = c.order.PushFront(cachedSnapshot{leaf, view})
			if c.order.Len() > c.capacity {
				old := c.order.Remove(c.order.Back()).(cachedSnapshot)
				delete(c.items, old.leaf)
			}
		}
	}
	c.mu.Unlock()
	return view, false, nil
}

func (c *CachedRegistry) reset(live bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resetLocked(live)
}

func (c *CachedRegistry) resetLocked(live bool) {
	c.live = live
	c.generation++
	clear(c.items)
	c.order.Init()
	if c.onReset != nil {
		c.onReset()
	}
}

func (c *CachedRegistry) Live() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.live
}

// ObservedBlock is the latest registry event block seen by this listener.
func (c *CachedRegistry) ObservedBlock() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.block
}

type subscribe func(context.Context, uint64) (<-chan *client.ChaincodeEvent, error)

// Listen starts at the first block and resumes from the last observed block.
// The replay position is inclusive, so several events in one block cannot be
// lost when the stream fails between two transactions.
func (c *CachedRegistry) Listen(ctx context.Context, peer *Client, notify func(ChangeNotice)) {
	c.listen(ctx, peer.events, notify, 250*time.Millisecond)
}

func (c *CachedRegistry) listen(ctx context.Context, open subscribe, notify func(ChangeNotice), retry time.Duration) {
	defer c.reset(false)
	var from uint64
	for ctx.Err() == nil {
		session, cancel := context.WithCancel(ctx)
		events, err := open(session, from)
		if err == nil {
			c.reset(true)
		stream:
			for {
				select {
				case <-ctx.Done():
					break stream
				case event, ok := <-events:
					if !ok {
						break stream
					}
					from = event.BlockNumber
					if event.EventName != protocol.RegistryChanged {
						continue
					}
					c.mu.Lock()
					c.block = max(c.block, event.BlockNumber)
					c.resetLocked(true)
					c.mu.Unlock()
					if notify != nil {
						var payload protocol.RegistryEvent
						if protocol.Decode(event.Payload, &payload) == nil {
							received := time.Now()
							for _, change := range payload.Changes {
								notify(ChangeNotice{event.TransactionID, event.BlockNumber, received, change})
							}
						}
					}
				}
			}
		}
		c.reset(false)
		cancel()
		timer := time.NewTimer(retry)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
}
