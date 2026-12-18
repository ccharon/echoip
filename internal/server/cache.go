package server

import (
	"container/list"
	"context"
	"log/slog"
	"net/netip"
	"sync"
	"time"
)

// Cache keeps responses by address, which saves the reverse lookup. A capacity
// of zero disables it. A full cache drops the entry read longest ago, so a
// client that keeps asking survives any number of one-time visitors.
type Cache struct {
	mu        sync.RWMutex
	capacity  int
	entries   map[netip.Addr]*list.Element
	values    *list.List
	evictions uint64
	// gen counts Clear calls. A response built before a Clear must not be
	// stored after it, or it outlives the database it came from.
	gen uint64
}

// cacheEntry carries its own key, so eviction does not have to read it back
// out of the response.
type cacheEntry struct {
	addr     netip.Addr
	response Response
}

// cacheStats is a snapshot of the cache for the log.
type cacheStats struct {
	Size      int
	Capacity  int
	Evictions uint64
}

// NewCache returns an empty cache. A capacity below zero counts as zero.
func NewCache(capacity int) *Cache {
	if capacity < 0 {
		capacity = 0
	}
	return &Cache{
		capacity: capacity,
		entries:  make(map[netip.Addr]*list.Element),
		values:   list.New(),
	}
}

// generation is read before a lookup and handed to set afterwards.
func (c *Cache) generation() uint64 {
	c.mu.RLock()
	defer c.mu.RUnlock()

	return c.gen
}

// set stores resp for addr, evicting the entry read longest ago when full. It
// drops resp when the cache was cleared since gen was read.
func (c *Cache) set(gen uint64, addr netip.Addr, resp Response) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.capacity == 0 || gen != c.gen {
		return
	}

	if current, ok := c.entries[addr]; ok {
		c.values.Remove(current)
		delete(c.entries, addr)
	}

	c.evict(len(c.entries) - c.capacity + 1)
	c.entries[addr] = c.values.PushBack(&cacheEntry{addr: addr, response: resp})
}

// get takes the write lock, because a hit moves its entry to the back of the
// eviction order.
func (c *Cache) get(addr netip.Addr) (Response, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	el, ok := c.entries[addr]
	if !ok {
		return Response{}, false
	}
	c.values.MoveToBack(el)

	return el.Value.(*cacheEntry).response, true
}

// Clear removes every entry.
func (c *Cache) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.entries = make(map[netip.Addr]*list.Element)
	c.values.Init()
	c.gen++
}

// stats returns the current size, capacity and evictions since the start.
func (c *Cache) stats() cacheStats {
	c.mu.RLock()
	defer c.mu.RUnlock()

	return cacheStats{
		Size:      len(c.entries),
		Capacity:  c.capacity,
		Evictions: c.evictions,
	}
}

// evict drops the n entries that were read longest ago. The caller holds the
// write lock.
func (c *Cache) evict(n int) {
	for el := c.values.Front(); n > 0 && el != nil; n-- {
		next := el.Next()
		delete(c.entries, el.Value.(*cacheEntry).addr)
		c.values.Remove(el)
		el = next
		c.evictions++
	}
}

// LogStats writes the size, capacity and evictions of the cache to the log
// every interval until ctx is done.
func (c *Cache) LogStats(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	var last uint64
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			last = c.logStats(last)
		}
	}
}

// logStats writes one line with the evictions since the count in last, and
// returns the count to pass next time. Evictions that keep up with the
// requests mean the capacity is too small for the traffic.
func (c *Cache) logStats(last uint64) uint64 {
	s := c.stats()
	slog.Info("cache", "size", s.Size, "capacity", s.Capacity, "evictions", s.Evictions-last)
	return s.Evictions
}
