package httpapi_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	httpapi "github.com/heracraft/repose/internal/api/http"
	"github.com/heracraft/repose/internal/api/triggers"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/triggerrun"
)

// `repose say` end to end against the api and the fake host (DECISIONS
// I-1144): the row, the command down the channel, its result, and the
// refusals a sender reads.

// TestSayStoresTheRowAndSendsOneCommand: POST /projects/:id/say writes a
// says row, sends exactly one SayToAgent carrying the text and the
// sender, and answers with the machine's state and window.
func TestSayStoresTheRowAndSendsOneCommand(t *testing.T) {
	a := newAskEnv(t, "sayer")

	r := a.do(t, a.tok, "POST", "/projects/"+a.p.ID.String()+"/say", map[string]any{"text": "run the tests before you commit"})
	if r.status != 200 {
		t.Fatalf("POST say: %d %s", r.status, r.raw)
	}
	if r.body["state"] != "delivered" || r.body["window"] != "claude" {
		t.Fatalf("answer = %v, want delivered in claude", r.body)
	}
	if r.body["text"] != "run the tests before you commit" {
		t.Fatalf("answer lost the text: %v", r.body)
	}

	cmds := a.h.Fake.Says()
	if len(cmds) != 1 {
		t.Fatalf("%d SayToAgent commands, want 1", len(cmds))
	}
	c := cmds[0]
	if c.GetGuestId() != a.p.GuestID.String() || c.GetText() != "run the tests before you commit" ||
		c.GetSender() == "" || !c.GetFromOwner() || c.GetSayId() != r.body["id"] {
		t.Fatalf("command = %+v", c)
	}

	var state, window, text, sender string
	var fromOwner bool
	if err := a.h.Pool.QueryRow(a.h.Ctx,
		"select state, tmux_window, text, sender, from_owner from says where id = $1", c.GetSayId()).
		Scan(&state, &window, &text, &sender, &fromOwner); err != nil {
		t.Fatal(err)
	}
	if state != "delivered" || window != "claude" || text != "run the tests before you commit" || !fromOwner {
		t.Fatalf("row = %s %s %q from_owner=%v", state, window, text, fromOwner)
	}
	if sender != a.u.Handle {
		t.Fatalf("sender = %q, want the account's handle %q", sender, a.u.Handle)
	}
}

// TestEverySayGetsItsOwnCommandID: the command_id is the idempotency key
// hostd stores a result under, so two messages never share one.
func TestEverySayGetsItsOwnCommandID(t *testing.T) {
	a := newAskEnv(t, "saytwice")
	for _, text := range []string{"first", "second"} {
		if r := a.do(t, a.tok, "POST", "/projects/"+a.p.ID.String()+"/say", map[string]any{"text": text}); r.status != 200 {
			t.Fatalf("POST say %q: %d %s", text, r.status, r.raw)
		}
	}
	rows, err := a.h.Pool.Query(a.h.Ctx, "select command_id from says where project_id = $1", a.p.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := map[uuid.UUID]bool{}
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		if seen[id] {
			t.Fatalf("two messages share command_id %s", id)
		}
		seen[id] = true
	}
	if len(seen) != 2 {
		t.Fatalf("%d command ids, want 2", len(seen))
	}
}

