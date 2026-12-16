package sample

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// TestWorkspaceSignalsDeduplicationAndCapPriority verifies DECISIONS I-2584:
//   - Workspace peers appear in Signals().Agents with opaque WireID("ws:"+tid)
//     matching ^a[0-9a-f]{16}$ and empty window/terminal, leaking no thread IDs.
//   - Raw w.agents records belonging to Workspace-owned PIDs (or their
//     descendants via /proc/<pid>/stat only) are deduplicated out of Signals()
//     and cleaned up on Refresh(), while independent windowless agents stay.
//   - Non-idle entries (working, needs_input, running) sort ahead of idle so
//     hostd's 32-entry capAgentProcs truncation never drops active threads
//     behind 40 idle threads.
func TestWorkspaceSignalsDeduplicationAndCapPriority(t *testing.T) {
	procs := []fakeProc{
		{pid: 400, ppid: 1, comm: "repose-workspace", start: 1000},
		{pid: 500, ppid: 400, comm: "agy", ticks: 20, start: 1100},
		{pid: 501, ppid: 500, comm: "agy", ticks: 10, start: 1101},
		{pid: 600, ppid: 1, comm: "2.1.330-3cc8a86", ticks: 5, start: 1200},
	}
	w, _, _, clk, _ := newWatcherFixture(t, procs)

	// Record a shared agy daemon PID (500), a descendant (501), and an
	// independent Claude Desktop session (600) in w.agents.
	w.RecordAgentHook(AgentHook{Agent: "agy", Kind: KindCompleted, Proc: "500:1100"}, clk.now())
	w.RecordAgentHook(AgentHook{Agent: "agy", Kind: KindCompleted, Proc: "501:1101"}, clk.now())
	w.RecordAgentHook(AgentHook{Agent: "claude", Kind: KindSessionStart, Proc: "600:1200"}, clk.now())

	wsPeers := []WorkspaceSignal{
		{ThreadID: "thr-secret-1", Agent: "agy", State: StateWorking},
		{ThreadID: "thr-secret-2", Agent: "agy", State: StateWorking},
		{ThreadID: "thr-secret-3", Agent: "agy", State: StateWorking},
		{ThreadID: "thr-secret-4", Agent: "agy", State: StateWorking},
	}
	ownedPIDs := map[int]bool{400: true, 500: true}
	w.SetWorkspaceSource(func() ([]WorkspaceSignal, map[int]bool) {
		return wsPeers, ownedPIDs
	})

	opaqueRe := regexp.MustCompile(`^a[0-9a-f]{16}$`)
	sig, _ := w.Signals()
	workingAgy := 0
	foundDesktop := false
	for _, a := range sig.GetAgents() {
		if !opaqueRe.MatchString(a.GetAgentId()) {
			t.Fatalf("agent_id %q does not match ^a[0-9a-f]{16}$", a.GetAgentId())
		}
		if strings.Contains(a.GetAgentId(), "thr-secret") || strings.Contains(a.GetTmuxWindow(), "thr-secret") {
			t.Fatalf("leaked thread id in signal: %+v", a)
		}
		if a.GetAgentId() == w.WireID("500:1100") || a.GetAgentId() == w.WireID("501:1101") {
			t.Fatalf("Workspace-owned raw process was not deduplicated: %+v", a)
		}
		if a.GetAgentId() == w.WireID("600:1200") {
			foundDesktop = true
		}
		if a.GetAgent() == "agy" && a.GetState() == StateWorking {
			if a.GetTmuxWindow() != "" || a.GetTerminal() != "" {
				t.Fatalf("Workspace signal should have empty window/terminal: %+v", a)
			}
			workingAgy++
		}
	}
	if workingAgy != 4 || !foundDesktop {
		t.Fatalf("workingAgy = %d (want 4), foundDesktop = %v (want true); agents = %+v", workingAgy, foundDesktop, sig.GetAgents())
	}

	// agentWorking and strayQuiet must see working Workspace threads.
	if !w.agentWorking() {
		t.Fatal("agentWorking() = false while 4 Workspace threads are working")
	}
	if w.strayQuiet(0) {
		t.Fatal("strayQuiet(0) = true while 4 Workspace threads are working")
	}

	// Refresh also drops Workspace-owned records from w.agents, leaving Claude Desktop.
	w.Refresh(context.Background())
	w.mu.Lock()
	_, has500 := w.agents["500:1100"]
	_, has501 := w.agents["501:1101"]
	_, has600 := w.agents["600:1200"]
	w.mu.Unlock()
	if has500 || has501 || !has600 {
		t.Fatalf("after Refresh: has500=%v has501=%v has600=%v, want false/false/true", has500, has501, has600)
	}

	// 40 idle Workspace threads + 2 working + 1 needs_input: active entries MUST
	// sort ahead of all idle entries so a 32-entry cap keeps every active one.
	many := make([]WorkspaceSignal, 0, 43)
	for i := 0; i < 40; i++ {
		many = append(many, WorkspaceSignal{
			ThreadID: fmt.Sprintf("thr-idle-%02d", i),
			Agent:    "agy",
			State:    StateIdle,
		})
	}
	many = append(many,
		WorkspaceSignal{ThreadID: "thr-work-1", Agent: "agy", State: StateWorking},
		WorkspaceSignal{ThreadID: "thr-work-2", Agent: "claude", State: StateWorking},
		WorkspaceSignal{ThreadID: "thr-wait-1", Agent: "codex", State: StateNeedsInput},
	)
	wsPeers = many

	sig, _ = w.Signals()
	agents := sig.GetAgents()
	if len(agents) < 43 {
		t.Fatalf("expected >= 43 agents, got %d", len(agents))
	}
	if agents[0].GetState() != StateWorking || agents[1].GetState() != StateWorking || agents[2].GetState() != StateNeedsInput {
		t.Fatalf("first 3 agents should be working, working, needs_input; got %s, %s, %s",
			agents[0].GetState(), agents[1].GetState(), agents[2].GetState())
	}
	wantWork := map[string]bool{
		w.WireID("ws:thr-work-1"): true,
		w.WireID("ws:thr-work-2"): true,
	}
	for i := 0; i < 2; i++ {
		if !wantWork[agents[i].GetAgentId()] {
			t.Fatalf("top-2 working agent %d has unexpected id %q", i, agents[i].GetAgentId())
		}
	}
	for _, a := range agents[:32] {
		if !opaqueRe.MatchString(a.GetAgentId()) {
			t.Fatalf("agent_id %q invalid", a.GetAgentId())
		}
	}
}

