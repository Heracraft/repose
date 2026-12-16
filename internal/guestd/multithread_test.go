package guestd

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	"github.com/heracraft/repose/internal/guestd/hooks"
	"github.com/heracraft/repose/internal/guestd/relay"
	"github.com/heracraft/repose/internal/guestd/sample"
	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// TestWorkspaceOnAgentHookSuppressedAndTmuxSubagentTracking verifies DECISIONS
// I-2584 end-to-end on guestd.Server:
//   - Workspace-owned shared agy daemon hooks skip RecordAgentHook and skip
//     relaying raw AgentEvent, leaving all 4 working Workspace threads intact.
//   - Independent windowless Claude Desktop hooks still record and relay.
//   - A subagent completing inside tmux window "agy" while conv-parent is
//     active keeps the window working and suppresses a false completed event;
//     conv-parent completing transitions to idle and emits the event.
func TestWorkspaceOnAgentHookSuppressedAndTmuxSubagentTracking(t *testing.T) {
	h := newHarness(t, func(h *harness) {
		mustMkdir(t, filepath.Dir(h.paths.ProjectJSON()))
		mustWrite(t, h.paths.ProjectJSON(), `{"slug":"demo"}`)
		h.runner.Match["list-windows"] = sysdep.RunResult{Stdout: []byte("agy\t200\tagy\t1700000000\t%1\t@1\t0\t/home/dev/demo\n")}
		h.runner.Match["list-clients"] = sysdep.RunResult{Stdout: []byte("1\t1700000000\n")}
		// Fake /proc entries:
		//   200: tmux agy window
		//   400: repose-workspace (fake trusted exe via symlink to /usr/bin/true won't work unless root, so we test via relay directly)
		//   500: shared agy ACP daemon under 400
		//   600: independent Claude Desktop under 1
		writeFakeProc(t, h.paths, 200, 1, "agy")
		writeFakeProc(t, h.paths, 400, 1, "repose-workspace")
		writeFakeProc(t, h.paths, 500, 400, "agy")
		writeFakeProc(t, h.paths, 501, 500, "repose-mcp")
		writeFakeProc(t, h.paths, 502, 500, "repose-mcp")
		writeFakeProc(t, h.paths, 600, 1, "claude")
		h.verifyWorkspaceCaller = func(pid int) bool { return pid == 400 }
	})

	tok1 := strings.Repeat("1", 64)
	tok2 := strings.Repeat("2", 64)
	if err := h.srv.relay.SyncWorkspace(400, relay.WorkspaceSyncRequest{
		DaemonPIDs: []relay.WorkspaceDaemonPID{{PID: 500, Agent: "agy"}},
		Peers: []relay.WorkspacePeer{
			{ID: "ws-1", ThreadID: "thr-1", Name: "t1", Agent: "agy", State: sample.StateWorking, Token: tok1},
			{ID: "ws-2", ThreadID: "thr-2", Name: "t2", Agent: "agy", State: sample.StateWorking, Token: tok2},
			{ID: "ws-3", ThreadID: "thr-3", Name: "t3", Agent: "agy", State: sample.StateWorking},
			{ID: "ws-4", ThreadID: "thr-4", Name: "t4", Agent: "agy", State: sample.StateWorking},
		},
	}); err != nil {
		t.Fatalf("SyncWorkspace: %v", err)
	}

	// Two subagents on the shared Workspace agy daemon emit completed hooks:
	// must NOT enter w.agents and must NOT emit raw AgentEvent.
	h.srv.onAgentHook(hooks.AgentHook{Agent: "agy", Kind: sample.KindCompleted, Proc: "500:100", SessionID: "sub-1", Summary: "sub1 done"})
	h.srv.onAgentHook(hooks.AgentHook{Agent: "agy", Kind: sample.KindCompleted, Proc: "500:100", SessionID: "sub-2", Summary: "sub2 done"})

	// Independent Claude Desktop emits completed: MUST still relay with its agent_id.
	h.srv.onAgentHook(hooks.AgentHook{Agent: "claude", Kind: sample.KindCompleted, Proc: "600:100", SessionID: "desk-1", Summary: "desktop done"})

	ev := h.waitForNotify(t, "desktop AgentEvent", func(n *guestdv1.Notify) bool {
		ae := n.GetAgentEvent()
		return ae != nil && ae.GetSummary() == "desktop done"
	}).GetAgentEvent()
	if ev.GetAgent() != "claude" || ev.GetAgentId() != h.srv.watcher.WireID("600:100") {
		t.Fatalf("unexpected desktop event: %+v", ev)
	}
	for _, n := range h.seen() {
		if ae := n.GetAgentEvent(); ae != nil && (ae.GetSummary() == "sub1 done" || ae.GetSummary() == "sub2 done") {
			t.Fatalf("Workspace-owned raw AgentEvent leaked: %+v", ae)
		}
	}

	// Sample must report all 4 working Workspace agy threads and NOT the raw 500:100 daemon.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h.srv.watcher.Refresh(ctx)
	resp, err := h.client.Do(ctx, &guestdv1.Request{Req: &guestdv1.Request_Sample{Sample: &guestdv1.Sample{}}})
	if err != nil || !resp.GetOk() {
		t.Fatalf("Sample: %v %+v", err, resp.GetError())
	}
	workingWS := 0
	for _, a := range resp.GetSample().GetSignals().GetAgents() {
		if a.GetAgentId() == h.srv.watcher.WireID("500:100") {
			t.Fatalf("raw Workspace daemon 500:100 appeared in Sample: %+v", a)
		}
		if a.GetAgent() == "agy" && a.GetTmuxWindow() == "" && a.GetState() == sample.StateWorking {
			workingWS++
		}
	}
	if workingWS != 4 {
		t.Fatalf("working Workspace agy threads = %d, want 4", workingWS)
	}

	// Standalone tmux "agy" window: conv-parent starts, conv-child completes ->
	// window stays working and emits NO false completed AgentEvent.
	h.srv.onHook("agy", "agy", hooks.KindPrompt, "", "conv-parent")
	h.srv.onHook("agy", "agy", sample.KindCompleted, "child finished", "conv-child")
	if st, ok := h.srv.watcher.WindowAgent("agy"); !ok || st != sample.StateWorking {
		t.Fatalf("tmux agy state after subagent stop = %q (ok=%v), want working", st, ok)
	}

	// Now conv-parent completes -> window transitions to idle and emits AgentEvent.
	h.srv.onHook("agy", "agy", sample.KindCompleted, "parent finished", "conv-parent")
	if st, ok := h.srv.watcher.WindowAgent("agy"); !ok || st != sample.StateIdle {
		t.Fatalf("tmux agy state after parent stop = %q (ok=%v), want idle", st, ok)
	}
	h.waitForNotify(t, "parent AgentEvent", func(n *guestdv1.Notify) bool {
		ae := n.GetAgentEvent()
		return ae != nil && ae.GetTmuxWindow() == "agy" && ae.GetSummary() == "parent finished"
	})
	for _, n := range h.seen() {
		if ae := n.GetAgentEvent(); ae != nil && ae.GetSummary() == "child finished" {
			t.Fatalf("suppressed subagent completed event leaked: %+v", ae)
		}
	}

	// Pass 2 P0-2: interrupted Esc on sess-1 cleared by SessionEnd("sess-1")
	// without emitting an AgentEvent, so sess-2 starts and completes cleanly.
	if !h.srv.onHook("agy", "agy", hooks.KindPrompt, "", "sess-1") {
		t.Fatal("sess-1 prompt should return true")
	}
	if !h.srv.onHook("agy", "agy", hooks.KindSessionEnd, "", "sess-1") {
		t.Fatal("sess-1 session_end should clear root session and return true")
	}
	if st, ok := h.srv.watcher.WindowAgent("agy"); !ok || st != sample.StateIdle {
		t.Fatalf("tmux agy state after sess-1 session_end = %q (ok=%v), want idle", st, ok)
	}
	h.srv.onHook("agy", "agy", hooks.KindPrompt, "", "sess-2")
	if !h.srv.onHook("agy", "agy", sample.KindCompleted, "sess-2 done", "sess-2") {
		t.Fatal("sess-2 completed should return true")
	}
	h.waitForNotify(t, "sess-2 AgentEvent", func(n *guestdv1.Notify) bool {
		ae := n.GetAgentEvent()
		return ae != nil && ae.GetTmuxWindow() == "agy" && ae.GetSummary() == "sess-2 done"
	})
	for _, n := range h.seen() {
		if ae := n.GetAgentEvent(); ae != nil && ae.GetKind() == hooks.KindSessionEnd {
			t.Fatalf("session_end leaked as AgentEvent: %+v", ae)
		}
	}

	// Pass 2 P1-2: Workspace peer relay delivery emits agent_prompted with
	// WireID("ws:thr-1") matching ^a[0-9a-f]{16}$ (never raw "ws-1" or "").
	waitDone := make(chan struct{})
	go func() {
		defer close(waitDone)
		_, _ = h.srv.relay.WaitAs(ctx, relay.Caller{PID: 501, Token: tok1}, relay.WaitRequest{TimeoutS: 3})
	}()
	time.Sleep(40 * time.Millisecond)
	if _, err := h.srv.relay.SendAs(ctx, relay.Caller{PID: 502, Token: tok2}, relay.SendRequest{To: "t1", Text: "ping"}); err != nil {
		t.Fatalf("SendAs t2->t1: %v", err)
	}
	<-waitDone
	prompted := h.waitForNotify(t, "Workspace agent_prompted", func(n *guestdv1.Notify) bool {
		ae := n.GetAgentEvent()
		return ae != nil && ae.GetKind() == sample.KindAgentPrompted
	}).GetAgentEvent()
	wantID := h.srv.watcher.WireID("ws:thr-1")
	if prompted.GetAgentId() != wantID || !regexp.MustCompile(`^a[0-9a-f]{16}$`).MatchString(prompted.GetAgentId()) {
		t.Fatalf("Workspace agent_prompted AgentId = %q, want %q", prompted.GetAgentId(), wantID)
	}

	// Kill repose-workspace (remove /proc/400) -> next Sample has 0 Workspace peers.
	if err := os.RemoveAll(h.paths.ProcPID("400")); err != nil {
		t.Fatal(err)
	}
	resp, err = h.client.Do(ctx, &guestdv1.Request{Req: &guestdv1.Request_Sample{Sample: &guestdv1.Sample{}}})
	if err != nil || !resp.GetOk() {
		t.Fatalf("Sample after SIGKILL: %v %+v", err, resp.GetError())
	}
	for _, a := range resp.GetSample().GetSignals().GetAgents() {
		if a.GetAgent() == "agy" && a.GetTmuxWindow() == "" {
			t.Fatalf("stale Workspace peer survived SIGKILL: %+v", a)
		}
	}
}