// TestASecondWaitingSayReplacesTheFirst (I-1144): the machine says a
// message was still waiting; the api moves the row it replaced out of
// `waiting`, so one row per window claims to be waiting.
func TestASecondWaitingSayReplacesTheFirst(t *testing.T) {
	a := newAskEnv(t, "sayreplace")
	a.h.Fake.SetSayAnswer("waiting", "claude")
	if r := a.do(t, a.tok, "POST", "/projects/"+a.p.ID.String()+"/say", map[string]any{"text": "first"}); r.status != 200 || r.body["state"] != "waiting" {
		t.Fatalf("first: %d %s", r.status, r.raw)
	}

	a.h.Fake.SetSayReplaced(true)
	r := a.do(t, a.tok, "POST", "/projects/"+a.p.ID.String()+"/say", map[string]any{"text": "second"})
	if r.status != 200 || r.body["state"] != "waiting" || r.body["replaced"] != true {
		t.Fatalf("second: %d %s", r.status, r.raw)
	}

	var waiting, replaced int
	if err := a.h.Pool.QueryRow(a.h.Ctx,
		"select count(*) filter (where state = 'waiting'), count(*) filter (where state = 'replaced') from says where project_id = $1",
		a.p.ID).Scan(&waiting, &replaced); err != nil {
		t.Fatal(err)
	}
	if waiting != 1 || replaced != 1 {
		t.Fatalf("%d waiting and %d replaced, want 1 and 1", waiting, replaced)
	}
}