// TestStandaloneTmuxSubagentSessionTracking verifies DECISIONS I-2584 for
// standalone tmux windows:
//   - Subagent conv-child completing while conv-parent is active keeps window
//     working and returns false (so guestd suppresses spurious completed event).
//   - Root conv-parent completing clears ActiveSessions and transitions to idle.
//   - Leaked child/parent sessions clear on PromptQuietAfter via quieten().
//   - ActiveSessions is bounded at MaxActiveSessions and never evicts RootSession.
//   - Empty SessionID preserves legacy single-slot behavior.
func TestStandaloneTmuxSubagentSessionTracking(t *testing.T) {
	procs := []fakeProc{
		{pid: 100, ppid: 1, comm: "bash", start: 10},
		{pid: 101, ppid: 100, comm: "agy", ticks: 50, start: 11},
	}
	w, run, _, clk, _ := newWatcherFixture(t, procs)
	run.Match["list-windows"] = tmuxOutput([4]string{"agy", "101", "agy", fmt.Sprint(clk.now().Unix())})
	ctx := context.Background()
	w.Refresh(ctx)

	state := func() string {
		t.Helper()
		st, ok := w.WindowAgent("agy")
		if !ok {
			t.Fatal("agy window missing")
		}
		return st
	}

	// Root turn starts in conv-parent.
	if !w.RecordHookSession("agy", KindPrompt, "conv-parent", clk.now()) {
		t.Fatal("root prompt should transition")
	}
	w.RecordSession("agy", "101:11", "conv-parent")
	if got := state(); got != StateWorking {
		t.Fatalf("state after parent prompt = %q, want working", got)
	}

	// Subagent starts (even if it emits KindPrompt or KindResume) and completes
	// while conv-parent is still active.
	w.RecordHookSession("agy", KindPrompt, "conv-child-1", clk.now().Add(time.Second))
	w.RecordSession("agy", "101:11", "conv-child-1")
	if w.RecordHookSession("agy", KindCompleted, "conv-child-1", clk.now().Add(2*time.Second)) {
		t.Fatal("subagent completion should return false while conv-parent is active")
	}
	if got := state(); got != StateWorking {
		t.Fatalf("state after conv-child-1 completed = %q, want working", got)
	}
	// Subagent completing without ever emitting a prompt also leaves parent working.
	if w.RecordHookSession("agy", KindCompleted, "conv-child-unseen", clk.now().Add(3*time.Second)) {
		t.Fatal("unseen subagent completion should return false while conv-parent is active")
	}
	if got := state(); got != StateWorking {
		t.Fatalf("state after unseen subagent completed = %q, want working", got)
	}
	// RecordSession must not have clobbered conv-parent with conv-child-1.
	w.mu.Lock()
	gotSess := w.hooks["agy"].Session
	w.mu.Unlock()
	if gotSess != "conv-parent" {
		t.Fatalf("window Session = %q, want conv-parent", gotSess)
	}

	// Spawn 40 subagents (> MaxActiveSessions=32) and verify cap + root preservation.
	for i := 0; i < 40; i++ {
		w.RecordHookSession("agy", KindResume, fmt.Sprintf("conv-burst-%02d", i), clk.now().Add(time.Duration(i+4)*time.Second))
	}
	w.mu.Lock()
	rec := w.hooks["agy"]
	activeCount := len(rec.ActiveSessions)
	_, hasRoot := rec.ActiveSessions["conv-parent"]
	rootID := rec.RootSession
	w.mu.Unlock()
	if activeCount != MaxActiveSessions || !hasRoot || rootID != "conv-parent" {
		t.Fatalf("activeCount=%d (want %d), hasRoot=%v, rootID=%q", activeCount, MaxActiveSessions, hasRoot, rootID)
	}

	// Root conv-parent completing clears every active session (even leaked children) -> idle.
	if !w.RecordHookSession("agy", KindCompleted, "conv-parent", clk.now().Add(50*time.Second)) {
		t.Fatal("root completion should return true")
	}
	if got := state(); got != StateIdle {
		t.Fatalf("state after conv-parent completed = %q, want idle", got)
	}
	w.mu.Lock()
	rec = w.hooks["agy"]
	w.mu.Unlock()
	if len(rec.ActiveSessions) != 0 || rec.RootSession != "" {
		t.Fatalf("after root completion: ActiveSessions=%v RootSession=%q, want empty", rec.ActiveSessions, rec.RootSession)
	}

	// Leaked subagent/parent cleared by PromptQuietAfter.
	clk.advance(time.Minute)
	w.RecordHookSession("agy", KindPrompt, "conv-leaked-parent", clk.now())
	w.RecordHookSession("agy", KindResume, "conv-leaked-child", clk.now().Add(time.Second))
	run.Match["list-windows"] = tmuxOutput([4]string{"agy", "101", "agy", fmt.Sprint(clk.now().Unix())})
	w.Refresh(ctx)
	if got := state(); got != StateWorking {
		t.Fatalf("state before quiet = %q, want working", got)
	}
	clk.advance(PromptQuietAfter + time.Second)
	w.Refresh(ctx)
	if got := state(); got != StateIdle {
		t.Fatalf("state after PromptQuietAfter = %q, want idle", got)
	}
	w.mu.Lock()
	rec = w.hooks["agy"]
	w.mu.Unlock()
	if len(rec.ActiveSessions) != 0 || rec.RootSession != "" {
		t.Fatalf("after quieten: ActiveSessions=%v RootSession=%q, want empty", rec.ActiveSessions, rec.RootSession)
	}

	// Legacy empty SessionID preserves single-slot behavior.
	w.RecordHook("agy", KindPrompt, clk.now())
	if got := state(); got != StateWorking {
		t.Fatalf("legacy prompt state = %q, want working", got)
	}
	if !w.RecordHookSession("agy", KindCompleted, "", clk.now().Add(time.Second)) {
		t.Fatal("legacy empty-session completed should return true")
	}
	if got := state(); got != StateIdle {
		t.Fatalf("legacy completed state = %q, want idle", got)
	}
}

