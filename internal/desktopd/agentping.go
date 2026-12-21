package desktopd

import (
	"context"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/cli"
)

// An agent that runs `repose-notify` is telling the owner something, so the
// desktop app shows it as an OS notification, attached or away (DECISIONS
// I-2617). The api already holds each ping as an agent_message or agent_done
// event (a finished turn is `completed`, which is not shown); this watcher
// reads the events of the running machines and publishes the new pings. The body is the text the agent wrote and nothing else, and
// it is never logged.

const (
	agentPingPollInterval = 10 * time.Second
	agentPingMaxSeen      = 512
	agentPingMaxBody      = 400
)

// agentPingWatcher remembers, per project, where its reading stopped.
type agentPingWatcher struct {
	since map[string]time.Time // project id -> time of the newest event read; present once the project is primed
	seen  map[string]struct{}  // event ids already read
	order []string             // seen ids, oldest first, for the cap
}

func newAgentPingWatcher() *agentPingWatcher {
	return &agentPingWatcher{since: map[string]time.Time{}, seen: map[string]struct{}{}}
}

// primed says whether project id has been read once.
func (w *agentPingWatcher) primed(id string) bool {
	_, ok := w.since[id]
	return ok
}

// collect reads evs, the api's newest-first list for project p, and returns
// the notifications for its new pings, oldest first. The first read of a
// project returns none: it only marks what is already there, so old pings
// never show and the reading follows the api's clock, not this computer's.
func (w *agentPingWatcher) collect(p cli.Project, evs []cli.Event) []DesktopNotification {
	first := !w.primed(p.ID)
	if first {
		w.since[p.ID] = time.Time{}
	}
	var out []DesktopNotification
	for i := len(evs) - 1; i >= 0; i-- {
		ev := evs[i]
		if ev.TS.After(w.since[p.ID]) {
			w.since[p.ID] = ev.TS
		}
		if ev.ID == "" {
			continue
		}
		if _, dup := w.seen[ev.ID]; dup {
			continue
		}
		w.seen[ev.ID] = struct{}{}
		w.order = append(w.order, ev.ID)
		if len(w.order) > agentPingMaxSeen {
			delete(w.seen, w.order[0])
			w.order = w.order[1:]
		}
		if first || (ev.Kind != "agent_message" && ev.Kind != "agent_done") {
			continue
		}
		body := strings.TrimSpace(ev.Summary)
		if r := []rune(body); len(r) > agentPingMaxBody {
			body = string(r[:agentPingMaxBody-1]) + "…"
		}
		title := p.Slug
		if ev.Agent != "" {
			title += " · " + ev.Agent
		}
		out = append(out, DesktopNotification{
			ID: ev.ID, Kind: "agent_ping", Title: title, Body: body,
			Machine: p.Slug, Urgency: "normal", CreatedAt: ev.TS.UTC().Format(time.RFC3339),
		})
	}
	return out
}

// sinceParam is the since= value for project id: empty until an event has
// been read, which asks the api for its newest events.
func (w *agentPingWatcher) sinceParam(id string) string {
	t := w.since[id]
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// forget drops the projects that are gone from the account.
func (w *agentPingWatcher) forget(keep map[string]bool) {
	for id := range w.since {
		if !keep[id] {
			delete(w.since, id)
		}
	}
}

// runAgentPingWatcher polls until the backend closes.
func (c *cloudBackend) runAgentPingWatcher() {
	w := newAgentPingWatcher()
	ticker := time.NewTicker(agentPingPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-ticker.C:
			c.pollAgentPings(w)
		}
	}
}

// pollAgentPings reads the project list the fleet view already keeps. Each
// project is read once when it is first seen, in any state; after that only
// a machine that runs is read, since no other machine has an agent that can
// ping.
func (c *cloudBackend) pollAgentPings(w *agentPingWatcher) {
	env, source := c.getEnv()
	if env == nil || env.Client == nil || source == "none" {
		return
	}
	c.cacheMu.RLock()
	projects := append([]cli.Project(nil), c.cachedProjects...)
	c.cacheMu.RUnlock()
	if len(projects) == 0 {
		return // not loaded yet, or signed out: keep the cursors
	}

	keep := make(map[string]bool, len(projects))
	for _, p := range projects {
		keep[p.ID] = true
		if w.primed(p.ID) && (p.State != "running" || p.Resting != nil) {
			continue
		}
		ctx, cancel := context.WithTimeout(c.ctx, cloudMetadataTimeout)
		evs, err := env.Client.ListEvents(ctx, p.ID, w.sinceParam(p.ID))
		cancel()
		if err != nil {
			continue // the next tick reads from the same place
		}
		for _, n := range w.collect(p, evs) {
			c.hub.Publish("notification", p.Slug, n)
		}
	}
	w.forget(keep)
}
