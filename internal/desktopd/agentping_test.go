package desktopd

import (
	"testing"
	"time"

	"github.com/heracraft/repose/internal/cli"
)

func TestAgentPingWatcherShowsEachNewPingOnce(t *testing.T) {
	w := newAgentPingWatcher()
	p := cli.Project{ID: "p1", Slug: "kanali"}
	t0 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

	// The first read marks what is already there and shows none of it.
	old := []cli.Event{{ID: "e0", TS: t0, Kind: "agent_done", Summary: "yesterday's ping"}}
	if w.sinceParam(p.ID) != "" {
		t.Fatal("a project not read yet must ask for the newest events")
	}
	if got := w.collect(p, old); len(got) != 0 {
		t.Fatalf("the first read must show nothing, got %+v", got)
	}

	// Newest first, as the api lists them. A finished turn (completed) is not a ping.
	evs := []cli.Event{
		{ID: "e3", TS: t0.Add(3 * time.Second), Kind: "completed", Summary: "turn ended"},
		{ID: "e2", TS: t0.Add(2 * time.Second), Kind: "agent_done", Agent: "claude", Summary: "  PR is up  "},
		{ID: "e1", TS: t0.Add(1 * time.Second), Kind: "agent_message", Summary: "halfway"},
		old[0],
	}
	got := w.collect(p, evs)
	if len(got) != 2 || got[0].ID != "e1" || got[1].ID != "e2" {
		t.Fatalf("want the two new pings oldest first, got %+v", got)
	}
	if got[1].Body != "PR is up" || got[1].Title != "kanali · claude" || got[1].Machine != "kanali" || got[1].Kind != "agent_ping" {
		t.Fatalf("unexpected notification: %+v", got[1])
	}
	if again := w.collect(p, evs); len(again) != 0 {
		t.Fatalf("a ping must show once, got %+v", again)
	}
	if want := t0.Add(3 * time.Second).Format(time.RFC3339); w.sinceParam(p.ID) != want {
		t.Fatalf("reading must move past the newest event of any kind: got %q want %q", w.sinceParam(p.ID), want)
	}

	// A project with no events yet still shows its first ping.
	q := cli.Project{ID: "p2", Slug: "fresh"}
	if got := w.collect(q, nil); len(got) != 0 {
		t.Fatalf("unexpected: %+v", got)
	}
	if got := w.collect(q, []cli.Event{{ID: "f1", TS: t0, Kind: "agent_message", Summary: "hi"}}); len(got) != 1 {
		t.Fatalf("want the first ping of an empty project, got %+v", got)
	}

	w.forget(map[string]bool{"p2": true})
	if w.primed("p1") || !w.primed("p2") {
		t.Fatal("forget must drop only the projects that are gone")
	}
}
