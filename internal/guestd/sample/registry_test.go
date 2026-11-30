package sample

import (
	"context"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// desktop is Claude Desktop's process tree on shule-id (ENG-255): its
// server, daemonised under pid 1, and its version-named CLI.
var desktop = []fakeProc{
	{pid: 500, ppid: 1, comm: "server", start: 4000},
	{pid: 501, ppid: 500, comm: "2.1.330-3cc8a86", ticks: 10, start: 4100},
}

const desktopID = "501:4100"

func agentsOf(t *testing.T, w *Watcher) map[string]string {
	t.Helper()
	sig, _ := w.Signals()
	out := map[string]string{}
	for _, a := range sig.GetAgents() {
		key := a.GetAgentId()
		if a.GetTmuxWindow() != "" {
			key = a.GetTerminal()
		}
		out[key] = a.GetState()
	}
	return out
}

// TestWindowlessSessionPromptsAndCompletes (I-1676, ENG-255): a Claude
// with no terminal is listed from its SessionStart, idle; its prompt
// makes it working at once, and announced so after the debounce; its
// Stop makes it idle; its SessionEnd removes it. Before the registry,
// none of these hooks listed any agent.
func TestWindowlessSessionPromptsAndCompletes(t *testing.T) {
	w, _, rec, clk, _ := newWatcherFixture(t, desktop)
	ctx := context.Background()
	settle := func() {
		clk.advance(Interval)
		w.Refresh(ctx)
		clk.advance(StateDebounce)
		w.Refresh(ctx)
	}
	hook := func(kind string) {
		w.RecordAgentHook(AgentHook{Agent: "claude", Kind: kind, Proc: desktopID, SessionID: "08b87fc9-c37a-4bc4-b0af-a55bc5dfc98a"}, clk.now())
	}
	hook(KindSessionStart)
	if got := agentsOf(t, w); got[w.WireID(desktopID)] != StateIdle || len(got) != 1 {
		t.Fatalf("after SessionStart, agents = %v, want %s idle", got, desktopID)
	}
	hook(KindPrompt)
	if got := agentsOf(t, w)[w.WireID(desktopID)]; got != StateWorking {
		t.Fatalf("after a prompt = %q, want working at once", got)
	}
	settle()
	hook(KindCompleted)
	if got := agentsOf(t, w)[w.WireID(desktopID)]; got != StateIdle {
		t.Fatalf("after its Stop = %q, want idle", got)
	}
	settle()
	states, _, _ := rec.snapshot()
	if !containsState(states, "claude/="+StateWorking) || !containsState(states, "claude/="+StateIdle) {
		t.Fatalf("states = %v, want working then idle announced", states)
	}
	if got := w.AgentSession(desktopID); got != "08b87fc9-c37a-4bc4-b0af-a55bc5dfc98a" {
		t.Fatalf("session id = %q", got)
	}
	sig, _ := w.Signals()
	if a := sig.GetAgents()[0]; a.GetTmuxWindow() != "" || a.GetTerminal() != "" || a.GetAgent() != "claude" {
		t.Fatalf("agent = %+v, want claude with no window and no terminal", a)
	}
	hook(KindSessionEnd)
	if got := agentsOf(t, w); len(got) != 0 {
		t.Fatalf("after SessionEnd, agents = %v, want none", got)
	}
}

// TestWindowlessAgentGoesWithItsProcess: killing the process removes the
// record at the next refresh, and so does a pid the kernel reused for
// another process (another start time).
func TestWindowlessAgentGoesWithItsProcess(t *testing.T) {
	w, _, rec, clk, p := newWatcherFixture(t, desktop)
	ctx := context.Background()
	w.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindPrompt, Proc: desktopID}, clk.now())
	clk.advance(StateDebounce)
	w.Refresh(ctx)
	if got := agentsOf(t, w)[w.WireID(desktopID)]; got != StateWorking {
		t.Fatalf("state = %q", got)
	}
	if err := os.RemoveAll(p.ProcPID("501")); err != nil {
		t.Fatal(err)
	}
	clk.advance(Interval)
	w.Refresh(ctx)
	if got := agentsOf(t, w); len(got) != 0 {
		t.Fatalf("after its process died, agents = %v, want none", got)
	}
	states, _, _ := rec.snapshot()
	if !containsState(states, "claude/="+StateUnknown) {
		t.Fatalf("states = %v, want the agent's end announced as unknown", states)
	}

	// The pid comes back as something else.
	writeProc(t, p, []fakeProc{{pid: 501, ppid: 500, comm: "2.1.330-3cc8a86", start: 9999}})
	w.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindPrompt, Proc: desktopID}, clk.now())
	w.Refresh(ctx)
	if got := agentsOf(t, w); len(got) != 0 {
		t.Fatalf("a reused pid kept the record: %v", got)
	}
}

