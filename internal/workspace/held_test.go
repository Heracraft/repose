package workspace

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/hold"
)

// heldBench is a machine on which one daemon after another runs, with a stand-in
// for Claude Code under a real holder.
type heldBench struct {
	t        *testing.T
	cfg      Config
	marks    string // the agent waits for files here, and leaves its own
	finished atomic.Int32
	asked    atomic.Int32
}

const heldClaude = `#!/usr/bin/env python3
import json, os, sys, time
marks = os.environ["LAB_MARKS"]
def emit(o): print(json.dumps(o), flush=True)
def wait(name):
    while not os.path.exists(marks + "/" + name): time.sleep(0.01)
def mark(name): open(marks + "/" + name, "a").write("x")
def text(s): emit({"type": "stream_event", "event": {"type": "content_block_delta", "index": 0, "delta": {"type": "text_delta", "text": s}}})
emit({"type": "system", "subtype": "init", "session_id": "sess-1"})
for raw in sys.stdin:
    m = json.loads(raw)
    if m["type"] == "control_request":
        if m["request"]["subtype"] == "set_permission_mode": mark("mode-" + m["request"]["mode"])
        continue
    if m["type"] == "control_response":
        mark("answer-" + m["response"]["response"]["behavior"])
        text("after ")
    else:
        mark("message")
        text("one ")
        emit({"type": "rate_limit_event", "rate_limit_info": {"status": "allowed", "unifiedWindows": {"five_hour": {"utilization": 0.4, "resetsAt": 1}}}})
        wait("go")
        if "ASK" in raw:
            emit({"type": "control_request", "request_id": "req-1", "request": {"subtype": "can_use_tool", "tool_name": "Bash", "input": {"command": "touch x"}, "description": "x"}})
            continue
        text("two ")
    wait("end")
    text("three")
    emit({"type": "result", "session_id": "sess-1", "is_error": False, "result": "x"})
`

func newHeldBench(t *testing.T) *heldBench {
	dir, err := os.MkdirTemp("", "hb") // a socket's path is short
	if err != nil {
		t.Fatal(err)
	}
	b := &heldBench{t: t, marks: filepath.Join(dir, "marks")}
	bin := filepath.Join(dir, "repose-hold")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/repose-hold").CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	for _, d := range []string{b.marks, dir + "/home", dir + "/repo"} {
		_ = os.MkdirAll(d, 0o700)
	}
	t.Setenv("LAB_MARKS", b.marks)
	installFakePersistentClaude(t, heldClaude)
	b.cfg = Config{HomeDir: dir + "/home", RepoRoot: dir + "/repo", ThreadsDir: dir + "/threads", PrefsPath: dir + "/prefs.json",
		Mode: "hosted", NoGuestdRelay: true, HoldBin: bin, HoldDir: dir + "/run/hold"}
	t.Cleanup(func() {
		agents, _ := filepath.Glob(dir + "/run/hold/*")
		for _, a := range agents {
			hold.Kill(a)
		}
		_ = os.RemoveAll(dir)
	})
	return b
}

func (b *heldBench) daemon() *Server {
	s := NewServer(b.cfg)
	s.runner.held.noScope = true
	s.runner.SetNotifyHooks(
		func(string, string, string, time.Duration) { b.finished.Add(1) },
		func(string, string, string, string) { b.asked.Add(1) })
	s.TakeOver()
	s.runner.openOutside(context.Background())
	return s
}

// crash is the end of a daemon that says nothing and saves nothing more.
func (b *heldBench) crash(s *Server) {
	r := s.runner
	r.SetNotifyHooks(nil, nil)
	r.mu.Lock()
	r.store = nil
	var all []*agentIO
	for _, act := range r.active {
		all = append(all, act.io)
	}
	r.mu.Unlock()
	r.claudeStream.mu.Lock()
	for _, p := range r.claudeStream.procs {
		all = append(all, p.io)
	}
	r.claudeStream.mu.Unlock()
	for _, io := range all {
		if io.held() {
			io.hold.p.Leave()
		}
	}
}

func (b *heldBench) thread(s *Server, mode AccessMode, prompt string) string {
	td, err := s.runner.CreateThread(context.Background(), s.fleet.LocalSlug(), CreateThreadRequest{Agent: AgentClaude, Model: "sonnet", AccessMode: mode, Title: "t", Prompt: prompt})
	if err != nil {
		b.t.Fatal(err)
	}
	s.runner.FlushPersistence() // as the request does before it answers
	return td.ID
}

func (b *heldBench) see(s *Server, id string) ThreadDetail {
	td, err := s.runner.GetThread(context.Background(), s.fleet.LocalSlug(), id)
	if err != nil {
		b.t.Fatal(err)
	}
	return td
}

