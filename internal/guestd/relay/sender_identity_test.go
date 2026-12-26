package relay

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/guestd/sample"
)

func writeFakeProcEntry(t *testing.T, procRoot string, pid int, comm string, ppid int, start, cgroup string) {
	t.Helper()
	dir := filepath.Join(procRoot, strconv.Itoa(pid))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	stat := strconv.Itoa(pid) + " (" + comm + ") S " + strconv.Itoa(ppid) +
		" 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 " + start + " 0 0\n"
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644); err != nil {
		t.Fatal(err)
	}
	if cgroup != "" {
		if err := os.WriteFile(filepath.Join(dir, "cgroup"), []byte(cgroup), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestOnlyWorkspaceMainPIDMayRegisterAndReportTurns verifies DECISIONS I-2736:
// a second repose-workspace process inside the same unit is refused (and cached
// for wsOtherFor), systemd's MainPID is accepted and cached, a restarted unit's
// new MainPID takes over cleanly, and a systemd lookup error keeps the existing
// daemon while rejecting a stranger.
func TestOnlyWorkspaceMainPIDMayRegisterAndReportTurns(t *testing.T) {
	procRoot := t.TempDir()
	writeFakeProcEntry(t, procRoot, 400, "repose-workspace", 1, "1000", "0::/system.slice/repose-workspace.service\n")
	writeFakeProcEntry(t, procRoot, 401, "repose-workspace", 400, "1050", "0::/system.slice/repose-workspace.service\n")
	writeFakeProcEntry(t, procRoot, 402, "repose-workspace", 1, "2000", "0::/system.slice/repose-workspace.service\n")

	var mainPID atomic.Int64
	mainPID.Store(400)
	var mainErr atomic.Bool
	var lookups atomic.Int32
	now := time.Date(2026, 12, 25, 7, 0, 0, 0, time.UTC)
	var mu sync.Mutex

	var logs bytes.Buffer
	rl := New(Config{
		Source:                &fakeSource{},
		ProcRoot:              procRoot,
		Now:                   func() time.Time { mu.Lock(); defer mu.Unlock(); return now },
		Log:                   slog.New(slog.NewTextHandler(&logs, nil)),
		VerifyWorkspaceCaller: func(int) bool { return true },
		WorkspaceMainPID: func(context.Context) (int, error) {
			lookups.Add(1)
			if mainErr.Load() {
				return 0, errors.New("systemd unavailable")
			}
			return int(mainPID.Load()), nil
		},
	})

	req := WorkspaceSyncRequest{
		Peers: []WorkspacePeer{{ID: "ws-1", ThreadID: "thr-1", Name: "one", Agent: "claude", State: sample.StateIdle}},
	}

	// MainPID 400 is accepted and cached.
	if err := rl.SyncWorkspace(400, req); err != nil {
		t.Fatalf("main pid 400 sync failed: %v", err)
	}
	if err := rl.SyncWorkspace(400, req); err != nil {
		t.Fatalf("main pid 400 second sync failed: %v", err)
	}
	if got := lookups.Load(); got != 1 {
		t.Fatalf("main pid lookups = %d, want 1 (cached)", got)
	}

	// Second daemon 401 is rejected on sync and turn, and cached for wsOtherFor.
	if err := rl.SyncWorkspace(401, req); err == nil {
		t.Fatal("second daemon 401 sync succeeded, want refusal")
	}
	if err := rl.ObserveWorkspaceTurn(401, WorkspaceTurnEvent{ThreadID: "thr-1", Kind: "completed", State: sample.StateIdle}); err == nil {
		t.Fatal("second daemon 401 turn succeeded, want refusal")
	}
	if got := lookups.Load(); got != 2 {
		t.Fatalf("after second daemon refusal+turn, lookups = %d, want 2 (cached)", got)
	}
	if !strings.Contains(logs.String(), "code=second_daemon") {
		t.Fatalf("expected code=second_daemon warning in logs, got %q", logs.String())
	}

	// After wsOtherFor expires, a systemd error keeps the registered daemon (400)
	// and still rejects the stranger (401).
	mu.Lock()
	now = now.Add(wsOtherFor + time.Second)
	mu.Unlock()
	mainErr.Store(true)
	if err := rl.SyncWorkspace(401, req); err == nil {
		t.Fatal("second daemon 401 should stay refused when systemd lookup errors")
	}
	if err := rl.SyncWorkspace(400, req); err != nil {
		t.Fatalf("already-registered daemon 400 should stay accepted: %v", err)
	}

	// After unit restart, new MainPID 402 is accepted cleanly.
	mainErr.Store(false)
	mainPID.Store(402)
	if err := rl.SyncWorkspace(402, req); err != nil {
		t.Fatalf("restarted main pid 402 sync failed: %v", err)
	}
}

// TestSpawnGenPreservationDoesNotSurviveDaemonRestart verifies DECISIONS I-2736
// (ghost scenario): an in-flight sync from the same daemon keeps a peer spawned
// at a newer generation, while a restarted daemon's sync replaces the old list
// so deleted threads do not linger.
func TestSpawnGenPreservationDoesNotSurviveDaemonRestart(t *testing.T) {
	procRoot := t.TempDir()
	writeFakeProcEntry(t, procRoot, 400, "repose-workspace", 1, "1000", "0::/system.slice/repose-workspace.service\n")
	writeFakeProcEntry(t, procRoot, 402, "repose-workspace", 1, "2000", "0::/system.slice/repose-workspace.service\n")

	rl := New(Config{
		Source:                &fakeSource{},
		ProcRoot:              procRoot,
		VerifyWorkspaceCaller: func(int) bool { return true },
	})

	if err := rl.SyncWorkspace(400, WorkspaceSyncRequest{
		SyncGen: 1,
		Peers: []WorkspacePeer{
			{ID: "ws-keep", ThreadID: "thr-keep", Name: "keep", Agent: "claude", State: sample.StateIdle},
		},
	}); err != nil {
		t.Fatal(err)
	}
	// Inject a peer spawned at generation 5 under daemon 400.
	rl.mu.Lock()
	rl.wsPeers["thr-ghost"] = WorkspacePeer{
		ID: "ws-ghost", ThreadID: "thr-ghost", Name: "ghost", Agent: "claude", State: sample.StateIdle, SpawnGen: 5,
	}
	rl.mu.Unlock()

	hasPeer := func(tid string) bool {
		peers, _ := rl.WorkspaceSignals()
		for _, p := range peers {
			if p.ThreadID == tid {
				return true
			}
		}
		return false
	}

	// Stale SyncGen=2 from the SAME daemon (400, start 1000) keeps thr-ghost.
	if err := rl.SyncWorkspace(400, WorkspaceSyncRequest{
		SyncGen: 2,
		Peers: []WorkspacePeer{
			{ID: "ws-keep", ThreadID: "thr-keep", Name: "keep", Agent: "claude", State: sample.StateIdle},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if !hasPeer("thr-ghost") {
		t.Fatal("same-daemon stale SyncGen dropped newly spawned peer")
	}

	// SyncGen=0 from a RESTARTED daemon (402, start 2000) drops thr-ghost.
	if err := rl.SyncWorkspace(402, WorkspaceSyncRequest{
		SyncGen: 0,
		Peers: []WorkspacePeer{
			{ID: "ws-keep", ThreadID: "thr-keep", Name: "keep", Agent: "claude", State: sample.StateIdle},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if hasPeer("thr-ghost") {
		t.Fatal("restarted daemon sync preserved deleted ghost peer across daemon restart")
	}
}

// TestCallerInWorkspaceUnitTriggersSyncOnStaleThreadList verifies DECISIONS
// I-2736: when a caller inside repose-workspace.service is missing from guestd's
// thread list (e.g. after guestd restarts), callerAgent pokes
// /api/v1/health?relay_sync=1 once and retries sender resolution; when recovery
// fails, it returns the Workspace-specific retryable refusal.
func TestCallerInWorkspaceUnitTriggersSyncOnStaleThreadList(t *testing.T) {
	procRoot := t.TempDir()
	writeFakeProcEntry(t, procRoot, 400, "repose-workspace", 1, "1000", "0::/system.slice/repose-workspace.service\n")
	writeFakeProcEntry(t, procRoot, 500, "claude", 400, "1010", "0::/system.slice/repose-workspace.service\n")
	writeFakeProcEntry(t, procRoot, 501, "repose-mcp", 500, "1020", "0::/system.slice/repose-workspace.service\n")

	tmp := t.TempDir()
	actSock := filepath.Join(tmp, "workspace.sock")
	cbSock := filepath.Join(tmp, "relay.sock")
	ln, err := net.Listen("unix", actSock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	var rl *Relay
	var gotQuery atomic.Value
	var doSync atomic.Bool
	doSync.Store(true)

	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery.Store(r.URL.RequestURI())
		if doSync.Load() {
			go func() {
				_ = rl.SyncWorkspace(400, WorkspaceSyncRequest{
					CallbackSocket: cbSock,
					Peers: []WorkspacePeer{{
						ID:         "ws-sender",
						ThreadID:   "thr-sender",
						Name:       "sender",
						Agent:      "claude",
						State:      sample.StateWorking,
						ActivePIDs: []int{500},
					}},
				})
			}()
		}
		w.WriteHeader(http.StatusOK)
	})}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	now := time.Date(2026, 12, 25, 7, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	rl = New(Config{
		Source:                  &fakeSource{},
		ProcRoot:                procRoot,
		Now:                     func() time.Time { mu.Lock(); defer mu.Unlock(); return now },
		AllowedWorkspaceSockDir: tmp,
		WorkspaceActivateSocket: actSock,
		VerifyWorkspaceCaller:   func(int) bool { return true },
	})

	// 1. Recovery succeeds: caller 501 (under claude 500) resolves to thr-sender.
	got, _, err := rl.callerAgent(context.Background(), Caller{PID: 501})
	if err != nil {
		t.Fatalf("callerAgent after recovery failed: %v", err)
	}
	if got == nil || got.ThreadID != "thr-sender" {
		t.Fatalf("callerAgent = %+v, want thr-sender", got)
	}
	if q, _ := gotQuery.Load().(string); q != wsHealthSync {
		t.Fatalf("health poke URI = %q, want %q", q, wsHealthSync)
	}

	// 2. When Workspace does not sync back, callerAgent gives the Workspace hint.
	doSync.Store(false)
	writeFakeProcEntry(t, procRoot, 600, "claude", 400, "1030", "0::/system.slice/repose-workspace.service\n")
	writeFakeProcEntry(t, procRoot, 601, "repose-mcp", 600, "1040", "0::/system.slice/repose-workspace.service\n")
	// Use a short context so recoverWorkspaceBridge fails promptly without waiting 2s.
	shortCtx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, _, err = rl.callerAgent(shortCtx, Caller{PID: 601})
	ref := AsRefusal(err)
	if ref == nil || ref.Code != CodeNoSender {
		t.Fatalf("expected CodeNoSender refusal, got %v", err)
	}
	if !strings.Contains(ref.Message, "which Workspace thread this agent runs") || !strings.Contains(ref.Hint, "try again") {
		t.Fatalf("unexpected refusal: msg=%q hint=%q", ref.Message, ref.Hint)
	}
}

// TestAskForThreadsOnlyPokesRunningWorkspace verifies DECISIONS I-2736: on
// guestd start, askForThreads fetches threads when repose-workspace.service
// already has a MainPID, and does not wake an idle-stopped service (MainPID 0).
func TestAskForThreadsOnlyPokesRunningWorkspace(t *testing.T) {
	tmp := t.TempDir()
	actSock := filepath.Join(tmp, "workspace.sock")
	ln, err := net.Listen("unix", actSock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	var pokes atomic.Int32
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		pokes.Add(1)
		w.WriteHeader(http.StatusOK)
	})}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	var mainPID atomic.Int64
	rl := New(Config{
		Source:                  &fakeSource{},
		ProcRoot:                t.TempDir(),
		WorkspaceActivateSocket: actSock,
		WorkspaceMainPID:        func(context.Context) (int, error) { return int(mainPID.Load()), nil },
	})

	// Idle-stopped (MainPID 0): must NOT poke.
	mainPID.Store(0)
	ctx0, cancel0 := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel0()
	rl.askForThreads(ctx0)
	if pokes.Load() != 0 {
		t.Fatalf("askForThreads poked stopped workspace %d times, want 0", pokes.Load())
	}

	// Running (MainPID 400): must poke once.
	mainPID.Store(400)
	ctx1, cancel1 := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel1()
	rl.askForThreads(ctx1)
	if pokes.Load() != 1 {
		t.Fatalf("askForThreads pokes = %d, want 1", pokes.Load())
	}
}

// TestCleanWorkspaceExeAllowsLiveSwappedBinary verifies DECISIONS I-2736:
// a running repose-workspace whose on-disk binary was atomically replaced
// during a live swap (leaving a single " (deleted)" suffix on /proc/<pid>/exe)
// resolves to its binary path while double-deleted or other binaries are refused.
func TestCleanWorkspaceExeAllowsLiveSwappedBinary(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"/usr/local/bin/repose-workspace", "/usr/local/bin/repose-workspace"},
		{"/usr/local/bin/repose-workspace (deleted)", "/usr/local/bin/repose-workspace"},
		{"/usr/local/bin/repose-workspace (deleted) (deleted)", ""},
		{"/usr/local/bin/other (deleted)", ""},
		{" (deleted)", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := cleanWorkspaceExe(tc.raw); got != tc.want {
			t.Errorf("cleanWorkspaceExe(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}