// TestWindowlessStandaloneSubagentSessionTracking verifies DECISIONS I-2584 for
// windowless standalone agents in the registry (RecordAgentHook + refreshAgents).
func TestWindowlessStandaloneSubagentSessionTracking(t *testing.T) {
	w, run, rec, clk, p := newWatcherFixture(t, desktop)
	ctx := context.Background()

	if !w.RecordAgentHook(AgentHook{Agent: "agy", Kind: KindPrompt, Proc: desktopID, SessionID: "conv-parent"}, clk.now()) {
		t.Fatal("parent prompt should transition")
	}
	if got := agentsOf(t, w)[w.WireID(desktopID)]; got != StateWorking {
		t.Fatalf("state = %q, want working", got)
	}
	// Subagent starts and finishes -> stays working.
	w.RecordAgentHook(AgentHook{Agent: "agy", Kind: KindResume, Proc: desktopID, SessionID: "conv-child"}, clk.now().Add(time.Second))
	if w.RecordAgentHook(AgentHook{Agent: "agy", Kind: KindCompleted, Proc: desktopID, SessionID: "conv-child"}, clk.now().Add(2*time.Second)) {
		t.Fatal("subagent completion should return false while conv-parent is active")
	}
	if got := agentsOf(t, w)[w.WireID(desktopID)]; got != StateWorking {
		t.Fatalf("after subagent stop, state = %q, want working", got)
	}

	// Survives guestd restart via agents.json.
	again := NewWatcher(p, run, &sysdep.FakeDocker{Up: true}, fixedSlug("todo-app"), rec, quietLog(), clk.now)
	if again.RecordAgentHook(AgentHook{Agent: "agy", Kind: KindCompleted, Proc: desktopID, SessionID: "conv-child-2"}, clk.now().Add(3*time.Second)) {
		t.Fatal("after restart, subagent completion should still be absorbed while conv-parent is active")
	}
	if got := agentsOf(t, again)[again.WireID(desktopID)]; got != StateWorking {
		t.Fatalf("after restart + subagent stop, state = %q, want working", got)
	}

	// Parent completes -> idle.
	if !again.RecordAgentHook(AgentHook{Agent: "agy", Kind: KindCompleted, Proc: desktopID, SessionID: "conv-parent"}, clk.now().Add(4*time.Second)) {
		t.Fatal("parent completion should return true")
	}
	if got := agentsOf(t, again)[again.WireID(desktopID)]; got != StateIdle {
		t.Fatalf("after parent stop, state = %q, want idle", got)
	}

	// Leaked subagent cleared by WindowlessQuietAfter in refreshAgents.
	again.RecordAgentHook(AgentHook{Agent: "agy", Kind: KindPrompt, Proc: desktopID, SessionID: "conv-leak-parent"}, clk.now().Add(5*time.Second))
	again.RecordAgentHook(AgentHook{Agent: "agy", Kind: KindResume, Proc: desktopID, SessionID: "conv-leak-child"}, clk.now().Add(6*time.Second))
	again.Refresh(ctx)
	clk.advance(WindowlessQuietAfter + time.Minute)
	again.Refresh(ctx)
	if got := agentsOf(t, again)[again.WireID(desktopID)]; got != StateIdle {
		t.Fatalf("after WindowlessQuietAfter, state = %q, want idle", got)
	}
	again.mu.Lock()
	ar := again.agents[desktopID]
	again.mu.Unlock()
	if ar == nil || len(ar.ActiveSessions) != 0 || ar.RootSession != "" {
		t.Fatalf("after WindowlessQuietAfter: ActiveSessions=%v RootSession=%q, want empty", ar.ActiveSessions, ar.RootSession)
	}
}