func (b *heldBench) until(what string, ok func() bool) {
	b.t.Helper()
	for end := time.Now().Add(15 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			b.t.Fatal("never: " + what)
		}
	}
}

func (b *heldBench) mark(name string) { _ = os.WriteFile(filepath.Join(b.marks, name), nil, 0o600) }
func (b *heldBench) marked(name string) int {
	raw, _ := os.ReadFile(filepath.Join(b.marks, name))
	return len(raw)
}

func TestTheNextDaemonGoesOnWithATurn(t *testing.T) {
	b := newHeldBench(t)
	s := b.daemon()
	id := b.thread(s, AccessFull, "hello")
	b.until("the first words", func() bool { return strings.Contains(b.see(s, id).Turns[0].AssistantMD, "one") })
	b.crash(s)
	crashed := time.Now()

	s = b.daemon()
	if got := b.see(s, id); got.Status != "working" || got.Turns[0].AssistantMD != "one " || !got.Turns[0].Streaming {
		t.Fatalf("after the first: %+v", got.Turns[0])
	}
	// The past is on disk already, and an older word about the account is no news.
	s.runner.mu.Lock()
	said := s.runner.accounts["claude"].at
	s.runner.mu.Unlock()
	if said.After(crashed) {
		t.Fatal("usage of the past was reported again")
	}
	b.mark("go")
	b.until("the second word", func() bool { return strings.Contains(b.see(s, id).Turns[0].AssistantMD, "two") })
	b.crash(s)
	b.mark("end") // it ends with no daemon there
	time.Sleep(200 * time.Millisecond)

	s = b.daemon()
	b.until("the end", func() bool { return !b.see(s, id).Turns[0].Streaming })
	got := b.see(s, id)
	if got.Turns[0].AssistantMD != "one two three" || got.Status != "idle" || b.marked("message") != 1 {
		t.Fatalf("%q %s, sent %d times", got.Turns[0].AssistantMD, got.Status, b.marked("message"))
	}
	b.until("the news of it", func() bool { return b.finished.Load() == 1 })
	b.until("an empty journal", func() bool { f, _ := filepath.Glob(b.cfg.HoldDir + "/*/j.*"); return len(f) == 0 })
	b.crash(s)

	s = b.daemon() // nothing is left to do
	time.Sleep(200 * time.Millisecond)
	if n := b.finished.Load(); n != 1 || b.see(s, id).Turns[0].AssistantMD != "one two three" {
		t.Fatalf("told %d times", n)
	}
}

func TestACardIsTheSameCardInTheNextDaemon(t *testing.T) {
	b := newHeldBench(t)
	s := b.daemon()
	id := b.thread(s, AccessSupervised, "ASK")
	b.mark("go")
	b.mark("end")
	b.until("a card", func() bool { return len(s.runner.PendingToolApprovals("")) == 1 })
	card := s.runner.PendingToolApprovals("")[0].ID
	for range 3 {
		b.crash(s)
		s = b.daemon()
		b.until("the card again", func() bool { return len(s.runner.PendingToolApprovals("")) == 1 })
		cards := s.runner.PendingToolApprovals("")
		if cards[0].ID != card || b.marked("answer-allow")+b.marked("answer-deny") != 0 {
			t.Fatalf("cards %+v", cards)
		}
	}
	if n := b.asked.Load(); n != 1 {
		t.Fatalf("the person was called %d times for one card", n)
	}
	if _, err := s.runner.ResolveToolApproval(s.fleet.LocalSlug(), card, "deny"); err != nil {
		t.Fatal(err)
	}
	b.until("the agent has the answer", func() bool { return b.marked("answer-deny") == 1 })
	b.crash(s)
	s = b.daemon()
	b.until("the end", func() bool { return !b.see(s, id).Turns[0].Streaming })
	if b.marked("answer-allow") != 0 || b.marked("answer-deny") != 1 || len(s.runner.PendingToolApprovals("")) != 0 {
		t.Fatal("answered twice, or asked again")
	}
}

// The daemon dies the moment the person has taken a thread out of YOLO.
func TestOutOfYoloHoldsInTheNextDaemon(t *testing.T) {
	b := newHeldBench(t)
	s := b.daemon()
	id := b.thread(s, AccessFull, "ASK")
	b.until("the message", func() bool { return b.marked("message") == 1 })
	mode := AccessSupervised
	if _, err := s.runner.UpdateThread(context.Background(), s.fleet.LocalSlug(), id, UpdateThreadRequest{AccessMode: &mode}); err != nil {
		t.Fatal(err)
	}
	b.crash(s)
	s = b.daemon()
	b.mark("go")
	b.until("a card", func() bool { return len(s.runner.PendingToolApprovals("")) == 1 })
	b.until("the agent is told", func() bool { return b.marked("mode-default") > 0 })
	if b.marked("answer-allow") != 0 {
		t.Fatal("it ran as in YOLO")
	}
}