// TestGuestdRestartRediscoversAWindowlessAgent: a guestd that restarts
// mid-turn reads the registry back from the run directory, checks it
// against /proc, and still lists the agent as working.
func TestGuestdRestartRediscoversAWindowlessAgent(t *testing.T) {
	w, run, rec, clk, p := newWatcherFixture(t, desktop)
	ctx := context.Background()
	w.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindSessionStart, Proc: desktopID}, clk.now())
	w.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindPrompt, Proc: desktopID}, clk.now())

	again := NewWatcher(p, run, &sysdep.FakeDocker{Up: true}, fixedSlug("todo-app"), rec, quietLog(), clk.now)
	clk.advance(Interval)
	again.Refresh(ctx)
	if got := agentsOf(t, again); got[again.WireID(desktopID)] != StateWorking || len(got) != 1 {
		t.Fatalf("after a restart, agents = %v, want %s working", got, desktopID)
	}
	again.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindCompleted, Proc: desktopID}, clk.now())
	if got := agentsOf(t, again)[again.WireID(desktopID)]; got != StateIdle {
		t.Fatalf("its Stop after the restart = %q", got)
	}

	// A restart after the process ended while guestd was down drops it.
	if err := os.RemoveAll(p.ProcPID("501")); err != nil {
		t.Fatal(err)
	}
	third := NewWatcher(p, run, &sysdep.FakeDocker{Up: true}, fixedSlug("todo-app"), rec, quietLog(), clk.now)
	third.Refresh(ctx)
	if got := agentsOf(t, third); len(got) != 0 {
		t.Fatalf("a dead process survived the restart: %v", got)
	}
}

// TestTmuxAgentIsUnchangedAndNotListedTwice: a tmux window's agent is
// listed as before, now with its process id and terminal; a windowless
// hook whose process turns out to be in that pane does not list it a
// second time.
func TestTmuxAgentIsUnchangedAndNotListedTwice(t *testing.T) {
	procs := []fakeProc{
		{pid: 100, ppid: 1, comm: "bash", start: 10},
		{pid: 101, ppid: 100, comm: "claude", ticks: 50, start: 11},
	}
	w, run, _, clk, _ := newWatcherFixture(t, procs)
	run.Match["list-windows"] = tmuxOutput([4]string{"claude", "101", "claude", "0"})
	ctx := context.Background()
	w.Refresh(ctx)
	w.RecordHook("claude", KindPrompt, clk.now())
	w.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindPrompt, Proc: "101:11"}, clk.now())
	clk.advance(Interval)
	w.Refresh(ctx)
	sig, _ := w.Signals()
	if len(sig.GetAgents()) != 1 {
		t.Fatalf("agents = %v, want the window alone", sig.GetAgents())
	}
	a := sig.GetAgents()[0]
	if a.GetTmuxWindow() != "claude" || a.GetState() != StateWorking || a.GetTerminal() != "tmux:claude" || a.GetAgentId() != w.WireID("101:11") {
		t.Fatalf("agent = %+v", a)
	}
}

// TestRegistryPIDsCoverTheAgent (I-200, ENG-255): Desktop's CLI is
// not named claude, so only the registry knows to protect it.
func TestRegistryPIDsCoverTheAgent(t *testing.T) {
	w, _, _, clk, _ := newWatcherFixture(t, desktop)
	w.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindSessionStart, Proc: desktopID}, clk.now())
	if got := w.registryPIDs(); len(got) != 1 || got[0] != 501 {
		t.Fatalf("registry pids = %v, want [501]", got)
	}
}

