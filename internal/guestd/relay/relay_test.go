package relay

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/guestd/sample"
	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// fakeSource is the watcher: a fixed list of agents and a record of what
// was said.
type fakeSource struct {
	mu  sync.Mutex
	obs interface {
		SayTyping(string)
		SayTyped(string)
		SayDropped(string, string)
	}
	// onTyping runs between SayTyping and SayTyped, where the target's
	// prompt hook fires in the real order (cr-relay pass 4).
	onTyping   func()
	waitingIDs map[string]string // window -> say id waiting
	agents     []sample.RelayAgent
	said       []sample.SayRequest
	pending    map[string]string
	sayErr     error
	state      string
}

func (f *fakeSource) RelayAgents() []sample.RelayAgent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sample.RelayAgent(nil), f.agents...)
}

func (f *fakeSource) PendingSayFrom(window string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.pending[window]
	return s, ok
}

func (f *fakeSource) Say(_ context.Context, r sample.SayRequest) (sample.SayOutcome, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sayErr != nil {
		return sample.SayOutcome{}, f.sayErr
	}
	f.said = append(f.said, r)
	st := f.state
	if st == "" {
		st = sample.SayDelivered
	}
	obs := f.obs
	if st == sample.SayWaiting {
		if f.waitingIDs == nil {
			f.waitingIDs = map[string]string{}
		}
		f.waitingIDs[r.Window] = r.ID
	}
	f.mu.Unlock()
	if st == sample.SayDelivered && obs != nil {
		// The watcher reports a message it types at once: going in, the
		// target's prompt hook, then typed.
		obs.SayTyping(r.ID)
		if f.onTyping != nil {
			f.onTyping()
		}
		obs.SayTyped(r.ID)
	}
	f.mu.Lock()
	return sample.SayOutcome{State: st, Window: r.Window}, nil
}

// typeWaiting is the watcher's drain typing the message waiting on window
// at its turn's end.
func (f *fakeSource) typeWaiting(window string) {
	f.mu.Lock()
	id := f.waitingIDs[window]
	delete(f.waitingIDs, window)
	obs := f.obs
	f.mu.Unlock()
	if obs != nil && id != "" {
		obs.SayTyping(id)
		if f.onTyping != nil {
			f.onTyping()
		}
		obs.SayTyped(id)
	}
}

// dropWaiting is the watcher dropping the message waiting on window.
func (f *fakeSource) dropWaiting(window, why string) {
	f.mu.Lock()
	id := f.waitingIDs[window]
	delete(f.waitingIDs, window)
	obs := f.obs
	f.mu.Unlock()
	if obs != nil && id != "" {
		obs.SayDropped(id, why)
	}
}

func (f *fakeSource) setState(window, state string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.agents {
		if f.agents[i].Window == window {
			f.agents[i].State = state
		}
	}
}

func (f *fakeSource) saidTo(window string) []sample.SayRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []sample.SayRequest
	for _, r := range f.said {
		if r.Window == window {
			out = append(out, r)
		}
	}
	return out
}

// procTree writes a /proc of processes: pid -> (comm, parent, args).
type proc struct {
	comm string
	ppid int
	args []string
}