// A message whose daemon died before the agent had it goes out once.
func TestAMessageOnItsWay(t *testing.T) {
	b := newHeldBench(t)
	s := b.daemon()
	id := b.thread(s, AccessFull, "")
	turn := Turn{ID: "turn-lost", Prompt: "hello", Streaming: true, CreatedAt: time.Now().UTC().Format(time.RFC3339), Agent: AgentClaude}
	s.runner.held.saveStarting(&startingTurn{Machine: s.fleet.LocalSlug(), Thread: id, Turn: turn, Prompt: "hello"})
	s.runner.FlushPersistence()
	b.crash(s)
	b.mark("go")
	b.mark("end")
	for range 2 {
		s = b.daemon()
		b.until("the answer", func() bool {
			td := b.see(s, id)
			return len(td.Turns) == 1 && td.Turns[0].AssistantMD == "one two three" && !td.Turns[0].Streaming
		})
		s.runner.FlushPersistence()
		b.crash(s)
	}
	if n := b.marked("message"); n != 1 {
		t.Fatalf("sent %d times", n)
	}
}

// A journal with a hole ends its turn, and says so.
func TestAJournalThatWasFull(t *testing.T) {
	b := newHeldBench(t)
	s := b.daemon()
	s.runner.held.capOwn, s.runner.held.capAll = 1, 1
	id := b.thread(s, AccessFull, "hello")
	b.until("the first words", func() bool { return strings.Contains(b.see(s, id).Turns[0].AssistantMD, "one") })
	b.until("an update waits", func() bool { why, _ := s.handoverBlocked(); return why == "journal_full" })
	pid := s.runner.claudeStream.procs[threadKey(s.fleet.LocalSlug(), id)].pid
	b.crash(s)
	s = b.daemon()
	td := b.see(s, id)
	if td.Turns[0].Streaming || td.Turns[0].SystemNote == "" {
		t.Fatalf("%s %+v", td.Status, td.Turns[0])
	}
	b.until("the agent is gone", func() bool { _, err := os.Stat("/proc/" + strconv.Itoa(pid)); return err != nil })
}

// A message into the run that the daemon had saved and not yet passed on. The
// run it was for is not over, and the message goes in once.
func TestASteerOnItsWay(t *testing.T) {
	b := newHeldBench(t)
	s := b.daemon()
	id := b.thread(s, AccessFull, "hello")
	b.until("the first words", func() bool { return strings.Contains(b.see(s, id).Turns[0].AssistantMD, "one") })
	r := s.runner
	r.mu.Lock()
	td := r.managed[threadKey(s.fleet.LocalSlug(), id)]
	td.Turns[0].Streaming = false
	td.Turns = append(td.Turns, Turn{ID: "turn-steer", Index: 1, Prompt: "more", Streaming: true, CreatedAt: td.Turns[0].CreatedAt, Agent: AgentClaude})
	r.markPersistDirtyLocked(s.fleet.LocalSlug(), id)
	r.mu.Unlock()
	r.FlushPersistence()
	b.crash(s)

	s = b.daemon()
	b.until("the message in the run", func() bool {
		td := b.see(s, id)
		return len(td.Turns) == 2 && td.Turns[1].Prompt == "more" && td.Turns[1].Streaming && len(td.Queue) == 0
	})
	if got := b.see(s, id).Turns[0].AssistantMD; got != "one " {
		t.Fatalf("%q", got)
	}
	b.mark("go")
	b.mark("end")
	b.until("the message with the agent", func() bool { return b.marked("message") == 2 })
	time.Sleep(100 * time.Millisecond)
	if n := b.marked("message"); n != 2 {
		t.Fatalf("%d messages", n)
	}
}

// crashedOn leaves what a daemon leaves that ended while it was at id: with a
// crash file when it was its own fault, without one when somebody killed it.
func (b *heldBench) crashedOn(id string, own bool) {
	dir := filepath.Dir(b.cfg.HoldDir)
	var d guardDoc
	if raw, err := os.ReadFile(dir + "/reading.json"); err == nil {
		_ = json.Unmarshal(raw, &d)
	}
	d.Open, d.ID, d.Reading = true, id, true
	raw, _ := json.Marshal(d)
	_ = os.WriteFile(dir+"/reading.json", raw, 0o600)
	if own {
		_ = os.WriteFile(dir+"/crash.txt", []byte("panic: x"), 0o600)
	}
}

