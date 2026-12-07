package cli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/agentprompt"
	"github.com/heracraft/repose/internal/agentwindow"
	"github.com/heracraft/repose/internal/multiplexer"
)

// tmuxMux is the machine's terminals in tmux: the session named after
// the slug that repose-tmux-session.service makes (guest-conventions.md
// "tmux"). Its behaviour is what every command did before I-509.
type tmuxMux struct{}

func (tmuxMux) Name() string { return multiplexer.Tmux }
func (tmuxMux) Unit() string { return "window" }

func (tmuxMux) PickName(ctx context.Context, t sshTarget, slug, agent string) (string, bool, error) {
	return windowNameFor(ctx, t, slug, agent)
}

func (tmuxMux) NamesScript(slug string) string {
	return fmt.Sprintf("tmux list-windows -t %s -F '#window #{window_name}'\n", slug)
}

func (tmuxMux) Label(extra, agent string) string { return windowLabel(extra, agent) }

func (tmuxMux) StartAgent(ctx context.Context, t sshTarget, s agentStart) error {
	return startAgentWindow(ctx, t, s.Slug, s.Name, s.Dir, s.Agent, s.Prompt, s.Resume, s.AttachOnly, s.OnLoading, s.MCPApprovals)
}

// Attach starts the session helper beside `tmux attach` (I-195).
func (tmuxMux) Attach(e *Env, a attachReq) error {
	startSessionHelper(e, a.Helper)
	if a.Named {
		colour := attachColour(os.Getenv("COLORTERM"))
		return attachSSH(a.Target, a.Project.Slug, colour+attachNamedCommand(a.Project.Slug, a.Target.Checkout, a.Window), colour+attachCommand(a.Project.Slug, a.Target.Checkout, ""), a.TZ, a.RepoDir, a.After, a.Renew)
	}
	return attachTmux(a.Target, a.Project.Slug, a.Window, a.TZ, a.RepoDir, a.After, a.Renew)
}

func (tmuxMux) PasteScript(slug, window string) string {
	t := "=" + slug + ":" + window
	return fmt.Sprintf(`p=$(tmux list-panes -t %s -F '#{?pane_active,#{pane_id},}' 2>/dev/null | grep .) || exit %d
tmux set-buffer -b repose-paste -- "$f" || exit 1
tmux paste-buffer -p -d -b repose-paste -t "$p" || exit 1
tmux display-message -p -t "$p" '#{window_name}'
`, shQuote(t), pasteExitNoPane)
}

// TypeScript types text into the window's active pane as keys, then
// Enter, and makes sure the pane took it (submitPromptFor), as
// startAgentWindow types a prompt.
func (tmuxMux) TypeScript(slug, window, text string) string {
	t := shQuote(tmuxWindowTarget(slug, window))
	return fmt.Sprintf("tmux has-session -t %s 2>/dev/null || exit %d\n", t, typeExitNoWindow) +
		submitPromptFor(tmuxSubmitShell(t), text)
}

// CloseScript kills the window and every process in it.
func (tmuxMux) CloseScript(slug, window string) string {
	t := shQuote(tmuxWindowTarget(slug, window))
	return fmt.Sprintf(`tmux has-session -t %[1]s 2>/dev/null || exit %[2]d
tmux kill-window -t %[1]s
`, t, typeExitNoWindow)
}

// MessageScript shows text on the session's clients for four seconds
// when it has any, and does nothing otherwise.
func (tmuxMux) MessageScript(slug, text string) string {
	return tmuxShowClients(slug, 4000, shQuote(strings.ReplaceAll(text, "#", "##")))
}

// tmuxClientsScript prints the name of each terminal attached to the
// project's session or to a session grouped with it, which is where each
// attach puts its terminal (DECISIONS I-1067), one per line.
func tmuxClientsScript(slug string) string {
	return fmt.Sprintf(`tmux list-clients -F '#{client_name} #{session_name} #{session_group}' 2>/dev/null | awk -v s=%s '$2 == s || $3 == s { print $1 }'`, shQuote(slug))
}

// tmuxShowClients shows msg, quoted for the shell, on each of those
// terminals for ms milliseconds.
func tmuxShowClients(slug string, ms int, msg string) string {
	return fmt.Sprintf(`for repose_c in $(%s); do tmux display-message -c "$repose_c" -d %d %s; done`, tmuxClientsScript(slug), ms, msg)
}

// SessionEnded is tmux answering that the session is missing (exit 1);
// an ssh that could not connect (255) says nothing.
func (tmuxMux) SessionEnded(ctx context.Context, t sshTarget, slug string) (bool, error) {
	_, err := runSSH(ctx, t, "tmux has-session -t "+shQuote("="+slug)+" 2>/dev/null", nil)
	if err == nil {
		return false, nil
	}
	var se *sshError
	if errors.As(err, &se) && se.ExitCode == 1 {
		return true, nil
	}
	return false, err
}

// agentNames are the six agents every guest ships (docs/features/agents.md).
var agentNames = []string{"claude", "opencode", "codex", "gemini", "agy", "pi"}

func isAgent(name string) bool {
	return slices.Contains(agentNames, name)
}

