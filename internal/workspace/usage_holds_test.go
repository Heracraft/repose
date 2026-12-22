package workspace

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The hold-*.jsonl streams are claude's recorded events with a reset time that
// counts from now: "$in10800" is three hours ahead.

func (g *compactionRig) hold() *UsageHold { g.t.Helper(); return g.get().Hold }

func (g *compactionRig) due(in time.Duration) {
	g.r.continueDueHolds(context.Background(), time.Now().Add(in))
}

func (g *compactionRig) newThread(prompt string) string {
	g.t.Helper()
	td, err := g.r.CreateThread(context.Background(), g.m, CreateThreadRequest{Agent: AgentClaude, Prompt: prompt})
	if err != nil {
		g.t.Fatal(err)
	}
	waitForRunnerThreadIdle(g.t, g.r, g.m, td.ID, 10*time.Second)
	return td.ID
}

func (g *compactionRig) thread(id string) ThreadDetail {
	g.t.Helper()
	d, err := g.r.GetThread(context.Background(), g.m, id)
	if err != nil {
		g.t.Fatal(err)
	}
	return d
}

func TestRunningALimitedTurnAgainKeepsTheQueue(t *testing.T) {
	g := newCompactionRig(t, "hold-midturn", "ok", "ok")
	g.send("send", "second")
	g.idle()
	g.send("queue", "third")
	if _, err := g.r.RerunTurn(t.Context(), g.m, g.id, 1, RerunTurnRequest{Text: "second"}); err != nil {
		t.Fatal(err)
	}
	g.idle()
	if got := prompts(g.get()); got != "first question|second|third" {
		t.Fatalf("ran %q", got)
	}
}

func TestAHeldThreadGoesOnByItself(t *testing.T) {
	g := newCompactionRig(t, "hold-midturn", "ok", "ok")
	g.send("send", "second")
	g.idle()
	h := g.hold()
	if h == nil || h.Window != "five_hour" || h.ContinuesAt == "" {
		t.Fatalf("hold %+v", h)
	}
	if early := parseRFC3339(h.ContinuesAt).Sub(parseRFC3339(h.ResetsAt)); early <= 0 {
		t.Fatalf("goes on %s after the reset", early)
	}
	g.send("send", "third")
	if d := g.get(); len(d.Queue) != 1 || len(d.Turns) != 2 {
		t.Fatalf("%d queued, %d turns: a message was spent on a held thread", len(d.Queue), len(d.Turns))
	}
	g.due(time.Hour)
	if d := g.get(); d.Status == "working" || len(d.Turns) != 2 {
		t.Fatal("went on before the limit lifted")
	}
	g.due(4 * time.Hour)
	g.idle()
	d := g.get()
	if len(d.Turns) != 3 || d.Hold != nil || len(d.Queue) != 0 {
		t.Fatalf("ran %q, hold %+v, %d queued", prompts(d), d.Hold, len(d.Queue))
	}
	// What the person wrote in the meantime can change the plan.
	if c := g.c.call(2); !strings.Contains(c.Text, "third") {
		t.Fatalf("went on without the message: %q", c.Text)
	}
	if limited := d.Turns[1]; len(limited.Steps) != 1 || !strings.Contains(limited.AssistantMD, "Halfway there.") {
		t.Fatalf("the work before the limit is gone: %+v", limited)
	}
	if c := g.c.call(2); c.Resume != "sid-0" || strings.Contains(c.Text, "second") {
		t.Fatalf("asked for the rest with %+v", c)
	}
}

func TestATurnThatDidNothingRunsAgainInItsPlace(t *testing.T) {
	g := newCompactionRig(t, "hold-first-request", "ok")
	g.send("send", "second")
	g.idle()
	g.due(4 * time.Hour)
	g.idle()
	if d := g.get(); prompts(d) != "first question|second" || d.Turns[1].ErrorCode != "" || d.Status != "idle" {
		t.Fatalf("ran %q, status %s", prompts(d), d.Status)
	}
}

func TestAShellCommandDoesNotEndTheWait(t *testing.T) {
	g := newCompactionRig(t, "hold-first-request", "ok")
	g.send("send", "second")
	g.idle()
	if _, err := g.r.RunThreadShell(t.Context(), g.m, g.id, "true"); err != nil {
		t.Fatal(err)
	}
	g.idle()
	g.due(4 * time.Hour)
	g.idle()
	d := g.get()
	if n := len(d.Turns); n != 4 || d.Turns[n-1].Prompt != "second" || d.Turns[n-1].ErrorCode != "" {
		t.Fatalf("ran %q", prompts(d))
	}
}