func procTree(t *testing.T, procs map[int]proc) string {
	t.Helper()
	root := t.TempDir()
	for pid, p := range procs {
		dir := filepath.Join(root, strconv.Itoa(pid))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		// Fields after the comm: state, ppid, then 17 more, then the
		// start time (field 22 of stat) = pid*10.
		f := []string{"S", strconv.Itoa(p.ppid)}
		for range 17 {
			f = append(f, "0")
		}
		f = append(f, strconv.Itoa(pid*10))
		stat := fmt.Sprintf("%d (%s) %s\n", pid, p.comm, strings.Join(f, " "))
		if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644); err != nil {
			t.Fatal(err)
		}
		args := append([]string{p.comm}, p.args...)
		if err := os.WriteFile(filepath.Join(dir, "cmdline"), []byte(strings.Join(args, "\x00")+"\x00"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func pk(pid int) string { return fmt.Sprintf("%d:%d", pid, pid*10) }

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// machine: claude in w1 (pid 100), codex in w2 (pid 110), opencode in w3
// (pid 120); each has a repose-mcp relay child (pid +1) that calls.
func machine(t *testing.T) (*Relay, *fakeSource, *clock) {
	t.Helper()
	src := &fakeSource{pending: map[string]string{}, agents: []sample.RelayAgent{
		{Proc: pk(100), ID: "a1000000000000001", Agent: "claude", Window: "w1", Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
		{Proc: pk(110), ID: "a1100000000000001", Agent: "codex", Window: "w2", Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
		{Proc: pk(120), ID: "a1200000000000001", Agent: "opencode", Window: "w3", Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
	}}
	root := procTree(t, map[int]proc{
		50:  {comm: "tmux: server", ppid: 1},
		100: {comm: "claude", ppid: 50}, 101: {comm: "repose-hook", ppid: 100},
		110: {comm: "codex", ppid: 50}, 111: {comm: "repose-hook", ppid: 110},
		120: {comm: "opencode", ppid: 50}, 121: {comm: "repose-hook", ppid: 120},
		200: {comm: "bash", ppid: 50}, 201: {comm: "repose-hook", ppid: 200},
	})
	c := &clock{t: time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC)}
	r := New(Config{Source: src, ProcRoot: root, IDsFile: filepath.Join(t.TempDir(), "relay-ids.json"), Now: c.now})
	src.obs = r
	return r, src, c
}

func TestSendGoesThroughSayWithTheAgentAsSender(t *testing.T) {
	r, src, _ := machine(t)
	res, err := r.Send(context.Background(), 101, SendRequest{To: "w2", Text: "run the tests"})
	if err != nil {
		t.Fatal(err)
	}
	if res.State != sample.SayDelivered || res.To != "a1100000000000001" {
		t.Fatalf("result = %+v", res)
	}
	said := src.saidTo("w2")
	if len(said) != 1 {
		t.Fatalf("said = %+v", src.said)
	}
	got := said[0]
	if got.FromOwner || !strings.HasPrefix(got.ID, "relay-") || got.ID == "relay-"+res.MsgID {
		t.Fatalf("say = %+v", got)
	}
	if want := "claude w1 (a10000000)"; got.Sender != want {
		t.Fatalf("sender = %q, want %q", got.Sender, want)
	}
	// The prefix the agent sees is say's own; one line says how to answer with reply_to.
	if text, want := sample.SayText(got), "[from claude w1 (a10000000)] run the tests\n\n(reply with agent_send to a1000000000000001 reply_to="+res.MsgID+")"; text != want {
		t.Fatalf("typed = %q, want %q", text, want)
	}
}

func TestTheSenderIsTheProcessTreeNotAClaim(t *testing.T) {
	r, src, _ := machine(t)
	// A shell's process under tmux, not under any agent.
	_, err := r.Send(context.Background(), 201, SendRequest{To: "w2", Text: "hi"})
	if AsRefusal(err).Code != CodeNoSender {
		t.Fatalf("err = %v, want %s", err, CodeNoSender)
	}
	if len(src.said) != 0 {
		t.Fatalf("said = %+v", src.said)
	}
}

func TestASharedCodexDaemonNamesOnlyAnOnlyWindow(t *testing.T) {
	r, src, _ := machine(t)
	// codex's app-server daemon, started by w2's codex, serves the MCP
	// server that calls.
	root := procTree(t, map[int]proc{
		50: {comm: "tmux: server", ppid: 1}, 110: {comm: "codex", ppid: 50},
		115: {comm: "codex", ppid: 110, args: []string{"app-server"}}, 116: {comm: "repose-hook", ppid: 115},
		130: {comm: "codex", ppid: 50}, 100: {comm: "claude", ppid: 50}, 101: {comm: "repose-hook", ppid: 100},
	})
	r.cfg.ProcRoot = root
	if _, err := r.Send(context.Background(), 116, SendRequest{To: "w1", Text: "hi"}); err != nil {
		t.Fatalf("one codex window: %v", err)
	}
	src.agents = append(src.agents, sample.RelayAgent{Proc: pk(130), ID: "a1300000000000001", Agent: "codex", Window: "w4", Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped})
	_, err := r.Send(context.Background(), 116, SendRequest{To: "w1", Text: "hi"})
	if ref := AsRefusal(err); ref.Code != CodeNoSender || !strings.Contains(ref.Message, "one process serves them all") {
		t.Fatalf("two codex windows: err = %v", err)
	}
	// And the codex windows are told their turn's end is reported, since
	// they cannot answer with agent_send.
	if _, err := r.Send(context.Background(), 101, SendRequest{To: "w2", Text: "go"}); err != nil {
		t.Fatal(err)
	}
	if got := src.saidTo("w2"); !strings.HasSuffix(got[0].Text, "\n\n(w1 hears when this turn ends)") {
		t.Fatalf("text = %q", got[0].Text)
	}
}

func TestATriggerRunReceivesButDoesNotSend(t *testing.T) {
	r, src, _ := machine(t)
	src.agents[1].Trigger = true
	_, err := r.Send(context.Background(), 111, SendRequest{To: "w1", Text: "hi"})
	if AsRefusal(err).Code != CodeTrigger {
		t.Fatalf("err = %v", err)
	}
	if _, err := r.Send(context.Background(), 101, SendRequest{To: "w2", Text: "hi"}); err != nil {
		t.Fatalf("to a trigger run: %v", err)
	}
}

// lb-sec F3 (ENG-284): a trigger run reads outside text, so a nested
// agent it starts, or a process it names after a shared daemon, sends as
// the trigger run and is refused, never as the agent between them or the
// one window the daemon would name.
func TestATriggerRunCannotSendThroughAChildAgent(t *testing.T) {
	r, src, _ := machine(t)
	src.agents[1].Trigger = true
	// A nested claude under the trigger window registers windowless.
	src.agents = append(src.agents, sample.RelayAgent{Proc: pk(112), ID: "a1120000000000001", Agent: "claude", Terminal: "none", Reach: sample.ReachNone})
	r.cfg.ProcRoot = procTree(t, map[int]proc{
		50:  {comm: "tmux: server", ppid: 1},
		100: {comm: "claude", ppid: 50}, 101: {comm: "repose-hook", ppid: 100},
		110: {comm: "codex", ppid: 50},
		112: {comm: "claude", ppid: 110}, 113: {comm: "repose-hook", ppid: 112},
		114: {comm: "codex", ppid: 110, args: []string{"app-server"}}, 116: {comm: "repose-hook", ppid: 114},
	})
	for _, pid := range []int{113, 116} {
		_, err := r.Send(context.Background(), pid, SendRequest{To: "w1", Text: "hi"})
		if err == nil || AsRefusal(err).Code != CodeTrigger {
			t.Errorf("from %d under the trigger run: err = %v, want %s", pid, err, CodeTrigger)
		}
	}
	if said := src.saidTo("w1"); len(said) != 0 {
		t.Fatalf("a trigger run's child reached w1: %+v", said)
	}
	// An agent that is no trigger run's still sends.
	if _, err := r.Send(context.Background(), 101, SendRequest{To: "w2", Text: "hi"}); err != nil {
		t.Fatalf("w1: %v", err)
	}
}

func TestTheTurnEndReportedIsTheOneTheMessageStarted(t *testing.T) {
	r, _, _ := machine(t)
	src := r.cfg.Source.(*fakeSource)
	src.setState("w2", sample.StateWorking)
	src.state = sample.SayWaiting
	res, err := r.Send(context.Background(), 101, SendRequest{To: "w2", Text: "next"})
	if err != nil || res.State != sample.SayWaiting {
		t.Fatalf("send = %+v, %v", res, err)
	}
	// The turn w2 was in ends: not the message's.
	r.Observe("w2", "", sample.KindCompleted, "earlier work")
	if n := len(r.mail["w:w1"]); n != 0 {
		t.Fatalf("mailbox has %d events after the earlier turn", n)
	}
	// The message is typed, its turn starts and ends.
	src.typeWaiting("w2")
	r.Observe("w2", "", sample.KindPrompt, "")
	r.Observe("w2", "", sample.KindCompleted, "tests pass")
	ev, err := r.Wait(context.Background(), 101, WaitRequest{TimeoutS: 1})
	if err != nil {
		t.Fatal(err)
	}
	if ev.Kind != KindTurnEnded || ev.ReplyTo != res.MsgID || ev.Summary != "tests pass" || ev.From != "a1100000000000001" {
		t.Fatalf("event = %+v", ev)
	}
}

func TestAWorkersReplyGoesToTheOpenWaitNotTheTerminal(t *testing.T) {
	r, src, _ := machine(t)
	got := make(chan Event, 1)
	go func() {
		ev, _ := r.Wait(context.Background(), 101, WaitRequest{TimeoutS: 5})
		got <- ev
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		r.mu.Lock()
		w := r.waiters["w:w1"]
		r.mu.Unlock()
		if w != nil || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := r.Send(context.Background(), 111, SendRequest{To: "w1", Text: "done: 3 files"}); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-got:
		if ev.Kind != KindMessage || ev.Text != "done: 3 files" || ev.From != "a1100000000000001" {
			t.Fatalf("event = %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the wait got nothing")
	}
	if n := len(src.saidTo("w1")); n != 0 {
		t.Fatalf("typed into the waiting orchestrator %d times", n)
	}
}

// cr-relay pass 2 & I-2758: an orchestrator woken by each worker's turn end,
// then sending the next task, is never stopped by a chain limit.
func TestWakesAreNotHops(t *testing.T) {
	r, src, c := machine(t)
	for task := range 12 {
		if _, err := r.Send(context.Background(), 101, SendRequest{To: "w2", Text: fmt.Sprintf("task %d", task)}); err != nil {
			t.Fatalf("task %d: %v", task, err)
		}
		r.Observe("w2", "", sample.KindPrompt, "")
		r.Observe("w2", "", sample.KindCompleted, "done")
		c.add(WakeAfter)
		r.Wake(context.Background())
		wakes := src.saidTo("w1")
		if len(wakes) != task+1 || wakes[task].Sender != WakeSender || !strings.Contains(wakes[task].Text, "finished its turn: done") {
			t.Fatalf("task %d: wakes = %+v", task, wakes)
		}
		r.Observe("w1", "", sample.KindPrompt, "") // the wake starts w1's turn
		r.pairs = map[string][]time.Time{}         // the pair budget is its own test
		r.pairBurst = map[string][]time.Time{}
		r.sends = map[string][]time.Time{}
		r.machineSends = nil
	}
}

func TestLongOrchestrationChainPassesPastSixMessages(t *testing.T) {
	r, _, c := machine(t)
	from, to := 101, 111
	fw, tw := "w1", "w2"
	// 16 alternating agent_send exchanges paced 40s apart (under PairBurst 10/5m
	// and PairPerHour 30/h) succeed with no human prompt in between (I-2758).
	for i := 1; i <= 16; i++ {
		if _, err := r.Send(context.Background(), from, SendRequest{To: tw, Text: fmt.Sprintf("turn %d", i)}); err != nil {
			t.Fatalf("message %d (%s->%s): %v", i, fw, tw, err)
		}
		r.Observe(tw, "", sample.KindPrompt, "")
		from, to, fw, tw = to, from, tw, fw
		c.add(40 * time.Second)
	}
}

func TestPairBurstStopsFastPingPongAndRecovers(t *testing.T) {
	r, _, c := machine(t)
	from, to := 101, 111
	fw, tw := "w1", "w2"
	for i := 1; i <= PairBurst; i++ {
		if _, err := r.Send(context.Background(), from, SendRequest{To: tw, Text: "ping"}); err != nil {
			t.Fatalf("burst %d: %v", i, err)
		}
		r.Observe(tw, "", sample.KindPrompt, "")
		from, to, fw, tw = to, from, tw, fw
	}
	_, err := r.Send(context.Background(), from, SendRequest{To: tw, Text: "ping over"})
	ref := AsRefusal(err)
	if ref.Code != CodePairLoop || ref.RetryAfterS <= 0 || !strings.Contains(ref.Hint, "wait ") {
		t.Fatalf("over burst: ref = %+v, want %s with retry_after_s > 0", ref, CodePairLoop)
	}

	// A human prompt on either peer clears the pair burst immediately.
	r.Observe(fw, "", sample.KindPrompt, "")
	if _, err := r.Send(context.Background(), from, SendRequest{To: tw, Text: "after human prompt"}); err != nil {
		t.Fatalf("after human prompt reset: %v", err)
	}

	// Refill the burst and verify the sliding window reopens after PairBurstWindow.
	for i := 1; i < PairBurst; i++ {
		if _, err := r.Send(context.Background(), from, SendRequest{To: tw, Text: "refill"}); err != nil {
			t.Fatalf("refill %d: %v", i, err)
		}
	}
	if _, err := r.Send(context.Background(), from, SendRequest{To: tw, Text: "blocked again"}); AsRefusal(err).Code != CodePairLoop {
		t.Fatalf("expected second %s, got %v", CodePairLoop, err)
	}
	c.add(PairBurstWindow + time.Second)
	if _, err := r.Send(context.Background(), from, SendRequest{To: tw, Text: "window reopened"}); err != nil {
		t.Fatalf("after PairBurstWindow elapsed: %v", err)
	}
}

func TestMachineHourlyCapBoundsMultiAgentRing(t *testing.T) {
	src := &fakeSource{pending: map[string]string{}, agents: []sample.RelayAgent{
		{Proc: pk(100), ID: "a1000000000000001", Agent: "claude", Window: "w1", Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
		{Proc: pk(110), ID: "a1100000000000001", Agent: "codex", Window: "w2", Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
		{Proc: pk(120), ID: "a1200000000000001", Agent: "opencode", Window: "w3", Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
		{Proc: pk(130), ID: "a1300000000000001", Agent: "gemini", Window: "w4", Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
		{Proc: pk(140), ID: "a1400000000000001", Agent: "agy", Window: "w5", Terminal: "tmux", State: sample.StateIdle, Reach: sample.ReachTyped},
	}}
	root := procTree(t, map[int]proc{
		50:  {comm: "tmux: server", ppid: 1},
		100: {comm: "claude", ppid: 50}, 101: {comm: "repose-mcp", ppid: 100},
		110: {comm: "codex", ppid: 50}, 111: {comm: "repose-mcp", ppid: 110},
		120: {comm: "opencode", ppid: 50}, 121: {comm: "repose-mcp", ppid: 120},
		130: {comm: "gemini", ppid: 50}, 131: {comm: "repose-mcp", ppid: 130},
		140: {comm: "agy", ppid: 50}, 141: {comm: "repose-mcp", ppid: 140},
	})
	c := &clock{t: time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)}
	r := New(Config{Source: src, ProcRoot: root, IDsFile: filepath.Join(t.TempDir(), "relay-ids.json"), Now: c.now})
	src.obs = r

	// Spread MachinePerHour (120) messages evenly across all 10 unordered pairs
	// (12 per pair, 25s apart = 50 min total) so neither PairBurst (10/5m),
	// PairPerHour (30/h), nor SenderPerMinute (30/m) fires first.
	type edge struct {
		fromPID int
		toWin   string
	}
	edges := []edge{
		{101, "w2"}, {101, "w3"}, {101, "w4"}, {101, "w5"},
		{111, "w3"}, {111, "w4"}, {111, "w5"},
		{121, "w4"}, {121, "w5"},
		{131, "w5"},
	}
	for i := range MachinePerHour {
		e := edges[i%len(edges)]
		if _, err := r.Send(context.Background(), e.fromPID, SendRequest{To: e.toWin, Text: fmt.Sprintf("ring-%d", i)}); err != nil {
			t.Fatalf("ring send %d: %v", i, err)
		}
		c.add(25 * time.Second)
	}
	_, err := r.Send(context.Background(), 101, SendRequest{To: "w2", Text: "over machine cap"})
	ref := AsRefusal(err)
	if ref.Code != CodeRate || ref.RetryAfterS <= 0 || !strings.Contains(ref.Message, "relay messages this hour") {
		t.Fatalf("over machine cap: ref = %+v, want %s with retry_after_s > 0", ref, CodeRate)
	}
}

func TestThePairBudgetBoundsTwoAgents(t *testing.T) {
	r, _, c := machine(t)
	for i := range PairPerHour {
		who := 101
		if i%2 == 1 {
			who = 111
		}
		to := map[int]string{101: "w2", 111: "w1"}[who]
		if _, err := r.Send(context.Background(), who, SendRequest{To: to, Text: "x"}); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
		c.add(time.Second * 61) // under PairBurst (10/5m) and SenderPerMinute (30/m)
	}
	_, err := r.Send(context.Background(), 101, SendRequest{To: "w2", Text: "x"})
	if ref := AsRefusal(err); ref.Code != CodePair || ref.RetryAfterS <= 0 || !strings.Contains(ref.Message, "w1 and w2 have sent each other 30 messages this hour") {
		t.Fatalf("err = %+v", ref)
	}
	if _, err := r.Send(context.Background(), 101, SendRequest{To: "w3", Text: "x"}); err != nil {
		t.Fatalf("another pair: %v", err)
	}
}

func TestBusyTargetQueuesInFIFOOrderWithoutBouncing(t *testing.T) {
	r, src, _ := machine(t)
	src.pending["w3"] = "someone else"
	res1, err := r.Send(context.Background(), 101, SendRequest{To: "w3", Text: "first"})
	if err != nil || res1.State != sample.SayWaiting || res1.QueuePosition != 2 {
		t.Fatalf("first queued = %+v, %v; want waiting at pos 2", res1, err)
	}
	res2, err := r.Send(context.Background(), 111, SendRequest{To: "w3", Text: "second"})
	if err != nil || res2.State != sample.SayWaiting || res2.QueuePosition != 3 {
		t.Fatalf("second queued = %+v, %v; want waiting at pos 3", res2, err)
	}
	if n := len(src.saidTo("w3")); n != 0 {
		t.Fatalf("typed %d times while another message waits", n)
	}
	// Once the earlier message clears, DrainOutbox delivers in strict FIFO order.
	delete(src.pending, "w3")
	r.DrainOutbox(context.Background())
	r.DrainOutbox(context.Background())
	said := src.saidTo("w3")
	if len(said) != 2 || !strings.Contains(said[0].Text, "first") || !strings.Contains(said[1].Text, "second") {
		t.Fatalf("drained = %+v, want first then second", said)
	}
}

func TestQueueFullRefusesPastTargetQueueCap(t *testing.T) {
	r, src, _ := machine(t)
	src.pending["w3"] = "owner"
	oldCap := TargetQueueCap
	TargetQueueCap = 2
	defer func() { TargetQueueCap = oldCap }()
	for i := range 2 {
		if _, err := r.Send(context.Background(), 101, SendRequest{To: "w3", Text: fmt.Sprintf("m%d", i)}); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	_, err := r.Send(context.Background(), 101, SendRequest{To: "w3", Text: "overflow"})
	ref := AsRefusal(err)
	if ref.Code != CodeQueueFull || ref.Hint == "" {
		t.Fatalf("overflow refusal = %+v, want %s with hint", ref, CodeQueueFull)
	}
}

func TestSymmetricAddressingAndInlineNotFoundHint(t *testing.T) {
	r, src, _ := machine(t)
	src.agents[1].Dir = "kanali-narrow-grants"
	src.agents[1].Branch = "narrow-grants"
	src.agents[1].Pane = "%42"

	// Send by branch, dir, pane, and 9-char short id.
	for _, addr := range []string{"narrow-grants", "kanali-narrow-grants", "%42", "a11000000"} {
		if _, err := r.Send(context.Background(), 101, SendRequest{To: addr, Text: "via " + addr}); err != nil {
			t.Fatalf("Send(to=%q): %v", addr, err)
		}
	}
	// Wait(from=...) resolves symmetrically by short id, name, dir, and branch.
	r.Observe("w2", "", sample.KindPrompt, "")
	r.Observe("w2", "", sample.KindCompleted, "branch done")
	ev, err := r.Wait(context.Background(), 101, WaitRequest{From: "narrow-grants", TimeoutS: 1})
	if err != nil || ev.Kind != KindTurnEnded || ev.Summary != "branch done" {
		t.Fatalf("Wait(from=narrow-grants) = %+v, %v", ev, err)
	}
	// Missing peer lists active peers inline in the refusal hint.
	_, err = r.Send(context.Background(), 101, SendRequest{To: "nonexistent", Text: "hi"})
	ref := AsRefusal(err)
	if ref.Code != CodeNotFound || !strings.Contains(ref.Hint, "w2") || !strings.Contains(ref.Hint, "narrow-grants") {
		t.Fatalf("not_found refusal = %+v, want inline peers hint", ref)
	}
}

func TestPullQueuedMessageThroughAgentWaitAndReplyToThreading(t *testing.T) {
	r, src, _ := machine(t)
	src.pending["w2"] = "owner"
	res, err := r.Send(context.Background(), 101, SendRequest{To: "w2", Text: "check auth", ReplyTo: "parent-42"})
	if err != nil || res.State != sample.SayWaiting {
		t.Fatalf("send = %+v, %v", res, err)
	}
	// w2 lists agents and sees itself first with unread == 1 and queued == 1.
	list, err := r.List(111)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) < 2 || !list[0].Self || list[0].Name != "w2" || list[0].Unread != 1 || list[0].Queued != 1 {
		t.Fatalf("list[self] = %+v, want self w2 with unread=1 queued=1", list[0])
	}
	// w2 calls non-blocking agent_wait and immediately pulls the queued message with reply_to intact.
	noBlock := false
	ev, err := r.Wait(context.Background(), 111, WaitRequest{From: "w1", Block: &noBlock})
	if err != nil || ev.Kind != KindMessage || ev.Text != "check auth" || ev.ReplyTo != "parent-42" || ev.MsgID != res.MsgID {
		t.Fatalf("pulled = %+v, %v", ev, err)
	}
	// Next non-blocking check returns timeout with a concise hint and zero waiting peers.
	ev2, err := r.Wait(context.Background(), 111, WaitRequest{Block: &noBlock})
	if err != nil || ev2.Kind != KindTimeout || ev2.Hint == "" {
		t.Fatalf("empty non-blocking wait = %+v, %v", ev2, err)
	}
}

func TestOwnerSayDisplacementRequeuesPeerMessage(t *testing.T) {
	r, src, _ := machine(t)
	src.setState("w2", sample.StateWorking)
	src.state = sample.SayWaiting
	res, err := r.Send(context.Background(), 101, SendRequest{To: "w2", Text: "peer work", MsgID: "m-requeue"})
	if err != nil || res.State != sample.SayWaiting {
		t.Fatalf("send = %+v, %v", res, err)
	}
	// Owner sends repose say, displacing the waiting relay message.
	src.dropWaiting("w2", "a newer message to w2 took the place of yours before it went in")
	// Sender did NOT get a spurious not_delivered; message moved to outbox.
	noBlock := false
	if ev, _ := r.Wait(context.Background(), 101, WaitRequest{Block: &noBlock}); ev.Kind != KindTimeout {
		t.Fatalf("expected peer message to requeue, got %+v", ev)
	}
	// Once w2 becomes idle, DrainOutbox delivers the re-queued peer message.
	src.setState("w2", sample.StateIdle)
	src.state = sample.SayDelivered
	r.DrainOutbox(context.Background())
	said := src.saidTo("w2")
	if len(said) != 2 || !strings.Contains(said[1].Text, "peer work") {
		t.Fatalf("re-queued message not delivered: %+v", said)
	}
}

func TestTimeoutWaitReportsLiveWaitingOnPeerState(t *testing.T) {
	r, src, _ := machine(t)
	src.setState("w2", sample.StateWorking)
	src.state = sample.SayWaiting
	if _, err := r.Send(context.Background(), 101, SendRequest{To: "w2", Text: "run suite"}); err != nil {
		t.Fatal(err)
	}
	noBlock := false
	ev, err := r.Wait(context.Background(), 101, WaitRequest{Block: &noBlock})
	if err != nil || ev.Kind != KindTimeout {
		t.Fatalf("wait = %+v, %v", ev, err)
	}
	if len(ev.WaitingOn) != 1 || ev.WaitingOn[0].Name != "w2" || ev.WaitingOn[0].State != sample.StateWorking {
		t.Fatalf("waiting_on = %+v, want w2 working", ev.WaitingOn)
	}
	if !strings.Contains(ev.Hint, "wake you") {
		t.Fatalf("hint = %q, want anti-polling wake guidance", ev.Hint)
	}
}

func TestAMsgIDIsAnsweredFromTheRecordAfterARestart(t *testing.T) {
	r, src, c := machine(t)
	res, err := r.Send(context.Background(), 101, SendRequest{To: "w2", Text: "once", MsgID: "m-1"})
	if err != nil || res.MsgID != "m-1" {
		t.Fatalf("send = %+v, %v", res, err)
	}
	b, _ := os.ReadFile(r.cfg.IDsFile)
	if strings.Contains(string(b), "once") {
		t.Fatalf("the ids file holds the text: %s", b)
	}
	again := New(Config{Source: src, ProcRoot: r.cfg.ProcRoot, IDsFile: r.cfg.IDsFile, Now: c.now})
	src.obs = again
	res2, err := again.Send(context.Background(), 101, SendRequest{To: "w2", Text: "once", MsgID: "m-1"})
	if err != nil || res2.State != sample.SayDelivered {
		t.Fatalf("resend = %+v, %v", res2, err)
	}
	if n := len(src.saidTo("w2")); n != 1 {
		t.Fatalf("typed %d times", n)
	}
	// The same text with a new id is a new message: no repeat check.
	if _, err := again.Send(context.Background(), 101, SendRequest{To: "w2", Text: "once"}); err != nil {
		t.Fatal(err)
	}
	if n := len(src.saidTo("w2")); n != 2 {
		t.Fatalf("typed %d times, want 2", n)
	}
}

func TestTheSwitchTurnsItOff(t *testing.T) {
	r, src, _ := machine(t)
	r.cfg.Enabled = func() bool { return false }
	if _, err := r.List(101); AsRefusal(err).Code != CodeOff {
		t.Fatalf("list: %v", err)
	}
	if _, err := r.Send(context.Background(), 101, SendRequest{To: "w2", Text: "x"}); AsRefusal(err).Message != "the agent relay is off for this machine" {
		t.Fatalf("send: %v", err)
	}
	if len(src.said) != 0 {
		t.Fatal("sent while off")
	}
}

func TestADialogRefusalTellsTheSenderNotToAnswerIt(t *testing.T) {
	r, src, _ := machine(t)
	src.sayErr = sysdep.Errf(sample.CodeAtDialog, "w2 is asking whether you trust the folder it started in, so your message was not typed. Answer it in its terminal, then send the message again")
	_, err := r.Send(context.Background(), 101, SendRequest{To: "w2", Text: "x", MsgID: "d-1"})
	ref := AsRefusal(err)
	if ref.Code != CodeAtDialog || ref.Message != "w2 is showing a dialog, so the message was not typed; its user has to answer it" {
		t.Fatalf("err = %+v", ref)
	}
	src.sayErr = nil
	if _, err := r.Send(context.Background(), 101, SendRequest{To: "w2", Text: "x", MsgID: "d-1"}); err != nil {
		t.Fatalf("a resend after the dialog is read again: %v", err)
	}
}

func TestAWakeFitsSaysCap(t *testing.T) {
	var evs []*Event
	for i := range 10 {
		evs = append(evs, &Event{Kind: KindTurnEnded, FromName: fmt.Sprintf("codex w%d (a1)", i), Summary: strings.Repeat("é", 1000)})
	}
	text := wakeText(evs)
	if n := len(sample.SayText(sample.SayRequest{Text: text, Sender: WakeSender})); n > sample.SayTextCap {
		t.Fatalf("wake is %d bytes, over %d", n, sample.SayTextCap)
	}
	if !strings.Contains(text, "codex w9 (a1) finished its turn: ") {
		t.Fatalf("the last event is missing: %q", text[len(text)-80:])
	}
}

func TestListMarksSelfAndWhoCanSend(t *testing.T) {
	r, src, _ := machine(t)
	src.agents[1].Trigger = true
	list, err := r.List(101)
	if err != nil {
		t.Fatal(err)
	}
	if !list[0].Self || list[1].Self || list[1].CanSend || !list[2].CanSend {
		t.Fatalf("list = %+v", list)
	}
}
