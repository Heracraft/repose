package workspace

import (
	"strings"
	"sync"
	"time"
)

// Coalescer runs one computation per key at a time and serves its cached result
// for ttl. Stale entries (>10*ttl) are evicted opportunistically on Do so the
// map stays bounded.
type Coalescer struct {
	ttl time.Duration

	mu      sync.Mutex
	entries map[string]*coalesceEntry
}

type coalesceEntry struct {
	done  chan struct{}
	val   any
	at    time.Time
	valid bool
}

func NewCoalescer(ttl time.Duration) *Coalescer {
	return &Coalescer{
		ttl:     ttl,
		entries: make(map[string]*coalesceEntry),
	}
}

// Do returns a fresh cached value for key, joins an in-flight computation, or
// executes fn. Setting force=true bypasses a fresh cached value while still
// joining an in-flight call.
func (c *Coalescer) Do(key string, force bool, fn func() any) any {
	c.mu.Lock()
	now := time.Now()
	for k, e := range c.entries {
		if e.valid && now.Sub(e.at) > 10*c.ttl {
			delete(c.entries, k)
		}
	}
	if e, ok := c.entries[key]; ok {
		if !e.valid {
			c.mu.Unlock()
			<-e.done
			return e.val
		}
		if !force && now.Sub(e.at) < c.ttl {
			c.mu.Unlock()
			return e.val
		}
	}
	e := &coalesceEntry{done: make(chan struct{})}
	c.entries[key] = e
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		e.at = time.Now()
		e.valid = true
		c.mu.Unlock()
		close(e.done)
	}()

	e.val = fn()
	return e.val
}

// Forget removes cached entries matching prefix so the next call recomputes.
func (c *Coalescer) Forget(prefix string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, e := range c.entries {
		if e.valid && strings.HasPrefix(k, prefix) {
			delete(c.entries, k)
		}
	}
}