// TestResumeParentNotHijackedBySubagentPrompt verifies Pass 2 P0-1:
// KindResume("conv-parent") sets RootSession when ActiveSessions is empty, so
// a subsequent subagent KindPrompt("conv-child") cannot hijack RootSession or
// overwrite rec.Session, and KindCompleted("conv-child") keeps the window working.
func TestResumeParentNotHijackedBySubagentPrompt(t *testing.T) {
	procs := []fakeProc{
		{pid: 100, ppid: 1, comm: "bash", start: 10},
		{pid: 101, ppid: 100, comm: "agy", ticks: 50, start: 11},
	}
	w, run, _, clk, _ := newWatcherFixture(t, procs)
	run.Match["list-windows"] = tmuxOutput([4]string{"agy", "101", "agy", fmt.Sprint(clk.now().Unix())})
	w.Refresh(context.Background())

	if !w.RecordHookSession("agy", KindResume, "conv-parent", clk.now()) {
		t.Fatal("parent resume should transition")
	}
	w.RecordSession("agy", "101:11", "conv-parent")

	// Subagent fires KindPrompt while conv-parent is already active.
	w.RecordHookSession("agy", KindPrompt, "conv-child", clk.now().Add(time.Second))
	w.RecordSession("agy", "101:11", "conv-child")

	// Subagent completes: must NOT hijack RootSession or idle the window.
	if w.RecordHookSession("agy", KindCompleted, "conv-child", clk.now().Add(2*time.Second)) {
		t.Fatal("subagent completion should return false while conv-parent is active")
	}
	if st, ok := w.WindowAgent("agy"); !ok || st != StateWorking {
		t.Fatalf("state after subagent stop = %q (ok=%v), want working", st, ok)
	}
	w.mu.Lock()
	rec := w.hooks["agy"]
	w.mu.Unlock()
	if rec.RootSession != "conv-parent" || rec.Session != "conv-parent" || len(rec.ActiveSessions) != 1 {
		t.Fatalf("hookRecord = %+v, want RootSession=conv-parent Session=conv-parent len(ActiveSessions)=1", rec)
	}

	// Parent completes: transitions cleanly to idle.
	if !w.RecordHookSession("agy", KindCompleted, "conv-parent", clk.now().Add(3*time.Second)) {
		t.Fatal("parent completion should return true")
	}
	if st, ok := w.WindowAgent("agy"); !ok || st != StateIdle {
		t.Fatalf("state after parent stop = %q (ok=%v), want idle", st, ok)
	}
}