// TestWindowlessWorkingGoesQuiet: a working agent with no hook and no CPU
// for WindowlessQuietAfter is idle (an interrupted turn sends no Stop).
func TestWindowlessWorkingGoesQuiet(t *testing.T) {
	w, _, _, clk, _ := newWatcherFixture(t, desktop)
	ctx := context.Background()
	w.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindPrompt, Proc: desktopID}, clk.now())
	w.Refresh(ctx)
	clk.advance(WindowlessQuietAfter - Interval)
	w.Refresh(ctx)
	if got := agentsOf(t, w)[w.WireID(desktopID)]; got != StateWorking {
		t.Fatalf("before the quiet time = %q", got)
	}
	clk.advance(2 * Interval)
	w.Refresh(ctx)
	if got := agentsOf(t, w)[w.WireID(desktopID)]; got != StateIdle {
		t.Fatalf("after the quiet time = %q, want idle", got)
	}
}

func TestRegistryRefusesABadKeyOrAgent(t *testing.T) {
	w, _, _, clk, _ := newWatcherFixture(t, desktop)
	for _, h := range []AgentHook{
		{Agent: "claude", Kind: KindPrompt, Proc: "501"},
		{Agent: "claude", Kind: KindPrompt, Proc: "0:1"},
		{Agent: "aider", Kind: KindPrompt, Proc: desktopID},
	} {
		w.RecordAgentHook(h, clk.now())
	}
	if got := agentsOf(t, w); len(got) != 0 {
		t.Fatalf("agents = %v, want none", got)
	}
}

// TestSayNamesAnAgentWithNoTerminal: with only a windowless agent, say
// refuses and says why, rather than "no agent is running".
func TestSayNamesAnAgentWithNoTerminal(t *testing.T) {
	w, _, _, clk, _ := newWatcherFixture(t, desktop)
	w.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindSessionStart, Proc: desktopID}, clk.now())
	_, err := w.Say(context.Background(), SayRequest{Text: "hello", FromOwner: true})
	if err == nil || err.Error() != "claude runs outside a terminal repose can type into" {
		t.Fatalf("say = %v", err)
	}
}

// TestWindowlessWorkCountsForTheBrowserStamp: a working Desktop session
// is agent work to the desktop's idle check, as a window's is (I-1122).
func TestWindowlessWorkCountsForTheBrowserStamp(t *testing.T) {
	w, _, _, clk, _ := newWatcherFixture(t, desktop)
	w.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindPrompt, Proc: desktopID}, clk.now())
	if !w.agentWorking() {
		t.Fatal("a working windowless agent is not agent work")
	}
	w.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindCompleted, Proc: desktopID}, clk.now())
	if w.agentWorking() {
		t.Fatal("an idle one still is")
	}
}

var opaqueAgentID = regexp.MustCompile(`^a[0-9a-f]{16}$`)

// TestSignalsCarryNoProcessNumber (I-1676, as amended): what leaves the
// guest names an agent by an opaque id, never its pid or start time, so
// the privacy policy's metering paragraph stays as it is. The id is the
// same across a guestd restart and differs between two agents.
func TestSignalsCarryNoProcessNumber(t *testing.T) {
	procs := append([]fakeProc{
		{pid: 100, ppid: 1, comm: "bash", start: 10},
		{pid: 101, ppid: 100, comm: "claude", ticks: 50, start: 11},
	}, desktop...)
	w, run, rec, clk, p := newWatcherFixture(t, procs)
	run.Match["list-windows"] = tmuxOutput([4]string{"claude", "101", "claude", "0"})
	ctx := context.Background()
	w.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindPrompt, Proc: desktopID}, clk.now())
	w.Refresh(ctx)
	sig, _ := w.Signals()
	if len(sig.GetAgents()) != 2 {
		t.Fatalf("agents = %v", sig.GetAgents())
	}
	ids := map[string]bool{}
	for _, a := range sig.GetAgents() {
		id := a.GetAgentId()
		if !opaqueAgentID.MatchString(id) {
			t.Fatalf("agent_id %q is not an opaque id", id)
		}
		for _, n := range []string{"101", "11", "501", "4100"} {
			if strings.Contains(id, n) && !opaqueAgentID.MatchString(id) {
				t.Fatalf("agent_id %q carries a process number", id)
			}
		}
		ids[id] = true
	}
	if len(ids) != 2 {
		t.Fatalf("two agents share an id: %v", ids)
	}
	again := NewWatcher(p, run, &sysdep.FakeDocker{Up: true}, fixedSlug("todo-app"), rec, quietLog(), clk.now)
	again.Refresh(ctx)
	sig2, _ := again.Signals()
	for _, a := range sig2.GetAgents() {
		if !ids[a.GetAgentId()] {
			t.Fatalf("after a restart agent_id %q is new; want one of %v", a.GetAgentId(), ids)
		}
	}
}

