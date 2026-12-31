package sample

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/agentprompt"
	"github.com/heracraft/repose/internal/guestd/sysdep"
	"github.com/heracraft/repose/internal/multiplexer"
	"github.com/heracraft/repose/internal/triggerrun"
)

// `repose say` (DECISIONS I-1144): the owner types a message for an agent
// and it reaches the agent's own terminal, the way `repose run -w -p`
// does. The watcher owns the delivery because it is the one place that
// knows each window's agent, its multiplexer and the hook state the
// delivery waits for.
//
// The message waits while the agent works. Claude Code queues input typed
// mid-turn, but opencode, codex, gemini and pi do not all behave the
// same, and a message that lands in the middle of a turn and is swallowed
// is worse than one that lands five seconds later. So it goes in only
// while the agent's own hook says idle or needs_input.

// Say outcome states, the enum of SayResult.state.
const (
	// SayDelivered: the text is in the agent's terminal now.
	SayDelivered = "delivered"
	// SayWaiting: the agent is mid-turn; it goes in at the end of it.
	SayWaiting = "waiting"
)

// CodeAtDialog is SayToAgent's refusal when the agent's terminal shows a
// dialog the message's Enter would answer (DECISIONS I-1764).
const CodeAtDialog = "at_dialog"

// CodeHeadlessTrigger is SayToAgent's refusal when no interactive agent can
// take the message (or the caller named a headless run) because a headless
// one-shot trigger run is working on this machine.
const CodeHeadlessTrigger = "headless_trigger"

// SayTextCap is the longest message that may be typed into an agent's
// terminal. It is four times an event summary: a message is something a
// person wrote, and a paragraph does not fit in 1 KB.
const SayTextCap = 4 << 10

// SayTries is how many refreshes in a row a waiting message may fail to
// go in before it is dropped. A failure here is tmux refusing the window
// or the agent never taking the text (I-752); retrying forever would
// type into a window the user has moved on from.
const SayTries = 3

// StartGrace is how long a Claude Code window this guestd saw open is
// refused for having sent no SessionStart (I-1764). Claude Code sends it
// within seconds of reaching its prompt; a window still silent after this
// is a session with hooks off, or one waiting at a screen, and the guard
// reads the screen instead.
const StartGrace = 2 * time.Minute

// SayRemembered is how many delivered say ids are kept so a command that
// hostd or the api resends does not type the same message twice.
const SayRemembered = 64

// SayRequest is one message for one of this guest's agents.
type SayRequest struct {
	ID string
	// Window is the tmux window or herdr agent key; empty means the
	// guest's single agent window.
	Window string
	Text   string
	Sender string
	// FromOwner says whether Sender is the project's owner. Anyone else
	// is named to the agent, since the agent is about to act on it.
	FromOwner bool
}

// SayOutcome is what became of a SayRequest.
type SayOutcome struct {
	State    string
	Window   string
	Replaced bool
}

// pendingSay is the one message waiting for a window.
type pendingSay struct {
	id     string
	text   string
	sender string
	at     time.Time
	tries  int
}

// SayText is what is typed into the terminal: the message, named when it
// did not come from the project's owner. The owner's own message is the
// message, with nothing in front of it — a prefix on every line the owner
// sends would be noise in their own agent's transcript.
func SayText(r SayRequest) string {
	if r.FromOwner || strings.TrimSpace(r.Sender) == "" {
		return r.Text
	}
	return "[from " + r.Sender + "] " + r.Text
}