// TestSayRefusals: what the sender reads when the message, the machine
// or the agent is not there. Each refusal carries detail.reason, which
// is what the CLI branches on.
func TestSayRefusals(t *testing.T) {
	a := newAskEnv(t, "sayrefuse")
	path := "/projects/" + a.p.ID.String() + "/say"

	t.Run("empty", func(t *testing.T) {
		r := a.do(t, a.tok, "POST", path, map[string]any{"text": "   "})
		if r.status != 400 {
			t.Fatalf("%d %s", r.status, r.raw)
		}
	})

	t.Run("too long", func(t *testing.T) {
		r := a.do(t, a.tok, "POST", path, map[string]any{"text": strings.Repeat("x", (4<<10)+1)})
		if r.status != 400 || reasonOf(r) != "text_too_long" {
			t.Fatalf("%d %s", r.status, r.raw)
		}
		var n int
		_ = a.h.Pool.QueryRow(a.h.Ctx, "select count(*) from says where project_id = $1", a.p.ID).Scan(&n)
		if n != 0 {
			t.Fatalf("%d rows stored for a refused message", n)
		}
	})

	t.Run("no agent", func(t *testing.T) {
		a.h.Fake.SetSayFailure("not_found", "no agent is running on this machine")
		t.Cleanup(func() { a.h.Fake.SetSayFailure("", "") })
		r := a.do(t, a.tok, "POST", path, map[string]any{"text": "hello"})
		if r.status != 409 || reasonOf(r) != "no_agent" {
			t.Fatalf("%d %s", r.status, r.raw)
		}
		var state, errReason string
		if err := a.h.Pool.QueryRow(a.h.Ctx,
			"select state, coalesce(error, '') from says where project_id = $1 order by created_at desc limit 1", a.p.ID).
			Scan(&state, &errReason); err != nil {
			t.Fatal(err)
		}
		if state != "failed" || errReason != "not_found" {
			t.Fatalf("row = %s / %q, want failed", state, errReason)
		}
	})

	t.Run("several agents names them", func(t *testing.T) {
		a.h.Fake.SetSayFailure("invalid_argument", "2 agents are running: claude, codex. Name one with --agent")
		t.Cleanup(func() { a.h.Fake.SetSayFailure("", "") })
		r := a.do(t, a.tok, "POST", path, map[string]any{"text": "hello"})
		if r.status != 400 || reasonOf(r) != "several_agents" {
			t.Fatalf("%d %s", r.status, r.raw)
		}
		if msg := errMessage(r); !strings.Contains(msg, "claude, codex") {
			t.Fatalf("the refusal lost the windows: %q", msg)
		}
	})

	// ENG-232, I-1764: the agent's terminal shows a dialog the message's
	// Enter would answer, so the machine typed nothing; the sender reads
	// the machine's sentence, which says which dialog and what to do.
	t.Run("an agent at its dialog", func(t *testing.T) {
		const sentence = "claude is asking whether you trust the folder it started in, so your message was not typed. Answer it in its terminal, then send the message again"
		a.h.Fake.SetSayFailure("at_dialog", sentence)
		t.Cleanup(func() { a.h.Fake.SetSayFailure("", "") })
		r := a.do(t, a.tok, "POST", path, map[string]any{"text": "hello"})
		if r.status != 409 || reasonOf(r) != "at_dialog" {
			t.Fatalf("%d %s", r.status, r.raw)
		}
		if msg := errMessage(r); msg != sentence {
			t.Fatalf("message %q, want the machine's sentence", msg)
		}
	})

	// I-2782: a working headless trigger run returns 409 headless_trigger with
	// an actionable explanation instead of misleading no_agent, both when a new
	// guestd reports headless_trigger directly and when an older guestd reports
	// not_found while Postgres has a working headless trigger run.
	t.Run("a headless trigger reported by guestd", func(t *testing.T) {
		sentence := triggerrun.HeadlessSayRefusal([]string{"ops-worker"})
		a.h.Fake.SetSayFailure("headless_trigger", sentence)
		t.Cleanup(func() { a.h.Fake.SetSayFailure("", "") })
		r := a.do(t, a.tok, "POST", path, map[string]any{"text": "hello"})
		if r.status != 409 || reasonOf(r) != "headless_trigger" {
			t.Fatalf("%d %s", r.status, r.raw)
		}
		if msg := errMessage(r); msg != sentence {
			t.Fatalf("message %q, want %q", msg, sentence)
		}
		list := a.do(t, a.tok, "GET", "/projects/"+a.p.ID.String()+"/says?limit=1", nil)
		if list.status != 200 {
			t.Fatalf("GET says: %d %s", list.status, list.raw)
		}
		says, _ := list.body["says"].([]any)
		newest, _ := says[0].(map[string]any)
		if newest["state"] != "failed" || newest["reason"] != "headless_trigger" || newest["detail"] != sentence {
			t.Fatalf("newest say = %v, want failed headless_trigger with sentence", newest)
		}
	})

	t.Run("older guestd not_found upgraded when headless trigger is working", func(t *testing.T) {
		defer httpapi.SetHeadlessMinBase("2026.12.05")()
		if _, err := a.h.Pool.Exec(a.h.Ctx, "insert into base_versions (version, nix_rev, released_at) values ('2026.12.05', 'b2', now()) on conflict do nothing"); err != nil {
			t.Fatal(err)
		}
		if _, err := a.h.Pool.Exec(a.h.Ctx, "update projects set base_version = '2026.12.05' where id = $1", a.p.ID); err != nil {
			t.Fatal(err)
		}
		if r := a.do(t, a.tok, "POST", "/projects/"+a.p.ID.String()+"/triggers", map[string]any{
			"name": "ops-worker", "kind": "schedule", "spec": "daily 03:00", "prompt_path": "p.md", "headless": true,
		}); r.status != 201 {
			t.Fatalf("add headless trigger: %d %s", r.status, r.raw)
		}
		runID := uuid.Must(uuid.NewV7())
		if _, _, err := a.h.Triggers.Apply(a.h.Ctx, triggers.Report{
			RunID: runID, ProjectID: a.p.ID, Trigger: "ops-worker",
			State: triggerrun.StateWorking, Source: triggerrun.SourceHand, Window: "t-ops-worker",
		}); err != nil {
			t.Fatal(err)
		}
		a.h.Fake.SetSayFailure("not_found", "no agent is running on this machine")
		t.Cleanup(func() { a.h.Fake.SetSayFailure("", "") })

		r := a.do(t, a.tok, "POST", path, map[string]any{"text": "hello"})
		if r.status != 409 || reasonOf(r) != "headless_trigger" {
			t.Fatalf("while working: %d %s", r.status, r.raw)
		}
		if msg := errMessage(r); !strings.Contains(msg, "ops-worker") || !strings.Contains(msg, "headless") {
			t.Fatalf("message %q, want ops-worker headless explanation", msg)
		}

		// Targeting another window when another interactive agent exists keeps no_agent.
		a.h.Fake.SetSayFailure("not_found", "no agent in window codex; the agents here are claude")
		r = a.do(t, a.tok, "POST", path, map[string]any{"agent": "codex", "text": "hello"})
		if r.status != 409 || reasonOf(r) != "no_agent" {
			t.Fatalf("other window with live agent: %d %s", r.status, r.raw)
		}

		// Once the headless trigger finishes, a truly idle machine returns no_agent again.
		if _, _, err := a.h.Triggers.Apply(a.h.Ctx, triggers.Report{
			RunID: runID, ProjectID: a.p.ID, Trigger: "ops-worker",
			State: triggerrun.StateDone, Source: triggerrun.SourceHand, Window: "t-ops-worker",
		}); err != nil {
			t.Fatal(err)
		}
		a.h.Fake.SetSayFailure("not_found", "no agent is running on this machine")
		r = a.do(t, a.tok, "POST", path, map[string]any{"text": "hello"})
		if r.status != 409 || reasonOf(r) != "no_agent" {
			t.Fatalf("after headless done: %d %s", r.status, r.raw)
		}
	})

	t.Run("a stopped machine", func(t *testing.T) {
		stopProject(t, a)
		r := a.do(t, a.tok, "POST", path, map[string]any{"text": "hello"})
		if r.status != 409 || reasonOf(r) != "not_running" {
			t.Fatalf("%d %s", r.status, r.raw)
		}
	})
}

