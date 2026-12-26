package workspace

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/guestd/relay"
)

// Real guestd's relayAnswer returns HTTP 409 Conflict with {"code":"not_found"}
// (not HTTP 404) when a Workspace thread is missing from guestd's peer table.
// Verify sendTurnEvent re-syncs and retries on 409 not_found, and drops a
// settled thread's notice instead of looping forever.
func TestSendTurnEventHandlesGuestd409NotFoundResyncAndSettledCleanup(t *testing.T) {
	b := newHeldBench(t)
	runDir := filepath.Dir(b.cfg.HoldDir)
	_ = os.MkdirAll(runDir, 0o700)

	sock := filepath.Join(runDir, "hooks-409.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var (
		mu       sync.Mutex
		syncs    int
		turnHits int
		known    = map[string]bool{}
	)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /relay/workspace/sync", func(w http.ResponseWriter, r *http.Request) {
		var req relay.WorkspaceSyncRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		syncs++
		known = map[string]bool{}
		for _, p := range req.Peers {
			known[p.ThreadID] = true
		}
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	mux.HandleFunc("POST /relay/workspace/turn", func(w http.ResponseWriter, r *http.Request) {
		var ev relay.WorkspaceTurnEvent
		_ = json.NewDecoder(r.Body).Decode(&ev)
		mu.Lock()
		turnHits++
		ok := known[ev.ThreadID]
		mu.Unlock()
		if !ok {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"code":"not_found","message":"workspace thread is not registered"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	httpSrv := &http.Server{Handler: mux}
	go func() { _ = httpSrv.Serve(ln) }()
	t.Cleanup(func() {
		_ = httpSrv.Close()
		_ = os.Remove(sock)
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := b.daemonWithRelay(ctx, sock, filepath.Join(runDir, "relay-409.sock"))
	defer s.Close()

	// 1. Active thread whose peer table was dropped by a guestd restart:
	// first POST /turn returns 409 {"code":"not_found"}, bridge re-syncs and retries -> 200 OK.
	tid := b.thread(s, AccessFull, "")
	b.until("initial sync registers thread", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return known[tid]
	})

	// Simulate guestd restart wiping its in-memory peer table while bridge still thinks tid is synced.
	mu.Lock()
	known = map[string]bool{}
	syncsBefore := syncs
	mu.Unlock()

	s.runner.savePendingTurnNotice(s.fleet.LocalSlug(), tid, "turn-resync-1", "completed", "idle", "done")
	if !s.relayBridge.sendTurnEvent(ctx, turnEvItem{
		noticeID: "turn-resync-1",
		ev:       relay.WorkspaceTurnEvent{ThreadID: tid, Kind: "completed", State: "idle", Summary: "done"},
	}) {
		t.Fatal("expected sendTurnEvent to recover from 409 not_found via re-sync")
	}
	mu.Lock()
	syncsAfter := syncs
	mu.Unlock()
	if syncsAfter <= syncsBefore {
		t.Fatalf("expected re-sync after 409 not_found: before=%d after=%d", syncsBefore, syncsAfter)
	}
	if left := s.runner.held.listNotices(); len(left) != 0 {
		t.Fatalf("expected pending notice removed after retry, got %d", len(left))
	}

	// 2. Settled/deleted thread: 409 not_found persists after re-sync -> notice is cleaned up.
	settledID := "thr-settled-missing"
	s.runner.savePendingTurnNotice(s.fleet.LocalSlug(), settledID, "turn-settled-1", "completed", "idle", "done")
	if !s.relayBridge.sendTurnEvent(ctx, turnEvItem{
		noticeID: "turn-settled-1",
		ev:       relay.WorkspaceTurnEvent{ThreadID: settledID, Kind: "completed", State: "idle", Summary: "done"},
	}) {
		t.Fatal("expected settled thread 409 not_found to drop notice and return true")
	}
	if left := s.runner.held.listNotices(); len(left) != 0 {
		t.Fatalf("expected settled notice cleaned up, got %d", len(left))
	}
}

// When guestd rejects /relay/workspace/sync (e.g. 409 no_sender), retrying N
// pending notices on disk must NOT multiply into N syncs + N turns per pass.
func TestNoticeRetryDoesNotAmplifyRejectedSyncs(t *testing.T) {
	b := newHeldBench(t)
	runDir := filepath.Dir(b.cfg.HoldDir)
	_ = os.MkdirAll(runDir, 0o700)

	sock := filepath.Join(runDir, "hooks-reject.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var (
		mu       sync.Mutex
		syncHits int
		turnHits int
	)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /relay/workspace/sync", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		syncHits++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"code":"no_sender","message":"only repose-workspace may register workspace threads"}`))
	})
	mux.HandleFunc("POST /relay/workspace/turn", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		turnHits++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"code":"no_sender","message":"only repose-workspace may report workspace turn events"}`))
	})
	httpSrv := &http.Server{Handler: mux}
	go func() { _ = httpSrv.Serve(ln) }()
	t.Cleanup(func() {
		_ = httpSrv.Close()
		_ = os.Remove(sock)
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := b.daemonWithRelay(ctx, sock, filepath.Join(runDir, "relay-reject.sock"))
	defer s.Close()

	// Seed 5 pending notices on tmpfs and trigger one retry cycle.
	local := s.fleet.LocalSlug()
	for i := range 5 {
		tid := b.thread(s, AccessFull, "")
		s.runner.savePendingTurnNotice(local, tid, "turn-reject-"+string(rune('a'+i)), "completed", "idle", "done")
	}
	mu.Lock()
	syncBefore := syncHits
	turnBefore := turnHits
	mu.Unlock()

	s.relayBridge.scheduleNoticeRetry()
	time.Sleep(450 * time.Millisecond)

	mu.Lock()
	syncDelta := syncHits - syncBefore
	turnDelta := turnHits - turnBefore
	mu.Unlock()

	// Before the fix, 5 notices triggered 5 syncs + 5 turns on EVERY retry tick.
	// Now a failed sync aborts the pass immediately with 0 /turn calls and backs off.
	if turnDelta != 0 {
		t.Fatalf("expected 0 /turn calls when /sync is rejected, got %d", turnDelta)
	}
	if syncDelta > 3 {
		t.Fatalf("expected bounded backed-off sync attempts (<=3 in 450ms), got %d", syncDelta)
	}
}