// Say takes a message for an agent. It types it in at once when the
// agent's hook state is idle or needs_input, and otherwise leaves it for
// the first refresh at which that is true. One message waits per window:
// a second replaces the first, and the outcome says so, which is what
// the sender is told.
//
// The text is tenant content: it is never logged, and the error paths
// name windows and codes only.
func (w *Watcher) Say(ctx context.Context, r SayRequest) (SayOutcome, error) {
	if strings.TrimSpace(r.Text) == "" {
		return SayOutcome{}, sysdep.Invalid("a message with nothing in it")
	}
	if len(r.Text) > SayTextCap {
		return SayOutcome{}, sysdep.Invalid("a message of %d bytes; at most %d", len(r.Text), SayTextCap)
	}

	// Before the lock, never under it: see triggerRuns.
	runs := w.triggerRuns()
	headless := w.triggerHeadless()

	w.mu.Lock()
	if out, done := w.saidAlready[r.ID]; done && r.ID != "" {
		w.mu.Unlock()
		return out, nil
	}
	window, inbox, err := w.sayWindow(r.Window, runs, headless)
	if sysdep.CodeOf(err) == sysdep.CodeNotFound || sysdep.CodeOf(err) == CodeHeadlessTrigger {
		// A window opened since the last refresh (every Interval) is not
		// in the list yet: read the machine again once before refusing
		// (rv-guest pass 2 P3-6).
		w.mu.Unlock()
		w.Refresh(ctx)
		runs = w.triggerRuns()
		headless = w.triggerHeadless()
		w.mu.Lock()
		window, inbox, err = w.sayWindow(r.Window, runs, headless)
	}
	if err != nil {
		w.mu.Unlock()
		return SayOutcome{}, err
	}
	if inbox != nil {
		// A Claude Code with no terminal: posted to its own inbox, at
		// once, whatever its state, since Claude Code queues it itself
		// (DECISIONS I-1766).
		to := inboxTarget{proc: inbox.ID, agent: inbox.Agent, socket: inbox.Inbox, pid: inbox.pid}
		w.mu.Unlock()
		out, err := w.sayInbox(ctx, r, to)
		if err != nil {
			return SayOutcome{}, err
		}
		w.rememberSay(r.ID, out)
		return out, nil
	}
	ws := w.windows[window]
	if ws.source == multiplexer.Herdr {
		w.mu.Unlock()
		// herdr's panes are written through herdr's own socket, not
		// tmux, and guestd only reads from it today.
		return SayOutcome{}, sysdep.Invalid("%s runs under herdr, which repose say does not reach yet", window)
	}
	if _, hooked := w.hooks[keyFor(ws)]; ws.born && ws.agent == "claude" && !hooked && w.now().Sub(ws.seenAt) < StartGrace {
		// A Claude Code this guestd saw start has sent no SessionStart:
		// it is at its trust dialog or its setup screens, which an Enter
		// answers (cr-say P2-2, I-1764). Refused, as a dialog is. Past
		// StartGrace the screen decides: a user whose settings turn
		// hooks off never sends one (cr-say second pass P3-e).
		slug := w.slugs.Slug()
		w.mu.Unlock()
		return SayOutcome{}, atDialog(slug, window, agentprompt.ExitSetupScreen)
	}
	prev := w.pending[window]
	replaced := prev != nil && prev.id != r.ID
	// A message being typed right now is not dropped by its replacement:
	// its own delivery reports what became of it (cr-relay pass 4 P3-1).
	typing := replaced && w.delivering[window]
	if w.pending == nil {
		w.pending = map[string]*pendingSay{}
	}
	w.pending[window] = &pendingSay{id: r.ID, text: SayText(r), sender: r.Sender, at: w.now()}
	ready := !ws.inMode && (saySendable(ws.state) || w.freshAgent(ws))
	slug := w.slugs.Slug()
	w.mu.Unlock()
	if replaced && !typing {
		w.sayDropped(prev.id, "a newer message to "+window+" took the place of yours before it went in")
	}

	out := SayOutcome{State: SayWaiting, Window: window, Replaced: replaced}
	if ready {
		switch d := w.deliverSay(ctx, slug, window, false); {
		case d.ok:
			out.State = SayDelivered
		case d.dialog != 0:
			// Not remembered: a resent command reads the screen again,
			// and the user may have answered the dialog by then.
			return SayOutcome{}, atDialog(slug, window, d.dialog)
		}
	}
	w.rememberSay(r.ID, out)
	return out, nil
}