func TestTheDayDecidesWhoContinues(t *testing.T) {
	g := newCompactionRig(t, "hold-weekly", "ok")
	g.send("send", "second")
	g.idle()
	if h := g.hold(); h == nil || h.Window != "weekly" || h.ResetsAt == "" || h.ContinuesAt != "" {
		t.Fatalf("hold %+v", h)
	}
	g.due(30 * 24 * time.Hour)
	if len(g.get().Turns) != 2 {
		t.Fatal("went on days later unasked")
	}
	on, off := true, false
	if _, err := g.r.UpdateThread(t.Context(), g.m, g.id, UpdateThreadRequest{ContinueAfterLimit: &on}); err != nil {
		t.Fatal(err)
	}
	if h := g.hold(); h.ContinuesAt <= h.ResetsAt {
		t.Fatalf("hold %+v", h)
	}
	if _, err := g.r.UpdateThread(t.Context(), g.m, g.id, UpdateThreadRequest{ContinueAfterLimit: &off}); err != nil {
		t.Fatal(err)
	}
	if h := g.hold(); h.ContinuesAt != "" {
		t.Fatalf("hold %+v", h)
	}
	// The limit is known to hold, so a message waits for the person as well.
	g.send("send", "third")
	if d := g.get(); len(d.Queue) != 1 || len(d.Turns) != 2 || d.Hold.ContinuesAt != "" {
		t.Fatalf("ran %q, %d queued", prompts(d), len(d.Queue))
	}
	// Once it is over, the next one takes it along.
	g.r.mu.Lock()
	td := g.r.managed[threadKey(g.m, g.id)]
	over := *td.Hold
	over.ResetsAt = wallRFC3339(time.Now().Add(-time.Hour))
	td.Hold = &over
	g.r.mu.Unlock()
	g.send("send", "fourth")
	g.idle()
	d := g.get()
	if len(d.Turns) != 3 || d.Hold != nil || len(d.Queue) != 0 || d.Turns[2].Prompt != "third\n\nfourth" {
		t.Fatalf("ran %q, hold %+v, %d queued", prompts(d), d.Hold, len(d.Queue))
	}
}

func TestTheMachineCanKeepThreadsWaiting(t *testing.T) {
	g := newCompactionRig(t, "hold-first-request")
	g.r.waitAtLimit = func(string) bool { return true }
	g.send("send", "second")
	g.idle()
	if h := g.hold(); h == nil || h.ContinuesAt != "" {
		t.Fatalf("hold %+v", h)
	}
}

func TestAThreadStopsTryingWhenNothingGetsDone(t *testing.T) {
	g := newCompactionRig(t, "hold-past")
	g.send("send", "second")
	g.idle()
	tries := 0
	for g.hold() != nil && g.hold().ContinuesAt != "" {
		if tries++; tries > 10 {
			t.Fatal("never stops")
		}
		if wait := time.Until(parseRFC3339(g.hold().ContinuesAt)); wait < time.Minute {
			t.Fatalf("tries again after %s", wait)
		}
		g.r.holdStarted = map[string]time.Time{}
		g.due(24 * time.Hour)
		g.idle()
	}
	if tries != maxHoldTries || g.hold() == nil {
		t.Fatalf("%d tries, hold %+v", tries, g.hold())
	}
}

func TestOneAccountFindsOutOnce(t *testing.T) {
	g := newCompactionRig(t, "hold-first-request", "hold-first-request", "hold-later", "ok", "ok")
	g.send("send", "a")
	g.idle()
	other := g.newThread("b")
	first := g.thread(other).Hold
	if first == nil {
		t.Fatal("the second thread is not held")
	}
	if u := g.r.Usage(g.m); len(u) != 1 || u[0].Held != 2 || u[0].Waiting != 2 || u[0].Limit == nil {
		t.Fatalf("account %+v", u)
	}
	// Both are due. One starts, and meets a limit that lifts an hour later.
	g.due(210 * time.Minute)
	g.idle()
	time.Sleep(50 * time.Millisecond)
	started := g.get()
	waiting := g.thread(other)
	if started.Hold == nil || waiting.Hold == nil || waiting.Hold.ResetsAt <= first.ResetsAt {
		t.Fatalf("one %+v, other %+v", started.Hold, waiting.Hold)
	}
	if u := g.r.Usage(g.m); u[0].Held != 2 {
		t.Fatalf("account %+v", u)
	}
	if g.failed.Load() != 1 {
		t.Fatalf("told %d times about one account", g.failed.Load())
	}
}