// TestSessionSwitchAfterEscClearsStaleRootSession verifies Pass 2 P0-2:
// interrupting sess-1 with Esc (no Stop) followed by either KindSessionEnd("sess-1")
// or KindSessionStart("sess-2") clears the stale RootSession so sess-2 can
// start and complete cleanly.
func TestSessionSwitchAfterEscClearsStaleRootSession(t *testing.T) {
	for _, switchKind := range []string{KindSessionEnd, KindSessionStart} {
		t.Run(switchKind, func(t *testing.T) {
			procs := []fakeProc{
				{pid: 100, ppid: 1, comm: "bash", start: 10},
				{pid: 101, ppid: 100, comm: "claude", ticks: 50, start: 11},
			}
			w, run, _, clk, _ := newWatcherFixture(t, procs)
			run.Match["list-windows"] = tmuxOutput([4]string{"claude", "101", "claude", fmt.Sprint(clk.now().Unix())})
			w.Refresh(context.Background())

			// sess-1 starts and is interrupted with Esc (no KindCompleted).
			w.RecordHookSession("claude", KindPrompt, "sess-1", clk.now())
			w.RecordSession("claude", "101:11", "sess-1")
			if st, _ := w.WindowAgent("claude"); st != StateWorking {
				t.Fatalf("after sess-1 prompt: %q, want working", st)
			}

			// Switch session via SessionEnd("sess-1") or SessionStart("sess-2").
			if switchKind == KindSessionEnd {
				if !w.RecordHookSession("claude", KindSessionEnd, "sess-1", clk.now().Add(time.Second)) {
					t.Fatal("KindSessionEnd(sess-1) should clear root session and return true")
				}
			} else {
				if !w.RecordHookSession("claude", KindSessionStart, "sess-2", clk.now().Add(time.Second)) {
					t.Fatal("KindSessionStart(sess-2) should clear stale sessions and return true")
				}
				w.RecordSession("claude", "101:11", "sess-2")
			}
			if st, _ := w.WindowAgent("claude"); st != StateIdle {
				t.Fatalf("after %s: %q, want idle", switchKind, st)
			}

			// New session sess-2 prompts and completes cleanly.
			w.RecordHookSession("claude", KindPrompt, "sess-2", clk.now().Add(2*time.Second))
			w.RecordSession("claude", "101:11", "sess-2")
			if st, _ := w.WindowAgent("claude"); st != StateWorking {
				t.Fatalf("after sess-2 prompt: %q, want working", st)
			}
			if !w.RecordHookSession("claude", KindCompleted, "sess-2", clk.now().Add(3*time.Second)) {
				t.Fatal("KindCompleted(sess-2) should return true and transition to idle")
			}
			if st, _ := w.WindowAgent("claude"); st != StateIdle {
				t.Fatalf("after sess-2 completed: %q, want idle", st)
			}
			w.mu.Lock()
			gotSess := w.hooks["claude"].Session
			w.mu.Unlock()
			if gotSess != "sess-2" {
				t.Fatalf("window Session = %q, want sess-2", gotSess)
			}
		})
	}
}