// agentPromptArgs is each agent's initial-prompt argument form: the words
// that go after the binary on the command line tmux starts it with, so
// the agent's own startup takes the prompt and stays interactive
// (DECISIONS I-780, amending I-752). The agent's own startup is what
// consumes it: nothing is typed, nothing is read back off the screen, and
// there is no readiness to judge. The live submission rate on a real
// guest is owed either way (I-780's OWED); I-752 is not closed by this. An agent with no entry here, or one whose entry
// refuses this particular prompt, keeps the typing path
// (submitPromptScript), as do the warm path (an agent window that is
// already open) and the Claude Code login waiter (I-607).
//
// Each form was verified against the release nix/overlay/agents/versions.json
// pins, in its own words, on the dev box; what was NOT verified is said so.
// A form must survive a prompt that begins with `-`, since every one of
// these parsers would otherwise read it as a flag.
var agentPromptArgs = map[string]func(prompt string) ([]string, bool){
	// Claude Code: `claude [options] [command] [prompt]`, "Arguments:
	// prompt  Your prompt" (`claude --help`; read on 2.1.266, the dev
	// box's own copy, where the guest pins 2.1.283). `--` first because
	// its parser reads a leading `-` as a flag: `claude -- '--help'`
	// answered the prompt "--help" instead of printing the help.
	// Seen taking the argument in a tmux window on the dev box (a window
	// made by hand, NOT one repose created): the prompt is the first turn
	// in the transcript, the input is empty after it, and the pane still
	// runs claude. It also survives the folder-trust dialog, which showed
	// first and was answered by hand: Claude Code then submitted the
	// argument itself.
	"claude": func(p string) ([]string, bool) { return []string{"--", p}, true },
	// Codex: "If no subcommand is specified, options will be forwarded to
	// the interactive CLI", `codex [OPTIONS] [PROMPT]`, "[PROMPT]
	// Optional user prompt to start the session" (`codex --help` from the
	// pinned 0.157.1 binary, run on the dev box). `--` because clap
	// refuses a leading `-` and says so itself: `codex '-lead prompt'` is
	// "error: unexpected argument '-l' found / tip: to pass '-l' as a
	// value, use '-- -l'", and `codex -- '-lead prompt'` gets past the
	// argv to "stdin is not a terminal". The wrapper's daemon check
	// (nix/overlay/agents/wrap.nix) reads a first word that is no
	// subcommand as an interactive start, which `--` is. NOT verified
	// live: there is no Codex login on this box.
	"codex": func(p string) ([]string, bool) { return []string{"--", p}, true },
	// Gemini CLI: `-i/--prompt-interactive`, "Execute the provided prompt
	// and continue in interactive mode"; `-p/--prompt` is headless and is
	// never used here. Read in the pinned 0.61.0 bundle's own yargs
	// options (gemini-NPCD6A4N.js) and exercised with node on the dev
	// box. One word, joined with `=`, because the separate-word form
	// loses a leading `-`: `gemini -i '-dash first'` is "Not enough
	// arguments following: i", while `--prompt-interactive=-dash first`
	// parses. The positional `[query..]` would also work (it becomes
	// promptInteractive when not headless) but pushes a "Positional
	// arguments now default to interactive mode" line into the user's
	// pane, so the flag is used. NOT verified live: no Gemini auth here.
	"gemini": func(p string) ([]string, bool) { return []string{"--prompt-interactive=" + p}, true },
	// Antigravity CLI: `--prompt-interactive`, "Run an initial prompt
	// interactively and continue the session" (`agy --help`, 1.5.20).
	// Joined with `=` so a leading `-` stays the prompt's. Seen live on
	// the dev box (I-1762): in a tmux window, `agy
	// '--prompt-interactive=-dash first prompt'` against a stand-in
	// model API ran the turn (the plugin's PreInvocation hook carried
	// lastUserInput "-dash first prompt") while the first-run colour
	// scheme screen was still up, and the TUI stayed open.
	"agy": func(p string) ([]string, bool) { return []string{"--prompt-interactive=" + p}, true },
	// opencode: the TUI's `--prompt`, "prompt to use" (`opencode --help`).
	// Joined with `=`: `opencode --prompt '-lead'` falls out of yargs into
	// the help banner, `--prompt=-lead` starts the TUI. The positional is
	// a project path and `opencode run` is headless, so neither is used.
	// Seen taking the argument in a tmux window on the dev box (again a
	// hand-made window) on 1.18.30: the prompt appears as the submitted
	// user message, the model answered it, and the TUI stayed
	// interactive. The guest pins 2.2.5 now (I-1050), whose own
	// `--help` still lists `--prompt string  Prompt to use` (read off
	// the built binary); that it takes a leading `-` with `=` is on
	// I-1050's live checks.
	// `--standalone` first ("Run with a private server instead of the
	// background service", `opencode --help` on 2.3.2): opencode 2's TUI
	// checks the machine's background service with 2000 ms requests, kills
	// it after three go unanswered, starts another, and exits after
	// 120000 ms (read out of the 2.3.2 binary). On a busy machine a
	// starting service cannot answer in 2 s, so the prompt never ran: the
	// review Mac, 3 of 3 (2026-11-22 council report M4), and a guest under
	// CPUQuota=10%, where the private server ran it (DECISIONS I-1562).
	"opencode": func(p string) ([]string, bool) { return []string{"--standalone", "--prompt=" + p}, true },
	// pi: `pi [options] [--] [@files...] [messages...]`, "message
	// Provide an initial prompt", "`--` Stop option parsing so a prompt
	// can begin with `-`", and "With terminal stdin and stdout, Pi opens
	// the terminal UI unless --print, --mode json, or --mode rpc"
	// (`pi --help` and docs/cli.md in the pinned 1.0.4 tree, run and read
	// on the dev box). `pi '-lead prompt'` is "Error: Unknown option";
	// `pi -- '-lead prompt'` reaches the no-API-key message.
	//
	// A prompt that begins with "@" keeps the typing path: `--` stops
	// option parsing but not pi's `@file` include, so `pi -- '@nope.txt
	// hello'` exits with "Error: File not found" and the window would be
	// left with no agent and no prompt — worse than typing it. NOT
	// verified live otherwise: there is no pi login here.
	"pi": func(p string) ([]string, bool) {
		if strings.HasPrefix(p, "@") {
			return nil, false
		}
		return []string{"--", p}, true
	},
}