// atDialog is the refusal for a message the submit script did not type
// because the window's screen showed a dialog an Enter would answer
// (agentprompt.Guard), or because its Claude Code has not reached its
// prompt yet: Claude Code's folder trust dialog answers "No, exit", and
// AskUserQuestion takes option 1 for the user (ENG-232, cr-say, DECISIONS
// I-1764). It names the dialog and the command that reaches it.
func atDialog(slug, window string, exit int) error {
	attach := "`repose attach " + slug + " -w " + window + "`"
	switch exit {
	case agentprompt.ExitMCPDialog:
		return sysdep.Errf(CodeAtDialog, "%s is asking whether to use an MCP server from the checkout's .mcp.json, so your message was not typed. Answer it with %s, then send the message again", window, attach)
	case agentprompt.ExitQuestionDialog:
		return sysdep.Errf(CodeAtDialog, "%s is asking you a question in its terminal, so your message was not typed. Answer it with %s, then send the message again", window, attach)
	case agentprompt.ExitSetupScreen:
		return sysdep.Errf(CodeAtDialog, "%s has not finished starting, so your message was not typed. Finish its setup with %s, then send the message again", window, attach)
	}
	return sysdep.Errf(CodeAtDialog, "%s is asking whether you trust the folder it started in, so your message was not typed. Answer it with %s, then send the message again", window, attach)
}

// saySendable reports whether a message may be typed into an agent in
// this state: idle, the agent at its prompt, or needs_input, the agent
// waiting on the owner. Every other state (working, running, unknown)
// waits. At needs_input the screen decides: a dialog an Enter answers,
// which is every one of Claude Code's (AskUserQuestion, plan approval,
// permission prompts), is refused by the guard (cr-say P1-1); an agent
// that takes a typed answer gets the text.
func saySendable(state string) bool {
	return state == StateIdle || state == StateNeedsInput
}

// freshAgent reports whether ws is an agent window that has sent no hook
// at all and reads `running` for that reason alone: Gemini CLI, agy,
// opencode and pi before their first prompt, which only a typed prompt
// brings, or an agent whose hooks are off. No turn will end to deliver
// at, so the message goes through the guard at once, typed at the
// agent's prompt or refused at a screen it shows (review pass 1,
// rv-guest P1-1). Claude Code and Codex are idle before any hook already.
// The caller holds the lock.
func (w *Watcher) freshAgent(ws *windowState) bool {
	if ws.state != StateRunning || ws.source != multiplexer.Tmux {
		return false
	}
	_, hooked := w.hooks[keyFor(ws)]
	return !hooked
}

// SetRunWindows gives the watcher the trigger registry's own run
// windows (trigger.Runner.RunWindows), which is how the pick below tells
// a run from one of the user's agents (DECISIONS I-1356). Unset, nothing
// is a run.
func (w *Watcher) SetRunWindows(f func() map[string]bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.runWindows = f
}

// SetHeadlessRuns gives the watcher the trigger registry's active headless
// runs (window -> trigger name, trigger.Runner.HeadlessRuns), so `repose say`
// never tries to type into a one-shot run and explains why when no interactive
// agent is running (DECISIONS I-2782).
func (w *Watcher) SetHeadlessRuns(f func() map[string]string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.headlessRuns = f
}

// SetDoneWindows gives the watcher the trigger registry's done windows
// (trigger.Runner.DoneWindows), whose agents the OOM priority leaves out
// (DECISIONS I-1941). Unset, every agent keeps I-200's protection.
func (w *Watcher) SetDoneWindows(f func() map[string]bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.doneWindows = f
}

// triggerDone reads the registry's done windows, never under the
// watcher's lock (see triggerRuns).
func (w *Watcher) triggerDone() map[string]bool {
	w.mu.Lock()
	f := w.doneWindows
	w.mu.Unlock()
	if f == nil {
		return nil
	}
	return f()
}

// triggerRuns reads the registry's run windows. It is called before the
// watcher's lock and never under it: the runs' supervisor holds the
// runner's lock while it reads a window's state from this watcher
// (trigger.Runner.sweep), so the other order is a deadlock.
func (w *Watcher) triggerRuns() map[string]bool {
	w.mu.Lock()
	f := w.runWindows
	w.mu.Unlock()
	if f == nil {
		return nil
	}
	return f()
}

// triggerHeadless reads the registry's active headless runs, never under the
// watcher's lock (see triggerRuns).
func (w *Watcher) triggerHeadless() map[string]string {
	w.mu.Lock()
	f := w.headlessRuns
	w.mu.Unlock()
	if f == nil {
		return nil
	}
	return f()
}

