package guestd

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	"github.com/heracraft/repose/internal/guestd/sample"
	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// keptWindowHarness is a machine with the user's Claude Code in `claude`
// and a trigger's done run kept in `t-apply`, as a restarted guestd
// finds it (trigger.Runner.Reconcile from a done mark, I-1941).
func keptWindowHarness(t *testing.T, kept bool) *harness {
	t.Helper()
	h := newHarness(t, func(h *harness) {
		// The sampler's list-windows and the runner's are told apart by
		// their format: the longer key wins.
		h.runner.Match["#{window_name}\t#{pane_pid}"] = sysdep.RunResult{Stdout: []byte("claude\t101\tclaude\t0\nt-apply\t201\tclaude\t0\n")}
		h.runner.Match["#{window_id}\t#{pid}"] = sysdep.RunResult{Stdout: []byte("@1\t4242\t1763362800\tclaude\n@2\t4242\t1763362800\tt-apply\n")}
	})
	uid, _ := sysdep.DevIdentity()
	for _, pr := range []struct {
		pid, ppid int
		comm      string
	}{{101, 1, "claude"}, {201, 1, "claude"}} {
		dir := h.paths.ProcPID(strconv.Itoa(pr.pid))
		mustMkdir(t, dir)
		fields := make([]string, 52)
		for i := range fields {
			fields[i] = "0"
		}
		fields[0] = strconv.Itoa(pr.ppid)
		fields[10] = "50"
		mustWrite(t, filepath.Join(dir, "stat"), fmt.Sprintf("%d (%s) S %s\n", pr.pid, pr.comm, strings.Join(fields, " ")))
		mustWrite(t, filepath.Join(dir, "comm"), pr.comm+"\n")
		mustWrite(t, filepath.Join(dir, "status"), fmt.Sprintf("Name:\t%s\nUid:\t%d\t%d\t%d\t%d\n", pr.comm, uid, uid, uid, uid))
		mustWrite(t, filepath.Join(dir, "oom_score_adj"), "0\n")
	}
	if err := h.srv.project.Setup(t.Context(), &guestdv1.SetupProject{ProjectSlug: "todo-app"}); err != nil {
		t.Fatal(err)
	}
	if kept {
		dir := filepath.Join(h.paths.RunDir(), "triggers")
		mustMkdir(t, dir)
		mustWrite(t, filepath.Join(dir, "0199bbbb-0000-7000-8000-00000000002a"),
			`{"trigger":"apply","window":"t-apply","source":"clock","started_unix":1,"timeout_s":3600,`+
				`"state":"done","ended_unix":2,"end_state":"idle","window_id":"@2","server_pid":4242,"server_start":1763362800}`)
		h.srv.triggers.Reconcile(t.Context())
		if !h.srv.triggers.DoneWindows()["t-apply"] {
			t.Fatalf("the kept run did not come back: %v", h.srv.triggers.DoneWindows())
		}
	}
	h.srv.watcher.Refresh(t.Context())
	return h
}

// A kept trigger window is the trigger's to the rest of guestd (I-1941):
// with one beside the user's own Claude Code, `repose say` with no
// --agent goes to the user's, not `several_agents`.
func TestSayPicksTheUsersAgentBesideAKeptTriggerWindow(t *testing.T) {
	h := keptWindowHarness(t, true)
	resp := h.do(t, &guestdv1.Request{Req: &guestdv1.Request_SayToAgent{SayToAgent: &guestdv1.SayToAgent{
		SayId: "0199aaaa-0000-7000-8000-00000000002b", Text: "run the tests", Sender: "heracraft", FromOwner: true,
	}}})
	if !resp.GetOk() {
		t.Fatalf("error: %+v", resp.GetError())
	}
	if got := resp.GetSay(); got.GetState() != "delivered" || got.GetWindow() != "claude" {
		t.Fatalf("say result = %+v, want delivered in claude", got)
	}
}

// The runner's kept state reaches the sampler through guestd's wiring: a
// kept run's agent is at 0, the user's at OOMProtected (I-200, I-1941).
func TestAKeptRunsAgentLosesItsOOMProtection(t *testing.T) {
	adj := func(h *harness, pid int) string {
		b, _ := os.ReadFile(filepath.Join(h.paths.ProcPID(strconv.Itoa(pid)), "oom_score_adj"))
		return strings.TrimSpace(string(b))
	}
	working := keptWindowHarness(t, false)
	if adj(working, 201) != strconv.Itoa(sample.OOMProtected) {
		t.Fatalf("with no kept run, t-apply's agent is %s, want %d", adj(working, 201), sample.OOMProtected)
	}
	h := keptWindowHarness(t, true)
	if adj(h, 201) != "0" {
		t.Errorf("the kept run's agent is %s, want 0", adj(h, 201))
	}
	if adj(h, 101) != strconv.Itoa(sample.OOMProtected) {
		t.Errorf("the user's agent is %s, want %d", adj(h, 101), sample.OOMProtected)
	}
}