// TestSayIsTheOwnersOnly: another account's project is not found, as
// every project route answers.
func TestSayIsTheOwnersOnly(t *testing.T) {
	a := newAskEnv(t, "sayowner")
	e := a.env
	other := e.signIn(t, "sub-saystranger", "saystranger")
	r := e.do(t, other, "POST", "/projects/"+a.p.ID.String()+"/say", map[string]any{"text": "hello"})
	if r.status != 404 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if n := len(a.h.Fake.Says()); n != 0 {
		t.Fatalf("%d commands sent for a stranger's say", n)
	}
}

func reasonOf(r resp) string {
	e, _ := r.body["error"].(map[string]any)
	d, _ := e["detail"].(map[string]any)
	s, _ := d["reason"].(string)
	return s
}

// stopProject moves the project out of running without going through an
// op, which is all this test needs of a stopped machine.
func stopProject(t *testing.T, a *askEnv) {
	t.Helper()
	if _, err := a.h.Pool.Exec(a.h.Ctx, "update projects set state = 'stopped' where id = $1", a.p.ID); err != nil {
		t.Fatal(err)
	}
}

// TestAWaitingSayStopsWaitingWhenTheMachineTypesItIn (I-1144): a
// message stored `waiting` is closed by the machine's own
// `agent_prompted` event, which is the only thing that knows a
// mid-turn message went in at the end of the turn.
func TestAWaitingSayStopsWaitingWhenTheMachineTypesItIn(t *testing.T) {
	a := newAskEnv(t, "saydelivered")
	a.h.Fake.SetSayAnswer("waiting", "claude")
	r := a.do(t, a.tok, "POST", "/projects/"+a.p.ID.String()+"/say", map[string]any{"text": "and squash the fixups"})
	if r.status != 200 || r.body["state"] != "waiting" {
		t.Fatalf("POST say: %d %s", r.status, r.raw)
	}

	a.h.Fake.AgentEvent(&hostdv1.AgentEvent{
		GuestId: a.p.GuestID.String(), Agent: "claude", TmuxWindow: "claude",
		Kind: "agent_prompted", Summary: a.u.Handle,
	})
	a.h.WaitFor("the says row to stop waiting", func() bool {
		var state string
		_ = a.h.Pool.QueryRow(a.h.Ctx, "select state from says where id = $1", r.body["id"]).Scan(&state)
		return state == "delivered"
	})
}

