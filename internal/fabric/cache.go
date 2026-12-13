package fabric

import (
	"container/list"
	"context"
	"sync"
	"time"

	"grad/internal/framework"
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

const recentChangeLimit = 256

type cachedSnapshot struct {
	leaf string
	view protocol.VerifiedChainSnapshot
}

type CachedRegistry struct {
	source      SnapshotSource
	capacity    int
	mu          sync.Mutex
	live        bool
	generation  uint64
	block       uint64
	items       map[string]*list.Element
	order       list.List
	onReset     func()
	changes     [recentChangeLimit]ChangeNotice
	nextChange  int
	changeCount int
}

func NewCachedRegistry(source SnapshotSource, capacity int, onReset func()) *CachedRegistry {
	return &CachedRegistry{source: source, capacity: capacity, items: make(map[string]*list.Element), onReset: onReset}
}

// Verify serves immutable snapshots only while subscribed and within the
// ledger-derived validity window.
func (c *CachedRegistry) Verify(ctx context.Context, leaf string, now int64) (framework.VerificationResult, error) {
	c.mu.Lock()
	generation := c.generation
	observedBlock := c.block
	if entry := c.items[leaf]; c.live && entry != nil {
		view := entry.Value.(cachedSnapshot).view
		if now >= view.ValidFrom && now < view.ValidUntil {
			c.order.MoveToFront(entry)
			c.mu.Unlock()
			return framework.VerificationResult{Snapshot: view, CacheHit: true, ObservedBlock: observedBlock}, nil
		}
		delete(c.items, leaf)
		c.order.Remove(entry)
	}
	c.mu.Unlock()

	view, err := c.source.Snapshot(ctx, leaf, now)
	verification := framework.VerificationResult{Snapshot: view, ObservedBlock: observedBlock}
	if err != nil {
		return verification, err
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
	return verification, nil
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

// Events returns a copy of the most recent changes in observation order.
func (c *CachedRegistry) Events() []ChangeNotice {
	c.mu.Lock()
	defer c.mu.Unlock()
	notices := make([]ChangeNotice, c.changeCount)
	first := (c.nextChange + recentChangeLimit - c.changeCount) % recentChangeLimit
	copied := copy(notices, c.changes[first:])
	copy(notices[copied:], c.changes[:c.nextChange])
	return notices
}

func (c *CachedRegistry) observe(event *client.ChaincodeEvent) []ChangeNotice {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.block = max(c.block, event.BlockNumber)
	c.resetLocked(true)
	received := time.Now()
	var payload protocol.RegistryEvent
	if protocol.Decode(event.Payload, &payload) != nil {
		return nil
	}
	notices := make([]ChangeNotice, 0, len(payload.Changes))
	for _, change := range payload.Changes {
		notice := ChangeNotice{TxID: event.TransactionID, Block: event.BlockNumber, Received: received, Change: change}
		c.changes[c.nextChange] = notice
		c.nextChange = (c.nextChange + 1) % recentChangeLimit
		c.changeCount = min(c.changeCount+1, recentChangeLimit)
		notices = append(notices, notice)
	}
	return notices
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
			// A successfully opened channel can already be closed by the peer.
			// Only receipt of a registry event establishes stream liveness.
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
					notices := c.observe(event)
					if notify != nil {
						for _, notice := range notices {
							notify(notice)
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
