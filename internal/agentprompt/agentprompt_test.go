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

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// ENG-232, I-1764, cr-say P1-1, P2-2: what each of Claude Code's screens
// that takes an Enter does to the guard, on 2.1.332's own screens
// captured from tmux. The trust dialog's default quits Claude Code;
// AskUserQuestion's picks option 1 for the user; the theme picker and the
// login method move to the next setup screen. Before cr-say, only the
// trust dialog was refused.
func TestGuardRefusesClaudeCodesScreens(t *testing.T) {
	for _, tc := range []struct {
		file string
		want int
	}{
		{"claude-2.1.332-trust.txt", ExitTrustDialog},
		{"claude-2.1.332-askuserquestion.txt", ExitQuestionDialog},
		{"claude-2.1.332-theme.txt", ExitSetupScreen},
		{"claude-2.1.332-login.txt", ExitSetupScreen},
		{"claude-2.1.332-prompt.txt", 0},
		// cr-say P3-8: the version images/guest/versions.json ships.
		{"claude-2.1.330-trust.txt", ExitTrustDialog},
		{"claude-2.1.330-askuserquestion.txt", ExitQuestionDialog},
		{"claude-2.1.330-theme.txt", ExitSetupScreen},
		{"claude-2.1.330-login.txt", ExitSetupScreen},
		{"claude-2.1.330-prompt.txt", 0},
		// ENG-308, I-1782: agy 1.5.20's first-run screens, which repose
		// never answers for the user (ai-agy's captures, I-1762).
		{"../../agentwindow/testdata/agy-screens/colour-scheme.txt", ExitSetupScreen},
		{"../../agentwindow/testdata/agy-screens/consent.txt", ExitSetupScreen},
		{"../../agentwindow/testdata/agy-screens/folder-trust.txt", ExitTrustDialog},
		// Review pass 1 (rv-guest P1-3, P2-1, P2-2), captured in the built
		// Ubuntu root from a2d593d2: Claude Code 2.1.330's API key question,
		// whose default "No" saves the key as rejected; Codex 0.171's sign-in,
		// whose Enter starts a ChatGPT sign-in; Gemini CLI 0.70's auth choice.
		{"claude-2.1.330-apikey.txt", ExitSetupScreen},
		{"codex-0.171-signin.txt", ExitSetupScreen},
		{"gemini-0.70-auth.txt", ExitSetupScreen},
		{"opencode-2.3.2-prompt.txt", 0},
		{"pi-1.6.0-prompt.txt", 0},
	} {
		if got := runGuard(t, fixture(t, tc.file), true); got != tc.want {
			t.Errorf("%s: exit %d, want %d", tc.file, got, tc.want)
		}
	}
}

// cr-say P2-3 and second pass P3-b: a transcript that quotes a
// dialog's lines, footer and options included, is not a dialog; only the dialog's own shape at the bottom
// of the screen is.
func TestGuardIgnoresAQuotedDialog(t *testing.T) {
	prompt := fixture(t, "claude-2.1.332-prompt.txt")
	quoted := "● The dialog offers two options:\n" +
		"  ❯ No, exit\n" +
		"  Yes, I trust this folder\n" +
		"● Read internal/agentprompt/agentprompt.go\n" +
		"  internal/agentprompt/agentprompt.go:149: \"Yes, I trust this folder\",\n" +
		"  New MCP server found in this project\n" +
		"  Enter to confirm · Esc to cancel\n" +
		"  Select login method:\n"
	i := strings.Index(prompt, "────")
	if i < 0 {
		t.Fatal("the prompt fixture has no input box")
	}
	screen := prompt[:i] + quoted + prompt[i:]
	if got := runGuard(t, screen, true); got != 0 {
		t.Fatalf("exit %d on a transcript quoting dialogs, want 0:\n%s", got, screen)
	}
}

func TestGuardReadsEveryDialog(t *testing.T) {
	footer := " Enter to confirm · Esc to cancel\n"
	for _, tc := range []struct {
		line string
		want int
	}{
		{" ❯ Yes, I trust this folder", ExitTrustDialog},
		{" Is this a project you created or one you trust? (Like your own code)", ExitTrustDialog},
		{" Do you trust the files in this folder?", ExitTrustDialog},
		{"  Trust this folder? Codex can read, edit and run files here", ExitTrustDialog},
		{" New MCP server found in this project: notes-db", ExitMCPDialog},
		{" Do you want to proceed?\n ❯ 1. Yes", ExitQuestionDialog},
	} {
		screen := "╭──────╮\n" + tc.line + "\n ❯ 1. No\n" + footer
		if got := runGuard(t, screen, true); got != tc.want {
			t.Errorf("exit %d on %q, want %d", got, tc.line, tc.want)
		}
	}
	if got := runGuard(t, "Press Enter to continue…\n", true); got != ExitQuestionDialog {
		t.Errorf("exit %d after a login, want %d", got, ExitQuestionDialog)
	}
	// cr-say P3-7: dialogs with no footer of Claude Code's, each string
	// checked in the pinned binary.
	for _, tc := range []struct {
		screen string
		want   int
	}{
		{"  Trust this folder? Codex can read, edit, and run files here\n  › 1. Yes, continue\n    2. No, quit\n", ExitTrustDialog},
		{"  Hooks need review\n  › 1. Trust all and continue\n    2. Continue without trusting (hooks won't run)\n", ExitQuestionDialog},
		{"│ ● 1. Trust folder (todo-app)        │\n│   2. Trust parent folder (dev)      │\n│   3. Don't trust                    │\n", ExitTrustDialog},
		{" Detected a custom API key in your environment\n ❯ 1. Yes\n   2. No (recommended)\n", ExitSetupScreen},
		{"● The guard knows Codex says Trust all and continue there.\n", 0},
		// Antigravity CLI 1.5.20, as cr-agy2 measured it.
		{" Do you trust the contents of this project?\n > Yes, I trust this folder\n   No, exit\n", ExitTrustDialog},
		{" [x] Yes, I agree to help improve Antigravity CLI by allowing Google to collect and use my Interactions data\n enter Toggle\n", ExitSetupScreen},
	} {
		if got := runGuard(t, tc.screen, true); got != tc.want {
			t.Errorf("exit %d on %q, want %d", got, tc.screen, tc.want)
		}
	}
}

// A screen with no dialog, and one that cannot be read, fall through to
// the typing: the submit script's own check says what it can then.
func TestGuardFallsThrough(t *testing.T) {
	if got := runGuard(t, "", false); got != 0 {
		t.Fatalf("exit %d on an unreadable screen, want 0", got)
	}
}

// The exit codes are read off a shell's exit by guestd, and the submit
// script's own code must not mean a dialog.
func TestGuardCodesAreTheirOwn(t *testing.T) {
	codes := map[int]bool{0: true, 1: true, ExitNotSubmitted: true}
	for _, c := range []int{ExitTrustDialog, ExitMCPDialog, ExitQuestionDialog, ExitSetupScreen} {
		if codes[c] {
			t.Fatalf("exit code %d is taken", c)
		}
		codes[c] = true
	}
	if g := Guard(TmuxShell("'=a:=b'")); !strings.Contains(g, "tmux capture-pane -p -t '=a:=b'") {
		t.Fatalf("the guard does not read the window's screen:\n%s", g)
	}
	// I-2089: `--` terminates send-keys options so a leading-dash prompt is literal.
	if s := For(TmuxShell("'%42'"), "- fix the bug"); !strings.Contains(s, `tmux send-keys -t '%42' -l -- "$repose_pp"`) {
		t.Fatalf("TmuxShell omits `--` before literal text:\n%s", s)
	}
}
