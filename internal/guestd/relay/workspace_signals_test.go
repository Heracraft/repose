package relay

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/guestd/sample"
)

// TestWorkspaceSignalsAndSIGKILLReap verifies DECISIONS I-2584:
//   - WorkspaceSignals exposes live Workspace threads and owned PIDs.
//   - IsWorkspaceOwnedProc / IsWorkspaceOwnedPID identify repose-workspace,
//     shared harness daemons, and descendant subprocesses via /proc/<pid>/stat
//     only, without falsely matching unrelated processes.
//   - When repose-workspace dies (SIGKILL) or its PID is reused, WorkspaceSignals
//     and IsWorkspaceOwnedPID immediately reap stale peers (zero stuck working).
func TestWorkspaceSignalsAndSIGKILLReap(t *testing.T) {
	procDir := procTree(t, map[int]proc{
		400: {comm: "repose-workspace", ppid: 1},
		500: {comm: "agy", ppid: 400},
		505: {comm: "repose-hook", ppid: 500},
		600: {comm: "claude", ppid: 1},
	})

	now := time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)
	rl := New(Config{
		Source:                &fakeSource{},
		ProcRoot:              procDir,
		Now:                   func() time.Time { return now },
		VerifyWorkspaceCaller: func(pid int) bool { return pid == 400 },
	})

	if err := rl.SyncWorkspace(400, WorkspaceSyncRequest{
		DaemonPIDs: []WorkspaceDaemonPID{{PID: 500, Agent: "agy"}},
		Peers: []WorkspacePeer{
			{ID: "ws-1", ThreadID: "thr-1", Name: "t1", Agent: "agy", State: sample.StateWorking},
			{ID: "ws-2", ThreadID: "thr-2", Name: "t2", Agent: "agy", State: sample.StateWorking},
			{ID: "ws-3", ThreadID: "thr-3", Name: "t3", Agent: "agy", State: sample.StateWorking},
			{ID: "ws-4", ThreadID: "thr-4", Name: "t4", Agent: "agy", State: sample.StateWorking},
		},
	}); err != nil {
		t.Fatalf("SyncWorkspace: %v", err)
	}

	peers, owned := rl.WorkspaceSignals()
	if len(peers) != 4 {
		t.Fatalf("WorkspaceSignals peers = %d, want 4", len(peers))
	}
	if !owned[400] || !owned[500] {
		t.Fatalf("ownedPIDs = %v, want 400 and 500", owned)
	}
	if !rl.IsWorkspaceOwnedPID(400) || !rl.IsWorkspaceOwnedPID(500) || !rl.IsWorkspaceOwnedPID(505) {
		t.Fatal("expected Workspace pid 400, daemon 500, and child 505 to be Workspace-owned")
	}
	if !rl.IsWorkspaceOwnedProc(pk(500)) || !rl.IsWorkspaceOwnedProc(pk(505)) {
		t.Fatal("expected IsWorkspaceOwnedProc true for daemon 500 and child 505")
	}
	if rl.IsWorkspaceOwnedPID(600) || rl.IsWorkspaceOwnedProc(pk(600)) {
		t.Fatal("independent pid 600 must not be Workspace-owned")
	}

	// Simulate SIGKILL on repose-workspace: /proc/400 disappears.
	if err := os.RemoveAll(filepath.Join(procDir, "400")); err != nil {
		t.Fatalf("remove fake proc 400: %v", err)
	}
	peers, owned = rl.WorkspaceSignals()
	if len(peers) != 0 || len(owned) != 0 {
		t.Fatalf("after SIGKILL: peers=%v owned=%v, want both empty", peers, owned)
	}
	if rl.IsWorkspaceOwnedPID(500) {
		t.Fatal("after SIGKILL, IsWorkspaceOwnedPID(500) should be false")
	}

	// Re-register with pid 400, then simulate PID reuse (different start time).
	writeProcStat := func(pid int, comm string, ppid int, start string) {
		t.Helper()
		dir := filepath.Join(procDir, strconvItoa(pid))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		stat := strconvItoa(pid) + " (" + comm + ") S " + strconvItoa(ppid) + " 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 " + start + " 0 0\n"
		if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeProcStat(400, "repose-workspace", 1, "5555")
	if err := rl.SyncWorkspace(400, WorkspaceSyncRequest{
		Peers: []WorkspacePeer{{ID: "ws-1", ThreadID: "thr-1", Name: "t1", Agent: "agy", State: sample.StateWorking}},
	}); err != nil {
		t.Fatalf("re-SyncWorkspace: %v", err)
	}
	if p, _ := rl.WorkspaceSignals(); len(p) != 1 {
		t.Fatalf("expected 1 peer before reuse, got %d", len(p))
	}
	writeProcStat(400, "other-daemon", 1, "9999")
	if p, o := rl.WorkspaceSignals(); len(p) != 0 || len(o) != 0 {
		t.Fatalf("after PID reuse: peers=%v owned=%v, want empty", p, o)
	}
}

// TestRelayEmitAgentIDForTmuxVsWorkspace verifies Pass 2 P1-2:
//   - Real tmux/herdr windows emit agent_prompted with agentID == "" (so
//     control-plane hookStates tracks them under tmux_window, I-2026).
//   - Workspace peers emit agentID == "ws:"+ThreadID (which guestd hashes
//     through WireID to ^a[0-9a-f]{16}$ so hostd cleanAgentID preserves it and
//     hookStates excludes it from same-named tmux windows).
//   - Windowless registry agents keep their opaque WireID (to.ID).
func TestRelayEmitAgentIDForTmuxVsWorkspace(t *testing.T) {
	type emitted struct{ agent, window, agentID, summary string }
	var got []emitted
	rl := New(Config{
		Source: &fakeSource{},
		Emit: func(agent, window, agentID, summary string) {
			got = append(got, emitted{agent, window, agentID, summary})
		},
	})

	rl.emit(sample.RelayAgent{Agent: "agy", Window: "agy", ID: "a1111111111111111", Terminal: "tmux"}, "claude")
	rl.emit(sample.RelayAgent{Agent: "agy", ThreadID: "thr-1", ID: "ws-thr-1", Terminal: TerminalWorkspace}, "claude")
	rl.emit(sample.RelayAgent{Agent: "claude", ID: "a2222222222222222", Terminal: "none"}, "codex")

	want := []emitted{
		{agent: "agy", window: "agy", agentID: "", summary: "claude"},
		{agent: "agy", window: "agy", agentID: "ws:thr-1", summary: "claude"},
		{agent: "claude", window: "claude", agentID: "a2222222222222222", summary: "codex"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("emit[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func strconvItoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
