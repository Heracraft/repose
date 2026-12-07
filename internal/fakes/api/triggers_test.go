package api

import (
	"testing"
	"time"
)

// The cross-project run listing (GET /v1/trigger-runs), which
// `repose triggers runs --all` reads. It is tested because the first
// version took f.mu, which ServeHTTP already holds for the whole
// dispatch: the route deadlocked, and no test called it, so the suite
// stayed green.
func TestFakeListsEveryProjectsTriggerRuns(t *testing.T) {
	f := New(Options{})
	defer f.Close()
	one, err := f.CreateProject("fleet-one", "large")
	if err != nil {
		t.Fatal(err)
	}
	two, err := f.CreateProject("fleet-two", "large")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []struct {
		id, name string
		ago      time.Duration
	}{{one.ID, "apply", 2 * time.Hour}, {two.ID, "triage", time.Hour}} {
		r := call(t, f, "POST", "/v1/projects/"+p.id+"/triggers", tok,
			map[string]any{"name": p.name, "kind": "schedule", "spec": "daily 03:00"})
		want(t, r, 201)
		f.AddTriggerRun(p.id, p.name, FakeTriggerRun{
			State: "done", Summary: "did it", Source: "clock",
			CreatedAt: time.Now().UTC().Add(-p.ago),
		})
	}

	var runs []FakeTriggerRun
	r := call(t, f, "GET", "/v1/trigger-runs", tok, nil)
	want(t, r, 200)
	r.json(t, &runs)
	if len(runs) != 2 {
		t.Fatalf("%d runs across two projects, want 2", len(runs))
	}
	// Newest first, each saying which machine it ran on.
	if runs[0].Project != "fleet-two" || runs[1].Project != "fleet-one" {
		t.Errorf("projects %q then %q, want fleet-two then fleet-one", runs[0].Project, runs[1].Project)
	}
	// The per-project listing says nothing about another project's.
	var mine []FakeTriggerRun
	r = call(t, f, "GET", "/v1/projects/"+one.ID+"/trigger-runs", tok, nil)
	want(t, r, 200)
	r.json(t, &mine)
	if len(mine) != 1 || mine[0].Trigger != "apply" {
		t.Errorf("one project's runs: %+v", mine)
	}

	r = call(t, f, "GET", "/v1/trigger-runs?limit=0", tok, nil)
	want(t, r, 400)
}

// A fire with payload_run replays an earlier run's event and says so in
// `replay_of`, and the fake refuses what the real api refuses (DECISIONS
// I-1898): a payload_run that is not a run id, a run this project does
// not have, and a run whose payload is not kept.
func TestFakeFireWithPayloadRunIsAReplay(t *testing.T) {
	f := New(Options{})
	defer f.Close()
	p, err := f.CreateProject("replay", "large")
	if err != nil {
		t.Fatal(err)
	}
	want(t, call(t, f, "POST", "/v1/projects/"+p.ID+"/triggers", tok,
		map[string]any{"name": "apply", "kind": "route", "route": "recruiting"}), 201)
	first := f.AddTriggerRun(p.ID, "apply", FakeTriggerRun{State: "done", Source: "route", PayloadBytes: 12})
	if first == "" {
		t.Fatal("AddTriggerRun gave no run id")
	}
	dup := f.AddTriggerRun(p.ID, "apply", FakeTriggerRun{State: "skipped", Reason: "duplicate", Source: "route",
		DedupeKey: "d1", DuplicateOf: first})

	fire := func(body map[string]any) resp {
		return call(t, f, "POST", "/v1/projects/"+p.ID+"/triggers/apply/fire", tok, body)
	}
	r := fire(map[string]any{"payload_run": first})
	want(t, r, 202)
	var run FakeTriggerRun
	r.json(t, &run)
	if run.ReplayOf != first || run.DuplicateOf != "" {
		t.Errorf("the fire answered replay_of %q, duplicate_of %q", run.ReplayOf, run.DuplicateOf)
	}
	var runs []FakeTriggerRun
	r = call(t, f, "GET", "/v1/projects/"+p.ID+"/trigger-runs", tok, nil)
	want(t, r, 200)
	r.json(t, &runs)
	for _, got := range runs {
		switch got.RunID {
		case dup:
			if got.DuplicateOf != first || got.DedupeKey != "d1" {
				t.Errorf("the duplicate lists as %+v", got)
			}
		case run.RunID:
			if got.ReplayOf != first {
				t.Errorf("the replay lists as %+v", got)
			}
		}
	}

	want(t, fire(map[string]any{"payload_run": "nope"}), 400)
	want(t, fire(map[string]any{"payload_run": "01900000-0000-7000-8000-999999999999"}), 404)
	r = fire(map[string]any{"payload_run": dup})
	want(t, r, 400)
	var e struct {
		Error struct {
			Detail map[string]any `json:"detail"`
		} `json:"error"`
	}
	r.json(t, &e)
	if e.Error.Detail["reason"] != "payload_gone" {
		t.Errorf("a replay of a run with no payload: %s", r.body)
	}
}
