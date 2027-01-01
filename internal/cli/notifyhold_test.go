//go:build !desktopd

package cli

import (
	"strings"
	"testing"
)

// TestNotSent (I-1280): `repose events` says why a notification went
// nowhere, and says nothing for every other row.
func TestNotSent(t *testing.T) {
	for _, c := range []struct {
		name string
		in   map[string]string
		want string
	}{
		{"no delivery queued", nil, ""},
		{"empty", map[string]string{}, ""},
		{"sent", map[string]string{"gchat": "2026-11-17T13:40:22Z"}, ""},
		{"failed on its own", map[string]string{"ntfy": "failed: the server answered 403"}, ""},
		{"sent on one channel", map[string]string{"gchat": "2026-11-17T13:40:22Z", "email": "dropped: resolved"}, ""},
		{"dropped", map[string]string{"gchat": "dropped: resolved"}, "not sent: it was over by then"},
	} {
		if got := notSent(c.in); got != c.want {
			t.Fatalf("%s: notSent = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestEventLineSaysWhyNothingWasSent (I-1280): the phrase lands on the
// row, after the agent's link.
func TestEventLineSaysWhyNothingWasSent(t *testing.T) {
	ev := Event{Kind: "agent_question", Agent: "claude", Summary: "deploy?",
		Link:      &EventLink{URL: "https://example.com/app"},
		Delivered: map[string]string{"gchat": "dropped: resolved"}}
	line := eventLine(ev, eventsWidths{})
	if !strings.Contains(line, "https://example.com/app  (not sent: it was over by then)") {
		t.Fatalf("event line: %q", line)
	}
	ev.Delivered = map[string]string{"gchat": "2026-11-17T13:40:22Z"}
	if line := eventLine(ev, eventsWidths{}); strings.Contains(line, "not sent") {
		t.Fatalf("a sent row says so: %q", line)
	}
}
