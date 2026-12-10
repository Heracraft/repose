// Package agentprompt generates the shell script that puts a prompt into
// a running agent's terminal and checks that the agent took it.
//
// It is a leaf package because two programs need the same script and
// neither may import the other: the CLI types a prompt over ssh
// (`repose run -w WINDOW -p TEXT`), and guestd types one from inside the
// guest when a `repose say` arrives (DECISIONS I-1144). Keeping one
// generator keeps I-752's check and retries in one place; two copies is
// how one of them would quietly lose the retry.
package agentprompt

import (
	"fmt"
	"strings"
)

// Typing a prompt is not submitting it (DECISIONS I-752). `repose run -p
// PROMPT` typed the prompt and pressed Enter, and once in a while the
// agent took the text and not the Enter: the prompt sat in Claude Code's
// input, the command printed "Ready" and exited 0, and the machine
// reported the agent idle. The race is not a slow start — the path that
// waits for the pane to go idle loses it too — so the fix is to check
// the terminal afterwards instead of waiting longer: the screen the
// prompt was typed into, unchanged after Enter, means the Enter was
// dropped, and Enter is pressed again, up to EnterTries times.

// ExitNotSubmitted is the script's exit code when the prompt was typed
// and the agent never took it. It is internal/cli's typeExitNotSubmitted
// and must stay the same number: the CLI reads it off an ssh exit.
const ExitNotSubmitted = 5

// EnterTries is how many Enters the submit script presses before it
// gives up; EnterPause is how long it waits before each check, as a
// shell `sleep` argument. Variables so a test can shorten the wait.
//
// The span is NOT the variable, and this was measured rather than
// reasoned (I-752, 2026-10-17). Live on a real `small` against prod:
// 4 Enters over about two seconds submitted 2 prompts in 10, and 30
// Enters over about a minute submitted 0 in 9, against a baseline of 1
// in 10 with no retrying at all. Widening it bought nothing and cost a
// minute of pressing Enter into a pane that was never going to take it,
// so it stays narrow. What the retries cannot fix is in I-752: a fresh
// agent satisfies the waiter's readiness gate while still not accepting
// a submission. A `repose say` does not meet that case: it is typed
// into an agent whose own hook says it is idle at its prompt.
var (
	EnterTries = 4
	EnterPause = "0.5"
)

// HeadRunes bounds the needle Head builds: short enough to sit on one
// line of any terminal the agent runs in, since a wrapped line would not
// be found in the screen.
const HeadRunes = 24

// Head is what the submit script looks for on the screen: the start of
// the prompt's first line with anything in it. "" when the prompt has no
// such line, and then nothing is checked.
func Head(prompt string) string {
	for _, l := range strings.Split(prompt, "\n") {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		if r := []rune(l); len(r) > HeadRunes {
			return string(r[:HeadRunes])
		}
		return l
	}
	return ""
}

// Shell is what one terminal gives the submit script: the shell to print
// its screen, to type the prompt in $repose_pp, and to press Enter. tmux
// and herdr each have their own (TmuxShell, HerdrShell).
type Shell struct {
	Capture string
	Text    string
	Enter   string
}

// Script types $repose_pp, presses Enter, and presses Enter again while
// the screen it typed into has not changed. It exits ExitNotSubmitted
// when the prompt is still sitting there after the last try, 0 once the
// screen has moved on, and 0 without checking anything when $repose_hd
// (Head) never showed on the screen: the check can say nothing then, and
// the Enter stands as it did before. The screen is read a pause after
// the prompt is typed, since a terminal shows what it was sent when it
// next draws, not when the keys land. The caller sets $repose_pp and
// $repose_hd; For writes both.
func Script(sh Shell) string {
	return fmt.Sprintf(`%[1]s || exit 1
sleep %[4]s
repose_st=$(%[2]s 2>/dev/null)
%[3]s || exit 1
printf '%%s\n' "$repose_st" | grep -qF -e "$repose_hd" || exit 0
repose_sn=0
while :; do
  sleep %[4]s
  [ "$(%[2]s 2>/dev/null)" = "$repose_st" ] || exit 0
  repose_sn=$((repose_sn + 1))
  [ "$repose_sn" -lt %[5]d ] || exit %[6]d
  %[3]s || exit 1
done
`, sh.Text, sh.Capture, sh.Enter, EnterPause, EnterTries, ExitNotSubmitted)
}

// For is Script for one prompt: the prompt and the head to look for are
// written once, into the shell variables the script reads. Nothing logs
// either (the CLI's sshLabel calls a script a script; guestd never logs
// a command line).
func For(sh Shell, prompt string) string {
	head := Head(prompt)
	assign := fmt.Sprintf("repose_pp=%s\nrepose_hd=%s\n", Quote(prompt), Quote(head))
	if head == "" {
		// Nothing to look for on the screen: type it as before.
		return assign + sh.Text + "\n" + sh.Enter + "\n"
	}
	return assign + Script(sh)
}

