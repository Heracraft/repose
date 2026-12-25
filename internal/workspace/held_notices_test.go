package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/guestd/relay"
)

type fakeGuestdRelay struct {
	sockPath string
	srv      *http.Server

	mu         sync.Mutex
	turnStatus int // 0 => 200
	syncs      int
	turns      []relay.WorkspaceTurnEvent
}

func startFakeGuestdRelay(t *testing.T, dir string) *fakeGuestdRelay {
	t.Helper()
	sock := filepath.Join(dir, "hooks.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeGuestdRelay{sockPath: sock}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /relay/workspace/sync", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.syncs++
		f.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("POST /relay/workspace/turn", func(w http.ResponseWriter, r *http.Request) {
		var ev relay.WorkspaceTurnEvent
		if err := json.NewDecoder(r.Body).Decode(&ev); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		st := f.turnStatus
		if st == 0 || (st >= 200 && st < 300) {
			f.turns = append(f.turns, ev)
		}
		f.mu.Unlock()
		if st != 0 && (st < 200 || st >= 300) {
			w.WriteHeader(st)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	f.srv = &http.Server{Handler: mux}
	go func() { _ = f.srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = f.srv.Close()
		_ = os.Remove(sock)
	})
	return f
}

func (f *fakeGuestdRelay) setTurnStatus(code int) {
	f.mu.Lock()
	f.turnStatus = code
	f.mu.Unlock()
}

func (f *fakeGuestdRelay) completedCount(threadID string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, ev := range f.turns {
		if ev.ThreadID == threadID && (ev.Kind == "completed" || ev.Kind == "error") {
			n++
		}
	}
	return n
}

func (b *heldBench) daemonWithRelay(ctx context.Context, hooksSock, relaySock string) *Server {
	cfg := b.cfg
	cfg.NoGuestdRelay = false
	cfg.RelayBridgeSocket = relaySock
	s := NewServer(cfg)
	s.hooksSocketPath = hooksSock
	s.runner.held.noScope = true
	s.runner.SetNotifyHooks(
		func(string, string, string, time.Duration) { b.finished.Add(1) },
		func(string, string, string, string) { b.asked.Add(1) })
	s.TakeOver()
	s.StartWatchers(ctx)
	return s
}

// Mode 1: SIGTERM cancels sigCtx while a held turn settles; Leave() must still
// deliver the turn_ended notice to guestd instead of dropping turnEvCh.
func TestHeldLeaveDrainsSettledTurnNoticeAfterCtxCancel(t *testing.T) {
	b := newHeldBench(t)
	runDir := filepath.Dir(b.cfg.HoldDir)
	_ = os.MkdirAll(runDir, 0o700)
	guestd := startFakeGuestdRelay(t, runDir)

	sigCtx, cancel := context.WithCancel(context.Background())
	s := b.daemonWithRelay(sigCtx, guestd.sockPath, filepath.Join(runDir, "relay1.sock"))
	defer s.Close()

	id := b.thread(s, AccessFull, "hello")
	b.until("first words", func() bool { return strings.Contains(b.see(s, id).Turns[0].AssistantMD, "one") })

	// Cancel sigCtx (simulating SIGTERM arriving) BEFORE the turn settles, then
	// let the turn complete and run Leave() as main.go does on restart.
	cancel()
	b.mark("go")
	b.mark("end")
	b.until("turn settled", func() bool { return !b.see(s, id).Turns[0].Streaming })

	s.Leave(3 * time.Second)

	if got := guestd.completedCount(id); got != 1 {
		t.Fatalf("expected 1 completed notice delivered across sigCtx cancel + Leave, got %d", got)
	}
	if left := s.runner.held.listNotices(); len(left) != 0 {
		t.Fatalf("expected notices dir clean after delivery, found %d", len(left))
	}
}

// Mode 2: A daemon dies (or guestd returns 403 unauthorized because /proc/<pid>/exe
// vanished mid-POST) after Streaming=false is flushed to disk. The replacement
// daemon must recover notices/<turn>.json on startup and deliver it once.
func TestHeldNoticeSurvivesUnauthorizedAndCrashAcrossReplacement(t *testing.T) {
	b := newHeldBench(t)
	runDir := filepath.Dir(b.cfg.HoldDir)
	_ = os.MkdirAll(runDir, 0o700)
	guestd := startFakeGuestdRelay(t, runDir)
	guestd.setTurnStatus(http.StatusForbidden) // simulate /proc/<pid>/exe vanished mid-POST

	ctx1, cancel1 := context.WithCancel(context.Background())
	s1 := b.daemonWithRelay(ctx1, guestd.sockPath, filepath.Join(runDir, "relay1.sock"))

	id := b.thread(s1, AccessFull, "hello")
	b.until("first words", func() bool { return strings.Contains(b.see(s1, id).Turns[0].AssistantMD, "one") })
	b.mark("go")
	b.mark("end")
	b.until("turn settled on disk", func() bool { return !b.see(s1, id).Turns[0].Streaming })

	// Wait briefly so daemon 1 has attempted POST /relay/workspace/turn and got 403.
	b.until("notice persisted on tmpfs", func() bool { return len(s1.runner.held.listNotices()) == 1 })
	if got := guestd.completedCount(id); got != 0 {
		t.Fatalf("expected 0 delivered while 403, got %d", got)
	}

	// Kill daemon 1 abruptly (SIGKILL simulation) without draining.
	cancel1()
	b.crash(s1)
	s1.relayBridge.Close()

	// Daemon 2 starts with a live /proc/<pid>/exe -> guestd now accepts 200 OK.
	guestd.setTurnStatus(http.StatusOK)
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	s2 := b.daemonWithRelay(ctx2, guestd.sockPath, filepath.Join(runDir, "relay2.sock"))
	defer s2.Close()

	b.until("replacement daemon delivers pending notice", func() bool { return guestd.completedCount(id) == 1 })
	b.until("notice removed once accepted", func() bool { return len(s2.runner.held.listNotices()) == 0 })
}

// Mode 3: handleDeliver must durably write starting/<turn>.json AND flush the
// thread to disk BEFORE returning HTTP 200, and deduplicate a crash-retried
// wake delivery if the old daemon died after flush but before HTTP 200.
func TestHeldDeliverPersistsBefore200AndDeduplicatesCrashRetry(t *testing.T) {
	b := newHeldBench(t)
	runDir := filepath.Dir(b.cfg.HoldDir)
	_ = os.MkdirAll(runDir, 0o700)
	guestd := startFakeGuestdRelay(t, runDir)

	ctx1, cancel1 := context.WithCancel(context.Background())
	s1 := b.daemonWithRelay(ctx1, guestd.sockPath, filepath.Join(runDir, "relay1.sock"))

	// Create an idle parent thread (no initial prompt).
	parentID := b.thread(s1, AccessFull, "")

	deliver := func(srv *Server, req relay.WorkspaceDeliverRequest) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(req)
		r := httptest.NewRequest(http.MethodPost, "/internal/relay/deliver", bytes.NewReader(raw))
		r = r.WithContext(context.WithValue(r.Context(), bridgePeerKey{}, uint32(0)))
		rec := httptest.NewRecorder()
		srv.relayBridge.handleDeliver(rec, r)
		return rec
	}

	wakeReq := relay.WorkspaceDeliverRequest{
		SayID:        "relay-wake-ws-1",
		ThreadID:     parentID,
		FromID:       "ws-child1",
		FromName:     "child",
		FromThreadID: "th-child-1",
		ReplyTo:      "msg-sub-1",
		IsWake:       true,
		WakeKind:     relay.KindTurnEnded,
		Text:         "[turn_ended from child] done",
	}

	// Block the fake claude right before it consumes stdin? Even simpler:
	// deliver returns 200 ONLY after starting/<turn>.json + disk thread flush.
	// Inspect disk synchronously right after handleDeliver returns 200!
	rec := deliver(s1, wakeReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("handleDeliver status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Thread JSON on disk MUST already have turn 1 persisted synchronously.
	streaming, ok := s1.runner.store.streamingTurns(parentID)
	if !ok || len(streaming) != 1 {
		t.Fatalf("expected 1 turn flushed to disk before 200 OK, ok=%v streaming=%v", ok, streaming)
	}

	// Simulate SIGKILL right after delivery persisted: crash daemon 1, start daemon 2.
	cancel1()
	b.crash(s1)
	s1.relayBridge.Close()

	// Ensure the wake completes once daemon 2 takes over (either via starting/ or journal).
	b.mark("go")
	b.mark("end")

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	s2 := b.daemonWithRelay(ctx2, guestd.sockPath, filepath.Join(runDir, "relay2.sock"))
	defer s2.Close()

	// Simulate guestd retrying the EXACT same wake delivery (with a fresh SayID)
	// as if HTTP 200 had been lost right before SIGKILL.
	retryReq := wakeReq
	retryReq.SayID = "relay-wake-ws-2"
	rec2 := deliver(s2, retryReq)
	if rec2.Code != http.StatusOK {
		t.Fatalf("dedup retry status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	var res2 relay.WorkspaceDeliverResponse
	_ = json.Unmarshal(rec2.Body.Bytes(), &res2)
	if res2.State != "delivered" {
		t.Fatalf("expected dedup retry to return state=delivered, got %+v", res2)
	}

	b.until("parent wake turn completed", func() bool {
		td := b.see(s2, parentID)
		return len(td.Turns) >= 1 && !td.Turns[0].Streaming
	})
	if td := b.see(s2, parentID); len(td.Turns) != 1 {
		t.Fatalf("expected exactly 1 parent turn (no duplicate on retry), got %d", len(td.Turns))
	}

	// StopAccepting() during Leave() must refuse new deliveries with 503 no_reach
	// so guestd keeps the mail and retries on the replacement daemon.
	s2.relayBridge.StopAccepting()
	rec3 := deliver(s2, relay.WorkspaceDeliverRequest{
		SayID:    "relay-wake-ws-3",
		ThreadID: parentID,
		FromID:   "ws-child2",
		FromName: "child2",
		IsWake:   true,
		WakeKind: relay.KindTurnEnded,
		Text:     "[turn_ended from child2] done",
	})
	if rec3.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 during Leave/StopAccepting, got %d body=%s", rec3.Code, rec3.Body.String())
	}
}

// ENOSPC fix 1: revoking "allow for this session" when /run is full must unlink
// allowed.json (0 blocks, fail-closed) instead of leaving stale session
// allowances behind for the next daemon to resurrect, while keeping relay tokens
// intact in carried.json.
func TestHeldRevokedAllowedUnlinksOnRunENOSPC(t *testing.T) {
	b := newHeldBench(t)
	s1 := b.daemon()
	local := s1.fleet.LocalSlug()

	id1 := b.thread(s1, AccessSupervised, "")
	id2 := b.thread(s1, AccessSupervised, "")
	k1 := threadKey(local, id1)
	k2 := threadKey(local, id2)

	// Persist relay tokens in carried.json and session allowances for both threads in allowed.json.
	s1.runner.held.state.change(func(d *carriedDoc) {
		d.Tokens = map[string]string{id1: "tok-keep-me"}
	})
	s1.runner.mu.Lock()
	s1.runner.sessionAllowedTools[k1] = map[string]bool{"Bash": true}
	s1.runner.carryAllowedLocked(k1)
	s1.runner.sessionAllowedTools[k2] = map[string]bool{"Read": true}
	s1.runner.carryAllowedLocked(k2)
	s1.runner.mu.Unlock()

	if _, err := os.Stat(s1.runner.held.state.allowedPath); err != nil {
		t.Fatalf("expected allowed.json to exist: %v", err)
	}

	// Simulate /run full (ENOSPC on every write, unlink still succeeds with 0 blocks).
	s1.runner.held.state.mu.Lock()
	s1.runner.held.state.writeFile = func(string, []byte, os.FileMode) error { return syscall.ENOSPC }
	s1.runner.held.state.mu.Unlock()

	// Revoke id1's session allowance by switching full -> supervised while /run is full.
	full := AccessFull
	sup := AccessSupervised
	if _, err := s1.runner.UpdateThread(context.Background(), local, id1, UpdateThreadRequest{AccessMode: &full}); err != nil {
		t.Fatalf("switch to full: %v", err)
	}
	if _, err := s1.runner.UpdateThread(context.Background(), local, id1, UpdateThreadRequest{AccessMode: &sup}); err != nil {
		t.Fatalf("switch to supervised: %v", err)
	}

	// allowed.json MUST be gone (unlinked fail-closed) while carried.json keeps relay tokens.
	if _, err := os.Stat(s1.runner.held.state.allowedPath); !os.IsNotExist(err) {
		t.Fatalf("expected allowed.json unlinked on ENOSPC, stat err=%v", err)
	}

	b.crash(s1)
	s2 := b.daemon()
	defer s2.Close()

	if s2.runner.isToolAllowedForSession(local, id1, "Bash") {
		t.Fatal("revoked Bash session allowance resurrected across restart after /run ENOSPC")
	}
	if got := s2.runner.held.state.doc.Tokens[id1]; got != "tok-keep-me" {
		t.Fatalf("expected carried.json relay token preserved, got %q", got)
	}
}

// ENOSPC fix 2: switching access_mode when /home/dev cannot save thread JSON
// must return errPersistFailed (HTTP 507), never HTTP 200. Tightening keeps the
// stricter mode in modes.json on /run so a replacement daemon never reverts to
// YOLO; loosening reverts in-memory and auto-approves nothing.
func TestHeldAccessModeFailClosedOnDiskENOSPC(t *testing.T) {
	b := newHeldBench(t)
	s1 := b.daemon()
	local := s1.fleet.LocalSlug()

	id := b.thread(s1, AccessFull, "")
	s1.runner.FlushPersistence()

	// Make ThreadsDir unwritable to simulate /home/dev ENOSPC.
	if err := os.Chmod(b.cfg.ThreadsDir, 0o500); err != nil {
		t.Fatalf("chmod threads dir read-only: %v", err)
	}
	defer func() { _ = os.Chmod(b.cfg.ThreadsDir, 0o700) }()

	// 1. Tighten YOLO -> Ask first on full disk: HTTP 507, NOT 200, and modes.json records supervised.
	sup := AccessSupervised
	if _, err := s1.runner.UpdateThread(context.Background(), local, id, UpdateThreadRequest{AccessMode: &sup}); !errors.Is(err, errPersistFailed) {
		t.Fatalf("expected errPersistFailed tightening on unwritable disk, got %v", err)
	}

	// Verify HTTP handler maps errPersistFailed -> 507 Insufficient Storage.
	reqBody := bytes.NewBufferString(`{"access_mode":"plan"}`)
	httpReq := httptest.NewRequest(http.MethodPatch, "/api/v1/machines/"+local+"/threads/"+id, reqBody)
	httpReq.SetPathValue("m", local)
	httpReq.SetPathValue("id", id)
	rec := httptest.NewRecorder()
	s1.handleUpdateThread(rec, httpReq)
	if rec.Code != http.StatusInsufficientStorage {
		t.Fatalf("expected HTTP 507 for mode switch on full disk, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Crash daemon 1 and start daemon 2 while disk still has "access_mode": "full".
	b.crash(s1)
	s2 := b.daemon()
	defer s2.Close()

	// Replacement daemon MUST see "plan" (stricter tmpfs override), NEVER revert to "full".
	td2 := b.see(s2, id)
	if td2.AccessMode != AccessPlan {
		t.Fatalf("expected replacement daemon to keep stricter mode %q, got %q", AccessPlan, td2.AccessMode)
	}

	// 3. Attempting to loosen Plan -> YOLO while disk is still unwritable must fail with
	// errPersistFailed AND revert in-memory mode back to Plan.
	full := AccessFull
	if _, err := s2.runner.UpdateThread(context.Background(), local, id, UpdateThreadRequest{AccessMode: &full}); !errors.Is(err, errPersistFailed) {
		t.Fatalf("expected errPersistFailed loosening on unwritable disk, got %v", err)
	}
	if got := b.see(s2, id).AccessMode; got != AccessPlan {
		t.Fatalf("expected failed loosening to revert in-memory mode to %q, got %q", AccessPlan, got)
	}

	// 4. Free disk: loosening Plan -> YOLO now succeeds, clears modes.json, and survives restart.
	if err := os.Chmod(b.cfg.ThreadsDir, 0o700); err != nil {
		t.Fatalf("chmod threads dir writable: %v", err)
	}
	if _, err := s2.runner.UpdateThread(context.Background(), local, id, UpdateThreadRequest{AccessMode: &full}); err != nil {
		t.Fatalf("loosening after disk freed: %v", err)
	}
	if _, err := os.Stat(s2.runner.held.state.modesPath); !os.IsNotExist(err) {
		t.Fatalf("expected modes.json cleared once saved to disk, stat err=%v", err)
	}
	b.crash(s2)
	s3 := b.daemon()
	defer s3.Close()
	if got := b.see(s3, id).AccessMode; got != AccessFull {
		t.Fatalf("expected persisted %q after disk freed, got %q", AccessFull, got)
	}
}

// Background-queue fix: a follow-up sent with mode="queue" AFTER the turn is
// already waiting on background work must stay in td.Queue across a daemon
// restart/replay instead of being prematurely live-injected by endHeldReplay.
func TestWaitingBackgroundQueueWaitsForTurnEndAcrossReplay(t *testing.T) {
	b := newHeldBench(t)
	s := b.daemon()
	defer s.Close()
	local := s.fleet.LocalSlug()

	id := b.thread(s, AccessFull, "")
	k := threadKey(local, id)

	injected := 0
	s.runner.mu.Lock()
	td := s.runner.managed[k]
	td.Turns = append(td.Turns, Turn{ID: "turn-bg-1", Index: 0, Prompt: "run bg", Streaming: true})
	td.Status = "working"
	td.WaitingBackground = true
	s.runner.active[k] = &activeRun{
		turnID:            "turn-bg-1",
		agent:             AgentClaude,
		waitingBackground: true,
		hasBackgroundWork: true,
		backgroundCount:   1,
		injectLive: func(liveMessageInput) error {
			injected++
			return nil
		},
	}
	s.runner.mu.Unlock()

	// Send with mode="queue" while already waitingBackground=true -> sets WaitForTurnEnd=true.
	if _, err := s.runner.SendMessage(context.Background(), local, id, SendMessageRequest{
		Text: "wait for bg to finish",
		Mode: "queue",
	}); err != nil {
		t.Fatalf("SendMessage(queue): %v", err)
	}

	// Simulate endHeldReplay re-invoking setActiveWaitingBackground(true, 1) after replay ends.
	s.runner.setActiveWaitingBackground(local, id, "turn-bg-1", true, 1)

	if injected != 0 {
		t.Fatalf("expected mode=queue message after waiting_background to wait for turn end, got injected=%d", injected)
	}
	got := b.see(s, id)
	if len(got.Queue) != 1 || !got.Queue[0].WaitForTurnEnd {
		t.Fatalf("expected 1 queued item with WaitForTurnEnd=true, got %+v", got.Queue)
	}
}
