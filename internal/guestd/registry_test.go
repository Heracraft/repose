package guestd

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	"github.com/heracraft/repose/internal/guestd/authshare"
	"github.com/heracraft/repose/internal/guestd/hooks"
	"github.com/heracraft/repose/internal/guestd/questions"
	"github.com/heracraft/repose/internal/guestd/sample"
	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// writeStartProc is writeFakeProc with a start time (stat field 22).
func writeStartProc(t *testing.T, p sysdep.Paths, pid, ppid int, comm, start string) {
	t.Helper()
	dir := p.ProcPID(itoa(pid))
	mustMkdir(t, dir)
	fields := make([]string, 52)
	for i := range fields {
		fields[i] = "0"
	}
	fields[0] = itoa(ppid)
	fields[18] = start
	mustWrite(t, filepath.Join(dir, "stat"), itoa(pid)+" ("+comm+") S "+strings.Join(fields, " ")+"\n")
}

// TestDesktopSessionIsListed is ENG-255 end to end through the hook
// socket: Claude Desktop's CLI, outside tmux and named for its version,
// starts a session, takes a prompt and finishes it. The Agents list
// shows it idle, working, idle; the Stop is relayed with its agent's opaque id;
// its SessionEnd takes it off the list. On main before I-1676 the list
// stayed empty throughout.
func TestDesktopSessionIsListed(t *testing.T) {
	h := newHarness(t, func(h *harness) {
		mustMkdir(t, filepath.Dir(h.paths.ProjectJSON()))
		mustWrite(t, h.paths.ProjectJSON(), `{"slug":"todo-app"}`)
		// The hook is this test process; above it sh, Desktop's CLI and
		// its daemonised server.
		writeStartProc(t, h.paths, os.Getpid(), 400, "repose-hook", "900")
		writeStartProc(t, h.paths, 400, 300, "sh", "850")
		writeStartProc(t, h.paths, 300, 200, "2.1.330-3cc8a86", "777")
		writeStartProc(t, h.paths, 200, 1, "server", "700")
	})
	ctx := context.Background()
	listed := func() map[string]string {
		t.Helper()
		h.srv.watcher.Refresh(ctx)
		sig, _ := h.srv.watcher.Signals()
		out := map[string]string{}
		for _, a := range sig.GetAgents() {
			out[a.GetAgent()+"@"+a.GetAgentId()+"/"+a.GetTmuxWindow()] = a.GetState()
		}
		return out
	}
	key := "claude@" + h.srv.watcher.WireID("300:777") + "/"
	sock := h.srv.HookSocketPath()
	postHook(t, sock, `{"agent":"claude","kind":"session_start","session_id":"08b87fc9-c37a-4bc4-b0af-a55bc5dfc98a"}`)
	if got := listed(); got[key] != sample.StateIdle || len(got) != 1 {
		t.Fatalf("after SessionStart, agents = %v, want %s idle", got, key)
	}
	postHook(t, sock, `{"agent":"claude","kind":"prompt","summary":"secret"}`)
	if got := listed(); got[key] != sample.StateWorking {
		t.Fatalf("after the prompt, agents = %v, want working", got)
	}
	postHook(t, sock, `{"agent":"claude","kind":"completed","summary":"tests pass"}`)
	if got := listed(); got[key] != sample.StateIdle {
		t.Fatalf("after the Stop, agents = %v, want idle", got)
	}
	n := h.waitForNotify(t, "AgentEvent", func(n *guestdv1.Notify) bool { return n.GetAgentEvent() != nil })
	if ev := n.GetAgentEvent(); ev.GetAgentId() != h.srv.watcher.WireID("300:777") || ev.GetTmuxWindow() != "claude" || ev.GetKind() != "completed" {
		t.Fatalf("event = %+v, want it under the agent's name with its id", ev)
	}
	postHook(t, sock, `{"agent":"claude","kind":"session_end"}`)
	if got := listed(); len(got) != 0 {
		t.Fatalf("after SessionEnd, agents = %v, want none", got)
	}
}

