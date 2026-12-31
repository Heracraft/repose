package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/guestd/relay"
	"github.com/heracraft/repose/internal/relaymcp"
)

// goalRig is a real Server on a scripted Claude. The person's side goes
// through the server's routes, and an agent's side through the relay bridge's
// own handlers, as guestd calls them.
type goalRig struct {
	t    *testing.T
	srv  *Server
	c    *claudeScript
	m    string
	dir  string
	logs *bytes.Buffer
	// hidden makes spawn start the default kind of child, a subagent tucked
	// under its parent, in place of a thread of its own in the rail.
	hidden bool
}

func newGoalRig(t *testing.T, plan ...string) *goalRig {
	t.Helper()
	if len(plan) == 0 {
		plan = []string{"ok"}
	}
	g := &goalRig{t: t, c: scriptedClaude(t, plan...), dir: t.TempDir()}
	g.start()
	return g
}

// start runs a server on the rig's files. A second call is a restart.
func (g *goalRig) start() {
	g.t.Helper()
	if g.srv != nil {
		g.srv.Close()
	}
	g.logs = &bytes.Buffer{}
	home := filepath.Join(g.dir, "home")
	repo := filepath.Join(g.dir, "repo")
	for _, d := range []string{home, repo} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			g.t.Fatal(err)
		}
	}
	g.srv = NewServer(Config{
		RepoRoot: repo, HomeDir: home, Mode: "local", NoGuestdRelay: true,
		ThreadsDir: filepath.Join(g.dir, "threads"), PrefsPath: filepath.Join(g.dir, "prefs.json"),
		GoalCommand: "repose-workspace goal",
		Logger:      slog.New(slog.NewTextHandler(g.logs, nil)),
	})
	g.srv.runner.streamStepDelay = time.Millisecond
	g.srv.runner.goalStagger = 0
	g.srv.runner.models = nil
	g.m = g.srv.fleet.LocalSlug()
	g.t.Cleanup(g.srv.Close)
}

func (g *goalRig) call(method, path string, body any) (int, map[string]json.RawMessage) {
	g.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			g.t.Fatal(err)
		}
	}
	rec := httptest.NewRecorder()
	g.srv.Handler().ServeHTTP(rec, httptest.NewRequest(method, "/api/v1/machines/"+g.m+path, &buf))
	out := map[string]json.RawMessage{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// goal makes a goal call that must work, and returns the goal in the answer.
func (g *goalRig) goal(method, path string, body any) Goal {
	g.t.Helper()
	code, out := g.call(method, path, body)
	if code != http.StatusOK {
		g.t.Fatalf("%s %s: %d %s", method, path, code, out["error"])
	}
	var goal Goal
	if err := json.Unmarshal(out["goal"], &goal); err != nil {
		g.t.Fatal(err)
	}
	return goal
}

// refused makes a goal call that must be refused with words for the agent.
func (g *goalRig) refused(method, path string, body any) {
	g.t.Helper()
	code, out := g.call(method, path, body)
	var reason, kind string
	_ = json.Unmarshal(out["error"], &reason)
	_ = json.Unmarshal(out["code"], &kind)
	if code != http.StatusUnprocessableEntity || kind != "goal_refused" || len(strings.Fields(reason)) < 4 {
		g.t.Fatalf("%s %s: %d %s %q, want a refusal that says what to do", method, path, code, kind, reason)
	}
}

func (g *goalRig) startGoal(text string) string {
	g.t.Helper()
	goal := g.goal("POST", "/goals", StartGoalRequest{Text: text, Agent: AgentClaude})
	g.idle(goal.LeadThreadID)
	return goal.LeadThreadID
}

func (g *goalRig) idle(id string) {
	g.t.Helper()
	waitForRunnerThreadIdle(g.t, g.srv.runner, g.m, id, 10*time.Second)
}

func (g *goalRig) thread(id string) ThreadDetail {
	g.t.Helper()
	td, err := g.srv.runner.GetThread(context.Background(), g.m, id)
	if err != nil {
		g.t.Fatal(err)
	}
	return td
}

func (g *goalRig) say(id, text string) {
	g.t.Helper()
	if code, out := g.call("POST", "/threads/"+id+"/messages", SendMessageRequest{Text: text, Mode: "send"}); code != http.StatusOK {
		g.t.Fatalf("message: %d %s", code, out["error"])
	}
}

func (g *goalRig) bridge(h http.HandlerFunc, body any) *httptest.ResponseRecorder {
	g.t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", "/internal/relay", bytes.NewReader(raw))
	req = req.WithContext(context.WithValue(req.Context(), bridgePeerKey{}, uint32(os.Getuid())))
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

// spawn starts a thread the way an agent's spawn tool does.
func (g *goalRig) spawn(from string) string {
	g.t.Helper()
	rec := g.bridge(g.srv.relayBridge.handleSpawn, relay.WorkspaceSpawnRequest{FromID: wsPeerID(from), FromThreadID: from, Agent: "claude", Title: "worker", TopLevel: !g.hidden})
	var out relay.WorkspaceSpawnResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
		g.t.Fatalf("spawn: %d %s", rec.Code, rec.Body)
	}
	return out.Peer.ThreadID
}

// deliver hands a thread a message from another agent, and returns what the
// relay hears back.
func (g *goalRig) deliver(to, from, text string) string {
	g.t.Helper()
	rec := g.bridge(g.srv.relayBridge.handleDeliver, relay.WorkspaceDeliverRequest{
		ThreadID: to, FromID: "ws-x", FromName: "lead", FromThreadID: from, Text: text, MsgID: "m-" + shortRandHex(3),
	})
	var out relay.WorkspaceDeliverResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
		g.t.Fatalf("deliver: %d %s", rec.Code, rec.Body)
	}
	return out.State
}

func (g *goalRig) settle() {
	g.t.Helper()
	g.srv.runner.settleGoalHolds(context.Background(), g.m)
}

