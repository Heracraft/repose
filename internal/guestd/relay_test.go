package guestd

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// writeProc writes one process of the harness's /proc.
func writeProc(t *testing.T, h *harness, pid, ppid int, comm string) {
	t.Helper()
	dir := h.paths.ProcPID(strconv.Itoa(pid))
	mustMkdir(t, dir)
	fields := make([]string, 52)
	for i := range fields {
		fields[i] = "0"
	}
	fields[0] = strconv.Itoa(ppid)
	fields[10] = "50"
	mustWrite(t, filepath.Join(dir, "stat"), fmt.Sprintf("%d (%s) S %s\n", pid, comm, strings.Join(fields, " ")))
	mustWrite(t, filepath.Join(dir, "comm"), comm+"\n")
}

// I-1786 end to end in guestd: an agent's `repose-mcp relay` (this test
// process, as the hook socket's peer credentials name it, a child of
// codex's window) sends to the claude window; the message is typed
// through say's script under codex's name, the claude window's turn
// starts and ends through its hooks, and codex's agent_wait gets that
// turn's end with the message's id.
func TestTheRelaySendsThroughSayAndHearsTheTurnEnd(t *testing.T) {
	h := newHarness(t, func(h *harness) {
		h.runner.Match["list-windows"] = sysdep.RunResult{Stdout: []byte("claude\t101\tclaude\t0\ncodex\t201\tcodex\t0\n")}
	})
	writeProc(t, h, 100, 1, "bash")
	writeProc(t, h, 101, 100, "claude")
	writeProc(t, h, 201, 1, "codex")
	writeProc(t, h, os.Getpid(), 201, "repose-hook")
	if err := h.srv.project.Setup(t.Context(), &guestdv1.SetupProject{ProjectSlug: "todo-app"}); err != nil {
		t.Fatal(err)
	}
	h.srv.watcher.Refresh(t.Context())
	c := hookClient(h.srv.HookSocketPath())
	post := func(path, body string) (int, map[string]any) {
		t.Helper()
		resp, err := c.Post("http://guestd"+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		return resp.StatusCode, m
	}

	resp, err := c.Get("http://guestd/relay/agents")
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Agents []struct {
			ID, Name string
			Self     bool
		}
	}
	_ = json.NewDecoder(resp.Body).Decode(&list)
	_ = resp.Body.Close()
	if len(list.Agents) != 2 || list.Agents[0].Name != "claude" || !list.Agents[1].Self {
		t.Fatalf("agents = %+v", list.Agents)
	}

	code, sent := post("/relay/send", `{"to":"claude","text":"run the tests"}`)
	if code != http.StatusOK || sent["state"] != "delivered" {
		t.Fatalf("send: %d %v", code, sent)
	}
	var typed string
	for _, call := range h.runner.Calls() {
		if len(call.Argv) == 3 && call.Argv[0] == "sh" && strings.Contains(call.Argv[2], "repose_pp=") {
			typed = call.Argv[2]
		}
	}
	codexID := list.Agents[1].ID
	if !strings.Contains(typed, "repose_pp='[from codex ("+codexID[:9]+")] run the tests") {
		t.Fatalf("typed:\n%s", typed)
	}

	for _, kind := range []string{"prompt", "completed"} {
		if code, _ := post("/", `{"agent":"claude","kind":"`+kind+`","summary":"3 passed","window":"claude"}`); code != http.StatusNoContent {
			t.Fatalf("%s hook: %d", kind, code)
		}
	}
	code, ev := post("/relay/wait", `{"timeout_s":2}`)
	if code != http.StatusOK || ev["kind"] != "turn_ended" || ev["reply_to"] != sent["msg_id"] || ev["summary"] != "3 passed" {
		t.Fatalf("wait: %d %v", code, ev)
	}
}