func (b *heldBench) agentOf(s *Server, id string) string {
	s.runner.mu.Lock()
	defer s.runner.mu.Unlock()
	return filepath.Base(s.runner.claudeStream.procs[threadKey(s.fleet.LocalSlug(), id)].io.hold.p.Dir)
}

// One agent wrote what no daemon survives. It ends and its thread says so; the
// other goes on, and Workspace is there.
func TestTheAgentThatADaemonCrashedOn(t *testing.T) {
	b := newHeldBench(t)
	s := b.daemon()
	bad, good := b.thread(s, AccessFull, "hello"), b.thread(s, AccessFull, "hello")
	for _, id := range []string{bad, good} {
		b.until("the first words", func() bool { return strings.Contains(b.see(s, id).Turns[0].AssistantMD, "one") })
	}
	agent, pid := b.agentOf(s, bad), s.runner.claudeStream.procs[threadKey(s.fleet.LocalSlug(), bad)].pid
	b.crash(s)

	b.crashedOn("", true) // on neither by name: it read both at once
	s = b.daemon()
	for _, id := range []string{bad, good} {
		if !b.see(s, id).Turns[0].Streaming {
			t.Fatal("ended for a crash that nobody can lay at its door")
		}
	}
	b.crash(s)

	b.crashedOn(agent, true)
	s = b.daemon()
	if got := b.see(s, bad).Turns[0]; got.Streaming || !strings.Contains(got.AssistantMD, errHeldAside) {
		t.Fatalf("%+v", got)
	}
	b.until("the agent is gone", func() bool { _, err := os.Stat("/proc/" + strconv.Itoa(pid)); return err != nil })
	if _, err := os.Stat(filepath.Dir(b.cfg.HoldDir) + "/aside/j.1"); err != nil {
		t.Fatal("nothing is kept to learn from", err)
	}
	b.mark("go")
	b.mark("end")
	b.until("the other one's end", func() bool { return !b.see(s, good).Turns[0].Streaming })
	if got := b.see(s, good).Turns[0].AssistantMD; got != "one two three" {
		t.Fatal(got)
	}
}

// Killed from outside in the middle of the same agent: bad luck twice, and the
// agent's reading the third time.
func TestADaemonKilledWhileItReads(t *testing.T) {
	b := newHeldBench(t)
	s := b.daemon()
	id := b.thread(s, AccessFull, "hello")
	b.until("the first words", func() bool { return strings.Contains(b.see(s, id).Turns[0].AssistantMD, "one") })
	agent := b.agentOf(s, id)
	for i := range 3 {
		b.crash(s)
		b.crashedOn(agent, false)
		s = b.daemon()
		if on := b.see(s, id).Turns[0].Streaming; on != (i < 2) {
			t.Fatalf("after %d kills: goes on %v", i+1, on)
		}
	}
}

func TestTheCrashGuardsCount(t *testing.T) {
	dir := t.TempDir()
	next := func(own bool) *crashGuard {
		if own {
			_ = os.WriteFile(dir+"/crash.txt", []byte("panic"), 0o600)
		}
		return openCrashGuard(dir)
	}
	g := next(false)
	if g.careful || g.hopeless() {
		t.Fatal("a first start")
	}
	for i := 1; i <= 4; i++ {
		if g = next(true); !g.careful || g.hopeless() != (i == 4) {
			t.Fatal(i, g.doc)
		}
	}
	g.well()
	if g = next(true); g.hopeless() || g.doc.Crashes != 1 {
		t.Fatal("a daemon that was well ends the count", g.doc)
	}
	next(true)
	g = next(true)
	g.doc.Since = time.Now().Add(-guardRow - time.Second) // nobody woke it for a while
	g.save()
	if g = next(true); g.doc.Crashes != 1 {
		t.Fatal("crashes far apart count as in a row", g.doc)
	}
}

// A message that daemons crash on is not sent for ever.
func TestTheMessageThatADaemonCrashedOn(t *testing.T) {
	b := newHeldBench(t)
	s := b.daemon()
	id := b.thread(s, AccessFull, "")
	turn := Turn{ID: "turn-lost", Prompt: "hello", Streaming: true, CreatedAt: time.Now().UTC().Format(time.RFC3339), Agent: AgentClaude}
	s.runner.held.saveStarting(&startingTurn{Machine: s.fleet.LocalSlug(), Thread: id, Turn: turn, Prompt: "hello"})
	b.crash(s)
	b.crashedOn("message turn-lost", true)
	s = b.daemon()
	b.until("a word about it", func() bool {
		td := b.see(s, id)
		return len(td.Turns) == 1 && !td.Turns[0].Streaming && strings.Contains(td.Turns[0].AssistantMD, errMessageAside)
	})
	if b.marked("message") != 0 {
		t.Fatal("it went out all the same")
	}
}