// ran waits until the thread has run n turns and rests.
func (g *goalRig) ran(id string, n int) ThreadDetail {
	g.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		td := g.thread(id)
		if len(td.Turns) == n && td.Status != "working" {
			return td
		}
		if time.Now().After(deadline) {
			g.t.Fatalf("thread ran %q, %d queued, hold %q: want %d turns", prompts(td), len(td.Queue), td.GoalHold, n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (g *goalRig) reserve(percent int) {
	g.t.Helper()
	if code, out := g.call("PATCH", "/preferences", map[string]int{"usage_reserve": percent}); code != http.StatusOK {
		g.t.Fatalf("reserve: %d %s", code, out["error"])
	}
}

// used is the account saying how full its window is.
func (g *goalRig) used(thread string, percent float64, resets time.Duration) {
	g.t.Helper()
	g.srv.runner.reportUsage(g.m, thread, AgentClaude, []UsageWindow{{
		Window: "five_hour", UsedPercent: percent, ResetsAt: wallRFC3339(time.Now().Add(resets)),
	}}, false)
	g.settle()
}

func steps(in ...GoalStepInput) PutGoalStepsRequest {
	return PutGoalStepsRequest{Now: "under way", Steps: in}
}

func TestAGoalGivesItsLeadTheBriefOnce(t *testing.T) {
	g := newGoalRig(t)
	const words = "Make the parser fast"
	lead := g.startGoal(words)

	td := g.thread(lead)
	if td.GoalLead != lead || len(td.Turns) != 1 {
		t.Fatalf("lead %q, %d turns", td.GoalLead, len(td.Turns))
	}
	// The thread shows the person's words as theirs, and the brief as a note.
	if turn := td.Turns[0]; turn.Prompt != words || turn.SystemNote != goalStartedNote || turn.PeerOrigin != nil {
		t.Fatalf("first turn %q, note %q", turn.Prompt, turn.SystemNote)
	}
	// The agent read the brief with its own command in it, then the words.
	first := g.c.call(0).Text
	command := "repose-workspace goal steps --thread " + lead
	if !strings.Contains(first, command) || !strings.HasSuffix(strings.TrimSpace(first), words) {
		t.Fatalf("the lead did not get its brief and the goal")
	}
	// Counted with the longest command a daemon prints: its own path and address.
	fullBrief := goalBrief("/usr/local/bin/repose-workspace goal --addr 127.0.0.1:4173", lead, relaymcp.ToolDelegate, nil)
	if n := len(strings.Fields(fullBrief)); n >= 480 {
		t.Fatalf("the brief has %d words", n)
	}
	for _, want := range []string{
		"Leave finished workers open under the goal",
		`step --title "..." --state doing`,
		"without touching steps so the finished state stays intact",
	} {
		if !strings.Contains(fullBrief, want) {
			t.Fatalf("brief missing %q", want)
		}
	}
	if b := goalBrief("repose-workspace goal", lead, relaymcp.ToolDelegate, &GoalWorkers{Agent: AgentClaude, Model: "claude-haiku-5-5", Effort: EffortLow}); !strings.Contains(b, "Worker default:") {
		t.Fatalf("brief missing worker default note")
	}
	if b := goalBrief("repose-workspace goal", lead, relaymcp.ToolDelegate, &GoalWorkers{Agent: AgentClaude, Model: "claude-haiku-5-5", Strict: true}); !strings.Contains(b, "Worker policy (strict):") {
		t.Fatalf("brief missing strict worker policy note")
	}

	g.say(lead, "how is it going")
	g.ran(lead, 2)
	if second := g.c.call(1).Text; strings.Contains(second, command) || second != "how is it going" {
		t.Fatalf("the brief went out a second time")
	}

	// New words on an active, unpaused, idle goal wake the lead immediately (AX-12).
	edited := g.goal("PATCH", "/goals/"+lead, map[string]string{"text": "Make the parser twice as fast"})
	if edited.Text != "Make the parser twice as fast" {
		t.Fatalf("edit: %q", edited.Text)
	}
	td = g.ran(lead, 3)
	third := g.c.call(2).Text
	if !strings.Contains(third, "twice as fast") || td.Turns[2].Prompt != "" || td.Turns[2].SystemNote != goalChangedNote {
		t.Fatalf("the idle lead did not wake with the new words: turn=%+v text=%q", td.Turns[2], third)
	}
	g.say(lead, "and now")
	g.ran(lead, 4)
	if strings.Contains(g.c.call(3).Text, "twice as fast") {
		t.Fatalf("the new words went out a second time")
	}

	// While paused, editing text waits for the next turn without auto-waking.
	g.goal("POST", "/goals/"+lead+"/pause", nil)
	g.goal("PATCH", "/goals/"+lead, map[string]string{"text": "Make the parser three times as fast"})
	time.Sleep(50 * time.Millisecond)
	if len(g.thread(lead).Turns) != 4 {
		t.Fatalf("paused edit started a turn: %d turns", len(g.thread(lead).Turns))
	}
	g.say(lead, "go on")
	td = g.ran(lead, 5)
	fifth := g.c.call(4).Text
	if !strings.Contains(fifth, "three times as fast") || !strings.Contains(fifth, "go on") || td.Turns[4].Prompt != "go on" || td.Turns[4].SystemNote != goalChangedNote {
		t.Fatalf("the paused lead was not told the new words on its next turn")
	}
}

func TestABriefThatDidNotArriveGoesOutAgain(t *testing.T) {
	g := newGoalRig(t, "refuse", "ok", "ok")
	lead := g.startGoal("try twice")
	command := "goal steps --thread " + lead
	if !strings.Contains(g.c.call(0).Text, command) {
		t.Fatal("the first turn had no brief")
	}
	g.say(lead, "again")
	g.ran(lead, 2)
	if !strings.Contains(g.c.call(1).Text, command) || !strings.Contains(g.c.call(1).Text, "again") {
		t.Fatal("the brief was lost with the turn that failed")
	}
	g.say(lead, "and on")
	g.ran(lead, 3)
	if strings.Contains(g.c.call(2).Text, command) {
		t.Fatal("the brief went out after it had arrived")
	}
}

func TestAThreadLeadsOneGoal(t *testing.T) {
	g := newGoalRig(t)
	lead := g.startGoal("first goal")
	worker := g.spawn(lead)

	for _, id := range []string{lead, worker} {
		code, out := g.call("POST", "/goals", StartGoalRequest{Text: "second goal", ThreadID: id})
		if code != http.StatusConflict || string(out["code"]) != `"goal_exists"` {
			t.Fatalf("a second goal on %s: %d %s", id, code, out["code"])
		}
	}
	if code, _ := g.call("POST", "/goals", StartGoalRequest{Text: " "}); code != http.StatusBadRequest {
		t.Fatalf("an empty goal: %d", code)
	}
	if code, _ := g.call("POST", "/goals", StartGoalRequest{Text: strings.Repeat("x", maxGoalText+1)}); code != http.StatusBadRequest {
		t.Fatalf("a goal past the limit: %d", code)
	}

	// A thread that exists becomes a lead, and gets the goal as a message.
	td, err := g.srv.runner.CreateThread(t.Context(), g.m, CreateThreadRequest{Agent: AgentClaude, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	g.idle(td.ID)
	goal := g.goal("POST", "/goals", StartGoalRequest{Text: "third goal", ThreadID: td.ID})
	got := g.ran(td.ID, 2)
	if goal.LeadThreadID != td.ID || got.GoalLead != td.ID || got.Turns[1].Prompt != "third goal" || got.Turns[1].SystemNote != goalStartedNote {
		t.Fatalf("lead %q, turn %q", got.GoalLead, got.Turns[1].Prompt)
	}
	if code, out := g.call("GET", "/goals", nil); code != http.StatusOK || strings.Count(string(out["goals"]), `"lead_thread_id"`) != 2 {
		t.Fatalf("goals: %d %s", code, out["goals"])
	}
}

func TestStepsAreKeptAndCheckedBeforeTheyShow(t *testing.T) {
	g := newGoalRig(t)
	lead := g.startGoal("ship the thing")
	worker := g.spawn(lead)
	outsider, err := g.srv.runner.CreateThread(t.Context(), g.m, CreateThreadRequest{Agent: AgentClaude})
	if err != nil {
		t.Fatal(err)
	}
	put := "/goals/" + lead + "/steps"
	name := "Ship it"

	first := g.goal("PUT", put, PutGoalStepsRequest{Name: &name, Now: "planning", Steps: []GoalStepInput{
		{Title: "read the code", State: "doing"},
		{Title: "write the fix", State: "todo", ThreadID: worker},
	}})
	if first.Name != name || first.Now != "planning" || first.NowAt == "" || len(first.Steps) != 2 || first.Steps[1].ThreadID != worker {
		t.Fatalf("steps %+v", first)
	}

	// A step keeps its id by its title, or by the id sent with a new title.
	second := g.goal("PUT", put, steps(
		GoalStepInput{Title: "read the code", State: "done", Proof: "https://example.com/notes"},
		GoalStepInput{ID: first.Steps[1].ID, Title: "write and test the fix", State: "doing", ThreadID: wsPeerID(worker)},
		GoalStepInput{Title: "open the pull request", State: "todo"},
	))
	if second.Revision <= first.Revision || second.Steps[0].ID != first.Steps[0].ID || second.Steps[1].ID != first.Steps[1].ID ||
		second.Steps[2].ID == "" || second.Steps[1].ThreadID != worker || second.Name != name {
		t.Fatalf("ids %+v then %+v", first.Steps, second.Steps)
	}

	for name, bad := range map[string][]GoalStepInput{
		"done without proof":       {{Title: "read the code", State: "done"}},
		"a thread outside":         {{Title: "read the code", State: "doing", ThreadID: outsider.ID}},
		"two steps with one title": {{Title: "same", State: "todo"}, {Title: "same", State: "doing"}},
		"an unknown state":         {{Title: "read the code", State: "finished"}},
		"no title":                 {{Title: " ", State: "todo"}},
	} {
		t.Run(name, func(t *testing.T) { g.t = t; g.refused("PUT", put, steps(bad...)) })
	}
	g.t = t
	many := make([]GoalStepInput, maxGoalSteps+1)
	for i := range many {
		many[i] = GoalStepInput{Title: fmt.Sprintf("step %d", i), State: "todo"}
	}
	g.refused("PUT", put, steps(many...))
	if now := g.goal("GET", "/goals/"+lead, nil); now.Revision != second.Revision || len(now.Steps) != 3 {
		t.Fatalf("a refused write changed the goal: revision %d, %d steps", now.Revision, len(now.Steps))
	}

	// Decisions are kept newest first.
	g.goal("POST", "/goals/"+lead+"/decisions", map[string]string{"what": "use the old API", "why": "the new one is not released"})
	decided := g.goal("POST", "/goals/"+lead+"/decisions", map[string]string{"what": "skip Windows", "why": "no user has it"})
	if len(decided.Decisions) != 2 || decided.Decisions[0].What != "skip Windows" || decided.Decisions[0].ID == decided.Decisions[1].ID {
		t.Fatalf("decisions %+v", decided.Decisions)
	}
	g.refused("POST", "/goals/"+lead+"/decisions", map[string]string{"what": "no reason"})

	// Finish needs every step done, and a later steps write opens the goal again.
	finish := "/goals/" + lead + "/finish"
	g.refused("POST", finish, map[string]string{"now": "all done"})
	done := []GoalStepInput{
		{Title: "read the code", State: "done", Proof: "https://example.com/notes"},
		{Title: "write and test the fix", State: "done", Proof: "https://example.com/c/1", ThreadID: worker},
		{Title: "open the pull request", State: "done", Proof: "https://example.com/pr/1"},
	}
	g.goal("PUT", put, steps(done...))
	// A done step keeps the time it was done when the lead only rewords it.
	before := g.goal("GET", "/goals/"+lead, nil).Steps[0].ChangedAt
	time.Sleep(1100 * time.Millisecond)
	done[0].Note = "You can read how the parser works"
	if s := g.goal("PUT", put, steps(done...)).Steps[0]; s.ChangedAt != before || s.Note != done[0].Note {
		t.Fatalf("a reworded step: %+v, was done at %s", s, before)
	}
	g.refused("POST", finish, map[string]string{"now": "done", "tested": strings.Repeat("a", maxGoalAccount+1)})
	finished := g.goal("POST", finish, map[string]string{"now": "the fix is in a pull request", "tested": "the whole suite", "left_out": "Windows"})
	if finished.FinishedAt == "" || finished.Now != "the fix is in a pull request" || finished.Tested != "the whole suite" || finished.LeftOut != "Windows" {
		t.Fatalf("finish %+v", finished)
	}
	if again := g.goal("PUT", put, steps(append(done, GoalStepInput{Title: "one more", State: "todo"})...)); again.FinishedAt+again.Tested+again.LeftOut != "" {
		t.Fatal("a goal with a new open step still says finished")
	}
	if code, out := g.call("PUT", "/goals/thr-none/steps", steps()); code != http.StatusNotFound {
		t.Fatalf("steps for no goal: %d %s", code, out["error"])
	}
}

func TestAGoalKeepsTheLinksItsLeadNames(t *testing.T) {
	g := newGoalRig(t)
	lead := g.startGoal("show me the page")
	put := func(links any) map[string]any {
		body := map[string]any{"now": "n", "steps": []GoalStepInput{{Title: "a", State: "todo"}}}
		if links != nil {
			body["links"] = links
		}
		return body
	}
	page := GoalLink{Label: "Invoice page", URL: "http://localhost:5173/invoices"}
	path := "/goals/" + lead + "/steps"
	if got := g.goal("PUT", path, put([]GoalLink{page})).Links; len(got) != 1 || got[0] != page {
		t.Fatalf("links %+v", got)
	}
	// Left out, they stay; refused, they stay; an empty list clears them.
	if got := g.goal("PUT", path, put(nil)).Links; len(got) != 1 {
		t.Fatalf("links after a write without them: %+v", got)
	}
	// Up to maxGoalLinks (6) are accepted; maxGoalLinks+1 is refused.
	six := slices.Repeat([]GoalLink{page}, maxGoalLinks)
	if got := g.goal("PUT", path, put(six)).Links; len(got) != maxGoalLinks {
		t.Fatalf("links after maxGoalLinks write: %+v", got)
	}
	for _, bad := range [][]GoalLink{
		{{Label: "", URL: page.URL}},
		{{Label: "run", URL: "javascript:alert(1)"}},
		{{Label: "file", URL: "/home/dev/a.html"}},
		slices.Repeat([]GoalLink{page}, maxGoalLinks+1),
	} {
		g.refused("PUT", path, put(bad))
	}
	if got := g.goal("PUT", path, put([]GoalLink{})).Links; len(got) != 0 {
		t.Fatalf("links after an empty list: %+v", got)
	}
}

func TestAFinishedGoalIsNotWokenByATurnThatEnds(t *testing.T) {
	g := newGoalRig(t)
	lead := g.startGoal("finish and rest")
	worker := g.spawn(lead)
	ended := func(to, from string) string {
		rec := g.bridge(g.srv.relayBridge.handleDeliver, relay.WorkspaceDeliverRequest{
			ThreadID: to, FromID: "ws-x", FromName: "peer", FromThreadID: from, Text: "finished its turn", IsWake: true, WakeKind: relay.KindTurnEnded,
		})
		var out relay.WorkspaceDeliverResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("deliver: %d %s", rec.Code, rec.Body)
		}
		return out.State
	}
	// While the goal is open, a worker's ended turn wakes the lead.
	ended(lead, worker)
	g.ran(lead, 2)

	g.goal("PUT", "/goals/"+lead+"/steps", steps(GoalStepInput{Title: "only", State: "done", Proof: "https://example.com/c/1"}))
	g.goal("POST", "/goals/"+lead+"/finish", map[string]string{"now": "done"})
	if state := ended(lead, worker); state != "delivered" {
		t.Fatalf("the relay heard %q", state)
	}
	ended(worker, lead)
	time.Sleep(100 * time.Millisecond)
	if l, w := g.thread(lead), g.thread(worker); len(l.Turns) != 2 || len(w.Turns) != 0 || len(l.Queue)+len(w.Queue) != 0 {
		t.Fatalf("after the finish: lead ran %q, worker ran %q", prompts(l), prompts(w))
	}
	// What an agent writes still arrives, and so does the person.
	g.deliver(lead, worker, "one more thing")
	g.ran(lead, 3)
}

func TestAGoalSaysWhatChangedOnTheStream(t *testing.T) {
	g := newGoalRig(t)
	events, stop := g.srv.broker.Subscribe()
	defer stop()
	seen := func(kind string) WorkspaceEvent {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			select {
			case ev := <-events:
				if ev.Type == kind {
					return ev
				}
			case <-deadline:
				t.Fatalf("no %s event", kind)
			}
		}
	}
	lead := g.startGoal("watch me")
	if got, ok := seen("goal.updated").Payload.(Goal); !ok || got.LeadThreadID != lead || got.Text != "watch me" {
		t.Fatalf("goal.updated carries %+v", got)
	}
	// Drain any reactive runtime goal.updated emitted when the lead's opening turn finished.
	for {
		select {
		case <-events:
		default:
			goto paused
		}
	}
paused:
	g.goal("POST", "/goals/"+lead+"/pause", nil)
	if got := seen("goal.updated").Payload.(Goal); got.PausedAt == "" {
		t.Fatal("the pause did not reach the stream")
	}
	if code, _ := g.call("DELETE", "/goals/"+lead, nil); code != http.StatusNoContent {
		t.Fatalf("remove: %d", code)
	}
	raw, _ := json.Marshal(seen("goal.removed").Payload)
	if !strings.Contains(string(raw), lead) || g.thread(lead).GoalLead != "" {
		t.Fatalf("goal.removed carries %s, and the thread still says %q", raw, g.thread(lead).GoalLead)
	}
}

func TestAPausedGoalHoldsWhatAgentsStart(t *testing.T) {
	g := newGoalRig(t)
	lead := g.startGoal("pause me")
	paused := g.goal("POST", "/goals/"+lead+"/pause", nil)
	if again := g.goal("POST", "/goals/"+lead+"/pause", nil); again.Revision != paused.Revision || again.PausedAt != paused.PausedAt {
		t.Fatalf("a second pause changed the goal: %d then %d", paused.Revision, again.Revision)
	}

	// A spawn during the pause makes the thread and holds its first turn.
	worker := g.spawn(lead)
	if state := g.deliver(worker, lead, "job one"); state != "delivered" {
		t.Fatalf("the relay heard %q", state)
	}
	g.deliver(worker, lead, "job two")
	td := g.thread(worker)
	if len(td.Turns) != 0 || len(td.Queue) != 2 || td.GoalHold != goalHoldPaused || td.Hold != nil || td.Status != "idle" {
		t.Fatalf("%d turns, %d queued, goal_hold %q, hold %v", len(td.Turns), len(td.Queue), td.GoalHold, td.Hold)
	}

	// What the person types runs, and what the agents sent keeps waiting.
	g.say(worker, "the person asks")
	td = g.ran(worker, 1)
	if td.Turns[0].Prompt != "the person asks" || len(td.Queue) != 2 || td.GoalHold != goalHoldPaused {
		t.Fatalf("ran %q, %d queued, goal_hold %q", prompts(td), len(td.Queue), td.GoalHold)
	}
	// A report to the lead waits too.
	g.deliver(lead, worker, "report")
	if td := g.thread(lead); len(td.Turns) != 1 || td.GoalHold != goalHoldPaused {
		t.Fatalf("the lead ran %q while paused", prompts(td))
	}

	resumed := g.goal("POST", "/goals/"+lead+"/resume", nil)
	if again := g.goal("POST", "/goals/"+lead+"/resume", nil); resumed.PausedAt != "" || again.Revision != resumed.Revision {
		t.Fatalf("resume: paused_at %q, %d then %d", resumed.PausedAt, resumed.Revision, again.Revision)
	}
	td = g.ran(worker, 3)
	if prompts(td) != "the person asks|job one|job two" || td.GoalHold != "" || td.Turns[1].PeerOrigin == nil {
		t.Fatalf("ran %q, goal_hold %q", prompts(td), td.GoalHold)
	}
	if td := g.ran(lead, 2); td.Turns[1].Prompt != "report" || td.GoalHold != "" {
		t.Fatalf("the lead ran %q", prompts(td))
	}
	g.settle()
	time.Sleep(50 * time.Millisecond)
	if n := len(g.thread(worker).Turns); n != 3 {
		t.Fatalf("a held message ran twice: %d turns", n)
	}
}

func TestAnAgentMessageBehindARunningTurnWaitsAtThePause(t *testing.T) {
	g := newGoalRig(t)
	lead := g.startGoal("queue behind")
	g.say(lead, "one")
	g.goal("POST", "/goals/"+lead+"/pause", nil)
	// It arrives while the lead works, so it is queued the ordinary way. (If
	// the turn has ended by now, it waits at the gate: the same for the person.)
	if _, err := g.srv.runner.SendMessage(t.Context(), g.m, lead, SendMessageRequest{Text: "from a worker", Mode: "queue", PeerOrigin: &PeerOrigin{FromID: "ws-w"}}); err != nil {
		t.Fatal(err)
	}
	g.say(lead, "two")
	td := g.ran(lead, 3)
	if prompts(td) != "queue behind|one|two" || len(td.Queue) != 1 || td.GoalHold != goalHoldPaused {
		t.Fatalf("ran %q, %d queued, goal_hold %q", prompts(td), len(td.Queue), td.GoalHold)
	}
	g.goal("POST", "/goals/"+lead+"/resume", nil)
	if td := g.ran(lead, 4); td.Turns[3].Prompt != "from a worker" {
		t.Fatalf("ran %q", prompts(td))
	}
}

func TestAWorkersWorkerBelongsToTheSameGoal(t *testing.T) {
	g := newGoalRig(t)
	lead := g.startGoal("deep work")
	worker := g.spawn(lead)
	helper := g.spawn(worker)
	other, err := g.srv.runner.CreateThread(t.Context(), g.m, CreateThreadRequest{Agent: AgentClaude})
	if err != nil {
		t.Fatal(err)
	}
	stray := g.spawn(other.ID)

	if td := g.thread(helper); td.SpawnedBy != worker || td.GoalLead != lead {
		t.Fatalf("helper: spawned_by %q, goal_lead %q", td.SpawnedBy, td.GoalLead)
	}
	if td := g.thread(stray); td.SpawnedBy != other.ID || td.GoalLead != "" {
		t.Fatalf("a thread outside a goal: spawned_by %q, goal_lead %q", td.SpawnedBy, td.GoalLead)
	}
	goal := g.goal("GET", "/goals/"+lead, nil)
	if !slices.Equal(goal.ThreadIDs, []string{lead, worker, helper}) {
		t.Fatalf("thread_ids %v", goal.ThreadIDs)
	}
	// The pause reaches the helper, and not the thread outside.
	g.goal("POST", "/goals/"+lead+"/pause", nil)
	g.deliver(helper, worker, "held")
	g.deliver(stray, other.ID, "runs")
	g.ran(stray, 1)
	if td := g.thread(helper); len(td.Turns) != 0 || td.GoalHold != goalHoldPaused {
		t.Fatalf("the helper ran %q", prompts(td))
	}

	// A deleted worker leaves the list.
	if code, _ := g.call("DELETE", "/threads/"+helper, nil); code >= 300 {
		t.Fatalf("delete: %d", code)
	}
	if goal := g.goal("GET", "/goals/"+lead, nil); !slices.Equal(goal.ThreadIDs, []string{lead, worker}) {
		t.Fatalf("thread_ids %v after the helper went", goal.ThreadIDs)
	}
}

func TestTheReserveHoldsGoalsAndNotThePerson(t *testing.T) {
	g := newGoalRig(t)
	lead := g.startGoal("mind the limit")
	worker := g.spawn(lead)
	other, err := g.srv.runner.CreateThread(t.Context(), g.m, CreateThreadRequest{Agent: AgentClaude})
	if err != nil {
		t.Fatal(err)
	}
	if code, _ := g.call("PATCH", "/preferences", map[string]int{"usage_reserve": 15}); code != http.StatusBadRequest {
		t.Fatalf("a reserve of 15: %d", code)
	}

	// With no word from the account nothing is held.
	g.reserve(20)
	g.deliver(worker, lead, "one")
	g.ran(worker, 1)

	// One percent under the line runs; at the line it waits.
	g.used(lead, 79, time.Hour)
	g.deliver(worker, lead, "two")
	g.ran(worker, 2)
	g.used(lead, 80, time.Hour)
	g.deliver(worker, lead, "three")
	if td := g.thread(worker); len(td.Turns) != 2 || td.GoalHold != goalHoldReserve || td.Hold != nil {
		t.Fatalf("at the line: ran %q, goal_hold %q", prompts(td), td.GoalHold)
	}
	// The person's message runs, and so does a thread in no goal.
	g.say(worker, "mine")
	if td := g.ran(worker, 3); td.Turns[2].Prompt != "mine" || td.GoalHold != goalHoldReserve {
		t.Fatalf("ran %q, goal_hold %q", prompts(td), td.GoalHold)
	}
	g.deliver(other.ID, lead, "outside")
	g.ran(other.ID, 1)

	// A lower reserve lets it go.
	g.reserve(10)
	if td := g.ran(worker, 4); td.Turns[3].Prompt != "three" || td.GoalHold != "" {
		t.Fatalf("ran %q, goal_hold %q", prompts(td), td.GoalHold)
	}

	// So does a window that drops.
	g.used(lead, 95, time.Hour)
	g.deliver(worker, lead, "four")
	if td := g.thread(worker); len(td.Turns) != 4 || td.GoalHold != goalHoldReserve {
		t.Fatalf("at 95: ran %q, goal_hold %q", prompts(td), td.GoalHold)
	}
	g.used(lead, 40, time.Hour)
	g.ran(worker, 5)

	// And one that resets, which nobody announces.
	g.used(lead, 95, 2*time.Second) // resets_at counts in whole seconds
	g.deliver(worker, lead, "five")
	if n := len(g.thread(worker).Turns); n != 5 {
		t.Fatalf("ran %d turns before the reset", n)
	}
	time.Sleep(2100 * time.Millisecond)
	g.settle()
	g.ran(worker, 6)

	if prefs := g.srv.notifier.GetPreferences(g.m); prefs.UsageReserve != 10 {
		t.Fatalf("usage_reserve %d", prefs.UsageReserve)
	}
}

func TestAHeldThreadWaitsOutThePauseBeforeItGoesOn(t *testing.T) {
	g := newGoalRig(t, "ok", "hold-midturn", "ok")
	lead := g.startGoal("limited")
	g.say(lead, "second")
	g.idle(lead)
	if h := g.thread(lead).Hold; h == nil || h.ContinuesAt == "" {
		t.Fatalf("hold %+v", h)
	}
	g.goal("POST", "/goals/"+lead+"/pause", nil)
	later := time.Now().Add(4 * time.Hour)
	g.srv.runner.continueDueHolds(t.Context(), later)
	time.Sleep(50 * time.Millisecond)
	if td := g.thread(lead); len(td.Turns) != 2 || td.Status == "working" || td.Hold == nil {
		t.Fatalf("went on while paused: %q", prompts(td))
	}
	g.goal("POST", "/goals/"+lead+"/resume", nil)
	g.srv.runner.continueDueHolds(t.Context(), later)
	if td := g.ran(lead, 3); td.Hold != nil || td.Turns[2].SystemNote != continueTurnNote {
		t.Fatalf("after resume: %q, hold %+v", prompts(td), td.Hold)
	}
}

func TestAGoalSurvivesARestart(t *testing.T) {
	g := newGoalRig(t)
	const words = "a secret plan nobody may log"
	lead := g.startGoal(words)
	worker := g.spawn(lead)
	g.goal("PUT", "/goals/"+lead+"/steps", steps(GoalStepInput{Title: "first", State: "done", Proof: "https://example.com/c/1"}))
	g.goal("POST", "/goals/"+lead+"/decisions", map[string]string{"what": "chose", "why": "because"})
	before := g.goal("POST", "/goals/"+lead+"/pause", nil)
	g.deliver(worker, lead, "held over the restart")

	// A file that cannot be read is skipped, and said without what is in it.
	goals := filepath.Join(g.dir, "threads", goalsDirName)
	if err := os.WriteFile(filepath.Join(goals, "thr-broken.json"), []byte(`{"goal": {"text": "`+words), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(goalFilePath(goals, lead)); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the goal's file: %v %v", st, err)
	}
	g.srv.runner.FlushPersistence()
	g.start()

	after := g.goal("GET", "/goals/"+lead, nil)
	if after.Revision != before.Revision || after.Text != words || after.PausedAt != before.PausedAt ||
		len(after.Steps) != 1 || len(after.Decisions) != 1 || !slices.Equal(after.ThreadIDs, []string{lead, worker}) {
		t.Fatalf("after the restart: %+v", after)
	}
	if code, out := g.call("GET", "/goals", nil); code != http.StatusOK || strings.Count(string(out["goals"]), `"lead_thread_id"`) != 1 {
		t.Fatalf("goals after the restart: %s", out["goals"])
	}
	if logs := g.logs.String(); !strings.Contains(logs, "thr-broken") || strings.Contains(logs, words) || strings.Contains(logs, "secret") {
		t.Fatalf("the log on the broken file: %q", logs)
	}

	// Still paused: the worker's turn waits, and the brief does not go out again.
	g.settle()
	time.Sleep(50 * time.Millisecond)
	if td := g.thread(worker); len(td.Turns) != 0 || len(td.Queue) != 1 || td.GoalHold != goalHoldPaused || td.GoalLead != lead {
		t.Fatalf("after the restart the worker ran %q, %d queued, goal_hold %q", prompts(td), len(td.Queue), td.GoalHold)
	}
	g.goal("POST", "/goals/"+lead+"/resume", nil)
	if td := g.ran(worker, 1); td.Turns[0].Prompt != "held over the restart" {
		t.Fatalf("ran %q", prompts(td))
	}
	g.say(lead, "still there?")
	g.ran(lead, 2)
	if strings.Contains(g.c.call(2).Text, "goal steps --thread") {
		t.Fatal("the lead got the brief again after the restart")
	}
}

func TestALeadThatGoesTakesOrClosesItsGoal(t *testing.T) {
	g := newGoalRig(t)

	// An archived lead: the goal stays readable and starts nothing.
	lead := g.startGoal("archive me")
	worker := g.spawn(lead)
	settled := true
	if code, _ := g.call("PATCH", "/threads/"+lead, UpdateThreadRequest{Settled: &settled}); code != http.StatusOK {
		t.Fatalf("archive: %d", code)
	}
	if goal := g.goal("GET", "/goals/"+lead, nil); goal.Text != "archive me" {
		t.Fatalf("the goal of an archived lead: %+v", goal)
	}
	g.deliver(worker, lead, "after the lead went")
	if td := g.thread(worker); len(td.Turns) != 0 || td.GoalHold != goalHoldPaused {
		t.Fatalf("a worker of an archived lead ran %q, goal_hold %q", prompts(td), td.GoalHold)
	}
	settled = false
	if code, _ := g.call("PATCH", "/threads/"+lead, UpdateThreadRequest{Settled: &settled}); code != http.StatusOK {
		t.Fatalf("reopen: %d", code)
	}
	g.settle()
	g.ran(worker, 1)

	// A deleted lead takes the goal, its file and its marks on the others.
	// What waited stays in the queue.
	g.goal("POST", "/goals/"+lead+"/pause", nil)
	g.deliver(worker, lead, "held")
	if code, _ := g.call("DELETE", "/threads/"+lead, nil); code >= 300 {
		t.Fatalf("delete: %d", code)
	}
	if code, _ := g.call("GET", "/goals/"+lead, nil); code != http.StatusNotFound {
		t.Fatalf("the goal of a deleted lead answers %d", code)
	}
	if _, err := os.Stat(goalFilePath(filepath.Join(g.dir, "threads", goalsDirName), lead)); !os.IsNotExist(err) {
		t.Fatalf("the goal's file is still there: %v", err)
	}
	g.settle()
	if td := g.ran(worker, 1); td.GoalLead != "" || td.GoalHold != "" || td.SpawnedBy != lead || len(td.Queue) != 1 {
		t.Fatalf("the worker: goal_lead %q, goal_hold %q, spawned_by %q, %d queued", td.GoalLead, td.GoalHold, td.SpawnedBy, len(td.Queue))
	}
}

// ---------- the review of 2026-12-22 ----------

func (g *goalRig) finish(lead string) {
	g.t.Helper()
	g.goal("PUT", "/goals/"+lead+"/steps", steps(GoalStepInput{Title: "only", State: "done", Proof: "https://example.com/c/1"}))
	g.goal("POST", "/goals/"+lead+"/finish", map[string]string{"now": "done"})
}

func (g *goalRig) turnEnded(to, from string) {
	g.t.Helper()
	rec := g.bridge(g.srv.relayBridge.handleDeliver, relay.WorkspaceDeliverRequest{
		ThreadID: to, FromID: "ws-x", FromName: "peer", FromThreadID: from, Text: "finished its turn", IsWake: true, WakeKind: relay.KindTurnEnded,
	})
	if rec.Code != http.StatusOK {
		g.t.Fatalf("deliver: %d %s", rec.Code, rec.Body)
	}
}

func TestTheThreadCapKeepsALeadAndItsGoal(t *testing.T) {
	g := newGoalRig(t)
	lead := g.startGoal("outlive the cap")
	worker := g.spawn(lead)
	g.goal("PUT", "/goals/"+lead+"/steps", steps(GoalStepInput{Title: "kept", State: "done", Proof: "https://example.com/c/1"}))
	settled := true
	if code, _ := g.call("PATCH", "/threads/"+lead, UpdateThreadRequest{Settled: &settled}); code != http.StatusOK {
		t.Fatalf("archive: %d", code)
	}
	g.srv.runner.mu.Lock()
	g.srv.runner.maxUserThreads = 20
	g.srv.runner.mu.Unlock()
	time.Sleep(1100 * time.Millisecond) // the worker is the oldest thread by a whole second
	for i := 0; i < 20+5; i++ {
		if _, err := g.srv.runner.CreateThread(t.Context(), g.m, CreateThreadRequest{Agent: AgentClaude, Title: fmt.Sprintf("filler %d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	g.srv.runner.FlushPersistence()
	g.settle()
	if code, _ := g.call("GET", "/threads/"+worker, nil); code != http.StatusNotFound {
		t.Fatalf("the oldest thread is still there (%d): the cap did not bite", code)
	}
	if code, _ := g.call("GET", "/threads/"+lead, nil); code != http.StatusOK {
		t.Fatalf("the cap took a thread that leads a goal: %d", code)
	}
	goal := g.goal("GET", "/goals/"+lead, nil)
	if len(goal.Steps) != 1 || !slices.Equal(goal.ThreadIDs, []string{lead}) {
		t.Fatalf("after the cap: %d steps, thread_ids %v", len(goal.Steps), goal.ThreadIDs)
	}
}

func TestWorkAfterTheFinishOpensTheGoalAgain(t *testing.T) {
	g := newGoalRig(t)
	lead := g.startGoal("finish, then more")
	worker := g.spawn(lead)
	g.goal("PUT", "/goals/"+lead+"/steps", steps(GoalStepInput{Title: "only", State: "done", Proof: "https://example.com/c/1"}))
	g.goal("POST", "/goals/"+lead+"/finish", map[string]string{"now": "done", "tested": "go test", "left_out": "none"})

	// A casual user follow-up does NOT wipe finished_at, tested, or left_out (AX-7),
	// and delivers the one-shot post-finish guidance without adding a system note.
	g.say(lead, "quick question: why SQLite?")
	td := g.ran(lead, 2)
	if td.Turns[1].Prompt != "quick question: why SQLite?" || td.Turns[1].SystemNote != "" {
		t.Fatalf("post-finish follow-up turn: %+v", td.Turns[1])
	}
	if callText := g.c.call(1).Text; !strings.Contains(callText, "This goal is finished") || !strings.Contains(callText, `step --title "..." --state doing`) || !strings.Contains(callText, "quick question: why SQLite?") {
		t.Fatalf("post-finish guidance missing: %q", callText)
	}
	if goal := g.goal("GET", "/goals/"+lead, nil); goal.FinishedAt == "" || goal.Tested != "go test" || goal.LeftOut != "none" {
		t.Fatalf("casual follow-up wiped finished metadata: %+v", goal)
	}
	// A second follow-up on the finished goal does not repeat the guidance.
	g.say(lead, "one more question")
	g.ran(lead, 3)
	if callText := g.c.call(2).Text; callText != "one more question" {
		t.Fatalf("post-finish guidance repeated: %q", callText)
	}

	// Publishing an open step reopens the goal so a worker's ended turn wakes the lead.
	g.goal("PATCH", "/goals/"+lead+"/step", map[string]any{"title": "follow-up fix", "state": "todo"})
	if goal := g.goal("GET", "/goals/"+lead, nil); goal.FinishedAt != "" || goal.Tested != "" || goal.LeftOut != "" {
		t.Fatalf("open step did not reopen finished goal: %+v", goal)
	}
	g.turnEnded(lead, worker)
	g.ran(lead, 4)

	// A new worker joining opens it too, and suppresses any armed post-finish reminder.
	g.finish(lead)
	g.spawn(lead)
	if goal := g.goal("GET", "/goals/"+lead, nil); goal.FinishedAt != "" {
		t.Fatal("the goal still says finished after a new worker joined")
	}
	g.say(lead, "carry on")
	g.ran(lead, 5)
	if strings.Contains(g.c.call(4).Text, "This goal is finished") {
		t.Fatalf("reopened goal still received post-finish reminder: %q", g.c.call(4).Text)
	}
}

func TestWhatThePersonTypedRunsWhenTheLimitLiftsInAPausedGoal(t *testing.T) {
	g := newGoalRig(t, "ok", "hold-midturn", "ok")
	lead := g.startGoal("limited and paused")
	g.say(lead, "second")
	g.idle(lead)
	g.goal("POST", "/goals/"+lead+"/pause", nil)
	g.say(lead, "typed while it waited")
	if td := g.thread(lead); len(td.Turns) != 2 || len(td.Queue) != 1 {
		t.Fatalf("%d turns, %d queued", len(td.Turns), len(td.Queue))
	}
	g.srv.runner.continueDueHolds(t.Context(), time.Now().Add(4*time.Hour))
	td := g.ran(lead, 3)
	if !strings.Contains(g.c.call(2).Text, "typed while it waited") || len(td.Queue) != 0 {
		t.Fatalf("the person's message did not run: %q, %d queued", prompts(td), len(td.Queue))
	}
}

func TestASlashCommandGoesOutBareAndTheGoalsNoteWaits(t *testing.T) {
	g := newGoalRig(t)
	lead := g.startGoal("old words")
	// Pause first so PATCH queues the note for the next turn without auto-waking (AX-12).
	g.goal("POST", "/goals/"+lead+"/pause", nil)
	g.goal("PATCH", "/goals/"+lead, map[string]string{"text": "brand new words"})
	g.say(lead, "/review the diff")
	td := g.ran(lead, 2)
	if got := g.c.call(1).Text; got != "/review the diff" || td.Turns[1].SystemNote != "" {
		t.Fatalf("the command went out as %q with the note %q", got, td.Turns[1].SystemNote)
	}
	g.say(lead, "go on")
	td = g.ran(lead, 3)
	if !strings.Contains(g.c.call(2).Text, "brand new words") || td.Turns[2].SystemNote != goalChangedNote {
		t.Fatal("the new words were lost behind the command")
	}
}

func TestANewAgentMessageWaitsBehindTheHeldOnes(t *testing.T) {
	g := newGoalRig(t)
	lead := g.startGoal("keep the order")
	worker := g.spawn(lead)
	g.reserve(20)
	// The window is full until it resets, and nobody says when it has.
	g.used(lead, 95, 2*time.Second)
	g.deliver(worker, lead, "first")
	if td := g.thread(worker); len(td.Turns) != 0 || len(td.Queue) != 1 {
		t.Fatalf("%d turns, %d queued", len(td.Turns), len(td.Queue))
	}
	time.Sleep(2100 * time.Millisecond)
	g.deliver(worker, lead, "second")
	if td := g.ran(worker, 2); prompts(td) != "first|second" || td.GoalHold != "" {
		t.Fatalf("ran %q, goal_hold %q", prompts(td), td.GoalHold)
	}
}

func TestAnOpenedGateWaitsForARewindAndATurnThatUnwinds(t *testing.T) {
	g := newGoalRig(t)
	lead := g.startGoal("guarded")
	worker := g.spawn(lead)
	g.goal("POST", "/goals/"+lead+"/pause", nil)
	g.deliver(worker, lead, "held")
	r := g.srv.runner
	td, err := r.ensureManagedThread(t.Context(), g.m, worker)
	if err != nil {
		t.Fatal(err)
	}
	top := r.threadWorktreeTop(t.Context(), g.m, td)
	unwinding := make(chan struct{})
	r.mu.Lock()
	r.rewindingWorktrees[top] = true
	r.cancelling[threadKey(g.m, worker)] = unwinding
	r.mu.Unlock()

	g.goal("POST", "/goals/"+lead+"/resume", nil)
	time.Sleep(50 * time.Millisecond)
	if td := g.thread(worker); len(td.Turns) != 0 || td.GoalHold == "" {
		t.Fatalf("a turn started in a worktree that is being rewound: %d turns, goal_hold %q", len(td.Turns), td.GoalHold)
	}
	r.mu.Lock()
	delete(r.rewindingWorktrees, top)
	r.mu.Unlock()
	g.settle()
	// The turn is the thread's, and its agent waits for the turn before it.
	if _, ok := waitGoal(func() bool { return len(g.thread(worker).Turns) == 1 }); !ok {
		t.Fatal("the held message did not start once the rewind was over")
	}
	time.Sleep(300 * time.Millisecond)
	if g.c.calls() != 1 {
		t.Fatalf("the agent started before the turn before it had unwound: %d calls", g.c.calls())
	}
	close(unwinding)
	g.ran(worker, 1)
	if g.c.calls() != 2 {
		t.Fatalf("%d agent calls", g.c.calls())
	}
}

func waitGoal(ok func() bool) (time.Duration, bool) {
	start := time.Now()
	for time.Since(start) < 5*time.Second {
		if ok() {
			return time.Since(start), true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return time.Since(start), false
}

// calls is how many times the scripted agent has been started.
func (s *claudeScript) calls() int {
	raw, err := os.ReadFile(filepath.Join(s.dir, "n"))
	if err != nil {
		return 0
	}
	var n int
	_, _ = fmt.Sscan(string(raw), &n)
	return n
}

func TestAMachineFullOfGoalsSaysSo(t *testing.T) {
	g := newGoalRig(t)
	td, err := g.srv.runner.CreateThread(t.Context(), g.m, CreateThreadRequest{Agent: AgentClaude})
	if err != nil {
		t.Fatal(err)
	}
	r := g.srv.runner
	r.mu.Lock()
	for i := 0; i < maxGoals; i++ {
		id := fmt.Sprintf("thr-full%04d", i)
		r.goals[threadKey("elsewhere", id)] = &goalRecord{Version: goalStoreVersion, Goal: Goal{LeadThreadID: id, Machine: "elsewhere", Text: "x"}}
	}
	r.mu.Unlock()
	for _, req := range []StartGoalRequest{{Text: "one too many", ThreadID: td.ID}, {Text: "one too many", Agent: AgentClaude}} {
		code, out := g.call("POST", "/goals", req)
		if code != http.StatusBadRequest || len(out["code"]) != 0 {
			t.Fatalf("goal past the cap (thread %q): %d %s %s", req.ThreadID, code, out["code"], out["error"])
		}
	}
}

func TestRemovingAGoalStartsNothingItHeld(t *testing.T) {
	for _, how := range []string{"remove the goal", "delete the lead"} {
		t.Run(how, func(t *testing.T) {
			g := newGoalRig(t)
			lead := g.startGoal("out of hand")
			worker := g.spawn(lead)
			g.goal("POST", "/goals/"+lead+"/pause", nil)
			g.deliver(worker, lead, "held")
			path := "/goals/" + lead
			if how == "delete the lead" {
				path = "/threads/" + lead
			}
			if code, _ := g.call("DELETE", path, nil); code >= 300 {
				t.Fatalf("%s: %d", how, code)
			}
			g.settle()
			time.Sleep(100 * time.Millisecond)
			td := g.thread(worker)
			if len(td.Turns) != 0 || len(td.Queue) != 1 || td.GoalHold != "" || td.GoalLead != "" || td.Status != "idle" {
				t.Fatalf("%d turns, %d queued, goal_hold %q, goal_lead %q", len(td.Turns), len(td.Queue), td.GoalHold, td.GoalLead)
			}
			// The message is the person's to run or remove.
			if code, _ := g.call("DELETE", "/threads/"+worker+"/queue/"+td.Queue[0].ID, nil); code != http.StatusOK {
				t.Fatalf("remove the held message: %d", code)
			}
		})
	}
}

func TestNoSecondBriefAfterAMessageWentInLive(t *testing.T) {
	g := newGoalRig(t, "steered", "ok")
	goal := g.goal("POST", "/goals", StartGoalRequest{Text: "background work", Agent: AgentClaude})
	lead := goal.LeadThreadID
	g.c.hanging()
	if code, out := g.call("POST", "/threads/"+lead+"/messages", SendMessageRequest{Text: "also this", Mode: "steer"}); code != http.StatusOK {
		t.Fatalf("steer: %d %s", code, out["error"])
	}
	if td := g.ran(lead, 2); g.c.calls() != 1 {
		t.Fatalf("the message did not go in live: %q, %d agent calls", prompts(td), g.c.calls())
	}
	g.say(lead, "and then")
	td := g.ran(lead, 3)
	if strings.Contains(g.c.call(1).Text, "goal steps --thread") || td.Turns[2].SystemNote != "" {
		t.Fatalf("the brief went out a second time, with the note %q", td.Turns[2].SystemNote)
	}
}

func TestAnOpenedGateStartsAnAccountsThreadsApart(t *testing.T) {
	g := newGoalRig(t)
	g.srv.runner.goalStagger = holdStagger
	lead := g.startGoal("not all at once")
	one, two := g.spawn(lead), g.spawn(lead)
	g.goal("POST", "/goals/"+lead+"/pause", nil)
	g.deliver(one, lead, "job")
	g.deliver(two, lead, "job")
	g.goal("POST", "/goals/"+lead+"/resume", nil)
	time.Sleep(300 * time.Millisecond)
	g.settle()
	a, b := g.thread(one), g.thread(two)
	if len(a.Turns)+len(b.Turns) != 1 || len(a.Queue)+len(b.Queue) != 1 {
		t.Fatalf("%d and %d turns started together", len(a.Turns), len(b.Turns))
	}
	waiting := b
	if len(a.Turns) == 0 {
		waiting = a
	}
	if waiting.GoalHold != goalHoldPaused && waiting.GoalHold != goalHoldReserve {
		t.Fatalf("the thread that waits its turn says goal_hold %q", waiting.GoalHold)
	}
	// Its turn comes.
	g.srv.runner.mu.Lock()
	clear(g.srv.runner.holdStarted)
	g.srv.runner.mu.Unlock()
	g.settle()
	g.ran(one, 1)
	g.ran(two, 1)
}

func TestAHeldAgentMessageReachesTheClientWithItsSender(t *testing.T) {
	g := newGoalRig(t)
	lead := g.startGoal("who sent it")
	worker := g.spawn(lead)
	g.goal("POST", "/goals/"+lead+"/pause", nil)
	g.deliver(lead, worker, "report")
	_, out := g.call("GET", "/threads/"+lead, nil)
	var thread struct {
		Queue []struct {
			PeerOrigin *struct {
				FromThreadID string `json:"from_thread_id"`
			} `json:"peer_origin"`
		} `json:"queue"`
	}
	if err := json.Unmarshal(out["thread"], &thread); err != nil || len(thread.Queue) != 1 || thread.Queue[0].PeerOrigin == nil || thread.Queue[0].PeerOrigin.FromThreadID != worker {
		t.Fatalf("the queue the client reads: %s", out["thread"])
	}
}

func TestACommitOpensAsProof(t *testing.T) {
	g := newGoalRig(t)
	repo := filepath.Join(g.dir, "repo")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "-b", "main")
	write("calc.py", "def add(a, b):\n    return a + b\n")
	git("add", ".")
	git("commit", "-q", "-m", "calc: add")
	write("calc.py", "def add(a, b):\n    return a + b\n\ndef sub(a, b):\n    return a - b\n")
	write("notes.txt", "one\n")
	git("add", ".")
	git("commit", "-q", "-m", "calc: subtract")
	sha := git("rev-parse", "HEAD")

	get := func(path string) (int, GitCommitView, map[string]json.RawMessage) {
		rec := httptest.NewRecorder()
		g.srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/machines/"+g.m+path, nil))
		var c GitCommitView
		raw := map[string]json.RawMessage{}
		_ = json.Unmarshal(rec.Body.Bytes(), &c)
		_ = json.Unmarshal(rec.Body.Bytes(), &raw)
		return rec.Code, c, raw
	}
	// The short id a lead writes as proof finds the commit.
	code, c, _ := get("/git/commits/" + sha[:7])
	if code != http.StatusOK || c.SHA != sha || c.Subject != "calc: subtract" || parseRFC3339(c.AuthorTime).IsZero() || c.Truncated {
		t.Fatalf("%d %+v", code, c)
	}
	if len(c.Files) != 2 || c.Additions != 4 || c.Deletions != 0 || !strings.Contains(c.Patch, "+def sub(a, b):") || strings.Contains(c.Patch, "calc: subtract") {
		t.Fatalf("files %+v, +%d -%d, patch %q", c.Files, c.Additions, c.Deletions, c.Patch)
	}
	for _, f := range c.Files {
		if (f.Path == "calc.py" && f.Additions != 3) || (f.Path == "notes.txt" && f.Additions != 1) {
			t.Fatalf("counts %+v", c.Files)
		}
	}
	if code, c, _ := get("/git/commits/" + sha + "?worktree=" + repo); code != http.StatusOK || c.SHA != sha {
		t.Fatalf("with its worktree named: %d", code)
	}

	// A patch past the cap is cut, and says so.
	write("big.txt", strings.Repeat("a line of a very large file\n", maxCommitPatchBytes/20))
	git("add", ".")
	git("commit", "-q", "-m", "big")
	if code, c, _ := get("/git/commits/" + git("rev-parse", "HEAD")); code != http.StatusOK || !c.Truncated || len(c.Patch) > maxCommitPatchBytes || len(c.Files) != 1 {
		t.Fatalf("a large commit: %d, truncated %v, %d bytes", code, c.Truncated, len(c.Patch))
	}

	for path, want := range map[string]int{
		"/git/commits/" + strings.Repeat("0", 40):          http.StatusNotFound,
		"/git/commits/HEAD":                                http.StatusBadRequest,
		"/git/commits/--output=x":                          http.StatusBadRequest,
		"/git/commits/" + sha + "?worktree=" + t.TempDir(): http.StatusBadRequest,
		"/git/commits/" + sha + "?worktree=../../etc":      http.StatusBadRequest,
	} {
		if code, _, raw := get(path); code != want || len(raw["error"]) == 0 {
			t.Fatalf("%s: %d, want %d", path, code, want)
		}
	}
}

func TestThePersonsAnswerIsADecisionOfTheirs(t *testing.T) {
	g := newGoalRig(t)
	lead := g.startGoal("ask me")
	worker := g.spawn(lead)
	outside, err := g.srv.runner.CreateThread(t.Context(), g.m, CreateThreadRequest{Agent: AgentClaude})
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("Which database should the new service keep its rows in? ", 8)
	// ask raises a question in a thread, as its agent does, and answers it
	// through the route the person's client uses.
	ask := func(thread, question string, body ApprovalDecisionRequest) {
		t.Helper()
		done := make(chan struct{})
		go func() {
			defer close(done)
			g.srv.runner.requestQuestionnaire(t.Context(), g.m, thread, "turn-none", "", AgentClaude, "", []QuestionItem{{
				ID: "q1", Question: question, Options: []QuestionOption{{Value: "Postgres", Label: "Postgres"}, {Value: "SQLite", Label: "SQLite"}},
			}})
		}()
		var id string
		if _, ok := waitGoal(func() bool {
			for _, ap := range g.thread(thread).PendingApprovals {
				if ap.Status == "pending" {
					id = ap.ID
				}
			}
			return id != ""
		}); !ok {
			t.Fatal("no question came up")
		}
		if code, out := g.call("POST", "/approvals/"+id, body); code != http.StatusOK {
			t.Fatalf("answer: %d %s", code, out["error"])
		}
		<-done
	}
	answer := ApprovalDecisionRequest{Decision: "submit", Answers: map[string]QuestionAnswer{"q1": {Selected: []string{"Postgres"}}}}

	ask(worker, long, answer)
	goal := g.goal("GET", "/goals/"+lead, nil)
	if len(goal.Decisions) != 1 {
		t.Fatalf("%d decisions after an answer", len(goal.Decisions))
	}
	d := goal.Decisions[0]
	if d.By != "you" || !strings.Contains(d.What, "Postgres") || !strings.HasPrefix(d.Why, "Which database") ||
		len([]rune(d.Why)) > maxGoalWhy || len([]rune(d.What)) > maxGoalWhat {
		t.Fatalf("decision %+v", d)
	}

	// A dismissal is kept as left to the agent; a question outside a goal is not kept.
	ask(worker, "And the cache?", ApprovalDecisionRequest{Decision: "dismiss"})
	ask(outside.ID, "Unrelated?", answer)
	// The lead's own decisions carry no such mark.
	g.goal("POST", "/goals/"+lead+"/decisions", map[string]string{"what": "use UTC", "why": "one clock"})
	goal = g.goal("GET", "/goals/"+lead, nil)
	if len(goal.Decisions) != 3 || goal.Decisions[0].By != "" || goal.Decisions[1].What != leftToAgent || goal.Decisions[1].Why != "And the cache?" || goal.Decisions[2].By != "you" {
		t.Fatalf("decisions %+v", goal.Decisions)
	}
}

// ---------- after main's delegate_task ----------

func TestBothKindsOfChildJoinTheGoal(t *testing.T) {
	g := newGoalRig(t)
	lead := g.startGoal("two kinds of worker")
	visible := g.spawn(lead)
	g.hidden = true
	tucked := g.spawn(lead)
	deeper := g.spawn(tucked)

	v, h, d := g.thread(visible), g.thread(tucked), g.thread(deeper)
	// spawned_by is the thread that started it, for every kind.
	if v.SpawnedBy != lead || h.SpawnedBy != lead || d.SpawnedBy != tucked {
		t.Fatalf("spawned_by %q, %q, %q", v.SpawnedBy, h.SpawnedBy, d.SpawnedBy)
	}
	if v.IsSubagent || v.ParentThreadID != "" || !h.IsSubagent || h.ParentThreadID != lead {
		t.Fatalf("kinds: visible %+v / tucked %+v", v.ThreadSummary, h.ThreadSummary)
	}
	if v.GoalLead != lead || h.GoalLead != lead || d.GoalLead != lead {
		t.Fatalf("goal_lead %q, %q, %q", v.GoalLead, h.GoalLead, d.GoalLead)
	}
	if goal := g.goal("GET", "/goals/"+lead, nil); !slices.Equal(goal.ThreadIDs, []string{lead, visible, tucked, deeper}) {
		t.Fatalf("thread_ids %v", goal.ThreadIDs)
	}
	// The gate holds both kinds.
	g.goal("POST", "/goals/"+lead+"/pause", nil)
	g.deliver(visible, lead, "job")
	g.deliver(tucked, lead, "job")
	if v, h := g.thread(visible), g.thread(tucked); len(v.Turns)+len(h.Turns) != 0 || v.GoalHold != goalHoldPaused || h.GoalHold != goalHoldPaused {
		t.Fatalf("held: %q and %q", v.GoalHold, h.GoalHold)
	}
	// A thread an agent outside Workspace started still counts as spawned.
	rec := g.bridge(g.srv.relayBridge.handleSpawn, relay.WorkspaceSpawnRequest{FromID: "tmux-7", Agent: "claude", Title: "from a pane", TopLevel: true})
	var out relay.WorkspaceSpawnResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("spawn from a pane: %d %s", rec.Code, rec.Body)
	}
	if td := g.thread(out.Peer.ThreadID); td.SpawnedBy != "tmux-7" || td.GoalLead != "" {
		t.Fatalf("from a pane: spawned_by %q, goal_lead %q", td.SpawnedBy, td.GoalLead)
	}
}

func TestAQuestionThatShowsOnTheParentIsAnsweredOnce(t *testing.T) {
	g := newGoalRig(t)
	lead := g.startGoal("one question, one answer")
	g.hidden = true
	tucked := g.spawn(lead)
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.srv.runner.requestQuestionnaire(t.Context(), g.m, tucked, "turn-none", "", AgentClaude, "", []QuestionItem{{
			ID: "q1", Question: "Which port?", Options: []QuestionOption{{Value: "8080", Label: "8080"}, {Value: "3000", Label: "3000"}},
		}})
	}()
	pending := func(id string) []PendingApproval {
		var out []PendingApproval
		for _, ap := range g.thread(id).PendingApprovals {
			if ap.Status == "pending" {
				out = append(out, ap)
			}
		}
		return out
	}
	if _, ok := waitGoal(func() bool { return len(pending(tucked)) == 1 && len(pending(lead)) == 1 }); !ok {
		t.Fatalf("the question: %d on the child, %d on the parent", len(pending(tucked)), len(pending(lead)))
	}
	// One question under one id: the parent's copy names the thread that asked.
	onChild, onParent := pending(tucked)[0], pending(lead)[0]
	if onChild.ID != onParent.ID || onParent.SubagentThreadID != tucked {
		t.Fatalf("child %q, parent %q naming %q", onChild.ID, onParent.ID, onParent.SubagentThreadID)
	}
	answer := ApprovalDecisionRequest{Decision: "submit", Answers: map[string]QuestionAnswer{"q1": {Selected: []string{"8080"}}}}
	if code, out := g.call("POST", "/approvals/"+onParent.ID, answer); code != http.StatusOK {
		t.Fatalf("answer: %d %s", code, out["error"])
	}
	<-done
	if code, _ := g.call("POST", "/approvals/"+onParent.ID, answer); code == http.StatusOK {
		t.Fatal("the same question took a second answer")
	}
	if len(pending(tucked))+len(pending(lead)) != 0 {
		t.Fatal("a thread still waits on the answered question")
	}
	if goal := g.goal("GET", "/goals/"+lead, nil); len(goal.Decisions) != 1 || goal.Decisions[0].By != "you" {
		t.Fatalf("decisions %+v", goal.Decisions)
	}
}

func TestAHeldTurnEndedWakeIsDroppedOnceTheGoalIsFinished(t *testing.T) {
	g := newGoalRig(t)
	lead := g.startGoal("finish with a wake in the queue")
	worker := g.spawn(lead)
	g.goal("POST", "/goals/"+lead+"/pause", nil)
	// The worker reports, then its turn ends: both wait at the pause.
	g.deliver(lead, worker, "report")
	g.turnEnded(lead, worker)
	g.finish(lead) // the lead's own command, as it runs it while it reads the report
	g.goal("POST", "/goals/"+lead+"/resume", nil)
	g.ran(lead, 2)
	time.Sleep(100 * time.Millisecond)
	if td := g.thread(lead); prompts(td) != "finish with a wake in the queue|report" || len(td.Queue) != 0 || td.GoalHold != "" {
		t.Fatalf("ran %q, %d queued, goal_hold %q", prompts(td), len(td.Queue), td.GoalHold)
	}
}

// ---------- UX-20, UX-22, AX-4, AX-5, AX-6 ----------

func TestRemovedWorkerWorktreeCommitFallback(t *testing.T) {
	g := newGoalRig(t)
	repo := filepath.Join(g.dir, "repo")
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "base.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(repo, "add", ".")
	git(repo, "commit", "-q", "-m", "base")

	// Create a sibling worktree, commit on its branch, merge to main, and remove it (Rule 5).
	wt := filepath.Join(g.dir, "repo-step-1")
	git(repo, "worktree", "add", "-q", "-b", "step-1", wt)
	if err := os.WriteFile(filepath.Join(wt, "worker.txt"), []byte("done\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(wt, "add", ".")
	git(wt, "commit", "-q", "-m", "worker step 1")
	sha := git(wt, "rev-parse", "HEAD")
	git(repo, "merge", "-q", "--no-ff", "step-1", "-m", "merge step 1")
	git(repo, "worktree", "remove", wt)

	get := func(path string) (int, GitCommitView) {
		rec := httptest.NewRecorder()
		g.srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/machines/"+g.m+path, nil))
		var c GitCommitView
		_ = json.Unmarshal(rec.Body.Bytes(), &c)
		return rec.Code, c
	}

	// Removed sibling worktree falls back cleanly to repoRoot (UX-20).
	if code, c := get("/git/commits/" + sha[:7] + "?worktree=" + wt); code != http.StatusOK || c.SHA != sha {
		t.Fatalf("removed sibling worktree: %d %+v", code, c)
	}

	// A recorded thread worktree at a custom removed path also falls back to repoRoot.
	lead := g.startGoal("inspect removed thread wt")
	customRemoved := filepath.Join(t.TempDir(), "deleted-worker-wt")
	g.srv.runner.mu.Lock()
	g.srv.runner.managed[threadKey(g.m, lead)].Worktree = customRemoved
	g.srv.runner.mu.Unlock()
	if code, c := get("/git/commits/" + sha[:7] + "?worktree=" + customRemoved); code != http.StatusOK || c.SHA != sha {
		t.Fatalf("recorded removed thread worktree: %d %+v", code, c)
	}

	// Malicious or unrelated paths still return 400.
	for _, bad := range []string{t.TempDir(), "/etc", "../../etc", filepath.Join(g.dir, "repo-step-1/../etc")} {
		if code, _ := get("/git/commits/" + sha[:7] + "?worktree=" + bad); code != http.StatusBadRequest {
			t.Fatalf("bad worktree %q: got %d, want 400", bad, code)
		}
	}
}

func TestRenameGoalUpdatesNameAuthoritatively(t *testing.T) {
	g := newGoalRig(t)
	lead := g.startGoal("speed up indexing")

	renamed := g.goal("PATCH", "/goals/"+lead, map[string]any{"name": "Index speed"})
	if renamed.Name != "Index speed" || renamed.Text != "speed up indexing" {
		t.Fatalf("rename: %+v", renamed)
	}
	// Combined name + workers patch works atomically on valid inputs.
	combined := g.goal("PATCH", "/goals/"+lead, map[string]any{
		"name":    strings.Repeat("n", maxGoalName),
		"workers": GoalWorkers{Agent: AgentClaude, Model: "claude-haiku-5-5"},
	})
	if len([]rune(combined.Name)) != maxGoalName || combined.Workers == nil || combined.Workers.Model != "claude-haiku-5-5" {
		t.Fatalf("combined patch: %+v", combined)
	}
	// Too-long name fails 400 and does NOT mutate workers.
	if code, _ := g.call("PATCH", "/goals/"+lead, map[string]any{
		"name":    strings.Repeat("x", maxGoalName+1),
		"workers": nil,
	}); code != http.StatusBadRequest {
		t.Fatalf("too-long name: %d, want 400", code)
	}
	if cur := g.goal("GET", "/goals/"+lead, nil); cur.Workers == nil {
		t.Fatalf("invalid name partially cleared workers")
	}
}

func TestGoalNowStepSettleWorkerAndLiveEndpoint(t *testing.T) {
	g := newGoalRig(t, "ok", "hang", "ok")
	lead := g.startGoal("ship incremental cli")
	idleWorker := g.spawn(lead)
	busyWorker := g.spawn(lead)

	// Relaxed character caps (AX-5).
	longName := strings.Repeat("a", 75)
	longNow := strings.Repeat("b", 300)
	longTitle := strings.Repeat("c", 150)
	longNote := strings.Repeat("d", 300)
	first := g.goal("PUT", "/goals/"+lead+"/steps", PutGoalStepsRequest{
		Name: &longName,
		Now:  longNow,
		Steps: []GoalStepInput{
			{Title: longTitle, State: "doing", ThreadID: idleWorker, Note: longNote},
		},
	})
	if first.Name != longName || first.Now != longNow || first.Steps[0].Title != longTitle || first.Steps[0].Note != longNote {
		t.Fatalf("relaxed caps failed: %+v", first)
	}
	step1ID := first.Steps[0].ID

	// PATCH /step appends a second step without wiping the first.
	added := g.goal("PATCH", "/goals/"+lead+"/step", map[string]any{
		"title": "verify live endpoint",
		"state": "todo",
		"now":   "added second step",
	})
	if len(added.Steps) != 2 || added.Steps[0].ID != step1ID || added.Now != "added second step" {
		t.Fatalf("patch append: %+v", added)
	}

	// PATCH /step by id updates only specified fields (keeps note & thread_id!).
	patched := g.goal("PATCH", "/goals/"+lead+"/step", map[string]any{
		"id":    step1ID,
		"state": "done",
		"proof": "verified: unit tests pass",
	})
	if patched.Steps[0].State != "done" || patched.Steps[0].Proof != "verified: unit tests pass" ||
		patched.Steps[0].Note != longNote || patched.Steps[0].ThreadID != idleWorker || len(patched.Steps) != 2 {
		t.Fatalf("patch by id: %+v", patched.Steps)
	}
	// Unknown id without title is refused (422).
	g.refused("PATCH", "/goals/"+lead+"/step", map[string]any{"id": "st-missing", "state": "doing"})

	// Complete step 2 and finish with relaxed tested/left_out (550 chars).
	g.goal("PATCH", "/goals/"+lead+"/step", map[string]any{
		"title": "verify live endpoint",
		"state": "done",
		"proof": "report: checked JSON schema",
	})
	longTested := strings.Repeat("t", 550)
	finished := g.goal("POST", "/goals/"+lead+"/finish", map[string]string{
		"now":      "all done",
		"tested":   longTested,
		"left_out": strings.Repeat("l", 550),
	})
	if finished.FinishedAt == "" || finished.Tested != longTested {
		t.Fatalf("finish relaxed account: %+v", finished)
	}
	// Finishing a goal leaves idle worker threads open and nested under the goal
	// until the person archives the goal or explicitly calls settle-worker.
	if g.thread(idleWorker).Settled || g.thread(busyWorker).Settled {
		t.Fatalf("finish unexpectedly settled worker threads: idle=%v busy=%v", g.thread(idleWorker).Settled, g.thread(busyWorker).Settled)
	}

	// PATCH /now updates now without clearing finished_at or touching steps!
	afterNow := g.goal("PATCH", "/goals/"+lead+"/now", map[string]string{"now": "awaiting review"})
	if afterNow.Now != "awaiting review" || afterNow.FinishedAt == "" || len(afterNow.Steps) != 2 {
		t.Fatalf("patch now broke finished goal: %+v", afterNow)
	}
	// Patching a done step's note on a finished goal keeps finished_at intact.
	afterNote := g.goal("PATCH", "/goals/"+lead+"/step", map[string]any{"id": step1ID, "note": "updated summary"})
	if afterNote.FinishedAt == "" || afterNote.Steps[0].Note != "updated summary" {
		t.Fatalf("patching done step note wiped finished_at: %+v", afterNote)
	}

	// POST /settle-worker (AX-6): refuses lead, refuses outsider, refuses working worker, settles idle worker.
	g.refused("POST", "/goals/"+lead+"/settle-worker", map[string]string{"thread_id": lead})
	outsider, err := g.srv.runner.CreateThread(t.Context(), g.m, CreateThreadRequest{Agent: AgentClaude})
	if err != nil {
		t.Fatal(err)
	}
	g.refused("POST", "/goals/"+lead+"/settle-worker", map[string]string{"thread_id": outsider.ID})

	g.deliver(busyWorker, lead, "hang on this")
	g.c.hanging()
	g.refused("POST", "/goals/"+lead+"/settle-worker", map[string]string{"thread_id": busyWorker})

	code, out := g.call("POST", "/goals/"+lead+"/settle-worker", map[string]string{"thread_id": wsPeerID(idleWorker)})
	if code != http.StatusOK || string(out["settled"]) != "true" {
		t.Fatalf("settle idle worker: %d %s", code, out["error"])
	}
	if !g.thread(idleWorker).Settled {
		t.Fatalf("idle worker was not settled")
	}
	if !slices.Contains(g.goal("GET", "/goals/"+lead, nil).ThreadIDs, idleWorker) {
		t.Fatalf("settled worker should remain in thread_ids for step inspection")
	}

	// GET /goals/{lead}?live=1 includes workers_live while default GET omits it (AX-4).
	_, plainOut := g.call("GET", "/goals/"+lead, nil)
	if _, has := plainOut["workers_live"]; has {
		t.Fatalf("plain GET should stay backwards-compatible without workers_live")
	}
	code, liveOut := g.call("GET", "/goals/"+lead+"?live=1", nil)
	if code != http.StatusOK {
		t.Fatalf("live GET: %d %s", code, liveOut["error"])
	}
	var liveWorkers []GoalWorkerLive
	if err := json.Unmarshal(liveOut["workers_live"], &liveWorkers); err != nil || len(liveWorkers) != 3 {
		t.Fatalf("workers_live: %v %s", err, liveOut["workers_live"])
	}
	foundSettled := false
	foundWorking := false
	for _, w := range liveWorkers {
		if w.ThreadID == idleWorker && w.Settled {
			foundSettled = true
		}
		if w.ThreadID == busyWorker && w.Status == "working" {
			foundWorking = true
		}
	}
	if !foundSettled || !foundWorking {
		t.Fatalf("unexpected workers_live: %+v", liveWorkers)
	}
}

func TestGoalThreadExtraEnvInjection(t *testing.T) {
	g := newGoalRig(t)
	g.srv.runner.goalCommand = "repose-workspace goal --socket /tmp/test-ws.sock"
	lead := g.startGoal("inject env vars")
	worker := g.spawn(lead)

	g.srv.runner.mu.Lock()
	leadTD := g.srv.runner.managed[threadKey(g.m, lead)]
	workerTD := g.srv.runner.managed[threadKey(g.m, worker)]
	leadEnv := g.srv.runner.threadExtraEnvLocked(leadTD, lead)
	workerEnv := g.srv.runner.threadExtraEnvLocked(workerTD, worker)
	g.srv.runner.mu.Unlock()

	for _, want := range []string{"REPOSE_THREAD_ID=" + lead, "REPOSE_GOAL_LEAD=" + lead, "REPOSE_WORKSPACE_SOCKET=/tmp/test-ws.sock"} {
		if !slices.Contains(leadEnv, want) {
			t.Fatalf("lead env missing %q: %v", want, leadEnv)
		}
	}
	for _, want := range []string{"REPOSE_THREAD_ID=" + worker, "REPOSE_GOAL_LEAD=" + lead, "REPOSE_WORKSPACE_SOCKET=/tmp/test-ws.sock"} {
		if !slices.Contains(workerEnv, want) {
			t.Fatalf("worker env missing %q: %v", want, workerEnv)
		}
	}
	inv := buildStructuredAgentCommand(cliRunSpec{Agent: AgentClaude, Prompt: "hi", ExtraEnv: leadEnv})
	if !slices.Contains(inv.Env, "REPOSE_GOAL_LEAD="+lead) {
		t.Fatalf("buildStructuredAgentCommand dropped ExtraEnv: %v", inv.Env)
	}
}
