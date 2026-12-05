//go:build !windows

package agentwindow_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/agentwindow"
)

// longPrompt is a prompt of n bytes holding everything a shell or an
// argv parser could take for something else: a leading dash, both
// quotes, $, a backtick, a command substitution, newlines and tabs.
func longPrompt(n int) string {
	head := "--help is not a flag here. It's \"quoted\", costs $HOME and `whoami` and $(touch /tmp/pwned)\n\tand ends\n"
	var b strings.Builder
	b.WriteString(head)
	for b.Len() < n {
		b.WriteString("Read the alert, find the runbook, it's fine; then $(echo nothing) and `nothing`.\n")
	}
	return b.String()[:n]
}

// privateTmux is a tmux server of the test's own (TMUX_TMPDIR in a
// temporary folder, never the user's server), a session `todo`, a HOME of
// its own so the agents' trust scripts write nowhere real, and every
// agent replaced by a script that writes the argv it was started with,
// NUL-separated, to out/<agent>.
func privateTmux(t *testing.T) (run func(string) (string, error), out string) {
	t.Helper()
	for _, bin := range []string{"tmux", "bash"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip("needs " + bin)
		}
	}
	// A short folder: a unix socket path has 108 bytes.
	dir, err := os.MkdirTemp("", "aw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	home, bin := filepath.Join(dir, "h"), filepath.Join(dir, "b")
	out = filepath.Join(dir, "o")
	for _, d := range []string{home, bin, out} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Every `tmux` the tests run, and every one a window runs, is this
	// shim: the real tmux pinned to this test's own socket with -S, which
	// tmux prefers to TMUX and TMUX_TMPDIR, so no call can reach the
	// server the test itself runs under.
	realTmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("needs tmux")
	}
	shim := "#!/bin/sh\nexec " + agentwindow.Quote(realTmux) + " -S " + agentwindow.Quote(filepath.Join(dir, "s")) + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"claude", "codex", "gemini", "agy", "opencode", "pi"} {
		script := "#!/bin/sh\nprintf '%s\\0' \"$@\" > " + agentwindow.Quote(filepath.Join(out, agent)) + ".tmp && mv " +
			agentwindow.Quote(filepath.Join(out, agent)) + ".tmp " + agentwindow.Quote(filepath.Join(out, agent)) + "\n"
		if err := os.WriteFile(filepath.Join(bin, agent), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var env []string
	for _, kv := range os.Environ() {
		switch strings.SplitN(kv, "=", 2)[0] {
		case "HOME", "TMUX", "TMUX_PANE", "TMUX_TMPDIR", "PATH":
		default:
			env = append(env, kv)
		}
	}
	env = append(env, "HOME="+home, "TMUX_TMPDIR="+dir, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	run = func(script string) (string, error) {
		c := exec.Command("bash", "-c", script)
		c.Env = env
		o, err := c.CombinedOutput()
		return string(o), err
	}
	if o, err := run("tmux -f /dev/null new-session -d -s todo -n shell -x 120 -y 30"); err != nil {
		t.Fatalf("tmux: %v %s", err, o)
	}
	t.Cleanup(func() { _, _ = run("tmux kill-server") })
	return run, out
}

// argvOf waits for the stand-in agent's argv.
func argvOf(t *testing.T, out, agent string) []string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, err := os.ReadFile(filepath.Join(out, agent))
		if err == nil {
			return strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00")
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s never started", agent)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// I-1904: a trigger's prompt up to the 64 KB cap, plus the event note,
// reaches every agent as its own argv word through a real tmux. tmux
// takes a command of at most 16 KiB in one message ("command too long"),
// so a prompt carried in the new-window command failed past about 15 KB
// and the run ended no_agent; the window reads it from the run's file.
func TestALongPromptReachesEveryAgentThroughTmux(t *testing.T) {
	run, out := privateTmux(t)
	prompt := longPrompt(64<<10) + "\n\nThe event that started this run is in the file /x/payload."
	file := filepath.Join(t.TempDir(), "prompt")
	if err := os.WriteFile(file, []byte(prompt), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"claude", "codex", "gemini", "agy", "opencode", "pi"} {
		cmd, ok := agentwindow.NewWindowFromFile("todo", "t-"+agent, agentwindow.Quote(t.TempDir()), agent, prompt, file, "")
		if !ok {
			t.Errorf("%s has no file form", agent)
			continue
		}
		if o, err := run(cmd); err != nil {
			t.Errorf("%s: the window did not open: %v %s", agent, err, strings.TrimSpace(o))
			continue
		}
		want, _ := agentwindow.PromptArgv(agent, prompt)
		if got := argvOf(t, out, agent); !equalWords(got, want) {
			t.Errorf("%s got %d words (%d bytes), want %d words (%d bytes)", agent, len(got), size(got), len(want), size(want))
		}
	}
}

func equalWords(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !bytes.Equal([]byte(a[i]), []byte(b[i])) {
			return false
		}
	}
	return true
}

func size(words []string) int {
	n := 0
	for _, w := range words {
		n += len(w)
	}
	return n
}

// The file form refuses what the argv form refuses, and its tmux command
// does not grow with the prompt.
func TestTheFileFormRefusesWhatTheArgvFormDoes(t *testing.T) {
	for _, c := range []struct{ binary, prompt string }{
		{"pi", "@notes.md read this"},
		{"nonesuch", "hi"},
		{"claude", ""},
	} {
		if _, ok := agentwindow.NewWindowFromFile("s", "w", "'/d'", c.binary, c.prompt, "/f", ""); ok {
			t.Errorf("%s took %q from a file", c.binary, c.prompt)
		}
	}
	short, _ := agentwindow.NewWindowFromFile("s", "w", "'/d'", "codex", "hi", "/f", "")
	long, _ := agentwindow.NewWindowFromFile("s", "w", "'/d'", "codex", longPrompt(64<<10), "/f", "")
	if short != long || strings.Contains(long, "Read the alert") {
		t.Errorf("the command carries the prompt:\n%s", long)
	}
}