// TestAWaitingSayThatMetADialogEnds (cr-say P2-3, I-1764): a message
// stored `waiting` that the machine dropped at the end of the turn,
// because a dialog was on the screen, is ended by the machine's
// `agent_not_prompted` event: `failed`, with the machine's sentence kept
// on the row, and no event stored for it.
func TestAWaitingSayThatMetADialogEnds(t *testing.T) {
	a := newAskEnv(t, "saynotdelivered")
	a.h.Fake.SetSayAnswer("waiting", "claude")
	r := a.do(t, a.tok, "POST", "/projects/"+a.p.ID.String()+"/say", map[string]any{"text": "and squash the fixups"})
	if r.status != 200 || r.body["state"] != "waiting" {
		t.Fatalf("POST say: %d %s", r.status, r.raw)
	}
	const why = "claude is asking you a question in its terminal, so your message was not typed. Answer it with `repose attach todo-app -w claude`, then send the message again"
	a.h.Fake.AgentEvent(&hostdv1.AgentEvent{
		GuestId: a.p.GuestID.String(), Agent: "claude", TmuxWindow: "claude",
		Kind: "agent_not_prompted", Summary: why,
	})
	a.h.WaitFor("the says row to fail", func() bool {
		var state string
		_ = a.h.Pool.QueryRow(a.h.Ctx, "select state from says where id = $1", r.body["id"]).Scan(&state)
		return state == "failed"
	})
	var code, refusal string
	if err := a.h.Pool.QueryRow(a.h.Ctx, "select coalesce(error, ''), coalesce(refusal, '') from says where id = $1", r.body["id"]).Scan(&code, &refusal); err != nil {
		t.Fatal(err)
	}
	if code != "not_prompted" || refusal != why {
		t.Fatalf("row error %q refusal %q", code, refusal)
	}
	var n int
	_ = a.h.Pool.QueryRow(a.h.Ctx, "select count(*) from events where project_id = $1 and kind = 'agent_not_prompted'", a.p.ID).Scan(&n)
	if n != 0 {
		t.Fatalf("%d agent_not_prompted events stored, want none", n)
	}
}

// TestListSaysIsTheOwnersHalfOfTheThread (I-1604): GET
// /projects/:id/says answers the project's messages newest first, with
// the state each one reached, leaves out a row still in the hand-off,
// honours limit and refuses a bad one, and is the owner's only.
func TestListSaysIsTheOwnersHalfOfTheThread(t *testing.T) {
	a := newAskEnv(t, "saylist")
	path := "/projects/" + a.p.ID.String() + "/says"

	if r := a.do(t, a.tok, "GET", path, nil); r.status != 200 {
		t.Fatalf("empty list: %d %s", r.status, r.raw)
	} else if got, _ := r.body["says"].([]any); got == nil || len(got) != 0 {
		t.Fatalf("empty list = %s, want says: []", r.raw)
	}

	for _, text := range []string{"first", "second"} {
		if r := a.do(t, a.tok, "POST", "/projects/"+a.p.ID.String()+"/say", map[string]any{"text": text}); r.status != 200 {
			t.Fatalf("POST say %q: %d %s", text, r.status, r.raw)
		}
	}
	// A row another process has not picked up yet is nobody's to show.
	if _, err := a.h.Pool.Exec(a.h.Ctx,
		`insert into says (id, project_id, user_id, text, state, command_id) values ($1, $2, $3, 'in flight', 'pending', $4)`,
		uuid.Must(uuid.NewV7()), a.p.ID, a.u.ID, uuid.Must(uuid.NewV7())); err != nil {
		t.Fatal(err)
	}

	r := a.do(t, a.tok, "GET", path, nil)
	if r.status != 200 {
		t.Fatalf("list: %d %s", r.status, r.raw)
	}
	got, _ := r.body["says"].([]any)
	if len(got) != 2 {
		t.Fatalf("%d messages, want 2: %s", len(got), r.raw)
	}
	newest, _ := got[0].(map[string]any)
	if newest["text"] != "second" || newest["state"] != "delivered" || newest["window"] != "claude" {
		t.Fatalf("newest = %v, want second, delivered, in claude", newest)
	}

	if r := a.do(t, a.tok, "GET", path+"?limit=1", nil); r.status != 200 {
		t.Fatalf("limit=1: %d %s", r.status, r.raw)
	} else if got, _ := r.body["says"].([]any); len(got) != 1 {
		t.Fatalf("limit=1 gave %d", len(got))
	}
	for _, bad := range []string{"0", "101", "x"} {
		if r := a.do(t, a.tok, "GET", path+"?limit="+bad, nil); r.status != 400 {
			t.Fatalf("limit=%s: %d, want 400", bad, r.status)
		}
	}

	other := a.signIn(t, "sub-saylistother", "saylistother")
	if r := a.do(t, other, "GET", path, nil); r.status != 404 {
		t.Fatalf("a stranger's list: %d, want 404", r.status)
	}
}

