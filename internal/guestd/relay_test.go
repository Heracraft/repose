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
	"github.com/heracraft/repose/internal/guestd/hooks"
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
func TestRelayThroughSay(t *testing.T) {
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
	// The caller comes first (DECISIONS I-2632).
	if len(list.Agents) != 2 || !list.Agents[0].Self || list.Agents[1].Name != "claude" {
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
	codexID := list.Agents[0].ID
	if !strings.Contains(typed, "repose_pp='[from codex ("+codexID[:9]+")] run the tests") {
		t.Fatalf("typed:\n%s", typed)
	}

	// Claude's own hooks run under claude (pid 101), not codex (pid 201) (ENG-318).
	writeProc(t, h, os.Getpid(), 101, "repose-hook")
	for _, kind := range []string{"prompt", "completed"} {
		if code, _ := post("/", `{"agent":"claude","kind":"`+kind+`","summary":"3 passed","window":"claude"}`); code != http.StatusNoContent {
			t.Fatalf("%s hook: %d", kind, code)
		}
	}
	writeProc(t, h, os.Getpid(), 201, "repose-hook")
	code, ev := post("/relay/wait", `{"timeout_s":2}`)
	if code != http.StatusOK || ev["kind"] != "turn_ended" || ev["reply_to"] != sent["msg_id"] || ev["summary"] != "3 passed" {
		t.Fatalf("wait: %d %v", code, ev)
	}
}

// I-2089, I-2090 end to end in guestd: two tmux windows both named `agy`
// (as tmux automatic-rename creates) appear distinctly with their pane and
// branch, sending by branch targets the immutable "%pane_id" with `--`, and
// non-blocking wait reports live peer status.
func TestRelayDuplicateAgyWindowsAndBranchAddressing(t *testing.T) {
	repo := t.TempDir()
	wt := t.TempDir()
	mustMkdir(t, filepath.Join(repo, ".git", "worktrees", "wt"))
	mustWrite(t, filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/main\n")
	mustWrite(t, filepath.Join(repo, ".git", "worktrees", "wt", "HEAD"), "ref: refs/heads/agent-relay-ux\n")
	mustWrite(t, filepath.Join(wt, ".git"), "gitdir: "+filepath.Join(repo, ".git", "worktrees", "wt")+"\n")

	h := newHarness(t, func(h *harness) {
		h.runner.Match["list-windows"] = sysdep.RunResult{Stdout: []byte(
			"agy\t101\tagy\t0\t%10\t@10\t2\t0\t" + repo + "\n" +
				"agy\t201\tagy\t0\t%42\t@42\t4\t0\t" + wt + "\n",
		)}
	})
	writeProc(t, h, 100, 1, "bash")
	writeProc(t, h, 101, 100, "agy")
	writeProc(t, h, 201, 100, "agy")
	writeProc(t, h, os.Getpid(), 101, "repose-hook")
	if err := h.srv.project.Setup(t.Context(), &guestdv1.SetupProject{ProjectSlug: "kanali"}); err != nil {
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
			ID, Name, Branch, Pane string
			Self                   bool
		}
	}
	_ = json.NewDecoder(resp.Body).Decode(&list)
	_ = resp.Body.Close()
	if len(list.Agents) != 2 || list.Agents[0].Name != "agy" || list.Agents[1].Name != "agy#4" || list.Agents[1].Branch != "agent-relay-ux" || list.Agents[1].Pane != "%42" {
		t.Fatalf("agents = %+v", list.Agents)
	}

	code, sent := post("/relay/send", `{"to":"agent-relay-ux","text":"- verify relay tests","reply_to":"req-1"}`)
	if code != http.StatusOK || sent["state"] != "delivered" || sent["to_name"] != "agy#4" {
		t.Fatalf("send: %d %v", code, sent)
	}
	var typed string
	for _, call := range h.runner.Calls() {
		if len(call.Argv) == 3 && call.Argv[0] == "sh" && strings.Contains(call.Argv[2], "repose_pp=") {
			typed = call.Argv[2]
		}
	}
	for _, want := range []string{
		`tmux send-keys -t '%42' -l -- "$repose_pp"`,
		"[reply_to req-1] - verify relay tests",
		"reply_to=" + sent["msg_id"].(string),
	} {
		if !strings.Contains(typed, want) {
			t.Fatalf("typed lacks %q:\n%s", want, typed)
		}
	}

	code, ev := post("/relay/wait", `{"from":"agent-relay-ux","block":false}`)
	if code != http.StatusOK || ev["kind"] != "timeout" || ev["hint"] == "" {
		t.Fatalf("non-blocking wait: %d %v", code, ev)
	}
}

// I-1786 with ENG-256: a Claude Code with no terminal (Desktop's) is
// reached through its inbox, by say's own `guestd claude-inbox`, with
// the sender's prefix in the posted text; the delivery sets say's mark,
// so the prompt it starts is not presence (ENG-257); and its turn's end
// comes back to the sender.
func TestRelayToAnInbox(t *testing.T) {
	h := newHarness(t, func(h *harness) {
		h.runner.Match["list-windows"] = sysdep.RunResult{Stdout: []byte("codex\t201\tcodex\t0\n")}
	})
	writeProc(t, h, 201, 1, "codex")
	writeProc(t, h, 501, 1, "claude")
	writeProc(t, h, os.Getpid(), 201, "repose-hook")
	if err := h.srv.project.Setup(t.Context(), &guestdv1.SetupProject{ProjectSlug: "todo-app"}); err != nil {
		t.Fatal(err)
	}
	h.srv.watcher.Refresh(t.Context())
	h.srv.watcher.SetSelf("/usr/local/bin/guestd")
	desktop := "501:0"
	h.srv.onAgentHook(hooks.AgentHook{Agent: "claude", Kind: "session_start", Proc: desktop, Inbox: "/run/user/1000/cc-socks/501.sock"})
	id := h.srv.watcher.WireID(desktop)

	c := hookClient(h.srv.HookSocketPath())
	resp, err := c.Post("http://guestd/relay/send", "application/json", strings.NewReader(`{"to":"`+id+`","text":"review the diff"}`))
	if err != nil {
		t.Fatal(err)
	}
	var sent map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&sent)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || sent["state"] != "delivered" {
		t.Fatalf("send: %d %v", resp.StatusCode, sent)
	}
	var posted map[string]any
	for _, call := range h.runner.Calls() {
		if len(call.Argv) == 2 && call.Argv[1] == "claude-inbox" {
			if call.User != "dev" {
				t.Fatalf("claude-inbox ran as %q", call.User)
			}
			_ = json.Unmarshal(call.Stdin, &posted)
		}
	}
	text, _ := posted["text"].(string)
	if !strings.HasPrefix(text, "[from codex (a") || !strings.Contains(text, "] review the diff\n\n(reply with agent_send to a") {
		t.Fatalf("posted text = %q", text)
	}
	// cr-say pass 2 P1: Claude Code drops a message identical to the last
	// one from the same sender, so each relay message has its own from.
	resp, err = c.Post("http://guestd/relay/send", "application/json", strings.NewReader(`{"to":"`+id+`","text":"review the diff"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	var froms []string
	for _, call := range h.runner.Calls() {
		if len(call.Argv) == 2 && call.Argv[1] == "claude-inbox" {
			var req map[string]any
			_ = json.Unmarshal(call.Stdin, &req)
			f, _ := req["from"].(string)
			froms = append(froms, f)
		}
	}
	if len(froms) != 2 || froms[0] == froms[1] || !strings.HasPrefix(froms[0], "uds:/run/repose/say-") {
		t.Fatalf("froms = %q, want two distinct per-message addresses", froms)
	}
	if !h.srv.watcher.TakeDelivered(desktop, h.srv.now()) {
		t.Fatal("the relay's delivery did not set say's mark, so its prompt would count as presence")
	}
	h.srv.onAgentHook(hooks.AgentHook{Agent: "claude", Kind: "prompt", Proc: desktop})
	h.srv.onAgentHook(hooks.AgentHook{Agent: "claude", Kind: "completed", Proc: desktop, Summary: "looks fine"})
	resp, err = c.Post("http://guestd/relay/wait", "application/json", strings.NewReader(`{"timeout_s":2}`))
	if err != nil {
		t.Fatal(err)
	}
	var ev map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&ev)
	_ = resp.Body.Close()
	if ev["kind"] != "turn_ended" || ev["from"] != id || ev["summary"] != "looks fine" || ev["reply_to"] != sent["msg_id"] {
		t.Fatalf("wait = %v", ev)
	}
}

// I-1786, cr-relay pass 3 P2-4: the switch reaches a running machine at
// once, with the trigger set: off, every tool says so; on again, they
// answer; a set without the field leaves it as it is.
func TestTheSwitchReachesARunningMachine(t *testing.T) {
	h := newHarness(t)
	writeProc(t, h, os.Getpid(), 1, "repose-hook")
	if err := h.srv.project.Setup(t.Context(), &guestdv1.SetupProject{ProjectSlug: "todo-app", ProjectJson: []byte(`{"slug":"todo-app","agent_relay":true}`)}); err != nil {
		t.Fatal(err)
	}
	c := hookClient(h.srv.HookSocketPath())
	list := func() int {
		resp, err := c.Get("http://guestd/relay/agents")
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	set := func(on *bool) {
		if resp := h.do(t, &guestdv1.Request{Req: &guestdv1.Request_SetTriggers{SetTriggers: &guestdv1.SetTriggers{AgentRelay: on}}}); !resp.GetOk() {
			t.Fatalf("SetTriggers: %+v", resp.GetError())
		}
	}
	if code := list(); code != http.StatusOK {
		t.Fatalf("on: %d", code)
	}
	off, on := false, true
	set(&off)
	if code := list(); code != http.StatusConflict {
		t.Fatalf("after off: %d, want the relay_off refusal", code)
	}
	set(nil)
	if code := list(); code != http.StatusConflict {
		t.Fatalf("a set without the field turned it back on: %d", code)
	}
	set(&on)
	if code := list(); code != http.StatusOK {
		t.Fatalf("after on: %d", code)
	}
	b, _ := os.ReadFile(h.paths.ProjectJSON())
	if !strings.Contains(string(b), `"slug": "todo-app"`) {
		t.Fatalf("project.json lost its other keys: %s", b)
	}
}

// cr-relay pass 4 (kept as a test): the target's prompt hook fires while say's
// submit script is still running (it sleeps after the Enter), which is
// before say reports the message typed. The relay must still report
// the turn that message started.
func TestRelayPromptBeforeTyped(t *testing.T) {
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
		resp, err := c.Post("http://guestd"+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Error(err)
			return 0, nil
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		return resp.StatusCode, m
	}
	fired := false
	h.runner.Hook = func(spec sysdep.RunSpec) {
		if !fired && len(spec.Argv) == 3 && spec.Argv[0] == "sh" && strings.Contains(spec.Argv[2], "repose_pp=") {
			fired = true
			// Claude Code's UserPromptSubmit runs under claude (pid 101), during the script's sleep (ENG-318).
			writeProc(t, h, os.Getpid(), 101, "repose-hook")
			post("/", `{"agent":"claude","kind":"prompt","window":"claude"}`)
			writeProc(t, h, os.Getpid(), 201, "repose-hook")
		}
	}
	code, sent := post("/relay/send", `{"to":"claude","text":"run the tests"}`)
	if code != http.StatusOK || sent["state"] != "delivered" || !fired {
		t.Fatalf("send: %d %v fired=%v", code, sent, fired)
	}
	writeProc(t, h, os.Getpid(), 101, "repose-hook")
	post("/", `{"agent":"claude","kind":"completed","summary":"3 passed","window":"claude"}`)
	writeProc(t, h, os.Getpid(), 201, "repose-hook")
	code, ev := post("/relay/wait", `{"timeout_s":2}`)
	if code != http.StatusOK || ev["kind"] != "turn_ended" || ev["reply_to"] != sent["msg_id"] {
		t.Fatalf("wait after the message's turn: %d %v; want turn_ended reply_to %v", code, ev, sent["msg_id"])
	}
}
