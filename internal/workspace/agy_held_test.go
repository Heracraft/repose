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

const heldFakeAgyACP = `#!/usr/bin/env python3
import json, os, sys, threading, time

marks = os.environ["LAB_MARKS"]
args = sys.argv[1:]
supervised = "--dangerously-skip-permissions" not in args
write_lock = threading.Lock()
req_lock = threading.Lock()
perm_events = {}
perm_outcomes = {}
session_prompts = {}
next_session = 0
next_server_id = 9000

def emit(obj):
    with write_lock:
        print(json.dumps(obj), flush=True)

def wait_mark(name):
    while not os.path.exists(os.path.join(marks, name)):
        time.sleep(0.01)

def add_mark(name):
    with open(os.path.join(marks, name), "a") as f:
        f.write("x")

def send_text(sid, text):
    emit({
        "jsonrpc": "2.0",
        "method": "session/update",
        "params": {
            "sessionId": sid,
            "update": {
                "sessionUpdate": "agent_message_chunk",
                "content": {"type": "text", "text": text},
            },
        },
    })

def handle_prompt(rpc_id, sid, text):
    global next_server_id
    add_mark("prompt-" + sid)
    if "STEER_FOLLOWUP" in text:
        prev_id = session_prompts.get(sid)
        if prev_id is not None:
            emit({"jsonrpc": "2.0", "id": prev_id, "result": {"stopReason": "end_turn"}})
        session_prompts[sid] = rpc_id
        send_text(sid, "steered ")
        wait_mark("end")
        send_text(sid, "done")
        emit({"jsonrpc": "2.0", "id": rpc_id, "result": {"stopReason": "end_turn"}})
        return

    session_prompts[sid] = rpc_id
    send_text(sid, "one ")
    if "ASK" in text:
        if not supervised:
            send_text(sid, "bypassed ")
        else:
            with req_lock:
                next_server_id += 1
                pid = str(next_server_id)
                ev = threading.Event()
                perm_events[pid] = ev
            emit({
                "jsonrpc": "2.0",
                "id": pid,
                "method": "session/request_permission",
                "params": {
                    "sessionId": sid,
                    "toolCall": {
                        "toolCallId": "tc-1",
                        "name": "run_command",
                        "title": "Run echo ok",
                        "args": {"CommandLine": "echo ok"},
                    },
                    "options": [
                        {"optionId": "allow_once", "name": "Allow", "kind": "allow_once"},
                        {"optionId": "reject_once", "name": "Deny", "kind": "reject_once"},
                    ],
                },
            })
            ev.wait(timeout=30)
            out = perm_outcomes.get(pid, "cancelled")
            add_mark("perm-" + out)
            send_text(sid, out + " ")
    if "WAIT_STEER" in text:
        # Stay open until a follow-up prompt resolves this RPC id.
        return
    wait_mark("end")
    send_text(sid, "two")
    emit({"jsonrpc": "2.0", "id": rpc_id, "result": {"stopReason": "end_turn"}})

for raw in sys.stdin:
    raw = raw.strip()
    if not raw:
        continue
    msg = json.loads(raw)
    if "id" in msg and "method" not in msg:
        key = str(msg["id"])
        with req_lock:
            ev = perm_events.get(key)
        if ev is not None:
            outcome = msg.get("result", {}).get("outcome", {})
            opt = outcome.get("optionId", outcome.get("outcome", "unknown"))
            perm_outcomes[key] = opt
            ev.set()
        continue

    method = msg.get("method", "")
    rpc_id = msg.get("id")
    params = msg.get("params") or {}
    if method == "initialize":
        emit({
            "jsonrpc": "2.0",
            "id": rpc_id,
            "result": {
                "protocolVersion": 1,
                "agentCapabilities": {
                    "sessionCapabilities": {"resume": {}, "close": {}},
                },
            },
        })
    elif method == "session/new":
        next_session += 1
        sid = f"agy-sess-{os.getpid()}-{next_session}"
        emit({"jsonrpc": "2.0", "id": rpc_id, "result": {"sessionId": sid}})
    elif method in ("session/resume", "session/load"):
        emit({"jsonrpc": "2.0", "id": rpc_id, "result": {"sessionId": params.get("sessionId", "")}})
    elif method == "session/set_config_option":
        if params.get("configId") == "mode":
            add_mark("mode-" + str(params.get("value", "")))
        emit({"jsonrpc": "2.0", "id": rpc_id, "result": {}})
    elif method == "session/close":
        emit({"jsonrpc": "2.0", "id": rpc_id, "result": {}})
    elif method == "session/prompt":
        sid = params.get("sessionId", "")
        blocks = params.get("prompt") or []
        text = " ".join(b.get("text", "") for b in blocks if isinstance(b, dict))
        threading.Thread(target=handle_prompt, args=(rpc_id, sid, text), daemon=True).start()
    elif method == "session/cancel":
        pass
    elif rpc_id is not None:
        emit({"jsonrpc": "2.0", "id": rpc_id, "result": {}})
`