// sayWindow resolves the window a message is for, out of the windows the
// agents list shows (Signals) and runs, the ones the trigger registry
// says hold its own runs, or the Claude Code with no terminal whose inbox
// it goes to (inbox, DECISIONS I-1766). The caller holds the lock.
//
// An empty name means the machine's one agent, whatever its window is
// called: with several the refusal names them, so the sender picks with
// --agent (DECISIONS I-1144, I-1356). A trigger's run is an agent of the
// machine's but not the user's, so it is left out of the choice while the
// user has an agent of their own: a 03:00 sweep must not turn an ordinary
// `repose say` into `several_agents` (I-1256). It is still the one agent
// running when it is the only one, and `--agent t-apply` reaches a run
// either way. Headless one-shot trigger runs (headless, I-2782) are excluded
// from interactive picks because their stdin is /dev/null; targeting one or
// finding no interactive agent while one is working returns headless_trigger.
// A Claude Code outside any terminal with an inbox is one of the user's
// agents and is named by its agent_id, as `repose ps` shows it, or by
// "claude" when no window has that name and it is the only such Claude.
func (w *Watcher) sayWindow(want string, runs map[string]bool, headless map[string]string) (string, *agentRecord, error) {
	var all, mine []string
	for name := range w.windows {
		if headless[name] != "" {
			continue
		}
		all = append(all, name)
		if !runs[name] {
			mine = append(mine, name)
		}
	}
	sort.Strings(all)
	sort.Strings(mine)
	inboxes := w.inboxRecords(false)
	if want != "" {
		if trig := headless[want]; trig != "" {
			return "", nil, headlessTriggerErr([]string{trig})
		}
		if _, ok := w.windows[want]; ok {
			return want, nil, nil
		}
		for _, r := range w.inboxRecords(true) {
			if w.WireID(r.ID) == want {
				return "", r, nil
			}
		}
		var named []*agentRecord
		for _, r := range inboxes {
			if r.Agent == want {
				named = append(named, r)
			}
		}
		switch {
		case len(named) == 1:
			return "", named[0], nil
		case len(named) > 1:
			return "", nil, sysdep.Invalid("%d agents are running: %s. Name one with --agent", len(named), strings.Join(w.inboxNames(named), ", "))
		}
		for _, trig := range headless {
			if trig == want {
				return "", nil, headlessTriggerErr([]string{trig})
			}
		}
		if len(all) == 0 && len(inboxes) == 0 {
			return "", nil, w.noAgentToType(headless)
		}
		return "", nil, sysdep.NotFound("no agent in window %s; the agents here are %s", want, strings.Join(append(all, w.inboxNames(inboxes)...), ", "))
	}
	names := mine
	if len(names) == 0 && len(inboxes) == 0 {
		names = all
	}
	switch {
	case len(names)+len(inboxes) == 0:
		return "", nil, w.noAgentToType(headless)
	case len(names) == 1 && len(inboxes) == 0:
		return names[0], nil, nil
	case len(names) == 0 && len(inboxes) == 1:
		return "", inboxes[0], nil
	}
	// Every agent running is counted and named, a trigger's run too:
	// --agent reaches each, and "2 agents are running" beside three
	// windows read as a miscount (review 2026-12-06, I-2040).
	list := append(append([]string{}, all...), w.inboxNames(inboxes)...)
	return "", nil, sysdep.Invalid("%d agents are running: %s. Name one with --agent", len(list), strings.Join(list, ", "))
}