// Dialogs are lines an agent's dialog shows that a typed prompt must not
// answer, since the Enter that submits a prompt picks the dialog's
// default instead: Claude Code's folder trust dialog, in the wording of
// 2.1.283 to 2.1.332 and of earlier releases ("No, exit" is its default,
// so the Enter quits Claude Code, ENG-232), Codex's (0.157), and Claude
// Code's dialog for a server in the checkout's .mcp.json (MCPDialog).
// Matching one only stops the typing; nothing ever presses a key in the
// dialog (DECISIONS I-486, I-544, I-1764). The CLI's wait for a fresh
// window and guestd's `repose say` read this one list.
var Dialogs = []string{
	"Yes, I trust this folder",
	"Is this a project you created or one you trust",
	"Do you trust the files in this folder?",
	"Trust this folder? Codex",
	MCPDialog,
}

// MCPDialog is the line of Claude Code's dialog for a server in the
// checkout's .mcp.json it has no answer for, shown outside
// bypassPermissions (2.1.283). Its default leaves the server off, so a
// typed Enter would answer it (I-556).
const MCPDialog = "New MCP server found in this project"

// Guard's exit codes: the screen shows a folder trust dialog
// (ExitTrustDialog), Claude Code's .mcp.json dialog (ExitMCPDialog), any
// other dialog an Enter would answer, such as AskUserQuestion, plan
// approval or a permission prompt (ExitQuestionDialog), or an agent's
// setup screens before its session starts (ExitSetupScreen). They follow
// ExitNotSubmitted and must not collide with it.
const (
	ExitTrustDialog    = 6
	ExitMCPDialog      = 7
	ExitQuestionDialog = 8
	ExitSetupScreen    = 9
)

// GuardTail is how many non-empty lines at the bottom of the screen Guard
// reads. A dialog sits at the bottom with its footer last; a transcript
// above the agent's input box is not read.
const GuardTail = 14

// dialogFooters are the footers of the dialogs an Enter answers, as the
// whole start of a line with at most one space before it. Claude Code
// 2.1.330 to 2.1.332 draws "Enter to confirm · Esc to cancel" under its
// trust and .mcp.json dialogs, "Enter to select · ↑/↓ to navigate · Esc
// to cancel" under AskUserQuestion, plan approval and permission prompts,
// and "Press Enter to continue…" after a login; its transcript is
// indented by two spaces or starts with a marker, so a quoted footer does
// not match (cr-say P2-3).
//
// Antigravity CLI 1.5.20 draws "  ↑/↓ Navigate · enter Confirm" (or
// "enter Toggle") under its first-run screens and folder trust (ai-agy's
// captures, internal/agentwindow/testdata/agy-screens, I-1762).
//
// Gemini CLI 0.70 writes "(Use Enter to select)" inside its dialog box.
const dialogFooters = `^ ?(Enter to (select|confirm)|Press Enter to continue)|^ *↑/↓ Navigate · enter (Confirm|Toggle)|^[[:space:]│]*\(Use Enter to select\)`

// lastFooter is a footer drawn as the last line of the screen, indented
// by up to two spaces: Claude Code 2.1.330's API key question ("  Enter
// to confirm · Esc to cancel") and Codex 0.171's sign-in ("  Press enter
// to continue"). Two spaces would match a transcript line elsewhere, but
// an agent at its prompt draws its input box and status line last
// (review pass 1, rv-guest P1-3, P2-1).
const lastFooter = `^ {0,2}(Enter to (select|confirm)|Press [Ee]nter to continue)`

// trustLines are lines that, beside a footer, make the dialog a folder
// trust dialog: Claude Code's option and its earlier wordings.
var trustLines = []string{
	"Yes, I trust this folder",
	"Is this a project you created or one you trust",
	"Do you trust the files in this folder?",
}

// Option and title lines of dialogs whose footer is not one of
// dialogFooters, matched at the start of a line after a dialog's own
// decorations (a cursor, a bullet, a border, "1. "), so a transcript line
// that quotes one does not match. Each string is in the pinned binary
// (images/guest/versions.json, checked 2026-11-29): Codex 0.171's folder
// trust title and its hooks review ("Hooks need review"), whose default
// trusts every hook; Gemini CLI 0.70's folder trust option.
// Antigravity CLI 1.5.20 (agy) draws its folder trust as "Do you trust
// the contents of this project?" over "> Yes, I trust this folder", and a
// data consent toggle on first run, measured by cr-agy2 (2026-11-30). Its
// title is matched, not the option: Claude's prose listing the trust
// options starts a line with "Yes, I trust this folder" too (cr-say
// second pass P3-b).
var (
	bareTrust    = []string{"Trust this folder? Codex", "Trust parent folder (", "Do you trust the contents of this project?"}
	bareQuestion = []string{"Trust all and continue"}
	bareSetup    = []string{
		"Yes, I agree to help improve Antigravity CLI",
		// Codex 0.171's sign-in and Gemini CLI 0.70's auth choice (review
		// pass 1, captured in the built Ubuntu root).
		"Choose how you want to use Codex.",
		"How would you like to authenticate for this project?",
	}
)

