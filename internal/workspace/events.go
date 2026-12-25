package workspace

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

const (
	sseClientBuffer   = 128
	sseHeartbeatEvery = 15 * time.Second
)

type sseClient struct {
	ch      chan WorkspaceEvent
	dropped atomic.Bool
}

// EventBroker fans out typed WorkspaceEvents to connected SSE clients.
// Slow clients drop frames rather than blocking publishers, and receive a
// resync.required signal as soon as queue space opens so UI state never drifts.
type EventBroker struct {
	mu      sync.RWMutex
	clients map[*sseClient]struct{}
	muted   map[string]bool // threads whose events nobody gets now
	closed  bool
}

// mute holds back the events of a thread while its turn is read again. What a
// client missed comes as the whole turn afterwards.
func (b *EventBroker) mute(threadID string, on bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !on {
		delete(b.muted, threadID)
		return
	}
	if b.muted == nil {
		b.muted = make(map[string]bool)
	}
	b.muted[threadID] = true
}

func NewEventBroker() *EventBroker {
	return &EventBroker{
		clients: make(map[*sseClient]struct{}),
	}
}

func (b *EventBroker) subscribeClient() (*sseClient, func()) {
	c := &sseClient{ch: make(chan WorkspaceEvent, sseClientBuffer)}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		close(c.ch)
		return c, func() {}
	}
	b.clients[c] = struct{}{}
	b.mu.Unlock()

	var once sync.Once
	unsub := func() {
		once.Do(func() {
			b.mu.Lock()
			if _, ok := b.clients[c]; ok {
				delete(b.clients, c)
				close(c.ch)
			}
			b.mu.Unlock()
		})
	}
	return c, unsub
}

func (b *EventBroker) Subscribe() (<-chan WorkspaceEvent, func()) {
	c, unsub := b.subscribeClient()
	return c.ch, unsub
}

func (b *EventBroker) ClientCount() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.clients)
}

func (b *EventBroker) Publish(ev WorkspaceEvent) {
	ev = normalizeWorkspaceEvent(ev)
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.closed || b.muted[ev.ThreadID] {
		return
	}
	for c := range b.clients {
		select {
		case c.ch <- ev:
		default:
			// Slow consumer dropped a frame; flag so ServeHTTP notifies it to resync.
			c.dropped.Store(true)
		}
	}
}

func (b *EventBroker) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.closed = true
	for c := range b.clients {
		delete(b.clients, c)
		close(c.ch)
	}
}

func (b *EventBroker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	// Disable write deadline for long-lived SSE connections when supported.
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	client, unsub := b.subscribeClient()
	defer unsub()

	// Send initial comment frame so EventSource transitions to open immediately.
	if _, err := fmt.Fprint(w, ": connected\n\n"); err != nil {
		return
	}
	flusher.Flush()

	heartbeat := time.NewTicker(sseHeartbeatEvery)
	defer heartbeat.Stop()

	writeEvent := func(ev WorkspaceEvent) bool {
		data, err := json.Marshal(ev)
		if err != nil {
			return true
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, data); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case <-heartbeat.C:
			if client.dropped.Swap(false) {
				if !writeEvent(WorkspaceEvent{Type: "resync.required"}) {
					return
				}
				continue
			}
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case ev, ok := <-client.ch:
			if !ok {
				return
			}
			if !writeEvent(ev) {
				return
			}
			if client.dropped.Swap(false) {
				if !writeEvent(WorkspaceEvent{Type: "resync.required"}) {
					return
				}
			}
		}
	}
}
