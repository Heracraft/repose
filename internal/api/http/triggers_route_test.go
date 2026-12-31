package httpapi_test

import (
	httpapi "github.com/heracraft/repose/internal/api/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/api/triggers"
	"github.com/heracraft/repose/internal/triggerrun"
)

// The two run listings over the real schema and the real routes
// (DECISIONS I-1248, I-1256). The cross-project one joins `projects`
// onto `trigger_runs`, and the two tables share `id`, `state` and
// `created_at`: with an unqualified column list it answered 500 to
// every call, `column reference "id" is ambiguous` (SQLSTATE 42702),
// which no test saw because the route had none and the fake api
// answers it in Go.
func TestTriggerRunListings(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-fleet", "fleet")
	var uid uuid.UUID
	if err := e.h.Pool.QueryRow(e.h.Ctx, "select id from users where logto_sub = $1", "sub-fleet").Scan(&uid); err != nil {
		t.Fatal(err)
	}
	u, err := store.GetUser(e.h.Ctx, e.h.Pool, uid)
	if err != nil {
		t.Fatal(err)
	}
	one := e.h.CreateRunning(u, "fleet-one")
	two := e.h.CreateRunning(u, "fleet-two")

	for _, p := range []struct {
		project *store.Project
		trigger string
	}{{one, "apply"}, {two, "triage"}} {
		if r := e.do(t, tok, "POST", "/projects/"+p.project.ID.String()+"/triggers", map[string]any{
			"name": p.trigger, "kind": "schedule", "spec": "daily 03:00", "prompt_path": "p.md",
		}); r.status != 201 {
			t.Fatalf("add %s: %d %s", p.trigger, r.status, r.raw)
		}
		if _, _, err := e.h.Triggers.Apply(e.h.Ctx, triggers.Report{
			RunID: uuid.Must(uuid.NewV7()), ProjectID: p.project.ID, Trigger: p.trigger,
			State: triggerrun.StateDone, Summary: "did it", Source: triggerrun.SourceClock,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Every project's runs, each saying which machine it ran on.
	r := e.do(t, tok, "GET", "/trigger-runs", nil)
	if r.status != 200 {
		t.Fatalf("GET /trigger-runs: %d %s", r.status, r.raw)
	}
	if len(r.list) != 2 {
		t.Fatalf("%d runs across two projects: %s", len(r.list), r.raw)
	}
	slugs := map[string]bool{}
	for _, item := range r.list {
		row, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("a run is %T", item)
		}
		slugs[row["project"].(string)] = true
		if row["state"] != "done" || row["summary"] != "did it" {
			t.Errorf("the join took the project's own columns: %v", row)
		}
	}
	if !slugs["fleet-one"] || !slugs["fleet-two"] {
		t.Errorf("the slugs are %v, want both projects", slugs)
	}

	// And one project's, which is the listing the tab reads.
	r = e.do(t, tok, "GET", "/projects/"+one.ID.String()+"/trigger-runs", nil)
	if r.status != 200 || len(r.list) != 1 {
		t.Fatalf("one project's runs: %d %s", r.status, r.raw)
	}
	if row := r.list[0].(map[string]any); row["trigger"] != "apply" {
		t.Errorf("the project's own run is %v", row)
	}
	// A limit outside 1..200 is the caller's mistake, not a 500.
	if r := e.do(t, tok, "GET", "/trigger-runs?limit=0", nil); r.status != 400 {
		t.Errorf("limit=0: %d %s", r.status, r.raw)
	}
	// Another account sees none of it.
	other := e.signIn(t, "sub-mallory", "mallory")
	if r := e.do(t, other, "GET", "/trigger-runs", nil); r.status != 200 || len(r.list) != 0 {
		t.Errorf("another account's listing: %d %s", r.status, r.raw)
	}
}

// The prompt a browser types, over the real schema and the real route
// (DECISIONS I-1266). It goes in on `prompt`, it never comes back, and
// it is refused for the same reasons `repose triggers add -p` refuses
// it: a machine that is not running has nothing to write to, and a
// prompt over the cap is one the runner would not read.
// TestTriggerAgyNeedsTheUbuntuBase: a trigger that starts agy is refused
// on a NixOS machine, in the sentence StartAgent uses (DECISIONS I-1762).
func TestTriggerAgyNeedsTheUbuntuBase(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-agy", "agy")
	var uid uuid.UUID
	if err := e.h.Pool.QueryRow(e.h.Ctx, "select id from users where logto_sub = $1", "sub-agy").Scan(&uid); err != nil {
		t.Fatal(err)
	}
	u, err := store.GetUser(e.h.Ctx, e.h.Pool, uid)
	if err != nil {
		t.Fatal(err)
	}
	p := e.h.CreateRunning(u, "agy-nix")
	body := map[string]any{"name": "nightly", "kind": "schedule", "spec": "daily 03:00", "prompt_path": "p.md", "agent": "agy"}
	r := e.do(t, tok, "POST", "/projects/"+p.ID.String()+"/triggers", body)
	if r.status != 400 || detailOf(t, r)["reason"] != "agent_not_on_base" || errMessage(r) != httpapi.MsgNoAgyOnNix {
		t.Fatalf("agy on NixOS: %d %s", r.status, r.raw)
	}
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update projects set guest_runtime = 'erofs' where id = $1", p.ID); err != nil {
		t.Fatal(err)
	}
	if r := e.do(t, tok, "POST", "/projects/"+p.ID.String()+"/triggers", body); r.status != 201 {
		t.Fatalf("agy on the Ubuntu base: %d %s", r.status, r.raw)
	}
}

func TestAPromptOnPostTriggers(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-prompt", "prompter")
	var uid uuid.UUID
	if err := e.h.Pool.QueryRow(e.h.Ctx, "select id from users where logto_sub = $1", "sub-prompt").Scan(&uid); err != nil {
		t.Fatal(err)
	}
	u, err := store.GetUser(e.h.Ctx, e.h.Pool, uid)
	if err != nil {
		t.Fatal(err)
	}
	p := e.h.CreateRunning(u, "prompt-one")
	const text = "Triage the new issues; tell me what needs me"

	r := e.do(t, tok, "POST", "/projects/"+p.ID.String()+"/triggers", map[string]any{
		"name": "triage", "kind": "schedule", "spec": "weekdays 07:00",
		"zone": "Europe/Berlin", "prompt": text,
	})
	if r.status != 201 {
		t.Fatalf("add with a prompt: %d %s", r.status, r.raw)
	}
	// The answer carries a path and never the text, and nor does the row.
	if r.body["prompt_path"] != ".repose/triggers/triage.md" {
		t.Errorf("prompt_path is %v", r.body["prompt_path"])
	}
	if strings.Contains(string(r.raw), "Triage the new issues") {
		t.Fatalf("the answer carries the prompt's text: %s", r.raw)
	}
	if r := e.do(t, tok, "GET", "/projects/"+p.ID.String()+"/triggers", nil); strings.Contains(string(r.raw), "Triage") {
		t.Fatalf("the listing carries the prompt's text: %s", r.raw)
	}
	// It is waiting for the machine, which is the whole of where it is.
	pending, err := e.h.Triggers.PendingPrompts(e.h.Ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].Body != text {
		t.Fatalf("the hand-off holds %+v", pending)
	}

	// Over the cap: `invalid`, with the reason a surface prints.
	big := e.do(t, tok, "POST", "/projects/"+p.ID.String()+"/triggers", map[string]any{
		"name": "big", "kind": "schedule", "spec": "daily 03:00",
		"prompt": strings.Repeat("x", triggers.PromptCap+1),
	})
	if big.status != 400 || errCode(big) != "invalid" {
		t.Fatalf("a prompt over the cap: %d %s", big.status, big.raw)
	}
	if errDetail(big, "reason") != "prompt_too_large" {
		t.Errorf("a long prompt's reason is %v", errDetail(big, "reason"))
	}

	// A machine that is not running has nothing to write to, and the
	// refusal says what to do instead, as the CLI's does.
	stopped := e.h.NewProject(u, "prompt-stopped", "large")
	bad := e.do(t, tok, "POST", "/projects/"+stopped.ID.String()+"/triggers", map[string]any{
		"name": "apply", "kind": "route", "route": "recruiting", "prompt": text,
	})
	if bad.status != 409 || errCode(bad) != "conflict" {
		t.Fatalf("a prompt on a machine that is not running: %d %s", bad.status, bad.raw)
	}
	if errDetail(bad, "reason") != "machine_not_running" {
		t.Errorf("the reason is %v", errDetail(bad, "reason"))
	}
	if !strings.Contains(string(bad.raw), "a prompt is written into the machine") {
		t.Errorf("the refusal reads %s", bad.raw)
	}
	// And the same trigger with a path instead is taken, because a file
	// already in the machine is not read until the first fire.
	ok := e.do(t, tok, "POST", "/projects/"+stopped.ID.String()+"/triggers", map[string]any{
		"name": "apply", "kind": "route", "route": "recruiting", "prompt_path": "apply.md",
	})
	if ok.status != 201 {
		t.Fatalf("add with a path on a stopped machine: %d %s", ok.status, ok.raw)
	}
}

// A run's JSON says which run it duplicates and which run's event it
// replays (DECISIONS I-1898), on every listing a surface reads: a
// project's runs, the cross-project runs, a trigger's last_run and the
// fire's own answer.
func TestARunSaysWhatItDuplicatesAndWhatItReplays(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-dup", "dup")
	var uid uuid.UUID
	if err := e.h.Pool.QueryRow(e.h.Ctx, "select id from users where logto_sub = $1", "sub-dup").Scan(&uid); err != nil {
		t.Fatal(err)
	}
	u, err := store.GetUser(e.h.Ctx, e.h.Pool, uid)
	if err != nil {
		t.Fatal(err)
	}
	p := e.h.CreateRunning(u, "dup-one")
	base := "/projects/" + p.ID.String()
	if r := e.do(t, tok, "POST", base+"/triggers", map[string]any{
		"name": "apply", "kind": "schedule", "spec": "daily 03:00", "prompt_path": "p.md",
	}); r.status != 201 {
		t.Fatalf("add: %d %s", r.status, r.raw)
	}
	first := uuid.Must(uuid.NewV7())
	if _, _, err := e.h.Triggers.Apply(e.h.Ctx, triggers.Report{RunID: first, ProjectID: p.ID, Trigger: "apply",
		State: triggerrun.StateDone, Source: triggerrun.SourceRoute, DedupeKey: "d1", PayloadBytes: 12}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.h.Triggers.Apply(e.h.Ctx, triggers.Report{RunID: uuid.Must(uuid.NewV7()), ProjectID: p.ID, Trigger: "apply",
		State: triggerrun.StateSkipped, Reason: triggerrun.ReasonDuplicate, Source: triggerrun.SourceRoute,
		DedupeKey: "d1", DuplicateOf: &first}); err != nil {
		t.Fatal(err)
	}

	r := e.do(t, tok, "POST", base+"/triggers/apply/fire", map[string]any{"payload_run": first.String()})
	if r.status != 202 {
		t.Fatalf("fire with payload_run: %d %s", r.status, r.raw)
	}
	if r.body["replay_of"] != first.String() || r.body["duplicate_of"] != nil {
		t.Errorf("the fire's answer: %s", r.raw)
	}

	byState := func(list []any) map[string]map[string]any {
		out := map[string]map[string]any{}
		for _, item := range list {
			row := item.(map[string]any)
			out[row["state"].(string)] = row
		}
		return out
	}
	for _, path := range []string{base + "/trigger-runs", "/trigger-runs"} {
		r := e.do(t, tok, "GET", path, nil)
		if r.status != 200 || len(r.list) != 3 {
			t.Fatalf("GET %s: %d %s", path, r.status, r.raw)
		}
		rows := byState(r.list)
		if dup := rows["skipped"]; dup["duplicate_of"] != first.String() || dup["dedupe_key"] != "d1" || dup["replay_of"] != nil {
			t.Errorf("%s: the duplicate row is %v", path, dup)
		}
		if replay := rows["queued"]; replay["replay_of"] != first.String() || replay["duplicate_of"] != nil {
			t.Errorf("%s: the replay is %v", path, replay)
		}
		if ran := rows["done"]; ran["replay_of"] != nil || ran["duplicate_of"] != nil {
			t.Errorf("%s: the run that ran is %v", path, ran)
		}
	}
	r = e.do(t, tok, "GET", base+"/triggers", nil)
	if r.status != 200 || len(r.list) != 1 {
		t.Fatalf("GET triggers: %d %s", r.status, r.raw)
	}
	if last, _ := r.list[0].(map[string]any)["last_run"].(map[string]any); last["replay_of"] != first.String() {
		t.Errorf("last_run: %v", last)
	}
}

// TestTriggerRunsExposeHeadless (I-2782): GET /projects/:id/trigger-runs,
// GET /trigger-runs, GET /projects/:id/trigger-runs/:run_id, fire, and
// last_run expose headless so callers know whether POST /say can reach a run.
func TestTriggerRunsExposeHeadless(t *testing.T) {
	defer httpapi.SetHeadlessMinBase("2026.12.05")()
	e := newEnv(t)
	tok := e.signIn(t, "sub-hlrun", "hlrun")
	var uid uuid.UUID
	if err := e.h.Pool.QueryRow(e.h.Ctx, "select id from users where logto_sub = $1", "sub-hlrun").Scan(&uid); err != nil {
		t.Fatal(err)
	}
	u, err := store.GetUser(e.h.Ctx, e.h.Pool, uid)
	if err != nil {
		t.Fatal(err)
	}
	p := e.h.CreateRunning(u, "hlrun-proj")
	if _, err := e.h.Pool.Exec(e.h.Ctx, "insert into base_versions (version, nix_rev, released_at) values ('2026.12.05', 'b2', now()) on conflict do nothing"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update projects set base_version = '2026.12.05' where id = $1", p.ID); err != nil {
		t.Fatal(err)
	}
	base := "/projects/" + p.ID.String()

	if r := e.do(t, tok, "POST", base+"/triggers", map[string]any{
		"name": "bg", "kind": "schedule", "spec": "daily 03:00", "prompt_path": "p.md", "headless": true,
	}); r.status != 201 {
		t.Fatalf("add bg: %d %s", r.status, r.raw)
	}
	if r := e.do(t, tok, "POST", base+"/triggers", map[string]any{
		"name": "chat", "kind": "schedule", "spec": "daily 04:00", "prompt_path": "p.md", "headless": false,
	}); r.status != 201 {
		t.Fatalf("add chat: %d %s", r.status, r.raw)
	}

	bgRunID := uuid.Must(uuid.NewV7())
	if _, _, err := e.h.Triggers.Apply(e.h.Ctx, triggers.Report{
		RunID: bgRunID, ProjectID: p.ID, Trigger: "bg",
		State: triggerrun.StateWorking, Source: triggerrun.SourceHand, Window: "t-bg",
	}); err != nil {
		t.Fatal(err)
	}
	chatRunID := uuid.Must(uuid.NewV7())
	if _, _, err := e.h.Triggers.Apply(e.h.Ctx, triggers.Report{
		RunID: chatRunID, ProjectID: p.ID, Trigger: "chat",
		State: triggerrun.StateWorking, Source: triggerrun.SourceHand, Window: "ws:thr-1",
	}); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{base + "/trigger-runs", "/trigger-runs"} {
		r := e.do(t, tok, "GET", path, nil)
		if r.status != 200 || len(r.list) != 2 {
			t.Fatalf("GET %s: %d %s", path, r.status, r.raw)
		}
		got := map[string]any{}
		for _, item := range r.list {
			row := item.(map[string]any)
			got[row["trigger"].(string)] = row["headless"]
		}
		if got["bg"] != true || got["chat"] != false {
			t.Errorf("GET %s headless = %v, want bg=true chat=false", path, got)
		}
	}

	r := e.do(t, tok, "GET", base+"/trigger-runs/"+bgRunID.String(), nil)
	if r.status != 200 || r.body["headless"] != true {
		t.Errorf("GET bg run: %d %s", r.status, r.raw)
	}
	r = e.do(t, tok, "GET", base+"/trigger-runs/"+chatRunID.String(), nil)
	if r.status != 200 || r.body["headless"] != false {
		t.Errorf("GET chat run: %d %s", r.status, r.raw)
	}
	r = e.do(t, tok, "POST", base+"/triggers/bg/fire", nil)
	if r.status != 202 || r.body["headless"] != true {
		t.Errorf("fire bg: %d %s", r.status, r.raw)
	}
}