// setupScreens are lines of an agent's screens before its session
// starts, which take an Enter and have no footer, matched at the start of
// a line anywhere on the screen: Claude Code's theme picker, login method
// and custom API key screens (2.1.330 to 2.1.332).
var setupScreens = []string{
	"Choose the text style that looks best with your terminal",
	"Select login method:",
	"Detected a custom API key in your environment",
	"Do you want to use this API key?",
	// Antigravity CLI 1.5.20's colour scheme picker (I-1762); repose never
	// answers agy's first-run screens for the user (ENG-308).
	"Choose your color scheme:",
}

// decorated is the start of a dialog's own line: spaces, a border, a
// cursor or bullet, and an option's number.
const decorated = `^[[:space:]│┃|❯›>●○◯•*]*([0-9]+\. )?`

// Guard is shell that reads the bottom of the terminal's screen once and
// exits with one of the codes above when it shows a dialog an Enter
// would answer, and falls through otherwise. It goes in front of For's
// script, in the same shell, so nothing is typed into a dialog on the
// screen when the typing starts (DECISIONS I-1764). A dialog is its
// footer in the last GuardTail lines, then classified by what else those
// lines hold, or one of the bare option lines there; a setup screen is
// one of its lines anywhere on the screen (Claude Code's theme picker
// draws a preview under its title). A screen that cannot be read falls
// through: the submit script's own capture says what it can.
func Guard(sh Shell) string {
	alt := func(ls ...[]string) string {
		var q []string
		for _, l := range ls {
			for _, x := range l {
				q = append(q, regexpQuote(x))
			}
		}
		return "(" + strings.Join(q, "|") + ")"
	}
	return fmt.Sprintf(`repose_gs=$(%[1]s 2>/dev/null) || repose_gs=
repose_gt=$(printf '%%s\n' "$repose_gs" | grep -v '^[[:space:]]*$' | tail -n %[2]d)
repose_gm() { printf '%%s\n' "$repose_gt" | grep -qE "$1"; }
repose_gsetup() { printf '%%s\n' "$repose_gs" | grep -qE -e %[11]s -e %[13]s; }
repose_gl=$(printf '%%s\n' "$repose_gt" | tail -n 2)
if repose_gm %[3]s || printf '%%s\n' "$repose_gl" | grep -qE %[14]s; then
  repose_gm %[4]s && exit %[5]d
  repose_gm %[6]s && exit %[7]d
  { repose_gsetup || repose_gm %[15]s; } && exit %[12]d
  exit %[8]d
fi
repose_gm %[9]s && exit %[7]d
repose_gm %[10]s && exit %[8]d
repose_gsetup && exit %[12]d
`, sh.Capture, GuardTail,
		Quote(dialogFooters),
		Quote(regexpQuote(MCPDialog)), ExitMCPDialog,
		Quote(alt(trustLines, bareTrust)), ExitTrustDialog,
		ExitQuestionDialog,
		Quote(decorated+alt(bareTrust)),
		Quote(decorated+alt(bareQuestion)),
		Quote(`^ ?`+alt(setupScreens)), ExitSetupScreen,
		Quote(decorated+`(\[[ x]\] )?`+alt(bareSetup)),
		Quote(lastFooter),
		Quote(`^ {0,2}`+alt(setupScreens)))
}

// regexpQuote escapes s for grep -E.
func regexpQuote(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(`\.+*?()|[]{}^$`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Quote single-quotes s for a POSIX shell command line, the way the
// literal `tmux send-keys -l '<prompt>'` needs when the prompt itself may
// contain spaces or shell metacharacters.
func Quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// TmuxShell is the submit script's shell for the tmux target t,
// already quoted. `--` ends send-keys flags so a prompt starting with `-`
// is typed literally rather than refused as an unknown flag (I-2089).
func TmuxShell(t string) Shell {
	return Shell{
		Capture: "tmux capture-pane -p -t " + t,
		Text:    "tmux send-keys -t " + t + ` -l -- "$repose_pp"`,
		Enter:   "tmux send-keys -t " + t + " Enter",
	}
}

// HerdrShell is the submit script's shell for the herdr pane whose id is
// in the shell variable named pane.
func HerdrShell(pane string) Shell {
	p := `"$` + pane + `"`
	return Shell{
		Capture: "herdr pane read " + p + " --source visible --format text",
		Text:    "herdr pane send-text " + p + ` "$repose_pp" >/dev/null`,
		Enter:   "herdr pane send-keys " + p + " enter >/dev/null",
	}
}
