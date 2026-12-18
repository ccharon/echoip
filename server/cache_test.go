package server

import (
	"context"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCacheCapacity(t *testing.T) {
	tests := []struct {
		addCount, capacity, size int
		evictions                uint64
	}{
		{1, 0, 0, 0},
		{1, 2, 1, 0},
		{2, 2, 2, 0},
		{3, 2, 2, 1},
		{10, 5, 5, 5},
	}
	for i, tt := range tests {
		c := NewCache(tt.capacity)
		var responses []Response
		for i := range tt.addCount {
			ip := netip.MustParseAddr(fmt.Sprintf("192.0.2.%d", i))
			r := Response{IP: ip}
			responses = append(responses, r)
			c.set(c.generation(), ip, r)
		}
		if got := len(c.entries); got != tt.size {
			t.Errorf("#%d: len(entries) = %d, want %d", i, got, tt.size)
		}
		if got := c.evictions; got != tt.evictions {
			t.Errorf("#%d: evictions = %d, want %d", i, got, tt.evictions)
		}
		if tt.capacity > 0 && tt.addCount > tt.capacity && tt.capacity == tt.size {
			lastAdded := responses[tt.addCount-1]
			if _, ok := c.get(lastAdded.IP); !ok {
				t.Errorf("#%d: Get(%s) = (_, %t), want (_, %t)", i, lastAdded.IP.String(), ok, !ok)
			}
			firstAdded := responses[0]
			if _, ok := c.get(firstAdded.IP); ok {
				t.Errorf("#%d: Get(%s) = (_, %t), want (_, %t)", i, firstAdded.IP.String(), ok, !ok)
			}
		}
	}
}

func TestCacheDuplicate(t *testing.T) {
	c := NewCache(10)
	ip := netip.MustParseAddr("192.0.2.1")
	response := Response{IP: ip}
	c.set(c.generation(), ip, response)
	c.set(c.generation(), ip, response)
	want := 1
	if got := len(c.entries); got != want {
		t.Errorf("want %d entries, got %d", want, got)
	}
	if got := c.values.Len(); got != want {
		t.Errorf("want %d values, got %d", want, got)
	}
}

func TestCacheEvictions(t *testing.T) {
	c := NewCache(10)
	for i := 1; i <= 20; i++ {
		ip := netip.MustParseAddr(fmt.Sprintf("192.0.2.%d", i))
		r := Response{IP: ip}
		c.set(c.generation(), ip, r)
	}
	if got, want := len(c.entries), 10; got != want {
		t.Errorf("want %d entries, got %d", want, got)
	}
	if got, want := c.evictions, uint64(10); got != want {
		t.Errorf("want %d evictions, got %d", want, got)
	}
}

func TestCacheClear(t *testing.T) {
	c := NewCache(10)
	ip := netip.MustParseAddr("127.0.0.1")
	c.set(c.generation(), ip, Response{IP: ip})

	c.Clear()

	if _, ok := c.get(ip); ok {
		t.Error("expected the entry to be gone")
	}
	if got := c.stats().Size; got != 0 {
		t.Errorf("Expected size 0, got %d", got)
	}

	// The cache stays usable.
	c.set(c.generation(), ip, Response{IP: ip})
	if _, ok := c.get(ip); !ok {
		t.Error("expected the entry to be cached again")
	}
}

func TestCacheKeyUnmapsIPv4(t *testing.T) {
	c := NewCache(10)
	addr := netip.MustParseAddr("192.0.2.1")
	c.set(c.generation(), addr, Response{IP: addr})

	// The mapped form is a different netip.Addr, so callers must unmap before
	// they reach the cache. ipFromRequest does that.
	mapped := netip.AddrFrom16(addr.As16())
	if _, ok := c.get(mapped); ok {
		t.Error("expected the mapped form to miss")
	}
	if _, ok := c.get(mapped.Unmap()); !ok {
		t.Error("expected the unmapped form to hit")
	}
}

func TestCacheOverwriteDoesNotEvict(t *testing.T) {
	c := NewCache(2)
	first := netip.MustParseAddr("192.0.2.1")
	second := netip.MustParseAddr("192.0.2.2")
	c.set(c.generation(), first, Response{IP: first})
	c.set(c.generation(), second, Response{IP: second})

	c.set(c.generation(), second, Response{IP: second})

	if _, ok := c.get(first); !ok {
		t.Error("expected the older entry to survive overwriting the newer one")
	}
	if got, want := c.evictions, uint64(0); got != want {
		t.Errorf("want %d evictions, got %d", want, got)
	}
}

func TestCacheDisabled(t *testing.T) {
	c := NewCache(0)
	ip := netip.MustParseAddr("192.0.2.1")

	c.set(c.generation(), ip, Response{IP: ip})

	if _, ok := c.get(ip); ok {
		t.Error("expected a disabled cache to keep nothing")
	}
}

// A read has to spare its entry from the next eviction, which is the whole
// difference between this cache and one that drops in insertion order.
func TestCacheEvictsLeastRecentlyRead(t *testing.T) {
	c := NewCache(3)

	a := netip.MustParseAddr("192.0.2.1")
	b := netip.MustParseAddr("192.0.2.2")
	d := netip.MustParseAddr("192.0.2.3")
	e := netip.MustParseAddr("192.0.2.4")

	for _, addr := range []netip.Addr{a, b, d} {
		c.set(c.generation(), addr, Response{IP: addr})
	}

	// a is the oldest by insertion. Reading it makes b the oldest by use.
	if _, ok := c.get(a); !ok {
		t.Fatal("expected a to be cached")
	}

	c.set(c.generation(), e, Response{IP: e})

	if _, ok := c.get(a); !ok {
		t.Error("a was read last and must have survived")
	}
	if _, ok := c.get(b); ok {
		t.Error("b was read longest ago and must have been evicted")
	}
	if got, want := c.evictions, uint64(1); got != want {
		t.Errorf("evictions = %d, want %d", got, want)
	}
}

// A capacity of zero is the documented way to switch the cache off, so it is
// valid rather than refused.
func TestCacheZeroCapacityIsValid(t *testing.T) {
	c := NewCache(0)
	if got := c.stats().Capacity; got != 0 {
		t.Errorf("Expected capacity 0, got %d", got)
	}

	if c = NewCache(-1); c.stats().Capacity != 0 {
		t.Errorf("Expected a negative capacity to count as 0, got %d", c.stats().Capacity)
	}
}

func TestCacheSetAfterClear(t *testing.T) {
	c := NewCache(10)
	ip := netip.MustParseAddr("127.0.0.1")
	gen := c.generation()

	c.Clear()
	c.set(gen, ip, Response{IP: ip})

	if _, ok := c.get(ip); ok {
		t.Error("expected a response from before the Clear to be dropped")
	}

	c.set(c.generation(), ip, Response{IP: ip})
	if _, ok := c.get(ip); !ok {
		t.Error("expected a response from after the Clear to be stored")
	}
}

// The log line counts the evictions since the previous one, so a quiet hour
// reads as zero however busy the cache was before.
func TestCacheLogStats(t *testing.T) {
	logged := captureLog(t)
	c := NewCache(2)
	for i := 1; i <= 5; i++ {
		ip := netip.MustParseAddr(fmt.Sprintf("192.0.2.%d", i))
		c.set(c.generation(), ip, Response{IP: ip})
	}

	last := c.logStats(0)
	if last != 3 {
		t.Errorf("logStats returned %d, want 3", last)
	}
	c.logStats(last)

	lines := strings.Split(strings.TrimSpace(logged.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 lines, got %q", logged.String())
	}
	for i, want := range []string{"size=2 capacity=2 evictions=3", "size=2 capacity=2 evictions=0"} {
		if !strings.Contains(lines[i], want) {
			t.Errorf("line %d = %q, want it to contain %q", i, lines[i], want)
		}
	}
}

// A reload clears the cache without counting the dropped entries, so the next
// line only counts what was evicted after it.
func TestCacheLogStatsAcrossClear(t *testing.T) {
	logged := captureLog(t)
	c := NewCache(2)
	fill := func(from, to int) {
		for i := from; i <= to; i++ {
			ip := netip.MustParseAddr(fmt.Sprintf("192.0.2.%d", i))
			c.set(c.generation(), ip, Response{IP: ip})
		}
	}

	fill(1, 5)
	last := c.logStats(0)
	c.Clear()
	fill(6, 8)
	if got := c.logStats(last); got != 4 {
		t.Errorf("logStats returned %d, want 4", got)
	}
	if want := "size=2 capacity=2 evictions=1"; !strings.Contains(logged.String(), want) {
		t.Errorf("log %q, want a line with %q", logged.String(), want)
	}
}

// lockedWriter lets the test read what a goroutine logs.
type lockedWriter struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *lockedWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// LogStats keeps logging at its interval and returns once ctx is done.
func TestCacheLogStatsLoop(t *testing.T) {
	var w lockedWriter
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&w, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	c := NewCache(2)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		c.LogStats(ctx, time.Millisecond)
		close(done)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for strings.Count(w.String(), "msg=cache") < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("no two lines within 5s, got %q", w.String())
		}
		time.Sleep(time.Millisecond)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("LogStats did not return after cancel")
	}
}
