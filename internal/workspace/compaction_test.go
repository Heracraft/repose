package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// scriptedClaude puts a claude on PATH. Like the real one it stays for every
// message on its stdin, and plays plan[n] on the nth message the test's
// processes got together (the last one repeats). An entry is a recording in
// testdata/compaction or one of:
//
//	ok      answers at 965,000 tokens
//	limit   ends on the usage limit
//	login   ends logged out
//	hang    starts a compaction and waits for a signal
//	bg      answers, then waits on a background task
//	refuse  fails before it says anything
//	steered compacts beside a background task and ends once a message came in
//
// It answers get_context_usage from usage.json, unless that says silent.
func scriptedClaude(t *testing.T, plan ...string) *claudeScript {
	t.Helper()
	bin, dir := t.TempDir(), t.TempDir()
	fixtures, err := filepath.Abs("testdata/compaction")
	if err != nil {
		t.Fatal(err)
	}
	pj, _ := json.Marshal(plan)
	if err := os.WriteFile(filepath.Join(dir, "plan.json"), pj, 0o600); err != nil {
		t.Fatal(err)
	}
	s := &claudeScript{t: t, dir: dir}
	s.usage(`{"totalTokens":31224,"maxTokens":1000000,"model":"claude-haiku-5-5","autoCompactThreshold":967000,"isAutoCompactEnabled":true}`)
	writeFakeExecutable(t, bin, "claude", fmt.Sprintf(`#!/usr/bin/env python3
import json,os,queue,re,signal,sys,threading,time
if os.environ.get("REPOSE_WORKSPACE_TITLE_GEN")=="1": sys.exit(1)
D,F=%q,%q
def path(n): return os.path.join(D,n)
plan=json.load(open(path("plan.json")))
signal.signal(signal.SIGINT,lambda *a:os._exit(0))
resumed="--resume" in sys.argv
sid=sys.argv[sys.argv.index("--resume")+1] if resumed else None
lock=threading.Lock()
inbox=queue.Queue(); steered=threading.Event(); busy=threading.Event()
def out(k):
    k["session_id"]=sid
    with lock:
        if k.get("type")=="result": busy.clear() # the next message is a turn of its own
        print(json.dumps(k),flush=True)
def read():
    for line in sys.stdin:
        q=json.loads(line)
        if q.get("type")=="user":
            if busy.is_set(): steered.set()
            else: busy.set(); inbox.put(q)
        if q.get("type")!="control_request" or q["request"].get("subtype")!="get_context_usage": continue
        u=open(path("usage.json")).read()
        if u!="silent": out({"type":"control_response","response":{"subtype":"success","request_id":q["request_id"],"response":json.loads(u)}})
    inbox.put(None)
threading.Thread(target=read,daemon=True).start()
first=True
while True:
    q=inbox.get()
    if q is None: sys.exit(0)
    n=int(open(path("n")).read()) if os.path.exists(path("n")) else 0
    open(path("n"),"w").write(str(n+1))
    kind=plan[min(n,len(plan)-1)]
    m=q["message"]["content"]
    text=m if isinstance(m,str) else "".join(b.get("text","") for b in m)
    # Resume is the session the message went on with: the one the process was
    # started on, or the one it has held since its first message.
    went_on=sid if resumed or not first else ""
    if sid is None: sid="sid-%%d"%%n
    tmp=path("tmp%%d"%%n); json.dump({"Text":text,"Resume":went_on,"Fork":first and "--fork-session" in sys.argv,"Pid":os.getpid()},open(tmp,"w")); os.rename(tmp,path("call%%d.json"%%n))
    first=False
    def say(t,u=965000):
        out({"type":"assistant","message":{"id":"m%%d"%%n,"model":"claude-haiku-5-5","content":[{"type":"text","text":t}],"usage":{"input_tokens":u,"output_tokens":5}}})
    def result(**k): out(dict({"type":"result","subtype":"success","is_error":False,"result":"","modelUsage":{"claude-haiku-5-5":{"contextWindow":1000000}}},**k))
    if kind=="ok":
        out({"type":"system","subtype":"init"}); say("answer %%d"%%n); result(result="answer %%d"%%n)
    elif kind=="limit":
        out({"type":"system","subtype":"init"}); result(is_error=True,result="You've hit your 5-hour limit")
    elif kind=="login":
        out({"type":"system","subtype":"init"}); result(is_error=True,result="Not logged in · Please run /login")
    elif kind=="refuse":
        out({"type":"system","subtype":"init"}); result(is_error=True,result="API Error: 529 overloaded")
    elif kind=="steered":
        def bg(*t): out({"type":"system","subtype":"background_tasks_changed","tasks":list(t)})
        out({"type":"system","subtype":"init"}); bg({"id":"t"})
        out({"type":"system","subtype":"status","status":"compacting"}); open(path("hang"),"w").write("1"); steered.wait(20)
        if os.path.exists(path("die")): os.kill(os.getpid(),signal.SIGKILL)
        out({"type":"system","subtype":"status","status":None,"compact_result":"success"})
        out({"type":"system","subtype":"compact_boundary","compact_metadata":{"trigger":"auto","pre_tokens":900000}})
        out({"type":"user","isSynthetic":True,"message":{"role":"user","content":"what was kept"}}); time.sleep(0.15)
        bg(); say("done",30000); result(result="done")
    elif kind=="hang":
        out({"type":"system","subtype":"status","status":"compacting"}); open(path("hang"),"w").write("1"); time.sleep(30)
    elif kind=="bg":
        out({"type":"system","subtype":"init"}); out({"type":"system","subtype":"background_tasks_changed","tasks":[{"id":"t"}]}); say("waiting"); result(result="waiting"); time.sleep(30)
    else:
        for line in open(os.path.join(F,kind+".jsonl")):
            line=re.sub(r'"\$in(\d+)"',lambda m:str(int(time.time())+int(m[1])),line) # "$in3600" is an hour from now
            e=json.loads(line); out(e)
            if e.get("isSynthetic"): time.sleep(0.15)
        if kind=="auto-killed":
            time.sleep(0.4); os.kill(os.getpid(),signal.SIGKILL)
    steered.clear(); busy.clear()
`, dir, fixtures))
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return s
}