// TestListSaysGivesAFailedMessagesReasonAndItsAgent (I-1784, amending
// I-1604; rv-web P3-7, P2-1): a failed message is listed with why, as
// POST /say's detail.reason names it, and the machine's sentence where
// one was kept (a dialog, a message dropped at the end of a turn), so
// the dashboard can say it under the message after a reload; a message
// to an agent with no terminal keeps the agent_id it went to, so two
// sessions both named "claude" stay apart in the thread.
func TestListSaysGivesAFailedMessagesReasonAndItsAgent(t *testing.T) {
	a := newAskEnv(t, "sayreason")
	path := "/projects/" + a.p.ID.String() + "/says"
	ins := func(text, window, state, errCode, refusal, agentID string, ago int) {
		t.Helper()
		if _, err := a.h.Pool.Exec(a.h.Ctx,
			`insert into says (id, project_id, user_id, tmux_window, text, state, error, refusal, agent_id, command_id, created_at)
			 values ($1, $2, $3, $4, $5, $6, nullif($7, ''), nullif($8, ''), nullif($9, ''), $10, now() - make_interval(secs => $11))`,
			uuid.Must(uuid.NewV7()), a.p.ID, a.u.ID, window, text, state, errCode, refusal, agentID, uuid.Must(uuid.NewV7()), ago); err != nil {
			t.Fatal(err)
		}
	}
	dropped := "claude is asking whether you trust the folder it started in, so your message was not typed. Answer it with `repose attach sayreason -w claude`, then send the message again"
	ins("dropped", "claude", "failed", "not_prompted", dropped, "", 40)
	ins("timed out", "claude", "failed", "the machine did not answer", "", "", 30)
	ins("to desktop", "claude", "delivered", "", "", "a0000000000000002", 20)
	r := a.do(t, a.tok, "GET", path, nil)
	if r.status != 200 {
		t.Fatalf("list: %d %s", r.status, r.raw)
	}
	got, _ := r.body["says"].([]any)
	if len(got) != 3 {
		t.Fatalf("says: %s", r.raw)
	}
	desk, timedOut, drop := got[0].(map[string]any), got[1].(map[string]any), got[2].(map[string]any)
	if drop["reason"] != "not_prompted" || drop["detail"] != dropped {
		t.Errorf("dropped = %v, want reason not_prompted and the machine's sentence", drop)
	}
	if timedOut["reason"] != "machine_unreachable" || timedOut["detail"] != nil {
		t.Errorf("timed out = %v, want reason machine_unreachable and no detail", timedOut)
	}
	if desk["agent_id"] != "a0000000000000002" || desk["reason"] != nil {
		t.Errorf("desktop = %v, want agent_id and no reason", desk)
	}
}