func TestATurnThatWorksFreesTheAccount(t *testing.T) {
	g := newCompactionRig(t, "hold-first-request", "ok", "ok")
	g.send("send", "a")
	g.idle()
	g.r.liftHolds(g.m, AgentClaude, nil, time.Now().Add(-time.Minute))
	if g.hold().Lifted {
		t.Fatal("a turn from before the limit freed the thread")
	}
	g.newThread("b")
	if h := g.hold(); h == nil || !h.Lifted {
		t.Fatalf("hold %+v", h)
	}
	g.due(time.Second)
	g.idle()
	if d := g.get(); d.Hold != nil || d.Status != "idle" {
		t.Fatalf("status %s, hold %+v", d.Status, d.Hold)
	}
}

func TestBackgroundWorkOutlivesARefusal(t *testing.T) {
	g := newCompactionRig(t, "hold-background-recovers", "ok")
	g.send("send", "second")
	g.send("queue", "third")
	g.idle()
	d := g.get()
	if prompts(d) != "first question|second|third" {
		t.Fatalf("ran %q, status %s, %d queued, last %+v", prompts(d), d.Status, len(d.Queue), d.Turns[1])
	}
	if turn := d.Turns[1]; turn.ErrorCode != "" || turn.Limit != nil || turn.AssistantMD != "all done" {
		t.Fatalf("a turn that recovered ended as %+v", turn)
	}
}

func TestSpentCreditsAreALimitNoClockLifts(t *testing.T) {
	g := newCompactionRig(t, "hold-credits")
	g.send("send", "second")
	g.idle()
	turn := g.last()
	if turn.Limit == nil || turn.Limit.Window != "credits" || g.hold().ContinuesAt != "" || strings.Count(turn.AssistantMD, "credits") != 1 {
		t.Fatalf("limit %+v, text %q", turn.Limit, turn.AssistantMD)
	}
	on := true
	if _, err := g.r.UpdateThread(t.Context(), g.m, g.id, UpdateThreadRequest{ContinueAfterLimit: &on}); !errors.Is(err, errNoReset) {
		t.Fatalf("err %v", err)
	}
}

func TestASubagentsLimitIsNotItsParents(t *testing.T) {
	g := newCompactionRig(t, "hold-subagent-then-busy")
	g.send("send", "second")
	g.idle()
	turn := g.last()
	if turn.Limit != nil || turn.ErrorCode != "" {
		t.Fatalf("a busy server became %+v", turn.Limit)
	}
	if len(turn.Steps) != 1 || turn.Steps[0].Status != "error" {
		t.Fatalf("the subagent's step %+v", turn.Steps)
	}
}

func TestAPeersMessageWaitsWithTheThread(t *testing.T) {
	g := newCompactionRig(t, "hold-weekly", "ok", "ok")
	g.send("send", "second")
	g.idle()
	for range 2 {
		if _, err := g.r.DeliverPeerMessageIfIdle(t.Context(), g.m, g.id, "from a peer", &PeerOrigin{FromID: "p"}); err != nil {
			t.Fatal(err)
		}
	}
	if d := g.get(); len(d.Turns) != 2 || len(d.Queue) != 2 || d.Queue[0].PeerOrigin == nil {
		t.Fatalf("%d turns, queue %+v", len(d.Turns), d.Queue)
	}
}

func TestAHeldThreadOutlivesTheDaemon(t *testing.T) {
	dir := t.TempDir()
	g := newCompactionRig(t, "hold-midturn", "ok", "ok")
	g.r.ConfigurePersistence(dir)
	g.send("send", "second")
	g.idle()
	g.send("queue", "third")
	want := *g.hold()
	g.r.FlushPersistence()
	g.r.Close()

	g.r = newTestRunnerForHardening(t, false)
	t.Cleanup(g.r.Close)
	g.m = g.r.fleet.LocalSlug()
	g.r.ConfigurePersistence(dir)
	var wake time.Time
	g.r.wakeHolds = func(_ context.Context, at time.Time) { wake = at }
	g.due(0)
	if !wake.Equal(parseRFC3339(want.ContinuesAt)) {
		t.Fatalf("wakes at %s, want %s", wake, want.ContinuesAt)
	}
	g.due(4 * time.Hour)
	g.idle()
	if d := g.get(); len(d.Turns) != 3 || d.Hold != nil {
		t.Fatalf("ran %q, hold %+v", prompts(d), d.Hold)
	}
	if g.c.call(2).Resume != "sid-0" {
		t.Fatal("lost the session")
	}
}

