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

	// One that already delivered a report to the lead during its latest turn
	// does not wake the lead on turn_ended — even with trailing cleanup commands
	// or a non-standard tool label (AX-11).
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
	// Trailing cleanup step or arbitrary ACP tool label still suppresses duplicate wake.
	last(send, ToolStep{Kind: "bash", Label: "git status", Status: "done"})
	g.ended(lead, worker, relay.KindTurnEnded)
	last(ToolStep{Kind: "other", Label: "custom_mcp_tool", Status: "done"})
	g.ended(lead, worker, relay.KindTurnEnded)
	time.Sleep(50 * time.Millisecond)
	if n := len(g.thread(lead).Turns); n != 3 {
		t.Fatalf("duplicate wake after structural report: lead ran %d turns, want 3", n)
	}
	// A subsequent worker turn that ends WITHOUT delivering a report DOES wake the lead.
	g.deliver(worker, lead, "second job")
	g.ran(worker, 2)
	g.ended(lead, worker, relay.KindTurnEnded)
	g.ran(lead, 4)
	// An error always wakes.
	g.ended(lead, worker, relay.KindError)
	g.ran(lead, 5)
	if n := len(g.thread(worker).Turns); n != 2 {
		t.Fatalf("the worker ran %d turns, want 2", n)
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
		"new.md:1 says so":                            "new.md:1",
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
	spawn := func(req relay.WorkspaceSpawnRequest) (ThreadDetail, relay.WorkspaceSpawnResponse) {
		t.Helper()
		req.FromID = wsPeerID(lead)
		req.FromThreadID = lead
		if req.Title == "" {
			req.Title = "w"
		}
		rec := g.bridge(g.srv.relayBridge.handleSpawn, req)
		var out relay.WorkspaceSpawnResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("spawn: %d %s", rec.Code, rec.Body)
		}
		return g.thread(out.Peer.ThreadID), out
	}

	// Default (Strict: false, AX-1): omitted agent/model/effort inherits goal.Workers,
	// while explicit overrides (mixed-model or effort) are honored!
	if w, _ := spawn(relay.WorkspaceSpawnRequest{TopLevel: true}); w.Agent != AgentClaude || w.Model != "claude-haiku-5-5" || w.Effort != EffortLow {
		t.Fatalf("omitted default got %s %s %s", w.Agent, w.Model, w.Effort)
	}
	if w, _ := spawn(relay.WorkspaceSpawnRequest{Agent: "claude", Model: "claude-opus-5-5", Effort: "high", TopLevel: true}); w.Agent != AgentClaude || w.Model != "claude-opus-5-5" || w.Effort != EffortHigh {
		t.Fatalf("explicit mixed-model request was not honored: %s %s %s", w.Agent, w.Model, w.Effort)
	}
	// Default with high effort still lets read-only plan subagents default to low effort.
	g.goal("PATCH", "/goals/"+lead, map[string]any{"workers": GoalWorkers{Agent: AgentClaude, Model: "claude-sonnet-5-5", Effort: EffortHigh}})
	if w, _ := spawn(relay.WorkspaceSpawnRequest{AccessMode: "plan", TopLevel: false}); w.Model != "claude-sonnet-5-5" || w.Effort != EffortLow {
		t.Fatalf("read-only plan subagent got %s %s, want sonnet low", w.Model, w.Effort)
	}
	if w, _ := spawn(relay.WorkspaceSpawnRequest{TopLevel: true}); w.Model != "claude-sonnet-5-5" || w.Effort != EffortHigh {
		t.Fatalf("top-level omitted got %s %s, want sonnet high", w.Model, w.Effort)
	}

	// Strict: true enforces the configured worker pick on every spawn and notes overrides.
	g.goal("PATCH", "/goals/"+lead, map[string]any{"workers": GoalWorkers{Agent: AgentClaude, Model: "claude-haiku-5-5", Effort: EffortLow, Strict: true}})
	for _, asked := range [][2]string{{"", ""}, {"claude", "claude-opus-5-5"}} {
		w, resp := spawn(relay.WorkspaceSpawnRequest{Agent: asked[0], Model: asked[1], Effort: "high", TopLevel: true})
		if w.Agent != AgentClaude || w.Model != "claude-haiku-5-5" || w.Effort != EffortLow {
			t.Fatalf("strict asked %v, got %s %s %s", asked, w.Agent, w.Model, w.Effort)
		}
		if asked[1] != "" && !strings.Contains(resp.Hint, "strict") {
			t.Fatalf("strict override missing hint: %+v", resp)
		}
	}
	// Strict changing agent with empty w.Effort clears mismatched effort.
	g.goal("PATCH", "/goals/"+lead, map[string]any{"workers": GoalWorkers{Agent: AgentCodex, Model: "gpt-5.4", Strict: true}})
	if w, _ := spawn(relay.WorkspaceSpawnRequest{Agent: "claude", Model: "claude-opus-5-5", Effort: "max", TopLevel: true}); w.Agent != AgentCodex || w.Model != "gpt-5.4" || w.Effort != "" {
		t.Fatalf("strict agent change kept mismatched effort: %s %s %q", w.Agent, w.Model, w.Effort)
	}

	// null gives worker selection back to the lead.
	if got := g.goal("PATCH", "/goals/"+lead, map[string]any{"workers": nil}); got.Workers != nil {
		t.Fatalf("workers %+v", got.Workers)
	}
	if w, _ := spawn(relay.WorkspaceSpawnRequest{TopLevel: true}); w.Model != "claude-opus-5-5" {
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

func TestProofUpgradesPRRemoteAnchorsSpacesDeletedExternalNonCodeAndAncientCommits(t *testing.T) {
	g := newGoalRig(t)
	repo := filepath.Join(g.dir, "repo")
	g.git("init", "-q", "-b", "main")
	// Make an ancient commit (2 hours ago) BEFORE the goal starts.
	if err := os.WriteFile(filepath.Join(repo, "ancient.txt"), []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "to-delete.txt"), []byte("bye\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "committed-delete.txt"), []byte("gone\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	g.git("add", ".")
	oldTS := time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)
	cmd := exec.Command("git", "-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "ancient commit")
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_DATE="+oldTS, "GIT_COMMITTER_DATE="+oldTS)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ancient commit: %v %s", err, out)
	}
	ancientSHA := g.git("rev-parse", "HEAD")

	g.git("remote", "add", "origin", "git@github.com:Heracraft/repose.git")
	lead := g.startGoal("verify every proof kind")

	// Fresh commit after goal started.
	if err := os.MkdirAll(filepath.Join(repo, "docs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "docs", "my spec.md"), []byte("line1\nline2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "fresh.go"), []byte("package x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	g.git("rm", "-q", "committed-delete.txt")
	g.git("add", "fresh.go", "docs/my spec.md")
	g.git("commit", "-qm", "fresh commit")
	freshSHA := g.git("rev-parse", "--short", "HEAD")

	// Working-tree deletion.
	g.git("rm", "-q", "to-delete.txt")

	// External newly written regular files under /tmp and <home>/.gemini.
	tmpFile, err := os.CreateTemp("/tmp", "goal-proof-*.txt")
	if err != nil {
		t.Fatal(err)
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	t.Cleanup(func() { _ = os.Remove(tmpPath) })

	gemDir := filepath.Join(g.dir, "home", ".gemini", "artifacts")
	if err := os.MkdirAll(gemDir, 0o700); err != nil {
		t.Fatal(err)
	}
	gemPath := filepath.Join(gemDir, "report.md")
	if err := os.WriteFile(gemPath, []byte("# report\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Symlink in /tmp pointing outside must be rejected.
	symPath := filepath.Join("/tmp", "goal-proof-sym-"+shortRandHex(4))
	if err := os.Symlink("/etc/passwd", symPath); err == nil {
		t.Cleanup(func() { _ = os.Remove(symPath) })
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

	// UX-21: GitHub remote canonicalizes bare #N to full PR URL.
	if s, ok := put("PR #412 ready"); !ok || s.Proof != "https://github.com/Heracraft/repose/pull/412" {
		t.Fatalf("GitHub PR canonicalization: ok=%v proof=%q", ok, s.Proof)
	}
	// UX-21: GitLab remote with embedded token strips credentials cleanly!
	g.git("remote", "set-url", "origin", "https://oauth2:SUPER_SECRET@gitlab.com/org/sub/repo.git")
	if s, ok := put("see #42"); !ok || s.Proof != "https://gitlab.com/org/sub/repo/-/merge_requests/42" || strings.Contains(s.Proof, "SUPER_SECRET") {
		t.Fatalf("GitLab MR canonicalization: ok=%v proof=%q", ok, s.Proof)
	}

	// AX-2 accepted cases.
	for proof, want := range map[string]string{
		freshSHA:                            freshSHA,
		"fresh.go:10-20":                    "fresh.go:10-20",
		"fresh.go#L5-L12":                   "fresh.go#L5-L12",
		`"docs/my spec.md:1-2"`:             "docs/my spec.md:1-2",
		`"docs/my spec.md":1-2`:             "docs/my spec.md:1-2",
		"to-delete.txt":                     "to-delete.txt",
		"committed-delete.txt":              "committed-delete.txt",
		tmpPath + ":1":                      tmpPath + ":1",
		gemPath:                             gemPath,
		"verified: go test ./... 42 passed": "verified: go test ./... 42 passed",
		"report: audited latency hotspots":  "report: audited latency hotspots",
		"decision: kept sqlite per owner":   "decision: kept sqlite per owner",
	} {
		if s, ok := put(proof); !ok || s.Proof != want {
			t.Errorf("proof %q => ok=%v %q, want %q", proof, ok, s.Proof, want)
		}
	}

	// AX-2 rejected cases: ancient pre-goal commit, bare verified:, symlink escape.
	for _, bad := range []string{ancientSHA[:9], "verified:", "report:   ", symPath} {
		if s, ok := put(bad); ok {
			t.Errorf("bad proof %q was accepted as %q", bad, s.Proof)
		}
	}
}

func TestGoalChangesFallbackOnPRBranchAndWorkerWorktrees(t *testing.T) {
	g := newGoalRig(t)
	repo := filepath.Join(g.dir, "repo")
	gitIn := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v in %s: %v %s", args, dir, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	g.git("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "base.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	g.git("add", ".")
	g.git("commit", "-qm", "base")

	lead := g.startGoal("pr branch and parallel workers")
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

	// 1. PR-branch workflow: commit on feat-pr, record commit on step, switch lead checkout back to main (HEAD == base).
	g.git("switch", "-qc", "feat-pr")
	if err := os.WriteFile(filepath.Join(repo, "pr1.txt"), []byte("pr line 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	g.git("add", ".")
	g.git("commit", "-qm", "pr commit 1")
	c1 := g.git("rev-parse", "--short", "HEAD")
	if err := os.WriteFile(filepath.Join(repo, "pr2.txt"), []byte("pr line 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	g.git("add", ".")
	g.git("commit", "-qm", "pr commit 2")
	c2 := g.git("rev-parse", "--short", "HEAD")
	g.git("switch", "-q", "main")

	g.goal("PUT", "/goals/"+lead+"/steps", steps(
		GoalStepInput{Title: "part 1", State: "done", Proof: c1},
		GoalStepInput{Title: "part 2", State: "done", Proof: c2},
	))
	if v := changes(); len(v.Files) != 2 || v.Additions != 2 || !strings.Contains(v.Patch, "+pr line 1") || !strings.Contains(v.Patch, "+pr line 2") {
		t.Fatalf("PR branch fallback changes: %+v", v)
	}

	// 2. In-flight parallel worker worktrees (while lead stays on main and steps have no commits yet).
	lead2 := g.startGoal("parallel worker worktrees")
	w1 := g.spawn(lead2)
	w2 := g.spawn(lead2)
	wt1 := filepath.Join(g.dir, "repo-w1")
	wt2 := filepath.Join(g.dir, "repo-w2")
	g.git("worktree", "add", "-q", "-b", "w1", wt1)
	g.git("worktree", "add", "-q", "-b", "w2", wt2)
	if err := os.WriteFile(filepath.Join(wt1, "w1.txt"), []byte("from w1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(wt1, "add", ".")
	gitIn(wt1, "commit", "-qm", "w1 work")
	if err := os.WriteFile(filepath.Join(wt2, "w2.txt"), []byte("from w2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(wt2, "add", ".")
	gitIn(wt2, "commit", "-qm", "w2 work")

	g.srv.runner.mu.Lock()
	g.srv.runner.managed[threadKey(g.m, w1)].Worktree = wt1
	g.srv.runner.managed[threadKey(g.m, w2)].Worktree = wt2
	g.srv.runner.mu.Unlock()

	rec := httptest.NewRecorder()
	g.srv.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/machines/"+g.m+"/goals/"+lead2+"/changes", nil))
	var v2 GitCommitView
	if err := json.Unmarshal(rec.Body.Bytes(), &v2); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("worker changes: %d %s", rec.Code, rec.Body)
	}
	if len(v2.Files) != 2 || v2.Additions != 2 || !strings.Contains(v2.Patch, "+from w1") || !strings.Contains(v2.Patch, "+from w2") {
		t.Fatalf("parallel worker changes: %+v", v2)
	}
}

func TestWatchGoalStallsSkipsAllDoneAndErroredLead(t *testing.T) {
	g := newGoalRig(t)
	r := g.srv.runner
	if r.goalNudgeAfter != 60*time.Second {
		t.Fatalf("default goalNudgeAfter = %v, want 60s", r.goalNudgeAfter)
	}
	var mu sync.Mutex
	var news []string
	r.onGoalNews = func(_, lead, n string) { mu.Lock(); news = append(news, lead+":"+n); mu.Unlock() }

	// 1. All steps done (len(Steps) > 0 && open == 0) never nudges or alerts (AX-7).
	leadDone := g.startGoal("all done already")
	g.goal("PUT", "/goals/"+leadDone+"/steps", steps(GoalStepInput{Title: "a", State: "done", Proof: "https://example.com/1"}))

	// 2. Errored lead skips auto-nudge but still alerts away user after goalAlertAfter (AX-8).
	leadErr := g.startGoal("errored lead")
	g.goal("PUT", "/goals/"+leadErr+"/steps", steps(GoalStepInput{Title: "a", State: "doing"}))
	r.mu.Lock()
	r.managed[threadKey(g.m, leadErr)].Status = "error"
	r.goalsWatched = true
	r.mu.Unlock()

	now := time.Now()
	r.watchGoalStalls(t.Context(), now)
	r.watchGoalStalls(t.Context(), now.Add(r.goalNudgeAfter+5*time.Second))
	r.watchGoalStalls(t.Context(), now.Add(r.goalAlertAfter+5*time.Second))
	time.Sleep(50 * time.Millisecond)

	if n := len(g.thread(leadDone).Turns); n != 1 {
		t.Fatalf("all-done goal was nudged: %d turns", n)
	}
	if n := len(g.thread(leadErr).Turns); n != 1 {
		t.Fatalf("errored lead was auto-nudged: %d turns", n)
	}
	mu.Lock()
	gotNews := strings.Join(news, ",")
	mu.Unlock()
	if strings.Contains(gotNews, leadDone) {
		t.Fatalf("all-done goal fired stopped alert: %q", gotNews)
	}
	if !strings.Contains(gotNews, leadErr+":stopped") {
		t.Fatalf("errored lead did not fire away stopped alert: %q", gotNews)
	}
}

func TestGoalLeadSpawnDefaultNotifyAndSyncHopReset(t *testing.T) {
	g := newGoalRig(t)
	lead := g.startGoal("notify and hops")
	outsider, err := g.srv.runner.CreateThread(t.Context(), g.m, CreateThreadRequest{Agent: AgentClaude})
	if err != nil {
		t.Fatal(err)
	}

	// AX-10: Goal lead top-level spawn with prompt gets DefaultNotify=true; idle or non-goal gets false.
	rec1 := g.bridge(g.srv.relayBridge.handleSpawn, relay.WorkspaceSpawnRequest{
		FromID: wsPeerID(lead), FromThreadID: lead, Agent: "claude", Title: "worker-1", TopLevel: true, PromptHint: "do work",
	})
	var sp1 relay.WorkspaceSpawnResponse
	if err := json.Unmarshal(rec1.Body.Bytes(), &sp1); err != nil || rec1.Code != http.StatusOK || !sp1.DefaultNotify {
		t.Fatalf("goal lead spawn with prompt: code=%d resp=%+v", rec1.Code, sp1)
	}
	worker := sp1.Peer.ThreadID

	recIdle := g.bridge(g.srv.relayBridge.handleSpawn, relay.WorkspaceSpawnRequest{
		FromID: wsPeerID(lead), FromThreadID: lead, Agent: "claude", Title: "idle-w", TopLevel: true,
	})
	var spIdle relay.WorkspaceSpawnResponse
	if err := json.Unmarshal(recIdle.Body.Bytes(), &spIdle); err != nil || spIdle.DefaultNotify {
		t.Fatalf("idle spawn should not default notify: %+v", spIdle)
	}

	recOut := g.bridge(g.srv.relayBridge.handleSpawn, relay.WorkspaceSpawnRequest{
		FromID: wsPeerID(outsider.ID), FromThreadID: outsider.ID, Agent: "claude", Title: "non-goal", TopLevel: true, PromptHint: "hi",
	})
	var spOut relay.WorkspaceSpawnResponse
	if err := json.Unmarshal(recOut.Body.Bytes(), &spOut); err != nil || spOut.DefaultNotify {
		t.Fatalf("non-goal spawn should not default notify: %+v", spOut)
	}

	// AX-9: Goal-internal delivery to lead sets ResetHop=true synchronously.
	recDel := g.bridge(g.srv.relayBridge.handleDeliver, relay.WorkspaceDeliverRequest{
		ThreadID: lead, FromID: wsPeerID(worker), FromName: "w", FromThreadID: worker, Text: "report", MsgID: "m-hop-1",
	})
	var delResp relay.WorkspaceDeliverResponse
	if err := json.Unmarshal(recDel.Body.Bytes(), &delResp); err != nil || recDel.Code != http.StatusOK || !delResp.ResetHop {
		t.Fatalf("goal-internal delivery to lead: code=%d resp=%+v", recDel.Code, delResp)
	}
	g.ran(lead, 2)

	// Outsider delivery to lead must NOT reset hop.
	recDelOut := g.bridge(g.srv.relayBridge.handleDeliver, relay.WorkspaceDeliverRequest{
		ThreadID: lead, FromID: wsPeerID(outsider.ID), FromName: "o", FromThreadID: outsider.ID, Text: "ping", MsgID: "m-hop-2",
	})
	var delOut relay.WorkspaceDeliverResponse
	if err := json.Unmarshal(recDelOut.Body.Bytes(), &delOut); err != nil || delOut.ResetHop {
		t.Fatalf("outsider delivery should not reset hop: %+v", delOut)
	}
	g.ran(lead, 3)
}

func TestGoalRecapPersistsAndTriggersOnFreshSessionAndAgentSwitch(t *testing.T) {
	g := newGoalRig(t)
	lead := g.startGoal("survive reset")

	// 1. recapGoalLocked persists to disk across server restart (AX-13).
	g.srv.runner.mu.Lock()
	g.srv.runner.recapGoalLocked(g.m, lead)
	g.srv.runner.mu.Unlock()
	// Wait briefly for async saveGoal to flush, then restart daemon.
	g.srv.runner.saveGoal(g.m, lead)
	g.srv.runner.FlushPersistence()
	g.start()

	g.say(lead, "after restart")
	g.ran(lead, 2)
	if text := g.c.call(1).Text; !strings.Contains(text, "compacted") || !strings.Contains(text, "after restart") {
		t.Fatalf("recap did not survive restart: %q", text)
	}

	// 2. FreshSession on a goal lead triggers recap on that turn (AX-13).
	if code, out := g.call("POST", "/threads/"+lead+"/messages", SendMessageRequest{Text: "fresh start", Mode: "send", FreshSession: true}); code != http.StatusOK {
		t.Fatalf("fresh session: %d %s", code, out["error"])
	}
	g.ran(lead, 3)
	if text := g.c.call(2).Text; !strings.Contains(text, "compacted") || !strings.Contains(text, "fresh start") {
		t.Fatalf("FreshSession did not remind lead: %q", text)
	}

	// 3. Switching the lead's agent arms and persists recap for the next turn (AX-13).
	codex := AgentCodex
	if code, out := g.call("PATCH", "/threads/"+lead, UpdateThreadRequest{Agent: &codex}); code != http.StatusOK {
		t.Fatalf("switch agent: %d %s", code, out["error"])
	}
	g.srv.runner.mu.Lock()
	rec := g.srv.runner.goals[threadKey(g.m, lead)]
	tell := ""
	if rec != nil {
		tell = rec.Tell
	}
	g.srv.runner.mu.Unlock()
	if tell != goalTellRecap {
		t.Fatalf("agent switch did not arm recap: tell=%q", tell)
	}
	// Verify it persisted to disk too.
	g.srv.runner.FlushPersistence()
	g.start()
	g.srv.runner.mu.Lock()
	tellAfter := g.srv.runner.goals[threadKey(g.m, lead)].Tell
	g.srv.runner.mu.Unlock()
	if tellAfter != goalTellRecap {
		t.Fatalf("agent switch recap did not persist across restart: tell=%q", tellAfter)
	}
}