// remoteControl is a Remote Control server in its tmux window and one
// session it spawned: the session is its own claude process under the
// server's, in the same pane (ENG-259).
var remoteControl = []fakeProc{
	{pid: 100, ppid: 1, comm: "bash", start: 10},
	{pid: 101, ppid: 100, comm: "claude", ticks: 50, start: 11},
	{pid: 140, ppid: 101, comm: "claude", ticks: 5, start: 40},
}

// TestRemoteControlSessionIsItsOwnAgent (ENG-259, I-1772): a session the
// Remote Control server spawned is listed as its own agent, with its own
// state, beside the server's window, and is not dropped for sitting in
// that window's pane. Before, every refresh dropped it and its turns
// moved the server window's state.
func TestRemoteControlSessionIsItsOwnAgent(t *testing.T) {
	w, run, _, clk, _ := newWatcherFixture(t, remoteControl)
	run.Match["list-windows"] = tmuxOutput([4]string{"remote-control", "101", "claude", "0"})
	ctx := context.Background()
	w.Refresh(ctx)
	w.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindPrompt, Proc: "140:40", InWindow: true}, clk.now())
	clk.advance(Interval)
	w.Refresh(ctx)
	got := agentsOf(t, w)
	if got[w.WireID("140:40")] != StateWorking || len(got) != 2 {
		t.Fatalf("agents = %v, want the server's window and the session %s working", got, w.WireID("140:40"))
	}
	if got["tmux:remote-control"] == StateWorking {
		t.Fatalf("the session's prompt moved the server's window: %v", got)
	}
	// The server's own process is still the window's, and listed once.
	w.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindPrompt, Proc: "101:11"}, clk.now())
	clk.advance(Interval)
	w.Refresh(ctx)
	if got := agentsOf(t, w); len(got) != 2 {
		t.Fatalf("the window's own process listed twice: %v", got)
	}
}

// TestWindowlessAgentCarriesItsStartAndInbox (I-1784, rv-web P2-1, P3-3):
// an agent with no terminal is sent with the wall-clock time its process
// started, from the boot time in /proc/stat and the start ticks in its
// own stat, so two Claude Desktop sessions can be told apart; and with
// whether guestd holds its inbox socket, so the dashboard does not offer
// one it cannot post to. A window's agent carries neither.
func TestWindowlessAgentCarriesItsStartAndInbox(t *testing.T) {
	procs := append([]fakeProc{
		{pid: 100, ppid: 1, comm: "bash", start: 10},
		{pid: 101, ppid: 100, comm: "claude", ticks: 50, start: 11},
		{pid: 502, ppid: 500, comm: "2.1.330-3cc8a86", ticks: 10, start: 9000},
	}, desktop...)
	w, run, _, clk, p := newWatcherFixture(t, procs)
	const btime = 1764500000
	if err := os.WriteFile(p.Proc()+"/stat", []byte("cpu  1 2 3 4\nbtime 1764500000\nprocesses 9\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run.Match["list-windows"] = tmuxOutput([4]string{"claude", "101", "claude", "0"})
	w.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindSessionStart, Proc: desktopID, Inbox: "/tmp/claude-1000/inbox-a.sock"}, clk.now())
	w.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindSessionStart, Proc: "502:9000"}, clk.now())
	w.Refresh(context.Background())
	sig, _ := w.Signals()
	got := map[string][2]any{}
	for _, a := range sig.GetAgents() {
		got[a.GetAgentId()+a.GetTerminal()] = [2]any{a.GetStartedUnix(), a.GetInbox()}
	}
	want := map[string][2]any{
		w.WireID(desktopID):  {uint64(btime + 41), true},
		w.WireID("502:9000"): {uint64(btime + 90), false},
	}
	for id, v := range want {
		if got[id] != v {
			t.Errorf("agent %s = %v, want started_unix and inbox %v (all: %v)", id, got[id], v, got)
		}
	}
	for k, v := range got {
		if strings.Contains(k, "tmux:") && (v[0] != uint64(0) || v[1] != false) {
			t.Errorf("window agent %s = %v, want neither", k, v)
		}
	}
}
