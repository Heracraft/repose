//go:build !windows

package agentwindow_test

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/agentwindow"
)

// waitFile waits for path and returns its contents.
func waitFile(t *testing.T, path string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if b, err := os.ReadFile(path); err == nil {
			return string(b)
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s never appeared", path)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// I-1941: a run window opens through a real tmux, prints its id and the
// server's pid and start time, and starts every agent on its prompt as
// the interactive form does.
func TestARunWindowPrintsItsIdentity(t *testing.T) {
	run, out := privateTmux(t)
	prompt := "-dash first, it's \"quoted\" and $(touch /tmp/pwned)"
	file := filepath.Join(t.TempDir(), "prompt")
	if err := os.WriteFile(file, []byte(prompt), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"claude", "codex", "gemini", "agy", "opencode", "pi"} {
		cmd, ok := agentwindow.NewRunWindowCommand("todo", "t-"+agent, agentwindow.Quote(t.TempDir()),
			agentwindow.RunWindow{Binary: agent, Prompt: prompt, PromptFile: file})
		if !ok {
			t.Fatalf("%s has no run window", agent)
		}
		o, err := run(cmd)
		if err != nil {
			t.Fatalf("%s: %v %s", agent, err, o)
		}
		f := strings.Fields(strings.TrimSpace(o))
		if len(f) != 3 || !strings.HasPrefix(f[0], "@") {
			t.Fatalf("%s: tmux printed %q, want `@N pid start`", agent, o)
		}
		server, _ := run("tmux display -p '#{pid} #{start_time}'")
		if f[1]+" "+f[2] != strings.TrimSpace(server) {
			t.Errorf("%s: identity %q, server %q", agent, o, server)
		}
		want, _ := agentwindow.PromptArgv(agent, prompt)
		if got := argvOf(t, out, agent); !equalWords(got, want) {
			t.Errorf("%s got %q, want %q", agent, got, want)
		}
	}
}

// A headless run's wrapper keeps the agent's output and its exit status
// in the run's directory, and the window closes when the agent exits.
func TestAHeadlessRunWindowKeepsOutputAndExitStatus(t *testing.T) {
	run, _ := privateTmux(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	// A claude that prints its argv and fails, as one that is not logged
	// in does.
	script := "#!/bin/sh\nprintf 'argv:%s|' \"$@\"; echo; echo 'Not logged in' >&2; exit 3\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	prompt := "-check the build, it's \"red\""
	file := filepath.Join(dir, "prompt")
	if err := os.WriteFile(file, []byte(prompt), 0o600); err != nil {
		t.Fatal(err)
	}
	w := agentwindow.RunWindow{Binary: "claude", Prompt: prompt, PromptFile: file, Headless: true,
		OutputFile: filepath.Join(dir, "output"), ExitFile: filepath.Join(dir, "exit"), OutputCap: 1 << 10}
	cmd, ok := agentwindow.NewRunWindowCommand("todo", "t-check", agentwindow.Quote(dir), w)
	if !ok {
		t.Fatal("claude has no headless run window")
	}
	// tmux gives a new window the PATH of the client that asked for it,
	// over `-e PATH=` and the server's own, so the stand-in goes first on
	// the client's PATH.
	o, err := run("PATH=" + agentwindow.Quote(bin) + ":$PATH; " + cmd)
	if err != nil {
		t.Fatalf("%v %s", err, o)
	}
	id := strings.Fields(o)[0]
	if got := strings.TrimSpace(waitFile(t, w.ExitFile)); got != "3" {
		t.Errorf("exit status %q, want 3", got)
	}
	got := waitFile(t, w.OutputFile)
	if !strings.Contains(got, "argv:-p|argv:--|argv:"+prompt+"|") || !strings.Contains(got, "Not logged in") {
		t.Errorf("output %q", got)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		ws, _ := run("tmux list-windows -a -F '#{window_id}'")
		if !strings.Contains(ws, id+"\n") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("window %s is still open after the agent exited", id)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// The output keeps its last OutputCap bytes, not its first.
func TestAHeadlessRunKeepsTheOutputsTail(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("needs bash")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	_ = os.MkdirAll(bin, 0o755)
	script := "#!/bin/sh\ni=0; while [ $i -lt 500 ]; do echo line$i; i=$((i+1)); done\n"
	if err := os.WriteFile(filepath.Join(bin, "pi"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "prompt")
	_ = os.WriteFile(file, []byte("go"), 0o600)
	w := agentwindow.RunWindow{Binary: "pi", Prompt: "go", PromptFile: file, Headless: true,
		OutputFile: filepath.Join(dir, "output"), ExitFile: filepath.Join(dir, "exit"), OutputCap: 64}
	start, _ := w.Command()
	c := exec.Command("bash", "-c", "bash -c "+start)
	c.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if o, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, o)
	}
	b, _ := os.ReadFile(w.OutputFile)
	if len(b) != 64 || !strings.HasSuffix(string(b), "line499\n") {
		t.Errorf("output is %d bytes ending %q", len(b), b)
	}
	if e, _ := os.ReadFile(w.ExitFile); strings.TrimSpace(string(e)) != "0" {
		t.Errorf("exit %q", e)
	}
}

// With dev's user manager, the agent runs in the run's own scope, and
// stopping the scope ends the agent and every process it started. Run on
// a machine with a user manager (a repose guest, the dev box); skipped
// elsewhere.
func TestARunWindowStartsTheAgentInItsScope(t *testing.T) {
	// Where the command itself looks when the variable is unset, so a
	// caller's environment without it (a clean `env -i`, a service) does
	// not skip this on a machine that has the manager.
	rt := os.Getenv("XDG_RUNTIME_DIR")
	if rt == "" {
		rt = "/run/user/" + strconv.Itoa(os.Getuid())
	}
	if _, err := os.Stat(filepath.Join(rt, "systemd/private")); err != nil {
		t.Skip("no systemd user manager")
	}
	// For this test's own systemctl --user; the window below still gets
	// none.
	t.Setenv("XDG_RUNTIME_DIR", rt)
	if _, err := exec.LookPath("systemd-run"); err != nil {
		t.Skip("no systemd-run")
	}
	run, _ := privateTmux(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	_ = os.MkdirAll(bin, 0o755)
	// A claude that starts a child, as a dev server is, and waits.
	script := "#!/bin/sh\nsleep 300 &\necho $! > " + agentwindow.Quote(filepath.Join(dir, "child.tmp")) +
		" && mv -f " + agentwindow.Quote(filepath.Join(dir, "child.tmp")) + " " + agentwindow.Quote(filepath.Join(dir, "child")) +
		"\ncat /proc/self/cgroup > " + agentwindow.Quote(filepath.Join(dir, "cgroup.tmp")) +
		" && mv -f " + agentwindow.Quote(filepath.Join(dir, "cgroup.tmp")) + " " + agentwindow.Quote(filepath.Join(dir, "cgroup")) + "\nwait\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "prompt")
	_ = os.WriteFile(file, []byte("go"), 0o600)
	var b [6]byte
	_, _ = rand.Read(b[:])
	unit := "repose-run-test-" + hex.EncodeToString(b[:])
	t.Cleanup(func() { _ = exec.Command("systemctl", "--user", "stop", unit+".scope").Run() })
	cmd, _ := agentwindow.NewRunWindowCommand("todo", "t-scope", agentwindow.Quote(dir),
		agentwindow.RunWindow{Binary: "claude", Prompt: "go", PromptFile: file, Scope: unit})
	// The window gets no XDG_RUNTIME_DIR and no session bus, as one in a
	// guest's tmux may not: the command's own default must find dev's
	// manager.
	if o, err := run("tmux set-environment -g -r XDG_RUNTIME_DIR; tmux set-environment -g -r DBUS_SESSION_BUS_ADDRESS; " +
		"unset XDG_RUNTIME_DIR DBUS_SESSION_BUS_ADDRESS; PATH=" + agentwindow.Quote(bin) + ":$PATH; " + cmd); err != nil {
		t.Fatalf("%v %s", err, o)
	}
	if cg := waitFile(t, filepath.Join(dir, "cgroup")); !strings.Contains(cg, "/"+unit+".scope") {
		t.Fatalf("the agent runs in %q, want the scope %s", cg, unit)
	}
	child := strings.TrimSpace(waitFile(t, filepath.Join(dir, "child")))
	if o, err := exec.Command("systemctl", "--user", "stop", unit+".scope").CombinedOutput(); err != nil {
		t.Fatalf("stop: %v %s", err, o)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat("/proc/" + child); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the agent's child %s outlived its scope", child)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// ENG-386: a run for a project whose tmux session does not exist opens
// the session first, and a session whose name only starts with the
// slug (`todo` against `tod`) is never the one the window lands in.
func TestARunWindowOpensAMissingSessionByItsExactName(t *testing.T) {
	run, _ := privateTmux(t)
	// The stand-in claude exits at once and its window goes with it,
	// sometimes before the question below is asked: it held only where
	// tmux took a moment to put the pane in a systemd scope, and failed
	// with XDG_RUNTIME_DIR unset (2026-12-21). Keep the window.
	if o, err := run("tmux set-option -g remain-on-exit on"); err != nil {
		t.Fatalf("%v %s", err, o)
	}
	cmd, ok := agentwindow.NewRunWindowCommand("tod", "t-claude", agentwindow.Quote(t.TempDir()),
		agentwindow.RunWindow{Binary: "claude", Prompt: "hi", PromptFile: writePrompt(t, "hi")})
	if !ok {
		t.Fatal("claude has no run window")
	}
	o, err := run(cmd)
	if err != nil {
		t.Fatalf("%v %s", err, o)
	}
	id := strings.Fields(o)[0]
	got, err := run("tmux display -p -t " + id + " '#{session_name}'")
	if err != nil || strings.TrimSpace(got) != "tod" {
		t.Fatalf("window %s is in session %q (%v), want tod", id, got, err)
	}
	if ws, _ := run("tmux list-windows -t =todo -F '#{window_name}'"); strings.Contains(ws, "t-claude") {
		t.Errorf("the run opened in todo: %q", ws)
	}
}

func writePrompt(t *testing.T, s string) string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "prompt")
	if err := os.WriteFile(f, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}
