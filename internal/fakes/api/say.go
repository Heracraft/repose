package api

import (
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/triggerrun"
)

// `repose say` against the fake api (DECISIONS I-1144): the fake has no
// guest, so it answers the way a machine with one idle agent window
// would, and records what arrived. SetSayAnswer makes it answer
// `waiting`, or refuse with the windows it has, so the CLI's two other
// lines can be tested.

// Say is a says row as docs/interfaces/api.md "Messages for an agent"
// shows it.
type Say struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	Window    string `json:"window,omitempty"`
	Text      string `json:"text"`
	Sender    string `json:"sender,omitempty"`
	State     string `json:"state"`
	Replaced  bool   `json:"replaced,omitempty"`
	// AgentID, Reason and Detail as the api answers them (I-1784): the
	// agent_id a message to an agent with no terminal went to; on a
	// failed row, why (POST /say's detail.reason, or not_prompted) and
	// the machine's sentence where it names the window or the dialog.
	AgentID   string    `json:"agent_id,omitempty"`
	Reason    string    `json:"reason,omitempty"`
	Detail    string    `json:"detail,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// SetSayAgents sets the agent windows the fake's machines run. One
// window is used without `agent`; several refuse a message that names
// none; none refuses every message. The default is one, `claude`.
func (f *Fake) SetSayAgents(windows ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sayAgents = append([]string(nil), windows...)
	f.sayAgentsSet = true
}

// SetSayState sets the state the fake answers a message with
// (`delivered` or `waiting`) and whether it replaced a waiting one.
func (f *Fake) SetSayState(state string, replaced bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sayState, f.sayReplaced = state, replaced
}

// SetSayDialog makes every window the fake picks show a dialog: "trust"
// (Claude Code's folder trust), "mcp" (its .mcp.json dialog), "question"
// (AskUserQuestion and the other select dialogs), "setup" (an agent that
// has not finished starting), or "" for none. A
// message is then refused the way guestd refuses one whose Enter would
// answer the dialog (DECISIONS I-1764): 409 at_dialog, with the
// machine's sentence, and the row stored `failed`, as the api keeps it.
func (f *Fake) SetSayDialog(dialog string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sayDialog = dialog
}

// SetSayNoInbox marks the windowless agents, by agent_id, whose hooks
// gave guestd no inbox socket: the project's signals say inbox false for
// them (I-1784), and a message to one is refused as guestd refuses it,
// "claude runs outside a terminal repose can type into" (cr-say second
// pass P3-d). None clears it.
func (f *Fake) SetSayNoInbox(agentIDs ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sayNoInbox = map[string]bool{}
	for _, id := range agentIDs {
		f.sayNoInbox[id] = true
	}
	for _, p := range f.projects {
		if p.Signals == nil {
			continue
		}
		for i := range p.Signals.Agents {
			if a := &p.Signals.Agents[i]; a.Window == "" && a.Agent == "claude" {
				a.Inbox = nil
			}
		}
		f.fillInbox(p.Signals)
	}
}

// DropWaitingSay ends the message still waiting for window the way the
// api does on the machine's agent_not_prompted event (I-1764, I-1784):
// the row goes to failed with the reason not_prompted and the machine's
// sentence, which names the window and the dialog.
func (f *Fake) DropWaitingSay(projectID, window, why string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.says {
		if s := &f.says[i]; s.ProjectID == projectID && s.Window == window && s.State == "waiting" {
			s.State, s.Reason, s.Detail = "failed", "not_prompted", why
		}
	}
}

// EventKinds are the kinds of the project's events, oldest first, for a
// test that checks what a say recorded.
func (f *Fake) EventKinds(projectID string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	if p, ok := f.projects[projectID]; ok {
		for _, ev := range p.events {
			out = append(out, ev.Kind)
		}
	}
	return out
}

// Says are the messages the fake took, oldest first.
func (f *Fake) Says() []Say {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Say(nil), f.says...)
}

// sayToAgent is POST /v1/projects/{id}/say.
func (f *Fake) sayToAgent(w http.ResponseWriter, r *http.Request) *apiError {
	p, e := f.project(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	var body struct {
		Text  string `json:"text"`
		Agent string `json:"agent"`
	}
	if e := decodeBody(r, &body, false); e != nil {
		return e
	}
	text := strings.TrimSpace(body.Text)
	switch {
	case text == "":
		return invalid("a message with nothing in it")
	case len(text) > 4<<10:
		return invalid("a message of at most %d bytes", 4<<10).withDetail(map[string]any{"reason": "text_too_long", "limit": 4 << 10})
	}

	// The handler already runs under f.mu (Fake.ServeHTTP).
	if p.State != "running" {
		return errf("conflict", "the machine is not running").withDetail(map[string]any{"reason": "not_running"})
	}
	// From here the real api has stored the row (internal/api/say Send),
	// so a refusal from the machine leaves it `failed`, and GET /says
	// lists it (cr-say P3-6).
	agentID := ""
	if agentIDShape.MatchString(body.Agent) {
		agentID = body.Agent
	}
	refuse := func(e *apiError) *apiError {
		// The list says why after a reload (I-1784): the machine's
		// sentence for a refusal that names the windows or the dialog.
		reason, _ := e.Detail["reason"].(string)
		detail := ""
		if reason == "no_agent" || reason == "several_agents" || reason == "at_dialog" || reason == "headless_trigger" {
			detail = e.Message
		}
		f.says = append(f.says, Say{
			ID: f.nextID(), ProjectID: p.ID, Window: body.Agent, Text: text,
			Sender: userFrom(r).Handle, State: "failed", AgentID: agentID,
			Reason: reason, Detail: detail, CreatedAt: f.now().UTC(),
		})
		return e
	}
	windows := f.sayAgents
	if !f.sayAgentsSet {
		windows = []string{"claude"}
	}
	sort.Strings(windows)
	// The pick mirrors internal/guestd/sample/say.go sayWindow (rv-cli
	// P3-10): the windows, and the Claude Codes with no terminal and an
	// inbox (DECISIONS I-1766), named by agent_id, or by their agent when
	// no window has that name, and counted in the pick of the one agent.
	var inboxes []AgentSignal
	var windowless []string
	if p.Signals != nil {
		for _, a := range p.Signals.Agents {
			if a.Window != "" || a.AgentID == "" {
				continue
			}
			if a.Agent == "claude" && !f.sayNoInbox[a.AgentID] && (a.Inbox == nil || *a.Inbox) {
				inboxes = append(inboxes, a)
			} else if !slices.Contains(windowless, a.Agent) {
				windowless = append(windowless, a.Agent)
			}
		}
	}
	sort.Slice(inboxes, func(i, j int) bool { return inboxes[i].AgentID < inboxes[j].AgentID })
	inboxNames := func(as []AgentSignal) []string {
		out := make([]string, 0, len(as))
		for _, a := range as {
			out = append(out, a.AgentID+" ("+a.Agent+", no terminal)")
		}
		return out
	}
	var headlessTriggers []string
	headlessByWindow := map[string]string{}
	for _, run := range p.triggerRuns {
		if run.State == triggerrun.StateWorking && run.Headless && !strings.HasPrefix(run.Window, "ws:") {
			headlessTriggers = append(headlessTriggers, run.Trigger)
			if run.Window != "" {
				headlessByWindow[run.Window] = run.Trigger
			}
		}
	}
	noAgent := func() *apiError {
		if len(headlessTriggers) > 0 {
			return refuse(errf("conflict", "%s", triggerrun.HeadlessSayRefusal(headlessTriggers)).withDetail(map[string]any{"reason": "headless_trigger"}))
		}
		if len(windowless) > 0 {
			sort.Strings(windowless)
			return refuse(errf("conflict", "%s runs outside a terminal repose can type into", strings.Join(windowless, " and ")).withDetail(map[string]any{"reason": "no_agent"}))
		}
		return refuse(errf("conflict", "no agent is running on this machine").withDetail(map[string]any{"reason": "no_agent"}))
	}
	window := body.Agent
	inbox := false
	switch want := body.Agent; {
	case want != "" && headlessByWindow[want] != "":
		return refuse(errf("conflict", "%s", triggerrun.HeadlessSayRefusal([]string{headlessByWindow[want]})).withDetail(map[string]any{"reason": "headless_trigger"}))
	case want != "" && slices.Contains(windows, want):
	case want != "":
		var named []AgentSignal
		for _, a := range inboxes {
			if a.AgentID == want {
				named = []AgentSignal{a}
				break
			}
			if a.Agent == want {
				named = append(named, a)
			}
		}
		if p.Signals != nil && len(named) == 0 {
			for _, a := range p.Signals.Agents {
				if a.Window == "" && a.AgentID == want {
					return refuse(errf("conflict", "%s runs outside a terminal repose can type into", a.Agent).withDetail(map[string]any{"reason": "no_agent"}))
				}
			}
		}
		switch {
		case len(named) == 1:
			window, inbox = named[0].Agent, true
		case len(named) > 1:
			return refuse(invalid("%d agents are running: %s. Name one with --agent", len(named), strings.Join(inboxNames(named), ", ")).
				withDetail(map[string]any{"reason": "several_agents"}))
		case len(windows) == 0 && len(inboxes) == 0:
			return noAgent()
		default:
			return refuse(errf("conflict", "no agent in window %s; the agents here are %s", want, strings.Join(append(append([]string{}, windows...), inboxNames(inboxes)...), ", ")).
				withDetail(map[string]any{"reason": "no_agent"}))
		}
	default:
		switch {
		case len(windows)+len(inboxes) == 0:
			return noAgent()
		case len(windows) == 1 && len(inboxes) == 0:
			window = windows[0]
		case len(windows) == 0 && len(inboxes) == 1:
			window, inbox = inboxes[0].Agent, true
		default:
			list := append(append([]string{}, windows...), inboxNames(inboxes)...)
			return refuse(invalid("%d agents are running: %s. Name one with --agent", len(list), strings.Join(list, ", ")).
				withDetail(map[string]any{"reason": "several_agents"}))
		}
	}
	if f.sayDialog != "" && !inbox {
		// internal/guestd/sample/say.go atDialog's words.
		attach := "`repose attach " + p.Slug + " -w " + window + "`"
		sentence := window + " is asking whether you trust the folder it started in, so your message was not typed. Answer it with " + attach + ", then send the message again"
		switch f.sayDialog {
		case "mcp":
			sentence = window + " is asking whether to use an MCP server from the checkout's .mcp.json, so your message was not typed. Answer it with " + attach + ", then send the message again"
		case "question":
			sentence = window + " is asking you a question in its terminal, so your message was not typed. Answer it with " + attach + ", then send the message again"
		case "setup":
			sentence = window + " has not finished starting, so your message was not typed. Finish its setup with " + attach + ", then send the message again"
		}
		return refuse(errf("conflict", "%s", sentence).withDetail(map[string]any{"reason": "at_dialog"}))
	}

	state := f.sayState
	if state == "" || inbox {
		// An inbox delivery is final at once, as guestd answers it.
		state = "delivered"
	}
	s := Say{
		ID: f.nextID(), ProjectID: p.ID, Window: window, Text: text,
		Sender: userFrom(r).Handle, State: state, Replaced: f.sayReplaced,
		AgentID: agentID, CreatedAt: f.now().UTC(),
	}
	if s.Replaced {
		// The row it took the place of moves out of waiting, as the
		// api's does: one row per window claims to be waiting.
		for i := len(f.says) - 1; i >= 0; i-- {
			if o := &f.says[i]; o.ProjectID == p.ID && o.Window == window && o.State == "waiting" {
				o.State = "replaced"
				break
			}
		}
	}
	f.says = append(f.says, s)
	if state == "delivered" {
		// The machine's agent_prompted event, carrying the sender, never
		// the message (I-1144), as the api records it (rv-cli P3-10).
		p.events = append(p.events, &Event{ID: f.nextID(), TS: f.now(), Kind: "agent_prompted", Agent: AgentOfWindow(window), Window: window, AgentID: agentID, Summary: s.Sender})
	}
	if f.sayReply != "" && state == "delivered" {
		f.replyLater(p.ID, window, agentID, f.sayReply, f.sayReplyAfter)
	}
	writeJSON(w, http.StatusOK, s)
	return nil
}

// listSays is GET /v1/projects/{id}/says (DECISIONS I-1604): the
// project's messages newest first, at most `limit` (1 to 100, default
// 100), as the api answers them.
func (f *Fake) listSays(w http.ResponseWriter, r *http.Request) *apiError {
	p, e := f.project(userFrom(r), r.PathValue("id"))
	if e != nil {
		return e
	}
	limit := 100
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 100 {
			return invalid("limit must be between 1 and 100")
		}
		limit = n
	}
	out := []Say{}
	for i := len(f.says) - 1; i >= 0 && len(out) < limit; i-- {
		if f.says[i].ProjectID == p.ID {
			out = append(out, f.says[i])
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"says": out})
	return nil
}

// SetSayReply makes the fake answer a delivered message the way an
// agent would, for a preview with no machine behind it: after `after`,
// the window's agent ends its turn with `text` as its last message (a
// `completed` event, which is what an agent's Stop hook sends). Empty
// text turns it off, which is the default.
func (f *Fake) SetSayReply(text string, after time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sayReply, f.sayReplyAfter = text, after
}

// replyLater adds the reply SetSayReply asked for. Called under f.mu.
// A reply from an agent with no terminal carries its agent_id, as the api
// stores it (I-1784).
func (f *Fake) replyLater(projectID, window, agentID, text string, after time.Duration) {
	go func() {
		time.Sleep(after)
		agent := window
		if i := strings.IndexByte(agent, '-'); i > 0 {
			agent = agent[:i]
		}
		if agentID != "" {
			f.AddAgentEvent(projectID, f.now(), "completed", agent, agentID, text)
			return
		}
		f.AddEventAs(projectID, f.now(), "completed", agent, window, text)
	}()
}

// agentIDShape is an agent_id as guestd makes it for an agent with no
// terminal (sample.WireID).
var agentIDShape = regexp.MustCompile(`^a[0-9a-f]{16}$`)

// AgentOfWindow is the agent a window's name names: "claude-2" is
// claude, a trigger's run "t-apply" is its own name.
func AgentOfWindow(window string) string {
	if i := strings.LastIndexByte(window, '-'); i > 0 {
		if _, err := strconv.Atoi(window[i+1:]); err == nil {
			return window[:i]
		}
	}
	return window
}