func TestASettledThreadStaysSettled(t *testing.T) {
	g := newCompactionRig(t, "hold-first-request", "ok")
	g.send("send", "second")
	g.idle()
	settled := true
	if _, err := g.r.UpdateThread(t.Context(), g.m, g.id, UpdateThreadRequest{Settled: &settled}); err != nil {
		t.Fatal(err)
	}
	g.due(4 * time.Hour)
	if d := g.get(); d.Status == "working" || !d.Settled {
		t.Fatal("a settled thread went on")
	}
}

func TestContinueWithAnotherAgentSaysWhatWasDone(t *testing.T) {
	g := newCompactionRig(t, "hold-midturn")
	g.send("send", "fix the parser")
	g.idle()
	g.send("queue", "third")
	rp := beginReplay(t, AgentCodex, replayPlan{Turn: []string{"codex-turn.jsonl"}}) // puts codex on PATH
	rp.idle()
	codex := AgentCodex
	if _, err := g.r.ContinueThread(t.Context(), g.m, g.id, ContinueThreadRequest{Agent: &codex}); err != nil {
		t.Fatal(err)
	}
	g.idle()
	d := g.get()
	if len(d.Turns) != 3 || d.Turns[2].Agent != AgentCodex || len(d.Queue) != 0 || d.Hold != nil {
		t.Fatalf("ran %q as %s", prompts(d), d.Agent)
	}
	if asked := rp.requests(); !strings.Contains(asked, "fix the parser") || !strings.Contains(asked, "Halfway there.") {
		t.Fatalf("codex was not told what happened: %s", asked)
	}
	if _, err := g.r.ContinueThread(t.Context(), g.m, g.id, ContinueThreadRequest{}); !errors.Is(err, errNotHeld) {
		t.Fatalf("continued twice: %v", err)
	}
}

func TestAReadThatShowsRoomFreesTheThread(t *testing.T) {
	read, ok := parseClaudeUsage([]byte(`{"type":"control_response","response":{"subtype":"success","request_id":"usage","response":{"rate_limits_available":true,"rate_limits":{"five_hour":{"utilization":4,"resets_at":"2099-01-02T03:04:05.123+00:00"},"seven_day":{"utilization":61.5,"resets_at":"2099-01-05T03:04:05+00:00"},"seven_day_opus":null,"model_scoped":[{"display_name":"Fable","utilization":100,"resets_at":"2099-01-05T03:04:05+00:00"}],"extra_usage":{"is_enabled":true}}}}}`))
	if !ok || !read.extra || len(read.windows) != 3 || read.windows[0].Model != "Fable" || read.windows[2].UsedPercent != 4 {
		t.Fatalf("read %+v", read)
	}
	g := newCompactionRig(t, "hold-first-request")
	g.send("send", "second")
	g.idle()
	g.r.readCodex = func(context.Context) (accountReport, bool) { return accountReport{}, false }
	g.r.readAgy = func(context.Context, string) map[string]accountReport { return nil }
	full := accountReport{windows: []UsageWindow{{Window: "five_hour", UsedPercent: 100}}}
	g.r.readClaude = func(context.Context, string) (accountReport, bool) { return full, true }
	g.r.RefreshUsage(t.Context(), g.m)
	if g.hold().Lifted {
		t.Fatal("a full window freed the thread")
	}
	g.r.usageReadAt = time.Time{}
	g.r.readClaude = func(context.Context, string) (accountReport, bool) { return read, true }
	g.r.RefreshUsage(t.Context(), g.m)
	if !g.hold().Lifted {
		t.Fatal("the plan has room, and the thread still waits")
	}
}

