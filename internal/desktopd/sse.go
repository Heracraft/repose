package desktopd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	sseClientBuffer   = 128
	sseKeepaliveEvery = 15 * time.Second
)

var (
	sseConnectedFrame = []byte(": connected\n\n")
	sseKeepaliveFrame = []byte(": keepalive\n\n")
)

type sseFrame struct {
	raw []byte
}

type sseSubscriber struct {
	machineFilter string // optional slug/id; only filters workspace_event
	ch            chan sseFrame
	dropped       atomic.Bool
}

// EventHub fans out desktop daemon SSE events to connected clients with bounded
// per-subscriber queues, monotonic IDs, 15s keepalives, and clean teardown.
type EventHub struct {
	mu      sync.RWMutex
	clients map[*sseSubscriber]struct{}
	closed  bool
	nextID  atomic.Int64
}

func NewEventHub() *EventHub {
	return &EventHub{
		clients: make(map[*sseSubscriber]struct{}),
	}
}

// Publish broadcasts an event to all matching subscribers without blocking.
// Slow subscribers have frames dropped and receive a resync.required signal.
func (h *EventHub) Publish(eventType, machine string, payload any) {
	id := h.nextID.Add(1)

	h.mu.RLock()
	if h.closed || len(h.clients) == 0 {
		h.mu.RUnlock()
		return
	}
	h.mu.RUnlock()

	env := SSEEnvelope{
		Type:      eventType,
		Timestamp: nowRFC3339(),
		Machine:   machine,
		Payload:   payload,
	}
	b, err := json.Marshal(env)
	if err != nil {
		return
	}
	var buf bytes.Buffer
	buf.Grow(32 + len(eventType) + len(b))
	buf.WriteString("id: ")
	buf.WriteString(strconv.FormatInt(id, 10))
	buf.WriteString("\nevent: ")
	buf.WriteString(eventType)
	buf.WriteString("\ndata: ")
	buf.Write(b)
	buf.WriteString("\n\n")
	frame := sseFrame{raw: buf.Bytes()}

	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.closed {
		return
	}
	for sub := range h.clients {
		if eventType == "workspace_event" && sub.machineFilter != "" && !strings.EqualFold(sub.machineFilter, machine) {
			continue
		}
		select {
		case sub.ch <- frame:
		default:
			sub.dropped.Store(true)
		}
	}
}

// Subscribe registers a subscriber and returns its channel and unsubscribe func.
func (h *EventHub) subscribe(machineFilter string) (*sseSubscriber, func()) {
	sub := &sseSubscriber{
		machineFilter: strings.TrimSpace(machineFilter),
		ch:            make(chan sseFrame, sseClientBuffer),
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		close(sub.ch)
		return sub, func() {}
	}
	h.clients[sub] = struct{}{}
	h.mu.Unlock()

	var once sync.Once
	unsub := func() {
		once.Do(func() {
			h.mu.Lock()
			if _, ok := h.clients[sub]; ok {
				delete(h.clients, sub)
				close(sub.ch)
			}
			h.mu.Unlock()
		})
	}
	return sub, unsub
}

// ClientCount returns the number of active SSE subscribers.
func (h *EventHub) ClientCount() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.clients)
}

// Close disconnects all subscribers cleanly.
func (h *EventHub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.closed = true
	for sub := range h.clients {
		delete(h.clients, sub)
		close(sub.ch)
	}
}

// ServeHTTP handles GET /desktop/v1/events.
func (h *EventHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal", "Streaming is not supported.", nil)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	machineFilter := strings.TrimSpace(r.URL.Query().Get("machine"))
	sub, unsub := h.subscribe(machineFilter)
	defer unsub()

	// Flush initial comment so clients immediately observe open stream headers.
	_, _ = w.Write(sseConnectedFrame)
	flusher.Flush()

	ticker := time.NewTicker(sseKeepaliveEvery)
	defer ticker.Stop()

	ctx := r.Context()
	for {
		if sub.dropped.Swap(false) {
			resync := SSEEnvelope{
				Type:      "resync.required",
				Timestamp: nowRFC3339(),
				Payload:   map[string]any{"reason": "slow_consumer"},
			}
			if b, err := json.Marshal(resync); err == nil {
				_, _ = fmt.Fprintf(w, "id: %d\nevent: resync.required\ndata: %s\n\n", h.nextID.Add(1), b)
				flusher.Flush()
			}
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := w.Write(sseKeepaliveFrame); err != nil {
				return
			}
			flusher.Flush()
		case frame, open := <-sub.ch:
			if !open {
				return
			}
			if _, err := w.Write(frame.raw); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
