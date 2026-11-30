package api

import (
	"net/http"
	"regexp"
	"time"
)

// The agent relay's machine switch and count (DECISIONS I-1786), as the
// api answers them: GET and PUT /projects/:id/relay {on, messages_24h}.
// The count is the last day's agent_prompted events whose sender is an
// agent ("AGENT [NAME ](aHEX)"), never the owner's says.

var relaySender = regexp.MustCompile(`^(claude|codex|opencode|gemini|agy|pi) (.+ )?\(a[0-9a-f]{6,16}\)$`)

func (f *Fake) relayState(p *project) map[string]any {
	n := 0
	since := f.now().Add(-24 * time.Hour)
	for _, e := range p.events {
		if e.Kind == "agent_prompted" && e.TS.After(since) && relaySender.MatchString(e.Summary) {
			n++
		}
	}
	return map[string]any{"on": !p.relayOff, "messages_24h": n}
}

// noRelay is the api's refusal for a machine on the NixOS base, which
// has no relay.
func noRelay(p *project) *apiError {
	return errf("conflict", "there is no agent relay on %s, which runs the NixOS base", p.Slug).withDetail(map[string]any{"reason": "no_relay"})
}

func (f *Fake) getRelay(w http.ResponseWriter, r *http.Request) *apiError {
	p, e := f.project(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	if p.GuestRuntime != "erofs" {
		return noRelay(p)
	}
	writeJSON(w, http.StatusOK, f.relayState(p))
	return nil
}

func (f *Fake) putRelay(w http.ResponseWriter, r *http.Request) *apiError {
	p, e := f.project(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	if p.GuestRuntime != "erofs" {
		return noRelay(p)
	}
	var body struct {
		On *bool `json:"on"`
	}
	if e := decodeBody(r, &body, false); e != nil {
		return e
	}
	if body.On == nil {
		return invalid("on is required: true or false")
	}
	p.relayOff = !*body.On
	writeJSON(w, http.StatusOK, f.relayState(p))
	return nil
}

// AddRelayDelivery records one delivery an agent sent on project id, as
// the machine's agent_prompted event (tests and the dashboard's fake).
func (f *Fake) AddRelayDelivery(id, sender string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.projects[id]
	if p == nil {
		return
	}
	p.events = append(p.events, &Event{ID: f.nextID(), TS: f.now(), Kind: "agent_prompted", Agent: "claude", Summary: sender, Source: "host"})
}

// SetGuestRuntime sets a project's runtime, nix or erofs (tests).
func (f *Fake) SetGuestRuntime(id, runtime string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p := f.projects[id]; p != nil {
		p.GuestRuntime = runtime
	}
}