type claudeScript struct {
	t   *testing.T
	dir string
}

type claudeCall struct {
	Text, Resume string
	Fork         bool
	Pid          int
}

func (s *claudeScript) usage(body string) {
	s.t.Helper()
	if err := os.WriteFile(filepath.Join(s.dir, "usage.json"), []byte(body), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

func (s *claudeScript) hanging() {
	s.t.Helper()
	waitForFile(s.t, filepath.Join(s.dir, "hang"), 5*time.Second)
}

func (s *claudeScript) call(n int) claudeCall {
	s.t.Helper()
	p := filepath.Join(s.dir, fmt.Sprintf("call%d.json", n))
	waitForFile(s.t, p, 5*time.Second)
	var c claudeCall
	b, err := os.ReadFile(p)
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	if err != nil {
		s.t.Fatal(err)
	}
	return c
}

// compactionRig is a thread of one answered turn on a scripted Claude.
type compactionRig struct {
	t      *testing.T
	r      *ThreadRunner
	c      *claudeScript
	m, id  string
	done   atomic.Int32
	failed atomic.Int32
}

func newCompactionRig(t *testing.T, plan ...string) *compactionRig {
	t.Helper()
	g := &compactionRig{t: t, c: scriptedClaude(t, append([]string{"ok"}, plan...)...), r: newTestRunnerForHardening(t, false)}
	t.Cleanup(g.r.Close)
	g.m = g.r.fleet.LocalSlug()
	td, err := g.r.CreateThread(context.Background(), g.m, CreateThreadRequest{Agent: AgentClaude, Prompt: "first question"})
	if err != nil {
		t.Fatal(err)
	}
	g.id = td.ID
	g.idle()
	g.r.SetNotifyHooks(func(_, _, _ string, _ time.Duration) { g.done.Add(1) }, nil)
	g.r.SetTurnFailedHook(func(_, _ string) { g.failed.Add(1) })
	g.r.onTurnLimited = func(string, UsageHold) { g.failed.Add(1) }
	return g
}

func (g *compactionRig) idle() {
	g.t.Helper()
	waitForRunnerThreadIdle(g.t, g.r, g.m, g.id, 10*time.Second)
}

func (g *compactionRig) get() ThreadDetail {
	g.t.Helper()
	d, err := g.r.GetThread(context.Background(), g.m, g.id)
	if err != nil {
		g.t.Fatal(err)
	}
	return d
}

func (g *compactionRig) last() Turn { g.t.Helper(); d := g.get(); return d.Turns[len(d.Turns)-1] }

func (g *compactionRig) compact(focus string) {
	g.t.Helper()
	if _, err := g.r.CompactThread(context.Background(), g.m, g.id, focus); err != nil {
		g.t.Fatalf("CompactThread: %v", err)
	}
}

func (g *compactionRig) send(mode, text string) {
	g.t.Helper()
	if _, err := g.r.SendMessage(context.Background(), g.m, g.id, SendMessageRequest{Text: text, Mode: mode}); err != nil {
		g.t.Fatalf("send %q: %v", text, err)
	}
}

func (g *compactionRig) session() string {
	g.r.mu.Lock()
	defer g.r.mu.Unlock()
	return g.r.providerSessions[threadKey(g.m, g.id)][AgentClaude].SessionID
}

func onlyCompaction(t *testing.T, turn Turn) *Compaction {
	t.Helper()
	if len(turn.Steps) != 1 || turn.Steps[0].Kind != "compaction" || turn.Steps[0].Compaction == nil {
		t.Fatalf("want one compaction step, got %+v", turn.Steps)
	}
	if len(turn.Blocks) != 1 || turn.Blocks[0].StepID != turn.Steps[0].ID {
		t.Fatalf("the step is not in blocks: %+v", turn.Blocks)
	}
	return turn.Steps[0].Compaction
}

func TestManualCompactionEndsInTheStateClaudeReported(t *testing.T) {
	for _, tc := range []struct {
		recording string
		state     CompactionState
		status    string
	}{
		{"manual-done", CompactionDone, "ok"},
		{"manual-empty-session", CompactionFailed, "error"},
		{"manual-too-small", CompactionFailed, "error"},
		{"manual-unavailable", CompactionFailed, "error"},
		{"manual-hook-blocked", CompactionFailed, "error"},
		{"manual-api-500", CompactionFailed, "error"},
		{"manual-usage-limit", CompactionFailed, "error"},
		{"manual-interrupted", CompactionStopped, "error"},
	} {
		t.Run(tc.recording, func(t *testing.T) {
			g := newCompactionRig(t, tc.recording)
			before := g.session()
			g.compact("the schema")
			g.idle()
			turn := g.last()
			c := onlyCompaction(t, turn)
			if c.State != tc.state || turn.Steps[0].Status != tc.status {
				t.Fatalf("state %q status %q, want %q %q", c.State, turn.Steps[0].Status, tc.state, tc.status)
			}
			if c.Trigger != "manual" || c.Focus != "the schema" || c.StartedAt == "" {
				t.Fatalf("lost what was asked: %+v", c)
			}
			if (c.Error != "") != (tc.state == CompactionFailed) {
				t.Fatalf("error %q on state %q", c.Error, c.State)
			}
			if turn.AssistantMD != "" {
				t.Fatalf("the CLI's own lines became a reply: %q", turn.AssistantMD)
			}
			if g.session() != before {
				t.Fatalf("session %q became %q", before, g.session())
			}
			if n := g.done.Load(); n != 0 {
				t.Fatalf("a compaction announced %d finished runs", n)
			}
			// Nobody pressed Stop, so anything but done is news.
			want := "idle"
			if tc.state != CompactionDone {
				want = "error"
			}
			if d := g.get(); d.Status != want || (g.failed.Load() == 1) != (want == "error") {
				t.Fatalf("thread %q, failure told %d times", d.Status, g.failed.Load())
			}
		})
	}
}

func TestManualCompactionReportsSummaryAndMeasuredSize(t *testing.T) {
	g := newCompactionRig(t, "manual-done", "ok")
	g.compact("")
	g.idle()
	d := g.get()
	c := onlyCompaction(t, d.Turns[1])
	if c.BeforeTokens != 43522 || c.AfterTokens != 31224 || d.ContextTokens != 31224 {
		t.Fatalf("before %d after %d meter %d", c.BeforeTokens, c.AfterTokens, d.ContextTokens)
	}
	if d.ContextWindow != 1000000 || d.AutoCompactAt != 967000 || !d.CanCompact {
		t.Fatalf("meter fields: %+v", d.ThreadSummary)
	}
	if !strings.HasPrefix(c.Summary, "1. Primary Request") {
		t.Fatalf("summary opens with the CLI's note to the model: %.80q", c.Summary)
	}
	for _, note := range []string{"system-reminder", "/home/user", "Resume directly", "kept verbatim"} {
		if strings.Contains(c.Summary, note) {
			t.Fatalf("summary still holds %q", note)
		}
	}
	g.send("send", "go on")
	g.idle()
	if call := g.c.call(2); call.Resume != "sid-0" || call.Fork || call.Text != "go on" {
		t.Fatalf("the next message must run on the compacted session: %+v", call)
	}
	// A second process on the session would leave the warm one with the long
	// context.
	if first, compact, next := g.c.call(0).Pid, g.c.call(1).Pid, g.c.call(2).Pid; first != compact || compact != next {
		t.Fatalf("the compaction left the warm process: %d %d %d", first, compact, next)
	}
}

func TestCompactionInAPlanTurnHasNoPlan(t *testing.T) {
	g := newCompactionRig(t, "manual-done")
	plan := AccessPlan
	if _, err := g.r.UpdateThread(context.Background(), g.m, g.id, UpdateThreadRequest{AccessMode: &plan}); err != nil {
		t.Fatal(err)
	}
	g.compact("")
	g.idle()
	if g.last().PlanReady {
		t.Fatal("a compaction offered a plan to approve")
	}
}

func TestAutoCompactionIsAStepWhereItRan(t *testing.T) {
	g := newCompactionRig(t, "auto-done")
	g.c.usage(`{"totalTokens":42000,"maxTokens":100000,"model":"claude-haiku-5-5","autoCompactThreshold":67000,"isAutoCompactEnabled":true}`)
	events, unsubscribe := g.r.broker.Subscribe()
	defer unsubscribe()
	g.send("send", "read six files")
	g.idle()
	live := map[string]CompactionState{}
	for len(events) > 0 {
		if ev := <-events; ev.Step != nil && ev.Step.Compaction != nil {
			live[ev.Step.ID] = ev.Step.Compaction.State
		}
	}
	d := g.get()
	turn := d.Turns[1]
	var order []string
	for _, b := range turn.Blocks {
		if b.Kind == "text" {
			order = append(order, "text")
			continue
		}
		i := slices.IndexFunc(turn.Steps, func(s ToolStep) bool { return s.ID == b.StepID })
		st := turn.Steps[i]
		order = append(order, st.Kind)
		if st.Kind != "compaction" {
			continue
		}
		c := st.Compaction
		if live[st.ID] != CompactionDone {
			t.Fatalf("an open page last heard %q", live[st.ID])
		}
		if c.State != CompactionDone || c.Trigger != "auto" || c.BeforeTokens == 0 || c.Summary == "" || c.AfterTokens != 42000 {
			t.Fatalf("auto compaction: %+v", c)
		}
	}
	if got := strings.Join(order, " "); got != "read read compaction read compaction read text" {
		t.Fatalf("order %q", got)
	}
	if d.ContextTokens != 42000 || d.ContextWindow != 1000000 || d.StatusLine != "" || g.done.Load() != 1 {
		t.Fatalf("after the turn: %+v, done %d", d.ThreadSummary, g.done.Load())
	}
}

func TestAutoCompactionFailures(t *testing.T) {
	for _, tc := range []struct {
		recording string
		states    []CompactionState
	}{
		// Each recording also holds an attempt the CLI dropped at once.
		{"auto-thrashing", []CompactionState{CompactionDone, CompactionDone, CompactionDone}},
		{"auto-usage-limit", []CompactionState{CompactionFailed}},
		{"auto-killed", []CompactionState{CompactionStopped}},
	} {
		t.Run(tc.recording, func(t *testing.T) {
			g := newCompactionRig(t, tc.recording)
			g.send("send", "work")
			g.idle()
			d := g.get()
			var states []CompactionState
			for _, st := range d.Turns[1].Steps {
				if st.Compaction != nil {
					states = append(states, st.Compaction.State)
				}
			}
			if !slices.Equal(states, tc.states) {
				t.Fatalf("states %v, want %v", states, tc.states)
			}
			if d.Status != "error" {
				t.Fatalf("turn status %q", d.Status)
			}
			raw, _ := json.Marshal(d.Turns[1])
			if n := strings.Count(string(raw), "hit your 5-hour limit"); tc.recording == "auto-usage-limit" && n != 2 {
				// The step holds it as error and, for an older page, error_msg.
				t.Fatalf("the limit is on the turn %d times: %s", n, raw)
			}
			if n := strings.Count(d.Turns[1].AssistantMD, "thrashing"); n != 0 {
				t.Fatalf("raw CLI text reached the reply: %q", d.Turns[1].AssistantMD)
			}
		})
	}
}

func TestCompactionShowsWhileItRuns(t *testing.T) {
	g := newCompactionRig(t, "auto-killed")
	g.send("send", "work")
	deadline := time.Now().Add(5 * time.Second)
	for {
		d := g.get()
		if st := runningCompactionStep(&d.Turns[1]); st != nil && d.StatusLine == "Compacting context" {
			break
		}
		if d.Status != "working" || time.Now().After(deadline) {
			t.Fatalf("never showed: %+v", d.ThreadSummary)
		}
		time.Sleep(5 * time.Millisecond)
	}
	g.idle()
}

func TestCompactRefusals(t *testing.T) {
	ctx := context.Background()
	t.Run("agent without its own", func(t *testing.T) {
		saved := nativeCompactors[AgentClaude]
		delete(nativeCompactors, AgentClaude)
		defer func() { nativeCompactors[AgentClaude] = saved }()
		srv := NewServer(Config{RepoRoot: t.TempDir(), HomeDir: t.TempDir(), AttachmentDir: t.TempDir()})
		defer srv.Close()
		m := srv.fleet.LocalSlug()
		td, err := srv.runner.CreateThread(ctx, m, CreateThreadRequest{Agent: AgentClaude, Title: "x"})
		if err != nil {
			t.Fatal(err)
		}
		k := threadKey(m, td.ID)
		srv.runner.mu.Lock()
		srv.runner.managed[k].Turns = []Turn{{ID: "t0", Prompt: "a", AssistantMD: "b", Agent: AgentClaude}}
		srv.runner.setProviderSessionLocked(k, AgentClaude, "sid", 1)
		srv.runner.mu.Unlock()
		for _, view := range []string{"", "?view=delta"} {
			w := httptest.NewRecorder()
			srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/machines/"+m+"/threads/"+td.ID+"/compact"+view, nil))
			if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"compact_unsupported"`) {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
		}
		got, _ := srv.runner.GetThread(ctx, m, td.ID)
		if srv.runner.providerSessions[k][AgentClaude].SessionID != "sid" || len(got.Turns) != 1 || got.CanCompact {
			t.Fatalf("a refusal changed the thread: %+v", got.ThreadSummary)
		}
	})
	t.Run("rewind in flight", func(t *testing.T) {
		g := newCompactionRig(t, "ok")
		top := g.r.threadWorktreeTop(ctx, g.m, g.r.managed[threadKey(g.m, g.id)])
		g.r.mu.Lock()
		g.r.rewindingWorktrees[top] = true
		g.r.mu.Unlock()
		if _, err := g.r.CompactThread(ctx, g.m, g.id, ""); !errors.Is(err, errRewindInProgress) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("background task", func(t *testing.T) {
		g := newCompactionRig(t, "bg")
		g.send("send", "start a server")
		deadline := time.Now().Add(5 * time.Second)
		for !g.get().WaitingBackground {
			if time.Now().After(deadline) {
				t.Fatal("never waited on the background task")
			}
			time.Sleep(5 * time.Millisecond)
		}
		if _, err := g.r.CompactThread(ctx, g.m, g.id, ""); !errors.Is(err, errCompactBackground) {
			t.Fatalf("got %v", err)
		}
	})
}

func TestSlashCommandsGoOutBareAndTheNoteWaits(t *testing.T) {
	g := newCompactionRig(t, "manual-done", "ok", "ok", "ok")
	if _, err := g.r.RunThreadShell(context.Background(), g.m, g.id, "echo marker-7"); err != nil {
		t.Fatal(err)
	}
	g.compact("keep the schema")
	g.idle()
	g.send("send", "/cost")
	g.idle()
	g.send("send", "next")
	g.idle()
	g.send("send", "after")
	g.idle()
	if got := g.c.call(1).Text; got != "/compact keep the schema" {
		t.Fatalf("compact prompt %q", got)
	}
	if got := g.c.call(2).Text; got != "/cost" {
		t.Fatalf("slash prompt %q", got)
	}
	if got := g.c.call(3).Text; !strings.Contains(got, "marker-7") || !strings.HasSuffix(got, "next") {
		t.Fatalf("the shell note never reached the agent: %q", got)
	}
	if got := g.c.call(4).Text; got != "after" {
		t.Fatalf("the note was sent twice: %q", got)
	}
}

func prompts(d ThreadDetail) string {
	var out []string
	for _, t := range d.Turns {
		out = append(out, t.Prompt)
	}
	return strings.Join(out, "|")
}

func TestQueueAfterACompactionThatDidNotWork(t *testing.T) {
	t.Run("stopped", func(t *testing.T) {
		g := newCompactionRig(t, "hang", "ok")
		g.compact("")
		g.c.hanging()
		g.send("send", "one")
		g.send("queue", "two")
		if _, err := g.r.CancelTurn(context.Background(), g.m, g.id); err != nil {
			t.Fatal(err)
		}
		g.idle()
		d := g.get()
		if got := prompts(d); got != "first question|/compact|one|two" || len(d.Queue) != 0 {
			t.Fatalf("ran %q, %d still queued", got, len(d.Queue))
		}
		if c := onlyCompaction(t, d.Turns[1]); c.State != CompactionStopped || d.Turns[1].AssistantMD != "" {
			t.Fatalf("%+v %q", c, d.Turns[1].AssistantMD)
		}
		if g.c.call(2).Resume != "sid-0" {
			t.Fatal("the queue left the old session")
		}
	})
	t.Run("failed", func(t *testing.T) {
		g := newCompactionRig(t, "manual-api-500", "ok")
		queueBeforeCompaction(g, "one")
		g.idle()
		if got := prompts(g.get()); got != "first question|/compact|one" {
			t.Fatalf("ran %q", got)
		}
	})
	t.Run("usage limit", func(t *testing.T) {
		g := newCompactionRig(t, "manual-usage-limit", "ok")
		queueBeforeCompaction(g, "one")
		g.idle()
		if d := g.get(); prompts(d) != "first question|/compact" || len(d.Queue) != 1 || g.failed.Load() != 1 {
			t.Fatalf("ran %q, %d queued, told %d times", prompts(d), len(d.Queue), g.failed.Load())
		}
	})
}

// queueBeforeCompaction puts a message behind a compaction that may end at
// once.
func queueBeforeCompaction(g *compactionRig, text string) {
	g.r.mu.Lock()
	td := g.r.managed[threadKey(g.m, g.id)]
	td.Queue = append(td.Queue, QueuedMessage{ID: "q1", Text: text})
	g.r.mu.Unlock()
	g.compact("")
}

func TestFailedTurnWithAQueueIsTold(t *testing.T) {
	g := newCompactionRig(t, "limit")
	g.r.mu.Lock()
	td := g.r.managed[threadKey(g.m, g.id)]
	td.Queue = append(td.Queue, QueuedMessage{ID: "q1", Text: "later"})
	g.r.mu.Unlock()
	g.send("send", "work")
	g.idle()
	// The person is told right after the thread reads as stopped.
	for deadline := time.Now().Add(5 * time.Second); g.failed.Load() == 0 && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	if g.failed.Load() != 1 || len(g.get().Queue) != 1 {
		t.Fatalf("told %d times, %d queued", g.failed.Load(), len(g.get().Queue))
	}
}

func TestSteerWaitsForAManualCompaction(t *testing.T) {
	g := newCompactionRig(t, "hang", "ok")
	g.compact("")
	g.c.hanging()
	g.send("send", "queued")
	g.send("steer", "steer 1")
	g.send("steer", "steer 2")
	d := g.get()
	if st := runningCompactionStep(&d.Turns[1]); st == nil {
		t.Fatal("a steer ended the compaction")
	}
	var q []string
	for _, m := range d.Queue {
		q = append(q, m.Text)
	}
	if got := strings.Join(q, "|"); got != "steer 1|steer 2|queued" {
		t.Fatalf("queue %q", got)
	}
}

func TestRestartDuringCompaction(t *testing.T) {
	g := newCompactionRig(t, "hang", "ok")
	dir := t.TempDir()
	g.r.ConfigurePersistence(dir)
	g.compact("")
	g.c.hanging()
	g.send("send", "queued before the crash")
	g.r.FlushPersistence()

	r2 := newTestRunnerForHardening(t, false)
	defer r2.Close()
	r2.fleet = g.r.fleet
	r2.ConfigurePersistence(dir)
	d, err := r2.GetThread(context.Background(), g.m, g.id)
	if err != nil {
		t.Fatal(err)
	}
	if c := onlyCompaction(t, d.Turns[1]); c.State != CompactionStopped {
		t.Fatalf("after a restart: %+v", c)
	}
	r2.ResumeQueuesAfterRestart(context.Background())
	waitForRunnerThreadIdle(t, r2, g.m, g.id, 10*time.Second)
	d, _ = r2.GetThread(context.Background(), g.m, g.id)
	if prompts(d) != "first question|/compact|queued before the crash" || g.c.call(2).Resume != "sid-0" {
		t.Fatalf("ran %q", prompts(d))
	}
}

func TestMeterNeverShowsASizeFromAnotherSession(t *testing.T) {
	ctx := context.Background()
	g := newCompactionRig(t, "manual-done", "ok", "ok")
	g.compact("")
	g.idle()
	tip, err := g.r.ForkThread(ctx, g.m, g.id, ForkThreadRequest{})
	if err != nil || tip.ContextTokens != 31224 {
		t.Fatalf("a branch of the session holds what it holds: %d %v", tip.ContextTokens, err)
	}
	zero := 0
	early, err := g.r.ForkThread(ctx, g.m, g.id, ForkThreadRequest{TurnIndex: &zero})
	if err != nil || early.ContextTokens != 0 {
		t.Fatalf("a branch on a new session: %d %v", early.ContextTokens, err)
	}
	other := "another-model"
	sum, err := g.r.UpdateThread(ctx, g.m, g.id, UpdateThreadRequest{Model: &other})
	if err != nil || sum.ContextTokens != 31224 || sum.ContextWindow != 0 || sum.AutoCompactAt != 0 {
		t.Fatalf("another model: %+v %v", sum, err)
	}
	codex := AgentCodex
	sum, err = g.r.UpdateThread(ctx, g.m, g.id, UpdateThreadRequest{Agent: &codex})
	if err != nil || sum.ContextTokens != 0 || sum.ContextWindow != 0 || sum.AutoCompactAt != 0 {
		t.Fatalf("another agent: %+v %v", sum, err)
	}
	claude := AgentClaude
	sum, err = g.r.UpdateThread(ctx, g.m, g.id, UpdateThreadRequest{Agent: &claude})
	if err != nil || sum.ContextTokens != 31224 {
		t.Fatalf("back on its own session: %d %v", sum.ContextTokens, err)
	}
}

func TestSilentCLIDoesNotHoldTheTurn(t *testing.T) {
	g := newCompactionRig(t, "ok")
	g.c.usage("silent")
	start := time.Now()
	g.send("send", "again")
	g.idle()
	if took := time.Since(start); took > 4*time.Second {
		t.Fatalf("took %v", took)
	}
	if d := g.get(); d.ContextTokens != 965000 || d.ContextWindow != 1000000 {
		t.Fatalf("fell back to %+v", d.ThreadSummary)
	}
}

func TestZeroUsageKeepsTheKnownSize(t *testing.T) {
	g := newCompactionRig(t, "limit")
	g.c.usage(`{}`)
	g.send("send", "work")
	g.idle()
	if got := g.get().ContextTokens; got != 31224 {
		t.Fatalf("meter %d", got)
	}
}

func TestRunAgainAfterAFailureKeepsTheSession(t *testing.T) {
	for _, kind := range []string{"limit", "login"} {
		t.Run(kind, func(t *testing.T) {
			g := newCompactionRig(t, kind, "ok")
			g.send("send", "second")
			g.idle()
			if _, err := g.r.RerunTurn(context.Background(), g.m, g.id, 1, RerunTurnRequest{Text: "second"}); err != nil {
				t.Fatal(err)
			}
			g.idle()
			if c := g.c.call(2); c.Resume != "sid-0" || c.Text != "second" {
				t.Fatalf("%+v", c)
			}
			if got := prompts(g.get()); got != "first question|second" {
				t.Fatalf("turns %q", got)
			}
		})
	}
	t.Run("an answered turn", func(t *testing.T) {
		g := newCompactionRig(t, "ok", "ok")
		g.send("send", "second")
		g.idle()
		if _, err := g.r.RerunTurn(context.Background(), g.m, g.id, 1, RerunTurnRequest{Text: "changed"}); err != nil {
			t.Fatal(err)
		}
		g.idle()
		if c := g.c.call(2); c.Resume != "" || !strings.Contains(c.Text, "answer 0") || strings.Contains(c.Text, "answer 1") {
			t.Fatalf("%+v", c)
		}
	})
	t.Run("a failed compaction", func(t *testing.T) {
		g := newCompactionRig(t, "login", "manual-done")
		g.compact("the schema")
		g.idle()
		if g.last().ErrorCode != "not_logged_in" {
			t.Fatalf("error code %q", g.last().ErrorCode)
		}
		if _, err := g.r.RerunTurn(context.Background(), g.m, g.id, 1, RerunTurnRequest{Text: "/compact the schema"}); err != nil {
			t.Fatal(err)
		}
		g.idle()
		if c := onlyCompaction(t, g.last()); c.State != CompactionDone || c.Focus != "the schema" {
			t.Fatalf("%+v", c)
		}
	})
}

// Codex opens the thread, then refuses the prompt that carried the context.
func TestContextSurvivesAPromptTheAgentRefused(t *testing.T) {
	bin, dir := t.TempDir(), t.TempDir()
	writeFakeExecutable(t, bin, "codex", fmt.Sprintf(`#!/usr/bin/env python3
import json,sys,os
n=0; log=open(os.path.join(%q,"rpc.log"),"a")
for raw in sys.stdin:
    if not raw.strip(): continue
    m=json.loads(raw); me=m.get("method",""); i=m.get("id"); p=m.get("params") or {}
    if i is None: continue
    def r(x): print(json.dumps({"jsonrpc":"2.0","id":i,"result":x}),flush=True)
    if me in("thread/start","thread/resume"): r({"thread":{"id":p.get("threadId") or "cx-new"}})
    elif me=="turn/start":
        n+=1; log.write(json.dumps(p["input"])+"\n"); log.flush()
        if n==1: print(json.dumps({"jsonrpc":"2.0","id":i,"error":{"code":-32000,"message":"stream disconnected: 503 overloaded"}}),flush=True)
        else:
            r({"turn":{"id":"t"}}); print(json.dumps({"jsonrpc":"2.0","method":"turn/completed","params":{"threadId":p["threadId"],"turn":{"id":"t","status":"completed"}}}),flush=True)
    else: r({})
`, dir))
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	r := newTestRunnerForHardening(t, false)
	defer r.Close()
	m := r.fleet.LocalSlug()
	td, err := r.CreateThread(context.Background(), m, CreateThreadRequest{Agent: AgentCodex, Title: "x"})
	if err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	r.managed[threadKey(m, td.ID)].Turns = []Turn{{ID: "t0", Prompt: "THE_TASK", AssistantMD: "THE_DECISION", Agent: AgentCodex}}
	r.pendingPriorContext[threadKey(m, td.ID)] = "SUMMARY of THE_TASK"
	r.mu.Unlock()
	for _, p := range []string{"continue", "continue again", "third"} {
		if _, err := r.SendMessage(context.Background(), m, td.ID, SendMessageRequest{Text: p}); err != nil {
			t.Fatal(err)
		}
		waitForRunnerThreadIdle(t, r, m, td.ID, 8*time.Second)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "rpc.log"))
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 3 || !strings.Contains(lines[1], "THE_TASK") || strings.Contains(lines[2], "SUMMARY") {
		t.Fatalf("prompts:\n%s", b)
	}
}

func TestHandoffContextStartsFromTheAgentsOwnSummary(t *testing.T) {
	compacted := func(state CompactionState, summary string) Turn {
		return Turn{Prompt: "/compact", SystemNote: "Context compaction", Agent: AgentClaude, Steps: []ToolStep{{
			Kind: "compaction", Compaction: &Compaction{State: state, Summary: summary},
		}}}
	}
	turns := []Turn{
		{Prompt: "OLD_TASK", AssistantMD: "OLD_ANSWER"},
		compacted(CompactionDone, "KEPT_ONE"),
		{Prompt: "MIDDLE", AssistantMD: "ok"},
		compacted(CompactionDone, "KEPT_TWO"),
		{Prompt: "RECENT", AssistantMD: "RECENT_ANSWER"},
		compacted(CompactionFailed, ""),
		{SystemNote: "Context compacted", AssistantMD: "Compacted 9 earlier turns"},
	}
	got := buildPriorTurnsContextSummary(turns)
	for _, want := range []string{"KEPT_TWO", "RECENT_ANSWER"} {
		if !strings.Contains(got, want) {
			t.Fatalf("lost %s:\n%s", want, got)
		}
	}
	for _, not := range []string{"KEPT_ONE", "OLD_ANSWER", "MIDDLE", "/compact", "Compacted 9"} {
		if strings.Contains(got, not) {
			t.Fatalf("holds %s:\n%s", not, got)
		}
	}
	turns = append(turns, Turn{Prompt: "NEW", SystemNote: "Fresh session", AssistantMD: "ok"})
	if got := buildPriorTurnsContextSummary(turns); strings.Contains(got, "KEPT") || !strings.Contains(got, "NEW") {
		t.Fatalf("a fresh session took the old summary along:\n%s", got)
	}

	// Forty rounds of work and old notices: the notices take no room.
	var alt []Turn
	for i := range 40 {
		alt = append(alt, Turn{Prompt: fmt.Sprintf("REQ%02d", i), AssistantMD: fmt.Sprintf("ANS%02d", i)},
			Turn{SystemNote: "Context compacted", AssistantMD: "Compacted earlier turns into a fresh context summary."})
	}
	if n := strings.Count(buildPriorTurnsContextSummary(alt), "ANS"); n != 40 {
		t.Fatalf("%d of 40 answers kept", n)
	}
}

// The agent can finish in the moment you press Stop. The context is shorter
// then, so the step must not say it was stopped.
func TestStopThatCameTooLate(t *testing.T) {
	g := newCompactionRig(t, "ok")
	saved := nativeCompactors[AgentClaude]
	started := make(chan struct{})
	nativeCompactors[AgentClaude] = func(_ *ThreadRunner, ctx context.Context, _ compactionRun) compactionOutcome {
		close(started)
		<-ctx.Done()
		return compactionOutcome{Result: compactionResult{Summary: "kept"}, Context: contextReport{Tokens: 7}}
	}
	defer func() { nativeCompactors[AgentClaude] = saved }()
	g.compact("")
	<-started
	if _, err := g.r.CancelTurn(context.Background(), g.m, g.id); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for onlyCompaction(t, g.last()).State != CompactionDone {
		if time.Now().After(deadline) {
			t.Fatalf("%+v", onlyCompaction(t, g.last()))
		}
		time.Sleep(5 * time.Millisecond)
	}
	if d := g.get(); d.ContextTokens != 7 || onlyCompaction(t, g.last()).Summary != "kept" {
		t.Fatalf("%+v", d.ThreadSummary)
	}
}

// A steer beside a background task goes into the live process, and the turn
// that compacts is no longer the last one.
func TestSteerIntoALiveTurnThatCompacts(t *testing.T) {
	for _, tc := range []struct {
		name  string
		delay time.Duration // before the steer
		die   bool
		state CompactionState
	}{
		{"shown", 2 * claudeCompactionShowDelay, false, CompactionDone},
		{"not shown yet", 0, false, CompactionDone},
		{"the process dies", 2 * claudeCompactionShowDelay, true, CompactionStopped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newCompactionRig(t, "steered")
			if tc.die {
				if err := os.WriteFile(filepath.Join(g.c.dir, "die"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			g.send("send", "work")
			g.c.hanging()
			time.Sleep(tc.delay)
			g.send("steer", "also this")
			if d := g.get(); runningCompactionStep(&d.Turns[1]) != nil && d.StatusLine != "Compacting context" {
				t.Fatalf("status line %q while it compacts", d.StatusLine)
			}
			g.idle()
			d := g.get()
			if len(d.Turns) != 3 {
				t.Fatalf("the steer did not go in live: %q", prompts(d))
			}
			c := onlyCompaction(t, d.Turns[1])
			if c.State != tc.state {
				t.Fatalf("state %q, want %q", c.State, tc.state)
			}
			if !tc.die && (c.Summary != "what was kept" || c.BeforeTokens != 900000 || c.AfterTokens != 31224) {
				t.Fatalf("lost what came after the steer: %+v", c)
			}
		})
	}
}

func TestDeletedSteerLeavesNoGapInTheOrder(t *testing.T) {
	g := newCompactionRig(t, "hang", "ok")
	g.compact("")
	g.c.hanging()
	g.send("send", "queued")
	g.send("steer", "steer 1")
	if _, err := g.r.DeleteQueued(context.Background(), g.m, g.id, g.get().Queue[0].ID); err != nil {
		t.Fatal(err)
	}
	g.send("steer", "steer 2")
	if q := g.get().Queue; len(q) != 2 || q[0].Text != "steer 2" {
		t.Fatalf("queue %+v", q)
	}
}

func (g *compactionRig) rerunLast(req RerunTurnRequest) {
	g.t.Helper()
	if _, err := g.r.RerunTurn(context.Background(), g.m, g.id, len(g.get().Turns)-1, req); err != nil {
		g.t.Fatalf("RerunTurn: %v", err)
	}
	g.idle()
}

// The agent's session keeps the prompt of a turn that failed. A rerun with
// other words has to take the first ones back, for the agent and nobody else.
func TestEditedRerunWithdrawsTheFailedMessage(t *testing.T) {
	const old, edited = "delete the staging database", "list the staging tables"
	withdraws := func(c claudeCall, text string) bool {
		return c.Resume == "sid-0" && strings.HasSuffix(c.Text, withdrawnMessageNote+"\n\n"+text) && !strings.Contains(c.Text, old)
	}
	bare := func(c claudeCall, text string) bool { return c.Resume == "sid-0" && c.Text == text }

	t.Run("text", func(t *testing.T) {
		g := newCompactionRig(t, "limit", "ok", "ok")
		g.send("send", old)
		g.idle()
		g.rerunLast(RerunTurnRequest{Text: edited})
		g.send("send", "next")
		g.idle()
		if c := g.c.call(2); !withdraws(c, edited) {
			t.Fatalf("%+v", c)
		}
		if c := g.c.call(3); !bare(c, "next") {
			t.Fatalf("the note went out twice: %+v", c)
		}
		shown, _ := json.Marshal(g.get())
		if strings.Contains(string(shown), withdrawnMessageNote) || prompts(g.get()) != "first question|"+edited+"|next" {
			t.Fatalf("the note is on screen: %s", shown)
		}
	})
	t.Run("attachments", func(t *testing.T) {
		g := newCompactionRig(t, "limit", "ok")
		g.send("send", "look")
		g.idle()
		p := filepath.Join(t.TempDir(), "a.txt")
		if err := os.WriteFile(p, []byte("a"), 0o600); err != nil {
			t.Fatal(err)
		}
		g.rerunLast(RerunTurnRequest{Text: "look", Attachments: []AttachmentRef{{ID: "a", Name: "a.txt", Path: p}}})
		if c := g.c.call(2); c.Resume != "sid-0" || !strings.Contains(c.Text, withdrawnMessageNote) {
			t.Fatalf("%+v", c)
		}
	})
	t.Run("unchanged", func(t *testing.T) {
		g := newCompactionRig(t, "limit", "ok")
		g.send("send", old)
		g.idle()
		g.rerunLast(RerunTurnRequest{Text: old + "\n"})
		if c := g.c.call(2); !bare(c, old) {
			t.Fatalf("%+v", c)
		}
	})
	t.Run("slash command", func(t *testing.T) {
		g := newCompactionRig(t, "limit", "ok", "ok")
		g.send("send", old)
		g.idle()
		g.rerunLast(RerunTurnRequest{Text: "/cost"})
		g.send("send", "next")
		g.idle()
		if c := g.c.call(2); !bare(c, "/cost") {
			t.Fatalf("%+v", c)
		}
		if c := g.c.call(3); !withdraws(c, "next") {
			t.Fatalf("the old message still stands: %+v", c)
		}
	})
	t.Run("with a shell note", func(t *testing.T) {
		g := newCompactionRig(t, "ok", "limit", "ok")
		g.send("send", "a")
		g.idle()
		if _, err := g.r.RunThreadShell(context.Background(), g.m, g.id, "echo marker-7"); err != nil {
			t.Fatal(err)
		}
		g.send("send", old)
		g.idle()
		g.rerunLast(RerunTurnRequest{Text: edited})
		if c := g.c.call(3); !withdraws(c, edited) || !strings.Contains(c.Text, "marker-7") {
			t.Fatalf("%+v", c)
		}
	})
	t.Run("the rerun never got through", func(t *testing.T) {
		g := newCompactionRig(t, "limit", "refuse", "ok")
		g.send("send", old)
		g.idle()
		g.rerunLast(RerunTurnRequest{Text: edited})
		g.rerunLast(RerunTurnRequest{Text: edited})
		if c := g.c.call(3); !withdraws(c, edited) {
			t.Fatalf("%+v", c)
		}
	})
	t.Run("after a restart", func(t *testing.T) {
		g := newCompactionRig(t, "limit", "refuse", "ok")
		dir := t.TempDir()
		g.r.ConfigurePersistence(dir)
		g.send("send", old)
		g.idle()
		g.rerunLast(RerunTurnRequest{Text: edited})
		g.r.FlushPersistence()
		r2 := newTestRunnerForHardening(t, false)
		t.Cleanup(r2.Close)
		r2.fleet = g.r.fleet
		r2.ConfigurePersistence(dir)
		g.r = r2
		g.rerunLast(RerunTurnRequest{Text: edited})
		if c := g.c.call(3); !withdraws(c, edited) {
			t.Fatalf("%+v", c)
		}
	})
	t.Run("on a new session", func(t *testing.T) {
		g := newCompactionRig(t, "limit", "ok")
		g.send("send", old)
		g.idle()
		k := threadKey(g.m, g.id)
		g.r.mu.Lock()
		delete(g.r.providerSessions, k)
		g.r.mu.Unlock()
		g.rerunLast(RerunTurnRequest{Text: edited})
		if c := g.c.call(2); c.Resume != "" || strings.Contains(c.Text, withdrawnMessageNote) || !strings.Contains(c.Text, "answer 0") {
			t.Fatalf("%+v", c)
		}
	})
}

// A page merges what it gets into what it has, so a value that is gone has to
// arrive as 0 or false. A field that is missing means an older daemon.
func TestThreadAlwaysSaysWhatItKnowsAboutTheContext(t *testing.T) {
	raw, err := json.Marshal(ThreadSummary{})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"context_tokens", "context_window", "auto_compact_at", "can_compact", "compact_focus"} {
		if _, ok := got[f]; !ok {
			t.Errorf("%s is missing", f)
		}
	}
}

// A page that hears the end before the start shows a compaction that never
// ends.
func TestCompactionOpensBeforeItEnds(t *testing.T) {
	saved := nativeCompactors[AgentClaude]
	nativeCompactors[AgentClaude] = func(*ThreadRunner, context.Context, compactionRun) compactionOutcome {
		return compactionOutcome{Err: "no"}
	}
	defer func() { nativeCompactors[AgentClaude] = saved }()
	r := newTestRunnerForHardening(t, false)
	t.Cleanup(r.Close)
	r.checkpoints = nil // a checkpoint would hold the end back
	g := &compactionRig{t: t, r: r, m: r.fleet.LocalSlug()}
	td, err := r.CreateThread(context.Background(), g.m, CreateThreadRequest{Agent: AgentClaude, Title: "x"})
	if err != nil {
		t.Fatal(err)
	}
	g.id = td.ID
	r.mu.Lock()
	r.managed[threadKey(g.m, g.id)].Turns = []Turn{{ID: "t0", Prompt: "a", AssistantMD: "b", Agent: AgentClaude}}
	r.setProviderSessionLocked(threadKey(g.m, g.id), AgentClaude, "sid", 1)
	r.mu.Unlock()
	for i := range 200 {
		events, unsubscribe := g.r.broker.Subscribe()
		g.compact("")
		g.idle()
		deadline := time.After(5 * time.Second)
		for seen := 0; seen < 2; {
			select {
			case ev := <-events:
				p, ok := ev.Payload.(ThreadPatchedEvent)
				if !ok || p.Patch.Turn == nil {
					continue
				}
				if p.Patch.Turn.Streaming != (seen == 0) {
					t.Fatalf("run %d: the end came first", i)
				}
				seen++
			case <-deadline:
				t.Fatalf("run %d: %d of 2 patches", i, seen)
			}
		}
		unsubscribe()
	}
}

func TestSearchFindsWhatACompactionKept(t *testing.T) {
	step := func(state CompactionState) ToolStep {
		return ToolStep{ID: "s", Kind: "compaction", Label: "Context compacted", ErrorMsg: "zebra error",
			Compaction: &Compaction{State: state, Focus: "zebra focus", Summary: "the zebra plan", Error: "zebra error"}}
	}
	find := func(q string, st ToolStep, scope ThreadSearchScope) []ThreadSearchMatch {
		m, err := CompileSearchMatcher(q, false, false, false)
		if err != nil {
			t.Fatal(err)
		}
		res, _ := SearchThreadDetail(ThreadDetail{Turns: []Turn{{ID: "t", Prompt: "/compact zebra focus", SystemNote: "Context compaction", Steps: []ToolStep{st}}}}, m, scope)
		return res.Matches
	}
	done := find("zebra", step(CompactionDone), SearchScopeAll)
	if len(done) != 2 || done[0].StepID != "s" || done[1].StepID != "s" || !strings.Contains(done[1].Snippet, "plan") {
		t.Fatalf("a done compaction shows its focus and its summary: %+v", done)
	}
	if got := find("zebra", step(CompactionFailed), SearchScopeTools); len(got) != 1 || !strings.Contains(got[0].Snippet, "error") {
		t.Fatalf("a failed one shows its error: %+v", got)
	}
	if got := find("compact zebra", step(CompactionDone), SearchScopePrompts); len(got) != 0 {
		t.Fatalf("the page does not show the command: %+v", got)
	}
}