func TestSwitchingAgentDropsTheOldOnesUsage(t *testing.T) {
	g := newCompactionRig(t, "limit-warning")
	g.send("send", "second")
	g.idle()
	codex, claude, model := AgentCodex, AgentClaude, "m"
	if _, err := g.r.UpdateThread(t.Context(), g.m, g.id, UpdateThreadRequest{Agent: &codex, Model: &model}); err != nil {
		t.Fatal(err)
	}
	if u := g.get().Usage; len(u) != 0 {
		t.Fatalf("codex shows %+v", u)
	}
	if _, err := g.r.UpdateThread(t.Context(), g.m, g.id, UpdateThreadRequest{Agent: &claude, Model: &model}); err != nil {
		t.Fatal(err)
	}
	if len(g.get().Usage) == 0 {
		t.Fatal("claude's usage is gone")
	}
}

func TestTheWakeTimerFollowsTheNextHold(t *testing.T) {
	home := t.TempDir()
	var ran []string
	w := newHoldWaker(home, "/run/x/workspace.sock")
	w.run = func(_ context.Context, args ...string) error { ran = append(ran, strings.Join(args, " ")); return nil }
	timer := filepath.Join(home, ".config/systemd/user", holdWakeUnit+".timer")
	at := time.Date(2099, 1, 2, 3, 4, 5, 0, time.FixedZone("x", 3600))
	for range 2 {
		if err := w.wakeAt(t.Context(), at); err != nil {
			t.Fatal(err)
		}
	}
	body, err := os.ReadFile(timer)
	if err != nil || !strings.Contains(string(body), "OnCalendar=2099-01-02 02:04:05 UTC\n") || len(ran) != 3 {
		t.Fatalf("%v %s ran %q", err, body, ran)
	}
	// A new daemon with nothing held clears what the last one left.
	next := newHoldWaker(home, "/run/x/workspace.sock")
	next.run = w.run
	if err := next.wakeAt(t.Context(), time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(timer); !os.IsNotExist(err) {
		t.Fatal("the timer is still there")
	}
}

func TestFollowUpsFromBeforeTheLimitStayFollowUps(t *testing.T) {
	g := newCompactionRig(t, "hold-midturn", "ok", "ok")
	g.send("send", "second")
	g.send("queue", "third") // while the turn runs
	g.idle()
	g.r.mu.Lock()
	g.r.managed[threadKey(g.m, g.id)].Queue[0].CreatedAt = wallRFC3339(time.Now().Add(-time.Minute))
	g.r.mu.Unlock()
	g.send("queue", "not like that")
	g.due(4 * time.Hour)
	g.idle()
	d := g.get()
	if len(d.Turns) != 4 || d.Turns[3].Prompt != "third" {
		t.Fatalf("ran %q", prompts(d))
	}
	if c := g.c.call(2); !strings.Contains(c.Text, "not like that") || strings.Contains(c.Text, "third") {
		t.Fatalf("asked %q", c.Text)
	}
}

func TestWorkDoneDoesNotExtendTheTriesForever(t *testing.T) {
	g := newCompactionRig(t, "hold-midturn")
	g.send("send", "second")
	g.idle()
	n := 0
	for ; g.hold().ContinuesAt != "" && n < 10; n++ {
		g.r.holdStarted = map[string]time.Time{}
		g.due(24 * time.Hour)
		g.idle()
	}
	if n != maxHoldTries {
		t.Fatalf("went on %d times unattended", n)
	}
	if _, err := g.r.ContinueThread(t.Context(), g.m, g.id, ContinueThreadRequest{}); err != nil {
		t.Fatal(err)
	}
	g.idle()
	if h := g.hold(); h.ContinuesAt == "" || h.Tries != 0 {
		t.Fatalf("the person asked, and the count stands: %+v", h)
	}
}

func TestAScheduleDoesNotPileUpBehindALimit(t *testing.T) {
	g := newCompactionRig(t, "hold-first-request", "ok")
	id := g.newThread("nightly")
	trig := TriggerDef{ID: "t", LastRun: &TriggerRun{ThreadID: id}}
	if !g.r.scheduledRunWaits(g.m, trig) {
		t.Fatal("the schedule would start a second run")
	}
	if _, err := g.r.ContinueThread(t.Context(), g.m, id, ContinueThreadRequest{}); err != nil {
		t.Fatal(err)
	}
	waitForRunnerThreadIdle(t, g.r, g.m, id, 10*time.Second)
	if g.r.scheduledRunWaits(g.m, trig) {
		t.Fatal("the schedule stays off after the run went on")
	}
}

func TestARefusedStartKeepsThePromptAndTheMessages(t *testing.T) {
	g := newCompactionRig(t, "hold-first-request", "ok")
	g.send("send", "second")
	g.idle()
	g.send("send", "typed meanwhile")
	td, err := g.r.ensureManagedThread(t.Context(), g.m, g.id)
	if err != nil {
		t.Fatal(err)
	}
	top := g.r.threadWorktreeTop(t.Context(), g.m, td)
	if top == "" {
		g.r.mu.Lock()
		td.Worktree = initRewindableRepo(t)
		g.r.mu.Unlock()
		top = g.r.threadWorktreeTop(t.Context(), g.m, td)
	}
	g.r.mu.Lock()
	g.r.rewindingWorktrees[top] = true
	g.r.mu.Unlock()
	g.due(4 * time.Hour)
	if d := g.get(); prompts(d) != "first question|second" || len(d.Queue) != 1 || d.Hold == nil || d.Hold.ContinuesAt == "" {
		t.Fatalf("ran %q, %d queued, hold %+v", prompts(d), len(d.Queue), d.Hold)
	}
	g.r.mu.Lock()
	delete(g.r.rewindingWorktrees, top)
	g.r.mu.Unlock()
	g.due(5 * time.Hour)
	g.idle()
	if d := g.get(); len(d.Turns) != 2 || d.Hold != nil || len(d.Queue) != 0 || !strings.Contains(d.Turns[1].Prompt, "typed meanwhile") {
		t.Fatalf("ran %q", prompts(d))
	}
}

func initRewindableRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	return dir
}

