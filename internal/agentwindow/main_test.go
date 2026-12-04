package agentwindow_test

import (
	"fmt"
	"os"
	"os/exec"
	"testing"
)

// TestMain keeps every tmux this package's tests start away from the tmux
// server the test runs under. On a repose machine `go test` runs inside
// the project's own tmux, where TMUX names the server that holds the
// user's agents; a bare `tmux` from any process that inherits it talks to
// that server, and a `kill-server` or `kill-window` there ends the
// session that ran the test (2026-12-04, a test run killed the Claude
// session driving it). With TMUX unset and TMUX_TMPDIR pointing at a
// folder of its own, a tmux that escapes privateTmux's shim still reaches
// only a server this binary made.
func TestMain(m *testing.M) {
	for _, k := range []string{"TMUX", "TMUX_PANE"} {
		_ = os.Unsetenv(k)
	}
	dir, err := os.MkdirTemp("", "awm")
	if err != nil {
		fmt.Fprintln(os.Stderr, "agentwindow tests:", err)
		os.Exit(1)
	}
	_ = os.Setenv("TMUX_TMPDIR", dir)
	code := m.Run()
	// A server something started on that folder's default socket ends
	// with the run, before its folder goes.
	if os.Getenv("TMUX") == "" && os.Getenv("TMUX_TMPDIR") == dir {
		_ = exec.Command("tmux", "kill-server").Run()
	}
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