// TestSubagentNeedsInputRestoresWorkingOnSubagentComplete verifies Pass 2 P2-1:
// when a subagent fires KindNeedsInput and then KindCompleted without a
// KindResume hook while conv-parent is still active, both windowed and
// windowless records restore working instead of sticking in needs_input.
func TestSubagentNeedsInputRestoresWorkingOnSubagentComplete(t *testing.T) {
	// 1. Standalone tmux window.
	procs := []fakeProc{
		{pid: 100, ppid: 1, comm: "bash", start: 10},
		{pid: 101, ppid: 100, comm: "agy", ticks: 50, start: 11},
	}
	w, run, _, clk, _ := newWatcherFixture(t, procs)
	run.Match["list-windows"] = tmuxOutput([4]string{"agy", "101", "agy", fmt.Sprint(clk.now().Unix())})
	ctx := context.Background()
	w.Refresh(ctx)

	w.RecordHookSession("agy", KindPrompt, "conv-parent", clk.now())
	w.RecordHookSession("agy", KindNeedsInput, "conv-child", clk.now().Add(time.Second))
	w.Refresh(ctx)
	if st, _ := w.WindowAgent("agy"); st != StateNeedsInput {
		t.Fatalf("window state after needs_input = %q, want needs_input", st)
	}
	if w.RecordHookSession("agy", KindCompleted, "conv-child", clk.now().Add(2*time.Second)) {
		t.Fatal("subagent completion should return false while conv-parent is active")
	}
	if st, _ := w.WindowAgent("agy"); st != StateWorking {
		t.Fatalf("window state after subagent stop from needs_input = %q, want working", st)
	}
	w.Refresh(ctx)
	if st, _ := w.WindowAgent("agy"); st != StateWorking {
		t.Fatalf("window state after Refresh = %q, want working", st)
	}

	// 2. Windowless standalone agent record.
	w2, _, _, clk2, _ := newWatcherFixture(t, desktop)
	w2.RecordAgentHook(AgentHook{Agent: "agy", Kind: KindPrompt, Proc: desktopID, SessionID: "conv-parent"}, clk2.now())
	w2.RecordAgentHook(AgentHook{Agent: "agy", Kind: KindNeedsInput, Proc: desktopID, SessionID: "conv-child"}, clk2.now().Add(time.Second))
	if got := agentsOf(t, w2)[w2.WireID(desktopID)]; got != StateNeedsInput {
		t.Fatalf("windowless state after needs_input = %q, want needs_input", got)
	}
	if w2.RecordAgentHook(AgentHook{Agent: "agy", Kind: KindCompleted, Proc: desktopID, SessionID: "conv-child"}, clk2.now().Add(2*time.Second)) {
		t.Fatal("windowless subagent completion should return false while conv-parent is active")
	}
	if got := agentsOf(t, w2)[w2.WireID(desktopID)]; got != StateWorking {
		t.Fatalf("windowless state after subagent stop from needs_input = %q, want working", got)
	}
}