func TestAThreadThatCannotStartLetsTheOthersGo(t *testing.T) {
	g := newCompactionRig(t, "hold-first-request", "ok")
	g.send("send", "second")
	g.idle()
	gone := g.get().ThreadSummary
	gone.ID, gone.Hold = "thr-gone", &UsageHold{UsageLimit: gone.Hold.UsageLimit, Since: "2000-01-01T00:00:00Z", ContinuesAt: gone.Hold.ContinuesAt, OnModel: gone.Hold.OnModel}
	g.r.mu.Lock()
	g.r.persistedIndex[threadKey(g.m, gone.ID)] = gone
	g.r.mu.Unlock()
	g.due(4 * time.Hour)
	g.due(4*time.Hour + time.Minute)
	g.idle()
	if g.hold() != nil {
		t.Fatal("a thread that is gone holds up the account")
	}
}

func TestAMessageThatStartsWithAPathWaitsToo(t *testing.T) {
	g := newCompactionRig(t, "hold-midturn", "ok")
	g.send("send", "second")
	g.idle()
	g.send("send", "/home/dev/x.go is the file")
	if d := g.get(); len(d.Turns) != 2 || len(d.Queue) != 1 {
		t.Fatalf("%d turns, %d queued", len(d.Turns), len(d.Queue))
	}
}

func TestStopEndsTheWait(t *testing.T) {
	g := newCompactionRig(t, "hold-first-request", "ok")
	g.send("send", "second")
	g.idle()
	if _, err := g.r.CancelTurn(t.Context(), g.m, g.id); err != nil {
		t.Fatal(err)
	}
	g.due(4 * time.Hour)
	if h := g.hold(); h == nil || h.ContinuesAt != "" || len(g.get().Turns) != 2 {
		t.Fatalf("hold %+v", h)
	}
}

func TestAPickedAgentWaitsForThePerson(t *testing.T) {
	g := newCompactionRig(t, "hold-first-request")
	g.send("send", "second")
	g.idle()
	codex, model := AgentCodex, "m"
	if _, err := g.r.UpdateThread(t.Context(), g.m, g.id, UpdateThreadRequest{Agent: &codex, Model: &model}); err != nil {
		t.Fatal(err)
	}
	g.r.liftHolds(g.m, AgentClaude, nil, time.Now().Add(time.Hour))
	g.due(4 * time.Hour)
	if d := g.get(); d.Status == "working" || len(d.Turns) != 2 {
		t.Fatal("codex started unasked")
	}
}