// agentPromptArgv is binary's form for this prompt: the words to put
// after it, and whether the prompt travels that way at all. An empty
// prompt never does.
func agentPromptArgv(binary, prompt string) ([]string, bool) {
	if prompt == "" {
		return nil, false
	}
	form, ok := agentPromptArgs[binary]
	if !ok {
		return nil, false
	}
	return form(prompt)
}

// agentStartCommand is `tmux new-window`'s command argument for the
// agent's window: the binary's name alone, as every window had before
// I-780, or a whole shell command line — the binary and the prompt as
// its own word — quoted a second time, so the bash tmux runs it in (the
// session's default-shell, nix/guest/base/tmux.nix) splits it back into
// exactly those words. Both levels go through shQuote, which is why a
// prompt holding single quotes, double quotes, newlines, `$`, a backtick
// or a leading `-` reaches the agent as one argv word and runs nothing.
func agentStartCommand(binary, prompt, resume string) string {
	args, ok := agentPromptArgv(binary, prompt)
	var pre []string
	if resume != "" {
		// `claude --resume <id>` opens the conversation `--session`
		// brought, and the prompt, which `--` keeps out of the option
		// parser, is its next turn (DECISIONS I-1328).
		pre = []string{"--resume", resume}
	}
	if !ok && len(pre) == 0 {
		return shQuote(binary)
	}
	line := shQuote(binary)
	for _, a := range append(pre, args...) {
		line += " " + shQuote(a)
	}
	return shQuote(line)
}

const paneIdleWait = 1 * time.Second
const paneIdlePoll = 100 * time.Millisecond

// paneIdleTimeout is a variable so a test can show a load outlasting it.
var paneIdleTimeout = 30 * time.Second

// devShellLoadTimeout bounds how long startAgentWindow keeps waiting while
// the agent wrapper loads the checkout's dev environment, which it marks
// with the pane option devShellLoadingOption (DECISIONS I-259). A first
// load builds the dev shell, which can take minutes, and a prompt typed
// before the agent runs is lost.
const devShellLoadTimeout = 30 * time.Minute

// devShellLoadingOption is the tmux pane option the agent wrapper
// (nix/overlay/agents/devshell.sh) sets to "loading" while it loads the
// dev environment and unsets after (guest-conventions.md "Agent wrappers").
const devShellLoadingOption = "@repose-devshell"

// listWindows returns the names of tmux session slug's windows.
func listWindows(ctx context.Context, t sshTarget, slug string) ([]string, error) {
	out, err := runSSH(ctx, t, fmt.Sprintf("tmux list-windows -t %s -F '#{window_name}'", slug), nil)
	if err != nil {
		return nil, err
	}
	return nonEmptyLines(string(out)), nil
}