type agyHeldBench struct {
	t        *testing.T
	cfg      Config
	marks    string
	binDir   string
	finished atomic.Int32
	asked    atomic.Int32
}

func newAgyHeldBench(t *testing.T) *agyHeldBench {
	t.Helper()
	dir, err := os.MkdirTemp("", "ahb")
	if err != nil {
		t.Fatal(err)
	}
	b := &agyHeldBench{
		t:      t,
		marks:  filepath.Join(dir, "marks"),
		binDir: filepath.Join(dir, "bin"),
	}
	holdBin := filepath.Join(dir, "repose-hold")
	if out, err := exec.Command("go", "build", "-o", holdBin, "../../cmd/repose-hold").CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	for _, d := range []string{b.marks, b.binDir, filepath.Join(dir, "home"), filepath.Join(dir, "repo")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	agyPath := filepath.Join(b.binDir, "agy")
	if err := os.WriteFile(agyPath, []byte(heldFakeAgyACP), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LAB_MARKS", b.marks)
	t.Setenv("PATH", b.binDir+":"+os.Getenv("PATH"))
	b.cfg = Config{
		HomeDir:       filepath.Join(dir, "home"),
		RepoRoot:      filepath.Join(dir, "repo"),
		ThreadsDir:    filepath.Join(dir, "threads"),
		PrefsPath:     filepath.Join(dir, "prefs.json"),
		Mode:          "hosted",
		NoGuestdRelay: true,
		HoldBin:       holdBin,
		HoldDir:       filepath.Join(dir, "run", "hold"),
	}
	t.Cleanup(func() {
		agents, _ := filepath.Glob(filepath.Join(b.cfg.HoldDir, "*"))
		for _, a := range agents {
			hold.Kill(a)
		}
		_ = os.RemoveAll(dir)
	})
	return b
}

func (b *agyHeldBench) daemon() *Server {
	s := NewServer(b.cfg)
	s.runner.held.noScope = true
	s.runner.SetNotifyHooks(
		func(string, string, string, time.Duration) { b.finished.Add(1) },
		func(string, string, string, string) { b.asked.Add(1) },
	)
	s.TakeOver()
	s.runner.openOutside(context.Background())
	return s
}

func (b *agyHeldBench) crash(s *Server) {
	r := s.runner
	r.SetNotifyHooks(nil, nil)
	r.mu.Lock()
	r.store = nil
	var all []*agentIO
	for _, act := range r.active {
		if act != nil {
			all = append(all, act.io)
		}
	}
	r.mu.Unlock()
	r.agyACP.mu.Lock()
	if r.agyACP.proc != nil {
		all = append(all, r.agyACP.proc.io)
	}
	if r.agyACP.supervisedProc != nil {
		all = append(all, r.agyACP.supervisedProc.io)
	}
	r.agyACP.mu.Unlock()
	for _, io := range all {
		if io.held() {
			io.hold.p.Leave()
		}
	}
}

func (b *agyHeldBench) thread(s *Server, mode AccessMode, prompt string) string {
	b.t.Helper()
	td, err := s.runner.CreateThread(context.Background(), s.fleet.LocalSlug(), CreateThreadRequest{
		Agent:      AgentAgy,
		Model:      "gemini-4-neon-high",
		AccessMode: mode,
		Title:      "agy-held",
		Prompt:     prompt,
	})
	if err != nil {
		b.t.Fatal(err)
	}
	s.runner.FlushPersistence()
	return td.ID
}

func (b *agyHeldBench) see(s *Server, id string) ThreadDetail {
	b.t.Helper()
	td, err := s.runner.GetThread(context.Background(), s.fleet.LocalSlug(), id)
	if err != nil {
		b.t.Fatal(err)
	}
	return td
}

func (b *agyHeldBench) until(what string, ok func() bool) {
	b.t.Helper()
	for end := time.Now().Add(15 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			b.t.Fatal("never: " + what)
		}
	}
}

func (b *agyHeldBench) mark(name string) {
	_ = os.WriteFile(filepath.Join(b.marks, name), nil, 0o600)
}

func TestAgyHeldResumeFullConcurrentTurns(t *testing.T) {
	b := newAgyHeldBench(t)
	s := b.daemon()
	id1 := b.thread(s, AccessFull, "first")
	id2 := b.thread(s, AccessFull, "second")

	for _, id := range []string{id1, id2} {
		b.until("initial chunk", func() bool {
			return strings.Contains(b.see(s, id).Turns[0].AssistantMD, "one ")
		})
	}
	if why, _ := s.handoverBlocked(); why != "" {
		t.Fatalf("expected held agy turns to allow handover, got blocked_by=%q", why)
	}
	s.runner.agyACP.mu.Lock()
	origProc := s.runner.agyACP.proc
	origSup := s.runner.agyACP.supervisedProc
	s.runner.agyACP.mu.Unlock()
	if origProc == nil || origSup != nil {
		t.Fatalf("expected proc only, got proc=%v supervisedProc=%v", origProc, origSup)
	}
	if origProc.supervised || !origProc.processPerSession {
		t.Fatalf("unexpected proc flags: supervised=%v processPerSession=%v", origProc.supervised, origProc.processPerSession)
	}
	origPID := origProc.pid

	b.crash(s)
	s = b.daemon()

	s.runner.agyACP.mu.Lock()
	adoptedProc := s.runner.agyACP.proc
	adoptedSup := s.runner.agyACP.supervisedProc
	s.runner.agyACP.mu.Unlock()
	if adoptedProc == nil || adoptedSup != nil {
		t.Fatalf("after restart: proc=%v supervisedProc=%v", adoptedProc, adoptedSup)
	}
	if adoptedProc.pid != origPID || adoptedProc.supervised || !adoptedProc.processPerSession {
		t.Fatalf("adopted proc mismatch: pid=%d (want %d) supervised=%v pps=%v",
			adoptedProc.pid, origPID, adoptedProc.supervised, adoptedProc.processPerSession)
	}
	for _, id := range []string{id1, id2} {
		got := b.see(s, id)
		if got.Status != "working" || !got.Turns[0].Streaming || got.Turns[0].AssistantMD != "one " {
			t.Fatalf("resumed thread %s = %+v", id, got.Turns[0])
		}
	}

	b.mark("end")
	for _, id := range []string{id1, id2} {
		b.until("turn completes", func() bool {
			return !b.see(s, id).Turns[0].Streaming
		})
		got := b.see(s, id)
		if got.Status != "idle" || got.Turns[0].AssistantMD != "one two" {
			t.Fatalf("finished thread %s = status=%q md=%q", id, got.Status, got.Turns[0].AssistantMD)
		}
	}

	// Follow-up turn reuses the adopted warm agy process without respawning.
	if _, err := s.runner.SendMessage(context.Background(), s.fleet.LocalSlug(), id1, SendMessageRequest{Text: "again"}); err != nil {
		t.Fatal(err)
	}
	b.until("second turn completes", func() bool {
		td := b.see(s, id1)
		return len(td.Turns) == 2 && !td.Turns[1].Streaming
	})
	s.runner.agyACP.mu.Lock()
	afterPID := s.runner.agyACP.proc.pid
	s.runner.agyACP.mu.Unlock()
	if afterPID != origPID {
		t.Fatalf("expected warm agy process reuse (pid %d), respawned pid %d", origPID, afterPID)
	}
}

func TestAgyHeldResumeSupervisedAndFullSlots(t *testing.T) {
	b := newAgyHeldBench(t)
	s := b.daemon()
	supID := b.thread(s, AccessSupervised, "ASK")

	b.until("permission card", func() bool { return len(s.runner.PendingToolApprovals("")) == 1 })
	card := s.runner.PendingToolApprovals("")[0].ID

	s.runner.agyACP.mu.Lock()
	origSup := s.runner.agyACP.supervisedProc
	origFull := s.runner.agyACP.proc
	s.runner.agyACP.mu.Unlock()
	if origSup == nil || origFull != nil || !origSup.supervised {
		t.Fatalf("expected supervisedProc only, got proc=%v supervisedProc=%v", origFull, origSup)
	}
	supPID := origSup.pid

	// Restart daemon while permission card is open.
	b.crash(s)
	s = b.daemon()

	s.runner.agyACP.mu.Lock()
	adoptedSup := s.runner.agyACP.supervisedProc
	adoptedFull := s.runner.agyACP.proc
	s.runner.agyACP.mu.Unlock()
	if adoptedSup == nil || adoptedFull != nil {
		t.Fatalf("after restart expected supervisedProc only, got proc=%v supervisedProc=%v", adoptedFull, adoptedSup)
	}
	if adoptedSup.pid != supPID || !adoptedSup.supervised {
		t.Fatalf("adopted supervisedProc mismatch: pid=%d (want %d) supervised=%v", adoptedSup.pid, supPID, adoptedSup.supervised)
	}

	b.until("same card restored", func() bool { return len(s.runner.PendingToolApprovals("")) == 1 })
	if gotCard := s.runner.PendingToolApprovals("")[0].ID; gotCard != card {
		t.Fatalf("card id changed across restart: got %q want %q", gotCard, card)
	}
	if n := b.asked.Load(); n != 1 {
		t.Fatalf("asked notified %d times, want 1", n)
	}

	b.mark("end")
	if _, err := s.runner.ResolveToolApproval(s.fleet.LocalSlug(), card, "allow_once"); err != nil {
		t.Fatal(err)
	}
	b.until("supervised turn finishes", func() bool { return !b.see(s, supID).Turns[0].Streaming })
	if got := b.see(s, supID).Turns[0].AssistantMD; got != "one allow_once two" {
		t.Fatalf("unexpected supervised output: %q", got)
	}

	// A YOLO turn starts its own bypass proc without overwriting supervisedProc.
	fullID := b.thread(s, AccessFull, "ASK")
	b.until("full turn finishes", func() bool { return !b.see(s, fullID).Turns[0].Streaming })
	if got := b.see(s, fullID).Turns[0].AssistantMD; got != "one bypassed two" {
		t.Fatalf("unexpected full output: %q", got)
	}
	s.runner.agyACP.mu.Lock()
	fullProc := s.runner.agyACP.proc
	stillSup := s.runner.agyACP.supervisedProc
	s.runner.agyACP.mu.Unlock()
	if fullProc == nil || stillSup == nil || fullProc.pid == stillSup.pid || stillSup.pid != supPID {
		t.Fatalf("expected separate proc (%v) and supervisedProc (%v, want pid %d)", fullProc, stillSup, supPID)
	}
}

func TestAgyHeldAdoptLegacyPinInfersSupervisedFromCmdline(t *testing.T) {
	b := newAgyHeldBench(t)
	s := b.daemon()
	supID := b.thread(s, AccessSupervised, "ASK")
	b.until("permission card", func() bool { return len(s.runner.PendingToolApprovals("")) == 1 })

	// Overwrite holder pin with the 2026.12.25.2/2026.12.26.1 shape (no supervised or process_per_session fields).
	s.runner.agyACP.mu.Lock()
	supProc := s.runner.agyACP.supervisedProc
	s.runner.agyACP.mu.Unlock()
	if supProc == nil || !supProc.io.held() {
		t.Fatal("expected held supervisedProc")
	}
	supPID := supProc.pid
	legacyPin, _ := json.Marshal(map[string]any{"agent": AgentAgy, "caps": []string{"resume", "close"}})
	if err := supProc.io.hold.p.Pin(legacyPin); err != nil {
		t.Fatal(err)
	}

	b.crash(s)
	s = b.daemon()

	s.runner.agyACP.mu.Lock()
	adoptedSup := s.runner.agyACP.supervisedProc
	adoptedFull := s.runner.agyACP.proc
	s.runner.agyACP.mu.Unlock()
	if adoptedSup == nil || adoptedFull != nil {
		t.Fatalf("legacy supervised pin must adopt into supervisedProc only, got proc=%v supervisedProc=%v", adoptedFull, adoptedSup)
	}
	if adoptedSup.pid != supPID || !adoptedSup.supervised || !adoptedSup.processPerSession {
		t.Fatalf("inferred flags wrong: pid=%d supervised=%v pps=%v", adoptedSup.pid, adoptedSup.supervised, adoptedSup.processPerSession)
	}

	b.until("card restored", func() bool { return len(s.runner.PendingToolApprovals("")) == 1 })
	b.mark("end")
	card := s.runner.PendingToolApprovals("")[0].ID
	if _, err := s.runner.ResolveToolApproval(s.fleet.LocalSlug(), card, "allow_once"); err != nil {
		t.Fatal(err)
	}
	b.until("turn finishes", func() bool { return !b.see(s, supID).Turns[0].Streaming })
	if got := b.see(s, supID).Turns[0].AssistantMD; got != "one allow_once two" {
		t.Fatalf("unexpected output: %q", got)
	}
}

func TestAgyHeldResumeLiveSteer(t *testing.T) {
	b := newAgyHeldBench(t)
	s := b.daemon()
	id := b.thread(s, AccessFull, "WAIT_STEER")
	b.until("first chunk", func() bool { return strings.Contains(b.see(s, id).Turns[0].AssistantMD, "one ") })

	if _, err := s.runner.SendMessage(context.Background(), s.fleet.LocalSlug(), id, SendMessageRequest{
		Text: "STEER_FOLLOWUP",
		Mode: "steer",
	}); err != nil {
		t.Fatal(err)
	}
	b.until("steered chunk", func() bool {
		td := b.see(s, id)
		return len(td.Turns) == 2 && strings.Contains(td.Turns[1].AssistantMD, "steered ")
	})
	s.runner.FlushPersistence()

	b.crash(s)
	s = b.daemon()

	got := b.see(s, id)
	if got.Status != "working" || len(got.Turns) != 2 || !got.Turns[1].Streaming || got.Turns[1].AssistantMD != "steered " {
		t.Fatalf("after restart steered thread = status=%q turns=%+v", got.Status, got.Turns)
	}

	b.mark("end")
	b.until("steered turn finishes", func() bool {
		td := b.see(s, id)
		return len(td.Turns) == 2 && !td.Turns[1].Streaming
	})
	got = b.see(s, id)
	if got.Status != "idle" || got.Turns[1].AssistantMD != "steered done" {
		t.Fatalf("finished steered turn = status=%q md=%q", got.Status, got.Turns[1].AssistantMD)
	}
}

type wrongHeldHost struct{}

func (wrongHeldHost) heldLine([]byte)   {}
func (wrongHeldHost) heldLive()         {}
func (wrongHeldHost) heldDrop(*heldNote) {}

func TestHeldResumeNilAndWrongHostGuards(t *testing.T) {
	binDir := t.TempDir()
	for _, name := range []string{"agy", "claude", "codex", "pi"} {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	broker := NewEventBroker()
	defer broker.Close()
	fleet := NewFleetManager(t.TempDir(), "", false, broker)
	gov := NewGovernanceManager(fleet.LocalSlug(), false, broker)
	scanner := NewTranscriptScanner(t.TempDir())
	runner := NewThreadRunner(fleet, gov, scanner, broker, false)
	defer runner.Close()

	for _, host := range []heldHost{nil, wrongHeldHost{}} {
		spec := func(agent AgentKind) cliRunSpec {
			return cliRunSpec{
				Agent:   agent,
				WorkDir: t.TempDir(),
				HomeDir: t.TempDir(),
				run: &turnRun{
					runner: runner,
					resume: &heldResume{
						note: heldNote{K: noteTurn, Turn: "t1", Session: "s1"},
						host: host,
					},
				},
			}
		}

		res, err := runner.agyACP.RunTurn(context.Background(), fleet.LocalSlug(), "thr-agy", "t1", spec(AgentAgy))
		if err != nil || res.ErrMsg != errHeldLost {
			t.Fatalf("agy nil/wrong host (%T): res=%+v err=%v", host, res, err)
		}

		res = runner.claudeStream.RunTurn(context.Background(), fleet.LocalSlug(), "thr-claude", "t1", spec(AgentClaude))
		if res.ErrMsg != errHeldLost {
			t.Fatalf("claude nil/wrong host (%T): res=%+v", host, res)
		}

		res, err = runner.codexApp.RunTurn(context.Background(), fleet.LocalSlug(), "thr-codex", "t1", spec(AgentCodex))
		if err != nil || res.ErrMsg != errHeldLost {
			t.Fatalf("codex nil/wrong host (%T): res=%+v err=%v", host, res, err)
		}
	}

	piSpec := cliRunSpec{
		Agent:   AgentPi,
		WorkDir: t.TempDir(),
		HomeDir: t.TempDir(),
		run: &turnRun{
			runner: runner,
			resume: &heldResume{
				note: heldNote{K: noteTurn, Turn: "t1", Session: "s1", File: filepath.Join(t.TempDir(), "mode.txt")},
				io:   nil,
			},
		},
	}
	res, err := runner.piRPC.RunTurn(context.Background(), fleet.LocalSlug(), "thr-pi", "t1", piSpec)
	if err != nil || res.ErrMsg != errHeldLost {
		t.Fatalf("pi nil io: res=%+v err=%v", res, err)
	}

	// Unknown agent kind in holder pin must not panic or deadlock TakeOver.
	b := newAgyHeldBench(t)
	s := b.daemon()
	id := b.thread(s, AccessFull, "hello")
	b.until("first chunk", func() bool { return strings.Contains(b.see(s, id).Turns[0].AssistantMD, "one ") })
	s.runner.agyACP.mu.Lock()
	proc := s.runner.agyACP.proc
	s.runner.agyACP.mu.Unlock()
	pid := proc.pid
	unknownPin, _ := json.Marshal(map[string]any{"agent": "future-agent"})
	if err := proc.io.hold.p.Pin(unknownPin); err != nil {
		t.Fatal(err)
	}
	b.crash(s)

	s = b.daemon()
	td := b.see(s, id)
	if td.Turns[0].Streaming || !strings.Contains(td.Turns[0].SystemNote+td.Turns[0].AssistantMD, errHeldLost) {
		t.Fatalf("expected unknown agent turn to settle with errHeldLost, got %+v", td.Turns[0])
	}
	b.until("unadopted process killed", func() bool {
		_, err := os.Stat("/proc/" + strconv.Itoa(pid))
		return err != nil
	})
}