func TestAWaitThePersonChoseMovesWithTheLimit(t *testing.T) {
	g := newCompactionRig(t, "hold-weekly", "hold-weekly", "ok")
	g.send("send", "second")
	g.idle()
	on := true
	if _, err := g.r.UpdateThread(t.Context(), g.m, g.id, UpdateThreadRequest{ContinueAfterLimit: &on}); err != nil {
		t.Fatal(err)
	}
	before := *g.hold()
	time.Sleep(1100 * time.Millisecond) // so the second refusal names a later reset
	g.newThread("b")
	if h := g.hold(); h.ContinuesAt <= before.ContinuesAt {
		t.Fatalf("was %+v, is %+v", before, h)
	}
	g.r.endUnaskedWaits(g.m)
	if g.hold().ContinuesAt == "" {
		t.Fatal("the machine's preference ended a wait the person chose")
	}
}

func TestWaitAtLimitEndsTheWaitsThatStand(t *testing.T) {
	g := newCompactionRig(t, "hold-first-request")
	g.send("send", "second")
	g.idle()
	g.r.endUnaskedWaits(g.m)
	if h := g.hold(); h == nil || h.ContinuesAt != "" {
		t.Fatalf("hold %+v", h)
	}
}

func TestAReadFromBeforeALoginOrALimitSaysNothing(t *testing.T) {
	g := newCompactionRig(t, "hold-first-request")
	g.r.readCodex = func(context.Context) (accountReport, bool) { return accountReport{}, false }
	g.r.readAgy = func(context.Context, string) map[string]accountReport { return nil }
	room := accountReport{windows: []UsageWindow{{Window: "five_hour", UsedPercent: 1}}}
	g.r.readClaude = func(context.Context, string) (accountReport, bool) {
		g.send("send", "second")
		g.idle()
		return room, true
	}
	g.r.RefreshUsage(t.Context(), g.m)
	if g.hold().Lifted {
		t.Fatal("a read from before the limit lifted it")
	}
	g.r.usageReadAt = time.Time{}
	g.r.readClaude = func(context.Context, string) (accountReport, bool) {
		g.r.forgetUsage(g.m, AgentClaude)
		return room, true
	}
	g.r.RefreshUsage(t.Context(), g.m)
	if u := g.r.Usage(g.m); len(u) != 1 || len(u[0].Windows) != 0 {
		t.Fatalf("the last account's usage is back: %+v", u)
	}
}

func TestARefusalAfterALiftHoldsAllAgain(t *testing.T) {
	g := newCompactionRig(t, "hold-weekly", "hold-weekly")
	g.send("send", "second")
	g.idle()
	g.r.liftHolds(g.m, AgentClaude, nil, time.Now())
	if !g.hold().Lifted {
		t.Fatal("not lifted")
	}
	g.newThread("b")
	if h := g.hold(); h.Lifted || h.ContinuesAt != "" {
		t.Fatalf("hold %+v", h)
	}
}

func TestMentionsOnATypedMessageReachTheAgent(t *testing.T) {
	g := newCompactionRig(t, "hold-midturn", "ok")
	g.send("send", "second")
	g.idle()
	if _, err := g.r.SendMessage(t.Context(), g.m, g.id, SendMessageRequest{Text: "look here", Mentions: []string{"src/parser.go"}}); err != nil {
		t.Fatal(err)
	}
	g.due(4 * time.Hour)
	g.idle()
	if c := g.c.call(2); !strings.Contains(c.Text, "src/parser.go") {
		t.Fatalf("asked %q", c.Text)
	}
}

func TestTheWakeTimerIsWrittenAgainAfterAFailure(t *testing.T) {
	w := newHoldWaker(t.TempDir(), "/run/x/workspace.sock")
	fail := false
	runs := 0
	w.run = func(context.Context, ...string) error {
		runs++
		if fail {
			return errors.New("no bus")
		}
		return nil
	}
	a := time.Now().Add(time.Hour)
	b := a.Add(time.Hour)
	if err := w.wakeAt(t.Context(), b); err != nil {
		t.Fatal(err)
	}
	fail = true
	if err := w.wakeAt(t.Context(), a); err == nil {
		t.Fatal("the failure went unsaid")
	}
	before := runs
	for range 10 {
		_ = w.wakeAt(t.Context(), a)
	}
	if runs != before {
		t.Fatalf("tried %d more times at once", runs-before)
	}
	fail, w.retry = false, time.Time{}
	if err := w.wakeAt(t.Context(), b); err != nil || runs == before {
		t.Fatalf("believes the timer still says b: %v", err)
	}
}