// TestDesktopQuestionCarriesItsAgentAndClosesOnPrompt (ENG-258, I-1768):
// through guestd, a repose-ask from Desktop's shell that names no agent
// is recorded under Desktop's CLI (found in the registry), announced with
// claude and the agent's opaque id, and closed by Desktop's next prompt.
func TestDesktopQuestionCarriesItsAgentAndClosesOnPrompt(t *testing.T) {
	h := newHarness(t, func(h *harness) {
		writeStartProc(t, h.paths, os.Getpid(), 400, "repose-hook", "900")
		writeStartProc(t, h.paths, 400, 300, "bash", "850")
		writeStartProc(t, h.paths, 300, 200, "2.1.330-3cc8a86", "777")
		writeStartProc(t, h.paths, 200, 1, "server", "700")
	})
	sock := h.srv.HookSocketPath()
	postHook(t, sock, `{"agent":"claude","kind":"session_start"}`)
	c := hookClient(sock)
	code, body := hookDo(t, c, http.MethodPost, "/ask", hooks.AskPayload{Text: "which branch?", TimeoutS: 600})
	if code != http.StatusCreated {
		t.Fatalf("POST /ask = %d %s", code, body)
	}
	var st hooks.AskState
	_ = json.Unmarshal(body, &st)
	id := h.srv.watcher.WireID("300:777")
	n := h.waitForNotify(t, "Question", func(n *guestdv1.Notify) bool { return n.GetQuestion().GetQuestionId() == st.ID })
	if q := n.GetQuestion(); q.GetAgent() != "claude" || q.GetAgentId() != id || q.GetAgentId() == "" {
		t.Fatalf("question = agent %q agent_id %q, want claude %q", q.GetAgent(), q.GetAgentId(), id)
	}
	postHook(t, sock, `{"agent":"claude","kind":"prompt","summary":"secret"}`)
	if q, _ := h.srv.Questions().Get(st.ID); q.Open() || q.Reason != questions.ReasonTerminal {
		t.Fatalf("Desktop's prompt left %+v", q)
	}
	h.waitForNotify(t, "the close", func(n *guestdv1.Notify) bool {
		q := n.GetQuestion()
		return q.GetQuestionId() == st.ID && q.GetReason() == questions.ReasonTerminal && q.GetAgentId() == id
	})
}

// TestGuestdRunsTheLoginKeeper (I-1780, cr-login): guestd starts the
// login-share keeper with the server.
func TestGuestdRunsTheLoginKeeper(t *testing.T) {
	old := authshare.Interval
	authshare.Interval = 10 * time.Millisecond
	t.Cleanup(func() { authshare.Interval = old })
	h := newHarness(t)
	deadline := time.Now().Add(5 * time.Second)
	for h.srv.authShare.Checks.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the keeper never looked")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestDesktopPromptIsHavingTyped (ENG-257, I-1774): a prompt typed in
// Claude Desktop moves the guest's last input, as typing in tmux does,
// so the notification hold (I-1272) sees the owner at the machine.
// Before, only tmux's client_activity moved it. The delivered prompt's
// exclusion is TestPresenceFromAnAppsPrompt (internal/guestd/sample).
func TestDesktopPromptIsHavingTyped(t *testing.T) {
	h := newHarness(t, func(h *harness) {
		mustMkdir(t, filepath.Dir(h.paths.ProjectJSON()))
		mustWrite(t, h.paths.ProjectJSON(), `{"slug":"todo-app"}`)
		// An attached client that last typed long ago.
		h.runner.Match["list-clients"] = sysdep.RunResult{Stdout: []byte("todo-app\t\t1000\n")}
		writeStartProc(t, h.paths, os.Getpid(), 400, "repose-hook", "900")
		writeStartProc(t, h.paths, 400, 300, "sh", "850")
		writeStartProc(t, h.paths, 300, 200, "2.1.330-3cc8a86", "777")
		writeStartProc(t, h.paths, 200, 1, "server", "700")
	})
	ctx := context.Background()
	lastInput := func() uint64 {
		t.Helper()
		h.srv.watcher.Refresh(ctx)
		sig, _ := h.srv.watcher.Signals()
		return sig.GetLastInputUnix()
	}
	sock := h.srv.HookSocketPath()
	postHook(t, sock, `{"agent":"claude","kind":"session_start"}`)
	before := lastInput()
	if before == 0 {
		t.Fatal("no last input: tmux is not readable in this harness")
	}
	// The next whole second, so a prompt is later than the watcher's start.
	for uint64(time.Now().Unix()) <= before {
		time.Sleep(50 * time.Millisecond)
	}
	at := uint64(time.Now().Unix())
	postHook(t, sock, `{"agent":"claude","kind":"prompt","summary":"secret"}`)
	if got := lastInput(); got < at {
		t.Fatalf("after a prompt typed in Desktop, last input = %d, want %d or later (was %d)", got, at, before)
	}
}