// inboxRecords are the registry's Claude Code records that have an
// inbox, oldest process first; called with mu held. A session under a
// window's own claude (Remote Control's, I-1772) is left out unless
// inWindow: the window is how the user names that agent, so it neither
// joins the unnamed pick nor answers to "claude", and its agent_id
// still reaches it.
func (w *Watcher) inboxRecords(inWindow bool) []*agentRecord {
	var out []*agentRecord
	for _, r := range w.agents {
		if r.Agent == "claude" && r.Inbox != "" && (inWindow || !r.InWindow) {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// inboxNames are the names a refusal lists inbox records by: the agent_id
// `--agent` takes, with what it is.
func (w *Watcher) inboxNames(recs []*agentRecord) []string {
	out := make([]string, 0, len(recs))
	for _, r := range recs {
		out = append(out, w.WireID(r.ID)+" ("+r.Agent+", no terminal)")
	}
	return out
}

// noAgentToType is the refusal when no window has an agent: active headless
// trigger runs are named first (DECISIONS I-2782), then any agent with no
// terminal (DECISIONS I-1676), since the owner sees it in the agents list.
// The caller holds the lock.
func (w *Watcher) noAgentToType(headless map[string]string) error {
	if len(headless) > 0 {
		names := make([]string, 0, len(headless))
		for _, trig := range headless {
			names = append(names, trig)
		}
		return headlessTriggerErr(names)
	}
	seen := map[string]bool{}
	var names []string
	for _, r := range w.agents {
		if !seen[r.Agent] {
			seen[r.Agent] = true
			names = append(names, r.Agent)
		}
	}
	if len(names) == 0 {
		return sysdep.NotFound("no agent is running on this machine")
	}
	sort.Strings(names)
	return sysdep.NotFound("%s runs outside a terminal repose can type into", strings.Join(names, " and "))
}

func headlessTriggerErr(triggers []string) error {
	return sysdep.Errf(CodeHeadlessTrigger, "%s", triggerrun.HeadlessSayRefusal(triggers))
}

// rememberSay keeps a delivered say id so a resent command is answered
// from the record instead of typed again.
func (w *Watcher) rememberSay(id string, out SayOutcome) {
	if id == "" {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.saidAlready == nil {
		w.saidAlready = map[string]SayOutcome{}
		w.saidOrder = nil
	}
	if _, seen := w.saidAlready[id]; !seen {
		w.saidOrder = append(w.saidOrder, id)
	}
	w.saidAlready[id] = out
	for len(w.saidOrder) > SayRemembered {
		delete(w.saidAlready, w.saidOrder[0])
		w.saidOrder = w.saidOrder[1:]
	}
	w.saveSaid()
}

// saidFile keeps the delivered say ids across a guestd restart, beside
// hooksFile in the run directory (a tmpfs): hostd or the api may resend
// a command after guestd restarts, and the record is what answers it
// instead of typing it again (review pass 1, rv-guest P2-4). Ids and
// outcomes only, never a message.
const saidFile = "said.json"

type saidRecord struct {
	ID       string `json:"id"`
	State    string `json:"state"`
	Window   string `json:"window,omitempty"`
	Replaced bool   `json:"replaced,omitempty"`
}

// saveSaid writes the remembered say ids, oldest first; called with mu
// held. A run directory that cannot be written costs only the record.
func (w *Watcher) saveSaid() {
	recs := make([]saidRecord, 0, len(w.saidOrder))
	for _, id := range w.saidOrder {
		o := w.saidAlready[id]
		recs = append(recs, saidRecord{ID: id, State: o.State, Window: o.Window, Replaced: o.Replaced})
	}
	b, _ := json.Marshal(recs)
	dir := w.paths.RunDir()
	tmp := filepath.Join(dir, saidFile+".tmp")
	if os.MkdirAll(dir, 0o755) != nil || os.WriteFile(tmp, b, 0o600) != nil || os.Rename(tmp, filepath.Join(dir, saidFile)) != nil {
		w.log.Debug("could not keep the said ids", "event", "agent_prompted", "reason", "write")
	}
}

// loadSaid reads the say ids a previous guestd remembered.
func (w *Watcher) loadSaid() {
	b, err := os.ReadFile(filepath.Join(w.paths.RunDir(), saidFile))
	if err != nil {
		return
	}
	var recs []saidRecord
	if json.Unmarshal(b, &recs) != nil {
		return
	}
	w.saidAlready = map[string]SayOutcome{}
	w.saidOrder = nil
	for _, r := range recs {
		if r.ID == "" || len(w.saidOrder) >= SayRemembered {
			continue
		}
		if _, dup := w.saidAlready[r.ID]; !dup {
			w.saidOrder = append(w.saidOrder, r.ID)
		}
		w.saidAlready[r.ID] = SayOutcome{State: r.State, Window: r.Window, Replaced: r.Replaced}
	}
}

// drainSays types in the messages waiting on windows whose agent has
// come back to its prompt. refreshPanes calls it once per refresh, after
// the states it computed are announced, so a turn that ended on this
// refresh delivers on this refresh.
func (w *Watcher) drainSays(ctx context.Context, slug string) {
	w.mu.Lock()
	var ready, gone, goneIDs []string
	for window := range w.pending {
		ws, ok := w.windows[window]
		if !ok {
			// The window closed with the message still waiting.
			goneIDs = append(goneIDs, w.pending[window].id)
			delete(w.pending, window)
			w.log.Info("message dropped", "event", "agent_prompted", "window", window, "reason", "window_gone")
			gone = append(gone, window)
			continue
		}
		if !ws.inMode && (saySendable(ws.state) || w.freshAgent(ws)) {
			ready = append(ready, window)
		}
	}
	sort.Strings(ready)
	w.mu.Unlock()

	for i, window := range gone {
		w.emit.AgentEvent(AgentOf(window), window, KindAgentNotPrompted,
			window+" closed before your message went in")
		w.sayDropped(goneIDs[i], window+" closed before your message went in")
	}
	for _, window := range ready {
		w.deliverSay(ctx, slug, window, true)
	}
}

// delivery is what deliverSay did: ok when the message went in; dialog
// is agentprompt.Guard's exit when the window showed a dialog, nothing
// was typed and the message is dropped.
type delivery struct {
	ok     bool
	dialog int
}

// deliverSay types the message waiting on one window into its terminal
// and reports whether it went in. The screen is read first
// (agentprompt.Guard), so a dialog on it is never typed into. On success it emits the agent_prompted
// event, which records the delivery, its sender and its window, and
// never the text. A failure is retried at the next refresh, SayTries
// times, and then dropped with a log line and the agent_not_prompted
// event, which ends the message's row; drained says a refresh delivers
// it, not Say, whose own refusal reaches the sender.
func (w *Watcher) deliverSay(ctx context.Context, slug, window string, drained bool) delivery {
	w.mu.Lock()
	p := w.pending[window]
	ws := w.windows[window]
	if p == nil || ws == nil || w.delivering[window] {
		// Already going in: Say delivers straight away when the agent is
		// at its prompt, and the refresh that follows must not type the
		// same message a second time.
		w.mu.Unlock()
		return delivery{}
	}
	if w.delivering == nil {
		w.delivering = map[string]bool{}
	}
	w.delivering[window] = true
	agent, text, sender, paneID := ws.agent, p.text, p.sender, ws.paneID
	w.mu.Unlock()

	sh := agentprompt.TmuxShell(sayTargetFor(slug, window, paneID))
	script := agentprompt.Guard(sh) + agentprompt.For(sh, text)
	// Before the script: the agent's prompt hook fires while it still
	// runs (it waits after the Enter), so whoever reads that hook must
	// know the message is going in now (cr-relay pass 4).
	w.sayTyping(p.id)
	res, err := w.tmux.client.run.Run(ctx, sysdep.RunSpec{
		Argv: []string{"sh", "-c", script},
		User: "dev",
		Env:  sysdep.TmuxEnv(w.paths, "dev"), // a script of tmux calls only

		MaxOutput: 4 << 10,
	})
	ok := err == nil && res.ExitCode == 0

	w.mu.Lock()
	delete(w.delivering, window)
	cur := w.pending[window]
	if cur == nil || cur.id != p.id {
		// Replaced while this one was being typed; the newer message
		// stands and this delivery's outcome is forgotten.
		w.mu.Unlock()
		if ok {
			w.sayTyped(p.id)
		} else {
			w.sayDropped(p.id, "a newer message to "+window+" took the place of yours before it went in")
		}
		return delivery{ok: ok}
	}
	if ok {
		delete(w.pending, window)
		if out, seen := w.saidAlready[p.id]; seen && p.id != "" && out.State != SayDelivered {
			// A resend of this id answers what became of it (rv-guest
			// pass 2 P3-5).
			out.State = SayDelivered
			w.saidAlready[p.id] = out
			w.saveSaid()
		}
		w.mu.Unlock()
		w.log.Info("message delivered", "event", "agent_prompted", "agent", agent, "window", window)
		w.emit.AgentEvent(agent, window, KindAgentPrompted, sender)
		w.sayTyped(p.id)
		return delivery{ok: true}
	}
	if err == nil && guardExit(res.ExitCode) {
		// Nothing was typed. The message is dropped, not retried: the
		// dialog waits for the user, and a message typed after they
		// answer it would land in a session they have moved on in. Say
		// tells the sender itself; a message that waited for the turn's
		// end is ended through the event.
		delete(w.pending, window)
		w.mu.Unlock()
		w.log.Warn("message not delivered", "event", "agent_prompted", "agent", agent, "window", window,
			"reason", CodeAtDialog, "dropped", true)
		if drained {
			w.emit.AgentEvent(agent, window, KindAgentNotPrompted, atDialog(slug, window, res.ExitCode).Error())
			w.sayDropped(p.id, window+" is showing a dialog, so the message was not typed; its user has to answer it")
		}
		return delivery{dialog: res.ExitCode}
	}
	// A failure is retried at the next refresh, SayTries times, unless
	// the agent took the text and did not submit it (I-752's exit 5) or
	// the pane is already gone: typing again would stack a duplicate or
	// retry a dead pane, so those drop at once.
	notSubmitted := err == nil && res.ExitCode == agentprompt.ExitNotSubmitted
	reason := "tmux_failed"
	if notSubmitted {
		reason = "not_submitted"
	} else if err == nil {
		reason = deliverFailure(string(res.Stderr))
	}
	cur.tries++
	tries := cur.tries
	give := notSubmitted || reason == "pane_gone" || tries >= SayTries
	if give {
		delete(w.pending, window)
	}
	w.mu.Unlock()
	level := w.log.Info
	if give {
		level = w.log.Warn
	}
	level("message not delivered", "event", "agent_prompted", "agent", agent, "window", window,
		"reason", reason, "tries", tries, "dropped", give)
	if give {
		why := deliverFailureSentence(window, reason)
		w.emit.AgentEvent(agent, window, KindAgentNotPrompted, why)
		w.sayDropped(p.id, why)
	}
	return delivery{}
}

// deliverFailure classifies tmux stderr from a failed submit script into a
// bounded reason without quoting tenant text or session names (I-2089).
func deliverFailure(stderr string) string {
	switch {
	case strings.Contains(stderr, "can't find pane"):
		return "pane_gone"
	case strings.Contains(stderr, "can't find window"):
		return "window_ambiguous"
	case strings.Contains(stderr, "no server running"):
		return "server_down"
	case strings.Contains(stderr, "invalid flag"), strings.Contains(stderr, "unknown flag"):
		return "invalid_flag"
	default:
		return "tmux_failed"
	}
}

func deliverFailureSentence(window, reason string) string {
	switch reason {
	case "not_submitted":
		return "your message is typed into " + window + " but was not sent; press Enter in its terminal"
	case "pane_gone":
		return window + " closed before your message went in"
	case "window_ambiguous":
		return window + " matched more than one tmux window; address it by agent id or pane"
	case "server_down":
		return "tmux is not running on this machine, so your message did not reach " + window
	default:
		return window + " did not accept the message (tmux error)"
	}
}

// guardExit reports whether a submit script's exit is agentprompt.Guard
// refusing a dialog.
func guardExit(code int) bool {
	switch code {
	case agentprompt.ExitTrustDialog, agentprompt.ExitMCPDialog, agentprompt.ExitQuestionDialog, agentprompt.ExitSetupScreen:
		return true
	}
	return false
}

// sayTarget is the tmux target of one agent window, named exactly so a
// prefix never hits another window (as setWindowState spells it).
func sayTarget(slug, window string) string {
	return agentprompt.Quote("=" + slug + ":=" + window)
}

// sayTargetFor targets the immutable pane id ("%N") when known so duplicate
// window names and automatic renames never break delivery (I-2089).
func sayTargetFor(slug, window, paneID string) string {
	if paneID != "" {
		return agentprompt.Quote(paneID)
	}
	return sayTarget(slug, window)
}

// PendingSays is how many messages wait in this guest, for tests.
func (w *Watcher) PendingSays() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.pending)
}
