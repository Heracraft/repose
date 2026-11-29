package agentprompt

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runGuard runs Guard in front of a stand-in for the rest of the submit
// script, against a screen read from a file, and returns its exit code.
// The stand-in exits 0 so falling through is told apart from a refusal.
func runGuard(t *testing.T, screen string, readable bool) int {
	t.Helper()
	f := filepath.Join(t.TempDir(), "screen")
	if readable {
		if err := os.WriteFile(f, []byte(screen), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sh := Shell{Capture: "cat " + Quote(f), Text: "true", Enter: "true"}
	err := exec.Command("sh", "-c", Guard(sh)+"exit 0\n").Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &ee):
		return ee.ExitCode()
	}
	t.Fatal(err)
	return -1
}

// ENG-232, I-1764: a Claude Code at its folder trust dialog quits on the
// Enter a typed message ends with, since the dialog's default is "No,
// exit". The screen is Claude Code 2.1.332's own, captured from tmux.
func TestGuardRefusesClaudeCodesTrustDialog(t *testing.T) {
	b, err := os.ReadFile("testdata/claude-2.1.332-trust.txt")
	if err != nil {
		t.Fatal(err)
	}
	if got := runGuard(t, string(b), true); got != ExitTrustDialog {
		t.Fatalf("exit %d on Claude Code's trust dialog, want %d", got, ExitTrustDialog)
	}
}

func TestGuardReadsEveryDialog(t *testing.T) {
	for _, d := range Dialogs {
		want := ExitTrustDialog
		if d == MCPDialog {
			want = ExitMCPDialog
		}
		screen := "╭──────╮\n " + d + ": notes-db\n ❯ 1. No\n"
		if got := runGuard(t, screen, true); got != want {
			t.Errorf("exit %d on %q, want %d", got, d, want)
		}
	}
}

// A screen with no dialog, and one that cannot be read, fall through to
// the typing: the submit script's own check says what it can then.
func TestGuardFallsThrough(t *testing.T) {
	prompt := "╭───────────────╮\n│ > Try \"fix the failing test\" │\n╰───────────────╯\n  ? for shortcuts\n"
	if got := runGuard(t, prompt, true); got != 0 {
		t.Fatalf("exit %d at Claude Code's prompt, want 0", got)
	}
	if got := runGuard(t, "", false); got != 0 {
		t.Fatalf("exit %d on an unreadable screen, want 0", got)
	}
}

// The exit codes are read off a shell's exit by guestd, and the submit
// script's own code must not mean a dialog.
func TestGuardCodesAreTheirOwn(t *testing.T) {
	codes := map[int]bool{0: true, 1: true, ExitNotSubmitted: true}
	for _, c := range []int{ExitTrustDialog, ExitMCPDialog} {
		if codes[c] {
			t.Fatalf("exit code %d is taken", c)
		}
		codes[c] = true
	}
	if g := Guard(TmuxShell("'=a:=b'")); !strings.Contains(g, "tmux capture-pane -p -t '=a:=b'") {
		t.Fatalf("the guard does not read the window's screen:\n%s", g)
	}
}