// isWindowOf reports whether window is one of agent's windows: the agent's
// own name or "<agent>-N" (the rule guestd's sample.AgentOf applies).
func isWindowOf(agent, window string) bool {
	if window == agent {
		return true
	}
	n, ok := strings.CutPrefix(window, agent+"-")
	if !ok || n == "" {
		return false
	}
	for _, c := range n {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// nextWindowName is the lowest free name among agent, agent-2, agent-3, ...
// (DECISIONS I-253: any number of agent windows in one guest).
func nextWindowName(agent string, taken func(string) bool) string {
	if !taken(agent) {
		return agent
	}
	for n := 2; ; n++ {
		if name := fmt.Sprintf("%s-%d", agent, n); !taken(name) {
			return name
		}
	}
}

// windowNameFor picks the agent's window name: the agent's own name, else
// the lowest free "<agent>-N", each behind "<checkout>/" in another
// checkout (windowLabel, I-480) (07-cli.md §5.5 step 7 and §6's "second
// prompt while agent window exists", DECISIONS I-253). othersOpen says
// another window of the same agent is open, which is what the
// shared-working-tree warning is for.
//
// An agent typed by hand in a window of another name (`claude` in the
// shell window, the first login before I-607) shares the tree too, so a
// window whose program is the agent counts for the warning; only in the
// machine's own checkout, whose windows carry no prefix.
func windowNameFor(ctx context.Context, t sshTarget, slug, agent string) (name string, othersOpen bool, err error) {
	out, err := runSSH(ctx, t, fmt.Sprintf("tmux list-windows -t %s -F '#{window_name}\t#{pane_current_command}'", slug), nil)
	if err != nil {
		return "", false, err
	}
	windows, byHand := windowsAndAgent(string(out), agent, t.Checkout == "")
	name, othersOpen = pickWindow(windowLabel(t.Checkout, agent), windows, nil)
	return name, othersOpen || byHand, nil
}

// windowsAndAgent reads "<name>\t<command>" lines: the window names, and
// whether a window of another name runs agent (when byCommand).
func windowsAndAgent(out, agent string, byCommand bool) (windows []string, byHand bool) {
	for _, l := range nonEmptyLines(out) {
		name, command, _ := strings.Cut(l, "\t")
		windows = append(windows, name)
		if byCommand && command == agent && !isWindowOf(agent, name) {
			byHand = true
		}
	}
	return windows, byHand
}

// pickWindow is windowNameFor's choice over a known window list;
// alsoTaken names what a worktree run must skip besides open windows.
func pickWindow(agent string, windows []string, alsoTaken func(string) bool) (name string, othersOpen bool) {
	open := map[string]bool{}
	for _, w := range windows {
		open[w] = true
		if isWindowOf(agent, w) {
			othersOpen = true
		}
	}
	name = nextWindowName(agent, func(n string) bool {
		return open[n] || (alsoTaken != nil && alsoTaken(n))
	})
	return name, othersOpen
}

// needsClaudeLogin implements the check in 07-cli.md §5.5 step 7: the
// claude agent with no on-guest credentials file and no
// CLAUDE_CODE_OAUTH_TOKEN secret must be attached to, not sent a prompt.
func needsClaudeLogin(ctx context.Context, t sshTarget, hasOAuthSecret bool) (bool, error) {
	if hasOAuthSecret {
		return false, nil
	}
	// Non-empty, not just present: with the Claude login share (I-278) the
	// file is always there, bind-mounted, and empty until the user's first
	// /login in any of their machines. A size check on the guest only; the
	// file is never read or copied (DECISIONS R2-8).
	err := runSSHOK(ctx, t, "test -s ~/.claude/.credentials.json")
	return err != nil, nil // a non-zero test means no login yet
}

// startAgentWindow opens the tmux window with the agent in it, and the
// prompt as the agent's own argument when it has a form for one
// (agentPromptArgs, I-780): the window is then all there is to do, since
// the agent's startup consumes the prompt. Without such a form it waits
// for the pane to go idle and types the prompt (submitPromptFor, I-752).
// binary is the process tmux launches and, on the typing path, the name
// pane_current_command must settle on before the prompt is sent;
// production passes the agent's real binary name, tests substitute a
// stand-in. dir is the window's
// working directory as the guest's shell spells it: the checkout's
// "~/<name>", a worktree's "~/<name>-worktree-<N>" (I-253), or "" to find
// the checkout in the guest (checkoutVar, I-368). onLoading, when not nil, is
// called once if the wrapper says it is loading the dev environment, which
// only the typing path waits for.
// For claude and codex, the same ssh first marks that folder trusted in
// the agent's own file (agentTrustScript, I-486, I-544). On the typing
// path a trust dialog that shows anyway is never typed into: the error is
// an *agentDialogError. With the prompt on the command line there is
// nothing to type into it, so the dialog is not looked for: it waits for
// the user in the window, with the prompt behind it.
func startAgentWindow(ctx context.Context, t sshTarget, slug, windowName, dir, binary, prompt, resume string, attachOnly bool, onLoading func(), appr mcpApprovals) error {
	// The login path opens the window on Claude Code's login and types
	// the prompt after it (I-607), so that window starts the agent with
	// nothing on its command line.
	argv := prompt
	if attachOnly {
		// The login comes first, so the window starts the plain binary:
		// nothing on its command line, the conversation `--session`
		// brought included (DECISIONS I-1328).
		argv, resume = "", ""
	}
	_, carried := agentPromptArgv(binary, argv)
	// A carried prompt rides ssh's stdin into a file the window reads
	// (agentWindowCommand), never the command line.
	var stdin io.Reader
	if carried {
		stdin = strings.NewReader(argv)
	}
	if _, err := runSSH(ctx, t, agentWindowCommand(slug, t.Checkout, windowName, dir, binary, argv, resume, appr), stdin); err != nil {
		var se *sshError
		if errors.As(err, &se) && se.ExitCode == typeExitNoAgent {
			return &agentMissingError{agent: binary}
		}
		return err
	}
	if attachOnly {
		if prompt != "" {
			// Typed after the login (I-607).
			_, err := runSSH(ctx, t, pendingPromptTmux(slug, windowName, prompt), nil)
			return err
		}
		return nil
	}
	if prompt == "" {
		// Nothing to type: a window `--session` opened has its
		// conversation on the agent's command line and no prompt
		// (DECISIONS I-1328).
		return nil
	}
	if carried {
		// The prompt is the agent's own first argument (I-780): the
		// agent's startup takes it, so there is nothing to wait for and
		// nothing to type. A dialog the pre-trust did not cover is the
		// user's to answer in the window, and the prompt waits in the
		// agent's argv while they do.
		return nil
	}
	if err := waitPaneIdle(ctx, t, slug, windowName, binary, onLoading); err != nil {
		return err
	}
	// Typing and the check it was taken ride one ssh (I-752): the idle
	// pane is as ready as it will be, and another round trip between the
	// text and the Enter is what the check is for, not a cure.
	script := submitPromptFor(tmuxSubmitShell(shQuote(tmuxWindowTarget(slug, windowName))), prompt)
	if _, err := runSSH(ctx, t, script, nil); err != nil {
		var se *sshError
		if errors.As(err, &se) && se.ExitCode == typeExitNotSubmitted {
			return &promptNotSubmittedError{agent: binary}
		}
		return err
	}
	return nil
}

// agentWindowCommand is the shell startAgentWindow runs to open the
// window, with the agent's folder trust set first. prompt is "" for a
// window that is not given the prompt on the command line (an agent with
// no form for it, the login path); otherwise it is one argument of the
// agent tmux starts (I-780). That prompt is not in the shell: the shell
// writes its own stdin, which the caller fills with the prompt, to a file
// in the guest, and the window reads the file into the agent's argv and
// deletes it (agentwindow.StartCommandReading). tmux takes a command of
// at most 16 KiB, so a prompt in the new-window command failed past
// about 16 KB (ENG-360, as triggers did before DECISIONS I-1904).
func agentWindowCommand(slug, extra, windowName, dir, binary, prompt, resume string, appr mcpApprovals) string {
	prefix, cdir := "", dir
	if dir == "" {
		prefix, cdir = checkoutVar(slug, extra), `"$repose_co"`
	}
	prefix += agentTrustScript(binary, cdir, appr)
	if newAgents[binary] {
		// An earlier base has no agy: say so instead of opening a window
		// on "command not found" (DECISIONS I-1762).
		prefix += fmt.Sprintf("command -v %s >/dev/null 2>&1 || exit %d\n", binary, typeExitNoAgent)
	}
	start := agentStartCommand(binary, prompt, resume)
	file := promptFileWord()
	var pre []string
	if resume != "" {
		pre = []string{"--resume", resume}
	}
	if fromFile, ok := agentwindow.StartCommandReading(binary, prompt, file, pre, true); ok {
		start = fromFile
		prefix += fmt.Sprintf("mkdir -p \"$HOME\"/%s && (umask 077 && cat > %s) || exit 1\n", promptDir, file)
	}
	line := prefix + fmt.Sprintf("tmux new-window -t %s -n %s -c %s -d %s", slug, windowName, cdir, start)
	if resume == "" {
		return line
	}
	// The window records the conversation it was resumed on, so the next
	// `--session` for it finds this window instead of starting a second
	// claude on one transcript (DECISIONS I-1328).
	return line + fmt.Sprintf("\ntmux set-option -w -t %s:%s @%s %s\n", slug, windowName, sessionWindowOption, shQuote(resume))
}

// promptDir is where, under the guest's $HOME, a prompt waits between the
// ssh that writes it and the window that reads it.
const promptDir = ".cache/repose"

// promptFileWord is a fresh prompt file as a shell word: random, so two
// runs started at once never share one.
func promptFileWord() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return `"$HOME"/` + promptDir + "/prompt-" + hex.EncodeToString(b)
}

// agentTrustScript is internal/agentwindow's, which guestd reads too
// (DECISIONS I-1256). The CLI marshals its own .mcp.json answers at this
// boundary, so the leaf package takes plain JSON and knows nothing of
// the carry.
func agentTrustScript(binary, dir string, appr mcpApprovals) string {
	a := ""
	if !appr.empty() {
		if b, err := json.Marshal(appr); err == nil {
			a = string(b)
		}
	}
	return agentwindow.TrustScript(binary, dir, a)
}

// claudeTrustScript and codexTrustScript keep their names here for the
// tests that are the evidence for I-486 and I-544: they read the shell
// these produce, and that evidence does not move with the code.
func claudeTrustScript(dir string, appr mcpApprovals) string {
	a := ""
	if !appr.empty() {
		if b, err := json.Marshal(appr); err == nil {
			a = string(b)
		}
	}
	return agentwindow.ClaudeTrustScript(dir, a)
}

func codexTrustScript(dir string) string { return agentwindow.CodexTrustScript(dir) }

// agentDialogs are internal/agentprompt's Dialogs, the lines of a dialog
// a typed prompt must not answer, which guestd's `repose say` reads too
// (I-486, I-544, I-1764). Matching them only stops the CLI from typing;
// it never presses a key in the dialog.
var agentDialogs = agentprompt.Dialogs

// mcpjsonDialog is Claude Code's .mcp.json dialog line (I-556).
const mcpjsonDialog = agentprompt.MCPDialog

// agentDisplayNames are the names the CLI's messages give the agents
// (docs/features/agents.md).
var agentDisplayNames = map[string]string{
	"claude":   "Claude Code",
	"codex":    "Codex",
	"opencode": "opencode",
	"gemini":   "Gemini CLI",
	"agy":      "Antigravity CLI",
	"pi":       "pi",
}

// agentDisplayName is binary's name in a message: its product name, or
// binary itself for one the CLI does not ship.
func agentDisplayName(binary string) string {
	if n, ok := agentDisplayNames[binary]; ok {
		return n
	}
	return binary
}

// newAgents are agents an earlier base lacks, so the window's ssh looks
// for the command first (agy, DECISIONS I-1762).
var newAgents = map[string]bool{"agy": true}

// agentMissingError is an agent an Ubuntu machine's base does not have
// yet: one from before agy (a NixOS machine is refused before the ssh,
// agentNotOnBase).
type agentMissingError struct{ agent string }

func (e *agentMissingError) Error() string {
	return agentDisplayName(e.agent) + " is not on this machine yet; it comes with the machine's next base update"
}

// agentNotOnBase is the one sentence for an agent the project's base
// never ships (agy on the NixOS base, I-1762), "" when it may run there.
// The api refuses the same in the same words.
func agentNotOnBase(agent string, p *Project) string {
	if agent != "agy" || p == nil || p.GuestRuntime == "erofs" {
		return ""
	}
	return "Antigravity CLI is only on the Ubuntu base, and " + p.Slug + " runs the older NixOS base."
}

// firstRunAgents are the agents whose first start shows screens of
// their own before the session (a sign-in, terms, a colour scheme) where
// repose has no file to look at first: Claude Code's login is a file
// (needsClaudeLogin). Gemini CLI 0.70 asks how to authenticate, and agy
// 1.5.20 to sign in, then for its colour scheme and terms (captured in
// the built Ubuntu root, review pass 2).
var firstRunAgents = map[string]bool{"agy": true, "gemini": true}

// codexLoginCheck is true on the machine when Codex has a login: the
// file `repose secrets choose` copies from the laptop, or one a `codex
// login` in the machine wrote. Codex's sign-in is a screen of its first
// start, and its prompt waits behind it (ENG-413).
const codexLoginCheck = `test -s "${CODEX_HOME:-$HOME/.codex}/auth.json"`

// wantsFirstRunCheck reports whether `run -d` with a prompt looks at the
// agent's window for a screen of its first start before it says Ready.
// Codex is looked at only with no login file, so a logged-in Codex pays
// nothing; before I-2018 it was never looked at, and a Codex with no
// login read "Ready" while it sat at its sign-in (ENG-413).
func wantsFirstRunCheck(agent string, hasCodexLogin func() bool) bool {
	if firstRunAgents[agent] {
		return true
	}
	return agent == "codex" && !hasCodexLogin()
}

// firstRunReady are lines of those agents' own prompt, once a session is
// up: the check stops looking for a setup screen when one shows.
var firstRunReady = []string{"? for shortcuts", "Type your message or @path/to/file"}

// firstRunWait is how long the check looks for either: the setup screens
// were up within 2 s in the built root, a ready prompt within 2 s.
const firstRunWait = 20

// firstRunScript polls the window until the agent shows its own prompt
// (exit 0), a screen a typed prompt would answer (agentprompt.Guard's
// exit, ExitSetupScreen for the first-run ones), or firstRunWait seconds
// pass (exit 0: nothing to say).
func firstRunScript(slug, window string) string {
	sh := agentprompt.TmuxShell(shQuote(tmuxWindowTarget(slug, window)))
	return fmt.Sprintf(`i=0
while [ "$i" -lt %d ]; do
  ( %s
  exit 0 ) || exit $?
  %s 2>/dev/null | grep -qF -e %s -e %s && exit 0
  i=$((i + 1)); sleep 1
done
exit 0
`, firstRunWait, agentprompt.Guard(sh), sh.Capture, shQuote(firstRunReady[0]), shQuote(firstRunReady[1]))
}

// agentFirstRunError is an agent whose window opened on a screen of its
// first start, so a prompt it was given never ran (review pass 2).
type agentFirstRunError struct{ agent, slug, window string }

func (e *agentFirstRunError) Error() string {
	return fmt.Sprintf("%s on %s stopped at a screen of its first start (sign-in or terms), so your prompt has not run. Finish it with `repose attach %s -w %s`.", agentDisplayName(e.agent), e.slug, e.slug, e.window)
}

// agentFlagError is the one wording of an --agent that is not an agent,
// for run and triggers add alike (review pass 1).
func agentFlagError(name string) string {
	return fmt.Sprintf("--agent must be one of %s, got %q", strings.Join(agentNames, ", "), name)
}

// agentDialogError says the agent's pane settled on a dialog, so the
// prompt was not typed. agent is the binary that showed it; MCP is
// Claude Code's .mcp.json dialog (I-556), else folder trust.
type agentDialogError struct {
	agent string
	MCP   bool
}

func (e *agentDialogError) Error() string {
	if e.MCP {
		return agentDisplayName(e.agent) + " is asking whether to use an MCP server from the checkout's .mcp.json"
	}
	return agentDisplayName(e.agent) + " is asking whether you trust the folder it started in"
}

// paneRuns reports whether a pane whose pane_current_command is current
// is running binary. Gemini CLI is a node script, so its pane shows
// "node" (I-544).
func paneRuns(binary, current string) bool {
	return current == binary || (binary == "gemini" && current == "node")
}

// paneShowsDialog reports whether capture holds one of agentDialogs.
func paneShowsDialog(capture string) bool {
	for _, d := range agentDialogs {
		if strings.Contains(capture, d) {
			return true
		}
	}
	return false
}

// dialogError is the *agentDialogError for a capture paneShowsDialog
// matched in binary's pane.
func dialogError(binary, capture string) *agentDialogError {
	return &agentDialogError{agent: binary, MCP: strings.Contains(capture, mcpjsonDialog)}
}

// waitPaneIdle polls pane_current_command until it names binary (paneRuns) and its
// captured content has not changed for paneIdleWait. While the pane
// carries devShellLoadingOption the agent has not started yet, and the
// wait goes on past paneIdleTimeout, up to devShellLoadTimeout (I-259).
// A pane that settles on a trust dialog (paneShowsDialog) returns an
// *agentDialogError instead of nil, so nothing is typed into it (I-486).
func waitPaneIdle(ctx context.Context, t sshTarget, slug, windowName, binary string, onLoading func()) error {
	start := time.Now()
	deadline := start.Add(paneIdleTimeout)
	var lastCapture string
	var stableSince time.Time
	sawLoading := false
	for {
		cmdOut, err := runSSH(ctx, t, fmt.Sprintf("tmux display -p -t %s:%s '#{pane_current_command} #{%s}'", slug, windowName, devShellLoadingOption), nil)
		if err != nil {
			return err
		}
		current, marker, _ := strings.Cut(strings.TrimSpace(string(cmdOut)), " ")
		loading := strings.TrimSpace(marker) == "loading"
		capture, err := runSSH(ctx, t, fmt.Sprintf("tmux capture-pane -p -t %s:%s", slug, windowName), nil)
		if err != nil {
			return err
		}
		if loading {
			stableSince = time.Time{}
			if !sawLoading && onLoading != nil {
				onLoading()
			}
			sawLoading = true
			deadline = time.Now().Add(paneIdleTimeout)
			if limit := start.Add(devShellLoadTimeout); deadline.After(limit) {
				deadline = limit
			}
		} else if paneRuns(binary, current) {
			if string(capture) == lastCapture {
				if !stableSince.IsZero() && time.Since(stableSince) >= paneIdleWait {
					if paneShowsDialog(string(capture)) {
						return dialogError(binary, string(capture))
					}
					return nil
				}
				if stableSince.IsZero() {
					stableSince = time.Now()
				}
			} else {
				stableSince = time.Time{}
			}
		} else {
			stableSince = time.Time{}
		}
		lastCapture = string(capture)
		if time.Now().After(deadline) {
			if paneShowsDialog(string(capture)) {
				return dialogError(binary, string(capture))
			}
			return nil // best effort: send the prompt anyway rather than hang forever
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(paneIdlePoll):
		}
	}
}

// capturePane is a small helper the integration test uses to assert the
// prompt landed inside the agent's pane.
func capturePane(ctx context.Context, t sshTarget, slug, windowName string) (string, error) {
	out, err := runSSH(ctx, t, fmt.Sprintf("tmux capture-pane -p -t %s:%s", slug, windowName), nil)
	return string(out), err
}

// shQuote single-quotes s for a POSIX shell command line, the way the
// doc's literal `tmux send-keys -l '<prompt>'` needs when prompt itself
// may contain spaces or shell metacharacters.
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// agentWorktree is where a `repose run --worktree` agent works (DECISIONS
// I-253, I-342): a git worktree of the guest's checkout beside it, outside
// the synced tree, on its own branch.
type agentWorktree struct {
	Window string // tmux window or herdr agent name, "<agent>" or "<agent>-N"
	N      int    // the worktree's number, 1 and up
	Dir    string // "~/<checkout>-worktree-<N>", as the machine's shell spells it
	// Checkout is the checkout's name under the home (I-368).
	Checkout string
	Branch   string // "worktree-<N>"
	Base     string // the checkout's HEAD the branch starts from
	Dirty    bool   // the checkout had uncommitted changes, which the worktree lacks
	Env      int    // .env files copied from the checkout (I-343)
}

// worktreeDir and worktreeBranch are the only places the worktree layout
// is spelled (DECISIONS I-342, interfaces/guest-conventions.md). The
// branch has no "repose/" of its own: the laptop's `git fetch repose`
// already files it under repose/, as repose/worktree-<N>.
func worktreeDir(checkout string, n int) string {
	return fmt.Sprintf("~/%s-worktree-%d", checkout, n)
}
func worktreeBranch(n int) string { return fmt.Sprintf("worktree-%d", n) }

// worktreeProbeScript reports, in one ssh, the agent names in use (from
// names, the muxer's NamesScript), the checkout's HEAD and whether it is
// dirty, and which worktree directories and worktree-N branches already
// exist, so the number skips both.
func worktreeProbeScript(slug, extra, names string) string {
	return fmt.Sprintf(`set -e
%[3]s%[2]s[ "$repose_co" != "$HOME" ] || { echo '#nogit'; exit 0; }
echo "#checkout ${repose_co##*/}"
cd "$repose_co" && [ -e .git ] || { echo '#nogit'; exit 0; }
h=$(git rev-parse -q --verify HEAD) || { echo '#nohead'; exit 0; }
echo "#head $h"
[ -z "$(git status --porcelain 2>/dev/null)" ] || echo '#dirty'
git for-each-ref --format='#branch %%(refname:strip=2)' 'refs/heads/worktree-*'
for p in "$repose_co"-worktree-*; do [ -e "$p" ] && echo "#dir ${p##*/}"; done
true`, slug, checkoutVar(slug, extra), names)
}

// worktreeAddScript makes the worktree and copies into it the checkout's
// gitignored .env files (I-343), the ones a sync carries (I-197), which
// `git worktree add` leaves behind. It prints "#env" once per file copied.
// Ignored directories come out of ls-files collapsed (node_modules/), so
// a dependency tree costs one line and is never looked into.
func worktreeAddScript(wt *agentWorktree) string {
	return fmt.Sprintf(`set -e
cd %[1]s
git worktree add -q -b %[2]s %[3]s %[4]s
w=%[3]s
git ls-files -z --others --ignored --exclude-standard --directory | tr '\0' '\n' | while IFS= read -r f; do
  case "${f##*/}" in .env|.env.*) ;; *) continue ;; esac
  [ -f "$f" ] && [ ! -L "$f" ] && [ ! -e "$w/$f" ] || continue
  mkdir -p "$w/$(dirname "$f")" && cp -p "$f" "$w/$f" && echo '#env'
done
true`, homeShell(wt.Checkout), shQuote(wt.Branch), wt.Dir, wt.Base)
}

// prepareWorktree picks the window name and the worktree number for a
// worktree run and creates the worktree: `git worktree add -b worktree-<N>
// ~/<slug>-worktree-<N> HEAD`, plus the checkout's .env files. It never
// reuses a worktree: a number whose directory or branch exists is skipped,
// so each --worktree run starts fresh from HEAD.
func prepareWorktree(ctx context.Context, t sshTarget, slug, agent string) (*agentWorktree, error) {
	return prepareWorktreeWith(ctx, t, slug, agent, tmuxMux{})
}

// prepareWorktreeWith is prepareWorktree on the machine's multiplexer,
// whose names the agent's name skips (I-509).
func prepareWorktreeWith(ctx context.Context, t sshTarget, slug, agent string, m muxer) (*agentWorktree, error) {
	out, err := runSSH(ctx, t, worktreeProbeScript(slug, t.Checkout, m.NamesScript(slug)), nil)
	if err != nil {
		step := "list the machine's tmux windows"
		if m.Name() == multiplexer.Herdr {
			step = "list herdr's agents on the machine"
		}
		return nil, stepFailed(step, err, "")
	}
	var windows []string
	taken := map[string]bool{}
	wt := &agentWorktree{}
	for _, l := range nonEmptyLines(string(out)) {
		switch l {
		case "#nogit":
			if wt.Checkout == "" {
				return nil, exitf(ExitUsage, "--worktree needs a git checkout on the machine, and %s has none yet. `repose sync` sends yours; or run without --worktree.", slug)
			}
			return nil, exitf(ExitUsage, "--worktree needs a git checkout on the machine, and %s is not one. Run without --worktree.", tildePath(wt.Checkout))
		case "#nohead":
			return nil, exitf(ExitUsage, "%s on the machine has no commits yet, so there is nothing to start a worktree from. Commit first, or run without --worktree.", tildePath(wt.Checkout))
		case "#dirty":
			wt.Dirty = true
		default:
			if w, ok := strings.CutPrefix(l, "#window "); ok {
				windows = append(windows, w)
			} else if c, ok := strings.CutPrefix(l, "#checkout "); ok {
				wt.Checkout = c
			} else if h, ok := strings.CutPrefix(l, "#head "); ok {
				wt.Base = h
			} else if b, ok := strings.CutPrefix(l, "#branch "); ok {
				taken[b] = true
			} else if d, ok := strings.CutPrefix(l, "#dir "); ok {
				if n, ok := strings.CutPrefix(d, wt.Checkout+"-"); ok {
					taken[n] = true
				}
			}
		}
	}
	wt.Window, _ = pickWindow(m.Label(t.Checkout, agent), windows, nil)
	wt.N = nextWorktree(taken)
	wt.Dir = worktreeDir(wt.Checkout, wt.N)
	wt.Branch = worktreeBranch(wt.N)
	out, err = runSSH(ctx, t, worktreeAddScript(wt), nil)
	if err != nil {
		return nil, stepFailed("create the worktree "+wt.Dir+" on the machine", err, "")
	}
	for _, l := range nonEmptyLines(string(out)) {
		if l == "#env" {
			wt.Env++
		}
	}
	return wt, nil
}

// nextWorktree is the lowest N >= 1 whose worktree-<N> is not taken, as a
// directory name or a branch.
func nextWorktree(taken map[string]bool) int {
	n := 1
	for taken[worktreeBranch(n)] {
		n++
	}
	return n
}
