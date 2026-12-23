package workspace

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/guestd/relay"
)

func (g *goalRig) ended(to, from, kind string) {
	g.t.Helper()
	rec := g.bridge(g.srv.relayBridge.handleDeliver, relay.WorkspaceDeliverRequest{
		ThreadID: to, FromID: "ws-x", FromName: "peer", FromThreadID: from, Text: "news", IsWake: true, WakeKind: kind,
	})
	if rec.Code != http.StatusOK {
		g.t.Fatalf("deliver: %d %s", rec.Code, rec.Body)
	}
}

// git runs a command in the rig's project, which it turns into a repository.
func (g *goalRig) git(args ...string) string {
	g.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", filepath.Join(g.dir, "repo"), "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		g.t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestTheNewsThatAReportedTurnEndedStartsNothing(t *testing.T) {
	g := newGoalRig(t)
	lead := g.startGoal("one turn for one report")
	worker := g.spawn(lead)
	g.deliver(worker, lead, "do it")
	g.ran(worker, 1)

	// The lead's own turn ending is no news to its worker.
	g.ended(worker, lead, relay.KindTurnEnded)
	// A worker that ended without a report still wakes the lead.
	g.ended(lead, worker, relay.KindTurnEnded)
	g.ran(lead, 2)

	// One whose last act was its report does not.
	r := g.srv.runner
	last := func(steps ...ToolStep) {
		r.mu.Lock()
		w := r.managed[threadKey(g.m, worker)]
		w.Turns[len(w.Turns)-1].Steps = steps
		r.mu.Unlock()
	}
	send := ToolStep{Kind: "other", Label: "repose-agents: agent_send", Status: "done"}
	g.deliver(lead, worker, "here is the report")
	g.ran(lead, 3)
	last(send)
	g.ended(lead, worker, relay.KindTurnEnded)
	time.Sleep(50 * time.Millisecond)
	if n := len(g.thread(lead).Turns); n != 3 {
		t.Fatalf("the lead ran %d turns, want 3", n)
	}
	// Work after the report means the report was not the end of it.
	last(send, ToolStep{Kind: "bash", Label: "make test", Status: "done"})
	g.ended(lead, worker, relay.KindTurnEnded)
	g.ran(lead, 4)
	// An error always wakes.
	last(send)
	g.ended(lead, worker, relay.KindError)
	g.ran(lead, 5)
	if n := len(g.thread(worker).Turns); n != 1 {
		t.Fatalf("the worker ran %d turns, want 1", n)
	}
}

func TestStoppingTheLeadPausesTheGoalAndResumeSendsItOn(t *testing.T) {
	g := newGoalRig(t, "ok", "hang", "ok")
	lead := g.startGoal("stop means stop")
	worker := g.spawn(lead)
	g.say(lead, "carry on")
	g.c.hanging()

	if code, out := g.call("POST", "/threads/"+lead+"/cancel", nil); code != http.StatusOK {
		t.Fatalf("stop: %d %s", code, out["error"])
	}
	if goal := g.goal("GET", "/goals/"+lead, nil); goal.PausedAt == "" {
		t.Fatal("the goal goes on after its lead was stopped")
	}
	g.idle(lead)
	if state := g.deliver(lead, worker, "a report"); state != "delivered" {
		t.Fatalf("the relay heard %q", state)
	}
	if td := g.thread(lead); len(td.Turns) != 2 || td.GoalHold != goalHoldPaused {
		t.Fatalf("a report woke the stopped lead: %d turns, hold %q", len(td.Turns), td.GoalHold)
	}

	g.goal("POST", "/goals/"+lead+"/resume", nil)
	g.ran(lead, 3)
	if text := g.c.call(2).Text; !strings.Contains(text, "resumed the goal") || !strings.Contains(text, "a report") {
		t.Fatal("the lead was not told to go on")
	}
}

func TestResumeWithNothingWaitingStillSendsAStoppedLeadOn(t *testing.T) {
	g := newGoalRig(t, "ok", "hang", "ok")
	lead := g.startGoal("stop and go")
	g.say(lead, "carry on")
	g.c.hanging()
	g.call("POST", "/threads/"+lead+"/cancel", nil)
	g.idle(lead)
	g.goal("POST", "/goals/"+lead+"/resume", nil)
	if td := g.ran(lead, 3); td.Turns[2].Prompt != "" || td.Turns[2].SystemNote != goalResumedNote {
		t.Fatalf("turn %q, note %q", td.Turns[2].Prompt, td.Turns[2].SystemNote)
	}

	// A pause that stopped nobody tells nobody anything.
	g.goal("POST", "/goals/"+lead+"/pause", nil)
	g.goal("POST", "/goals/"+lead+"/resume", nil)
	time.Sleep(50 * time.Millisecond)
	if n := len(g.thread(lead).Turns); n != 3 {
		t.Fatalf("resume started a turn: %d", n)
	}
}

func TestAGoalGoesOnAfterARestartThatCutIt(t *testing.T) {
	g := newGoalRig(t, "ok", "hang", "ok")
	lead := g.startGoal("outlive the daemon")
	worker := g.spawn(lead)
	g.deliver(worker, lead, "a long job")
	g.c.hanging()
	g.srv.runner.FlushPersistence()
	g.start()

	g.srv.runner.continueCutGoals(context.Background())
	g.ran(lead, 2)
	if text := g.c.call(2).Text; !strings.Contains(text, "restarted") || !strings.Contains(text, worker) {
		t.Fatalf("the lead was not told what was cut")
	}
	// It is said once, and a restart that cut nothing says nothing.
	g.srv.runner.FlushPersistence()
	g.start()
	g.srv.runner.continueCutGoals(context.Background())
	time.Sleep(50 * time.Millisecond)
	if n := len(g.thread(lead).Turns); n != 2 {
		t.Fatalf("%d turns after a quiet restart", n)
	}
}

func TestAGoalThatStandsStillIsAskedOnceAndThenToldToThePerson(t *testing.T) {
	g := newGoalRig(t)
	r := g.srv.runner
	var mu sync.Mutex
	var news []string
	r.onGoalNews = func(_, _, n string) { mu.Lock(); news = append(news, n); mu.Unlock() }
	heard := func() string { mu.Lock(); defer mu.Unlock(); return strings.Join(news, " ") }

	lead := g.startGoal("do not stand still")
	g.goal("PUT", "/goals/"+lead+"/steps", steps(GoalStepInput{Title: "a", State: "doing"}, GoalStepInput{Title: "b", State: "todo"}))
	now := time.Now()
	r.watchGoalStalls(t.Context(), now)
	r.watchGoalStalls(t.Context(), now.Add(time.Second)) // the clock starts
	r.goalStalls[threadKey(g.m, lead)].alerted = false   // as in a daemon that watched it stop
	r.watchGoalStalls(t.Context(), now.Add(r.goalNudgeAfter+2*time.Second))
	if td := g.ran(lead, 2); td.Turns[1].SystemNote != goalNudgeNote || !strings.Contains(g.c.call(1).Text, "Nothing runs") {
		t.Fatalf("note %q", td.Turns[1].SystemNote)
	}
	// Still nothing: no second nudge, one alert.
	at := now.Add(10 * time.Minute)
	for i := range 5 {
		r.watchGoalStalls(t.Context(), at.Add(time.Duration(i)*r.goalAlertAfter))
	}
	if n := len(g.thread(lead).Turns); n != 2 || heard() != "stopped" {
		t.Fatalf("%d turns, news %q", n, heard())
	}

	// A paused goal is quiet on purpose, and a finished one is one alert.
	g.goal("POST", "/goals/"+lead+"/pause", nil)
	r.watchGoalStalls(t.Context(), at.Add(time.Hour))
	g.goal("POST", "/goals/"+lead+"/resume", nil)
	done := steps(GoalStepInput{Title: "a", State: "done", Proof: "https://example.com/1"})
	g.goal("PUT", "/goals/"+lead+"/steps", done)
	g.goal("POST", "/goals/"+lead+"/finish", map[string]string{"now": "done"})
	g.goal("POST", "/goals/"+lead+"/finish", map[string]string{"now": "done"})
	r.watchGoalStalls(t.Context(), at.Add(2*time.Hour))
	if heard() != "stopped finished" {
		t.Fatalf("news %q", heard())
	}
}

func TestABlockedGoalIsNotAskedToGoOn(t *testing.T) {
	g := newGoalRig(t)
	r := g.srv.runner
	lead := g.startGoal("blocked")
	g.goal("PUT", "/goals/"+lead+"/steps", steps(GoalStepInput{Title: "a", State: "blocked", Note: "needs a file"}))
	r.goalsWatched = true
	now := time.Now()
	for i := range 4 {
		r.watchGoalStalls(t.Context(), now.Add(time.Duration(i)*r.goalNudgeAfter*2))
	}
	if n := len(g.thread(lead).Turns); n != 1 {
		t.Fatalf("%d turns", n)
	}
}

func TestProofIsSomethingThePersonCanOpen(t *testing.T) {
	g := newGoalRig(t)
	g.git("init", "-q", "-b", "main")
	old := filepath.Join(g.dir, "repo", "old.py")
	if err := os.WriteFile(old, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	long := time.Now().Add(-time.Hour)
	if err := os.Chtimes(old, long, long); err != nil {
		t.Fatal(err)
	}
	g.git("add", ".")
	g.git("commit", "-qm", "work")
	sha := g.git("rev-parse", "HEAD")
	lead := g.startGoal("prove it")
	if err := os.WriteFile(filepath.Join(g.dir, "repo", "new.md"), []byte("y\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	put := func(proof string) (GoalStep, bool) {
		code, out := g.call("PUT", "/goals/"+lead+"/steps", steps(GoalStepInput{Title: "s", State: "done", Proof: proof}))
		if code == http.StatusUnprocessableEntity {
			return GoalStep{}, false
		}
		var goal Goal
		if err := json.Unmarshal(out["goal"], &goal); err != nil || code != http.StatusOK {
			t.Fatalf("%q: %d %s", proof, code, out["error"])
		}
		return goal.Steps[0], true
	}
	for proof, want := range map[string]string{
		"commit " + sha[:9] + " on main, 42 tests OK": g.git("rev-parse", "--short", "HEAD"),
		"new.md:1 says so":                            "new.md",
		"PR #41 (see checks)":                         "#41",
		"see https://example.com/pull/7.":             "https://example.com/pull/7",
	} {
		if s, ok := put(proof); !ok || s.Proof != want {
			t.Errorf("proof %q became %q (taken %v), want %q", proof, s.Proof, ok, want)
		}
	}
	if s, _ := put("commit " + sha[:9] + " on main, 42 tests OK"); !strings.Contains(s.Note, "42 tests") {
		t.Errorf("what the lead ran was lost: note %q", s.Note)
	}
	for _, proof := range []string{"all tests pass", "deadbeef1", "old.py", "missing.md", "../outside.md", "Reply to message 12"} {
		if s, ok := put(proof); ok {
			t.Errorf("proof %q was taken as %q", proof, s.Proof)
		}
	}
}

func TestFinishAsksForTheCheckoutBack(t *testing.T) {
	g := newGoalRig(t)
	g.git("init", "-q", "-b", "main")
	g.git("commit", "-qm", "first", "--allow-empty")
	lead := g.startGoal("leave it as it was")
	g.git("switch", "-qc", "side")
	g.goal("PUT", "/goals/"+lead+"/steps", steps(GoalStepInput{Title: "a", State: "done", Proof: "https://example.com/1"}))
	g.refused("POST", "/goals/"+lead+"/finish", map[string]string{"now": "done"})
	// Said once: the lead may have a reason.
	if goal := g.goal("POST", "/goals/"+lead+"/finish", map[string]string{"now": "it is on side"}); goal.FinishedAt == "" {
		t.Fatal("not finished")
	}
}

func TestTheReserveReadsTheLimitThatCoversTheModel(t *testing.T) {
	g := newGoalRig(t)
	lead := g.startGoal("mind the right limit")
	worker := g.spawn(lead)
	g.reserve(10)
	model := g.thread(worker).Model
	report := func(name string, percent float64) {
		g.srv.runner.reportUsage(g.m, lead, AgentClaude, []UsageWindow{
			{Window: "weekly", UsedPercent: 50, ResetsAt: wallRFC3339(time.Now().Add(time.Hour))},
			{Window: "model", Model: name, UsedPercent: percent, ResetsAt: wallRFC3339(time.Now().Add(time.Hour))},
		}, false)
		g.settle()
	}
	report("some-other-model", 99)
	g.deliver(worker, lead, "one")
	g.ran(worker, 1)
	report(model, 99)
	g.deliver(worker, lead, "two")
	if td := g.thread(worker); len(td.Turns) != 1 || td.GoalHold != goalHoldReserve {
		t.Fatalf("model %q: ran %d, hold %q", model, len(td.Turns), td.GoalHold)
	}
}

func TestEachAnswerOfACardIsItsOwnDecision(t *testing.T) {
	g := newGoalRig(t)
	lead := g.startGoal("two questions")
	g.srv.runner.addPersonDecision(g.m, lead, PendingApproval{
		Kind: "questionnaire", Status: "granted", Reason: "Questions",
		Questions: []QuestionItem{{ID: "a", Question: "Which database?"}, {ID: "b", Question: "Which port?"}},
		Answers:   map[string]QuestionAnswer{"a": {OtherText: "SQLite"}, "b": {OtherText: "8080"}},
	})
	goal := g.goal("GET", "/goals/"+lead, nil)
	if len(goal.Decisions) != 2 || goal.Decisions[0].Why != "Which port?" || !strings.Contains(goal.Decisions[1].What, "SQLite") {
		t.Fatalf("decisions %+v", goal.Decisions)
	}
}

func TestACompactedLeadIsRemindedOnce(t *testing.T) {
	g := newGoalRig(t)
	lead := g.startGoal("remember me")
	g.srv.runner.mu.Lock()
	g.srv.runner.recapGoalLocked(g.m, lead)
	g.srv.runner.mu.Unlock()
	g.say(lead, "next")
	if td := g.ran(lead, 2); td.Turns[1].Prompt != "next" || td.Turns[1].SystemNote != "" {
		t.Fatalf("turn %q, note %q", td.Turns[1].Prompt, td.Turns[1].SystemNote)
	}
	if text := g.c.call(1).Text; !strings.Contains(text, "compacted") || !strings.Contains(text, "next") {
		t.Fatal("the lead was not reminded")
	}
	g.say(lead, "and then")
	g.ran(lead, 3)
	if text := g.c.call(2).Text; text != "and then" {
		t.Fatal("the reminder went out twice")
	}
}

func TestThePersonChoosesWhoDoesTheWork(t *testing.T) {
	g := newGoalRig(t)
	goal := g.goal("POST", "/goals", StartGoalRequest{Text: "cheap hands", Agent: AgentClaude, Model: "claude-opus-5-5",
		Workers: &GoalWorkers{Agent: AgentClaude, Model: "claude-haiku-5-5", Effort: EffortLow}})
	lead := goal.LeadThreadID
	g.idle(lead)
	spawn := func(agent, model string) ThreadDetail {
		t.Helper()
		rec := g.bridge(g.srv.relayBridge.handleSpawn, relay.WorkspaceSpawnRequest{FromID: wsPeerID(lead), FromThreadID: lead, Agent: agent, Model: model, Title: "w", TopLevel: true})
		var out relay.WorkspaceSpawnResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("spawn: %d %s", rec.Code, rec.Body)
		}
		return g.thread(out.Peer.ThreadID)
	}
	// The lead cannot put a dearer model in its place.
	for _, asked := range [][2]string{{"", ""}, {"claude", "claude-opus-5-5"}} {
		if w := spawn(asked[0], asked[1]); w.Agent != AgentClaude || w.Model != "claude-haiku-5-5" || w.Effort != EffortLow {
			t.Fatalf("asked %v, got %s %s %s", asked, w.Agent, w.Model, w.Effort)
		}
	}
	// Changed later, it holds from the next worker on; null gives it back to the lead.
	if got := g.goal("PATCH", "/goals/"+lead, map[string]any{"workers": GoalWorkers{Agent: AgentClaude, Model: "claude-sonnet-5-5"}}); got.Workers == nil || got.Text != "cheap hands" {
		t.Fatalf("goal %+v", got)
	}
	if w := spawn("", ""); w.Model != "claude-sonnet-5-5" {
		t.Fatalf("model %s", w.Model)
	}
	if got := g.goal("PATCH", "/goals/"+lead, map[string]any{"workers": nil}); got.Workers != nil {
		t.Fatalf("workers %+v", got.Workers)
	}
	if w := spawn("", ""); w.Model != "claude-opus-5-5" {
		t.Fatalf("a worker with no choice made has the model %s", w.Model)
	}
	if code, _ := g.call("PATCH", "/goals/"+lead, map[string]any{"workers": map[string]string{"agent": "nobody"}}); code != http.StatusBadRequest {
		t.Fatalf("an unknown agent: %d", code)
	}
}

func TestAGoalShowsAllItChangedAsOneDiff(t *testing.T) {
	g := newGoalRig(t)
	repo := filepath.Join(g.dir, "repo")
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		g.git("add", ".")
		g.git("commit", "-qm", "work on "+name)
	}
	g.git("init", "-q", "-b", "main")
	write("before.txt", "old\n")
	lead := g.startGoal("two commits")
	changes := func() GitCommitView {
		t.Helper()
		rec := httptest.NewRecorder()
		g.srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/machines/"+g.m+"/goals/"+lead+"/changes", nil))
		var v GitCommitView
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("changes: %d %s", rec.Code, rec.Body)
		}
		return v
	}
	if v := changes(); len(v.Files) != 0 || v.Patch != "" {
		t.Fatalf("before any work: %+v", v)
	}
	write("a.txt", "one\ntwo\n")
	write("b.txt", "three\n")
	if v := changes(); len(v.Files) != 2 || v.Additions != 3 || !strings.Contains(v.Patch, "+three") || strings.Contains(v.Patch, "+old") {
		t.Fatalf("changes %+v", v)
	}
}
