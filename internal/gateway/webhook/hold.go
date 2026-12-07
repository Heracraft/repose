package webhook

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// A trigger's delivery to a machine that is stopped (with --start) or on
// its way up is held here and run once the machine is up (DECISIONS
// I-2014, ENG-401). Before, the edge started the machine, answered 503
// and kept nothing, so an event from a sender that does not retry
// (GitHub) was lost and the machine ran with nothing to do.
//
// Only a trigger's route is held. Its receiver is guestd's, whose answer
// is a 202 the edge can give now; an app's reply is the provider's
// answer, and a held delivery could not carry it back.
const (
	// HoldPollDefault is how often a held delivery looks for its machine.
	HoldPollDefault = 2 * time.Second
	// HoldForDefault is how long it waits. A start takes 12 to 14 s on a
	// cloud host and tens of seconds on a Mac restoring a save; the
	// clock's own fire waits ten minutes, and a held body is memory.
	HoldForDefault = 5 * time.Minute
	// MaxHeld and MaxHeldPerProject bound the memory: 64 bodies at the
	// 1 MiB cap is 64 MiB. A delivery past either cap gets the old 503.
	MaxHeld           = 64
	MaxHeldPerProject = 8
)

// holds counts the deliveries waiting, in all and per project.
type holds struct {
	mu    sync.Mutex
	total int
	per   map[string]int
}

func newHolds() *holds { return &holds{per: map[string]int{}} }

func (c *holds) acquire(projectID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.total >= MaxHeld || c.per[projectID] >= MaxHeldPerProject {
		return false
	}
	c.total++
	c.per[projectID]++
	return true
}

func (c *holds) release(projectID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.total--
	if c.per[projectID]--; c.per[projectID] <= 0 {
		delete(c.per, projectID)
	}
}

// Held is how many deliveries wait now.
func (h *Handler) Held() int {
	h.holds.mu.Lock()
	defer h.holds.mu.Unlock()
	return h.holds.total
}

func (h *Handler) holdPoll() time.Duration {
	if h.cfg.HoldPoll > 0 {
		return h.cfg.HoldPoll
	}
	return HoldPollDefault
}

func (h *Handler) holdFor() time.Duration {
	if h.cfg.HoldFor > 0 {
		return h.cfg.HoldFor
	}
	return HoldForDefault
}

func (h *Handler) baseCtx() context.Context {
	h.baseMu.Lock()
	defer h.baseMu.Unlock()
	if h.base != nil {
		return h.base
	}
	return context.Background()
}

// hold reads the delivery into memory, answers the sender 202 and runs
// the delivery once the machine is up. false is a delivery it could not
// hold (a cap, or a body it could not read), which the caller answers as
// before.
func (h *Handler) hold(w http.ResponseWriter, r *http.Request, d *delivery, route Route, rest string) bool {
	if !h.holds.acquire(route.ProjectID) {
		return false
	}
	body, n, err := h.requestBody(r)
	var b []byte
	if err == nil && body != nil {
		b, err = io.ReadAll(body)
	}
	if err != nil {
		h.holds.release(route.ProjectID)
		if errors.Is(err, errTooLarge) {
			h.refuse(w, d, http.StatusRequestEntityTooLarge, "too_large", "repose: a webhook body is at most 1 MiB", 0)
			return true
		}
		return false
	}
	held := r.Clone(context.Background())
	held.Body = io.NopCloser(bytes.NewReader(b))
	held.ContentLength = int64(len(b))
	d.bytesIn = n
	// `started` is the word the api already knows for "the machine is
	// coming up for this delivery"; it writes no skipped run.
	h.refuse(w, d, http.StatusAccepted, "started", "repose: the machine is starting; this event runs when it is up", 0)
	h.cfg.Log.Info("webhook delivery held for a starting machine", "event", "webhook_held",
		"project_id", route.ProjectID, "route_id", route.RouteID)
	go h.deliverHeld(held, route, rest, d.prefix)
	return true
}

// deliverHeld waits for the machine to run and delivers r to it, once.
// Its record is a second delivery on the route: the receiver's own
// answer once it ran, or what kept it from running, which for a trigger
// becomes the skipped run its owner reads.
func (h *Handler) deliverHeld(r *http.Request, route Route, rest, prefix string) {
	defer h.holds.release(route.ProjectID)
	ctx, cancel := context.WithTimeout(h.baseCtx(), h.holdFor())
	defer cancel()
	d := &delivery{routeID: route.RouteID, project: route.ProjectID, prefix: prefix, bytesIn: r.ContentLength, held: true}
	status, outcome := http.StatusServiceUnavailable, "stopped"
	tick := time.NewTimer(h.holdPoll())
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			d.started, d.status, d.outcome = h.clock(), status, outcome
			h.finish(d)
			return
		case <-tick.C:
		}
		tick.Reset(h.holdPoll())
		// A route removed or rotated while it waited is not delivered:
		// its owner took the URL back.
		if cur, found := h.cfg.Table.Lookup(strings.ToLower(route.TokenHash)); found != Found || cur.RouteID != route.RouteID {
			d.started, d.status, d.outcome = h.clock(), http.StatusGone, "gone"
			h.finish(d)
			return
		}
		h.states.invalidate(route.ProjectID)
		st, err := h.states.lookup(ctx, h.cfg.API, route.ProjectID)
		if err != nil {
			status, outcome = http.StatusServiceUnavailable, "unavailable"
			continue
		}
		switch {
		case st.State == "running" && st.GuestIP != "":
		case st.State == "stopped":
			// Still stopped: the start's op has not begun, or it failed.
			status, outcome = http.StatusServiceUnavailable, "stopped"
			continue
		default:
			status, outcome = http.StatusServiceUnavailable, "unavailable"
			continue
		}
		if st.Resting {
			if err := h.cfg.API.WebhookWake(ctx, route.ProjectID); err != nil {
				status, outcome = http.StatusServiceUnavailable, "wake_failed"
				continue
			}
		}
		conn, err := h.cfg.Dial.DialGuestPort(ctx, route.ProjectID, st.Login, st.GuestIP, route.Port)
		if err != nil {
			// sshd or guestd's receiver is not up yet.
			status, outcome = http.StatusBadGateway, "no_listener"
			continue
		}
		d.started = h.clock()
		h.exchange(discardWriter{h: http.Header{}}, r.WithContext(ctx), d, route, conn, rest, "delivered")
		return
	}
}

// discardWriter takes a held delivery's reply: its sender was answered
// when the delivery was held.
type discardWriter struct{ h http.Header }

func (w discardWriter) Header() http.Header         { return w.h }
func (w discardWriter) Write(b []byte) (int, error) { return len(b), nil }
func (w discardWriter) WriteHeader(int)             {}