func TestUsageOutlivesTheDaemonAndNotALogin(t *testing.T) {
	dir := t.TempDir()
	g := newCompactionRig(t, "limit-warning")
	g.r.ConfigurePersistence(dir)
	g.send("send", "second")
	g.idle()
	restart := func() {
		g.r.FlushPersistence()
		g.r.Close()
		g.r = newTestRunnerForHardening(t, false)
		t.Cleanup(g.r.Close)
		g.r.ConfigurePersistence(dir)
	}
	restart()
	if u := g.r.Usage(g.m); len(u) != 1 || u[0].SaidAt == "" {
		t.Fatalf("usage %+v", u)
	}
	g.r.forgetUsage(g.m, AgentClaude) // no thread is loaded
	restart()
	if u := g.r.Usage(g.m); len(u) != 0 {
		t.Fatalf("the last account is back: %+v", u)
	}
	for _, sum := range g.r.ListThreads(t.Context(), g.m, "") {
		if len(sum.Usage) != 0 {
			t.Fatalf("on the thread too: %+v", sum.Usage)
		}
	}
}

func TestAReopenedThreadDoesNotStartByItself(t *testing.T) {
	g := newCompactionRig(t, "hold-first-request", "ok")
	g.send("send", "second")
	g.idle()
	for _, settled := range []bool{true, false} {
		if _, err := g.r.UpdateThread(t.Context(), g.m, g.id, UpdateThreadRequest{Settled: &settled}); err != nil {
			t.Fatal(err)
		}
	}
	if h := g.hold(); h == nil || h.ContinuesAt != "" {
		t.Fatalf("hold %+v", h)
	}
}

func TestACompactionThatMeetsTheLimitGoesOnToo(t *testing.T) {
	g := newCompactionRig(t, "manual-usage-limit", "manual-done", "ok")
	queueBeforeCompaction(g, "one")
	g.idle()
	h := g.hold()
	if h == nil || g.last().ErrorCode != turnErrorCodeUsageLimit {
		t.Fatalf("hold %+v", h)
	}
	if _, err := g.r.ContinueThread(t.Context(), g.m, g.id, ContinueThreadRequest{}); err != nil {
		t.Fatal(err)
	}
	g.idle()
	if d := g.get(); prompts(d) != "first question|/compact|/compact|one" || d.Hold != nil {
		t.Fatalf("ran %q", prompts(d))
	}
}

func TestADailyScheduleRunsDailyWhenNobodyKnowsTheEnd(t *testing.T) {
	g := newCompactionRig(t, "hold-credits")
	id := g.newThread("nightly")
	trig := TriggerDef{ID: "t", LastRun: &TriggerRun{ThreadID: id}}
	if !g.r.scheduledRunWaits(g.m, trig) {
		t.Fatal("an hourly schedule would pile up")
	}
	g.r.mu.Lock()
	td := g.r.managed[threadKey(g.m, id)]
	old := *td.Hold
	old.Since = time.Now().Add(-24*time.Hour + 10*time.Second).UTC().Format(holdSinceFormat)
	td.Hold = &old
	g.r.mu.Unlock()
	if g.r.scheduledRunWaits(g.m, trig) {
		t.Fatal("a daily schedule skips a day")
	}
}

func TestTheThreadShowsWhatThePersonWroteAndNotOurWords(t *testing.T) {
	g := newCompactionRig(t, "hold-midturn", "hold-first-request", "ok")
	g.send("send", "second")
	g.idle()
	g.due(4 * time.Hour)
	g.idle()
	if turn := g.last(); turn.Prompt != "" || turn.SystemNote != continueTurnNote || turn.Limit == nil {
		t.Fatalf("turn %+v", turn)
	}
	first := g.c.call(2).Text
	// That turn got nowhere. The next try asks for the same, with the new words.
	g.send("send", "use tabs")
	g.r.holdStarted = map[string]time.Time{}
	g.due(8 * time.Hour)
	g.idle()
	d := g.get()
	if len(d.Turns) != 3 || d.Turns[2].Prompt != "use tabs" || d.Turns[2].SystemNote != continueTurnNote {
		t.Fatalf("ran %q", prompts(d))
	}
	if again := g.c.call(3).Text; !strings.HasSuffix(again, "use tabs") || !strings.HasPrefix(again, strings.TrimSpace(first)) {
		t.Fatalf("asked %q, then %q", first, again)
	}
}
