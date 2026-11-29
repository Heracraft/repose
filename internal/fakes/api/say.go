package api

import (
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// `repose say` against the fake api (DECISIONS I-1144): the fake has no
// guest, so it answers the way a machine with one idle agent window
// would, and records what arrived. SetSayAnswer makes it answer
// `waiting`, or refuse with the windows it has, so the CLI's two other
// lines can be tested.

// Say is a says row as docs/interfaces/api.md "Messages for an agent"
// shows it.
type Say struct {
	ID        string    `json:"id"`
	ProjectID string    `json:"project_id"`
	Window    string    `json:"window,omitempty"`
	Text      string    `json:"text"`
	Sender    string    `json:"sender,omitempty"`
	State     string    `json:"state"`
	Replaced  bool      `json:"replaced,omitempty"`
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
// (Claude Code's folder trust), "mcp" (its .mcp.json dialog), or "" for
// none. A message is then refused the way guestd refuses one whose
// Enter would answer the dialog (DECISIONS I-1764): 409 at_dialog, with
// the machine's sentence, and nothing stored.
func (f *Fake) SetSayDialog(dialog string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sayDialog = dialog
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
	windows := f.sayAgents
	if !f.sayAgentsSet {
		windows = []string{"claude"}
	}
	sort.Strings(windows)
	window := body.Agent
	inbox := false
	// A Claude Code with no terminal, named by its agent_id, takes the
	// message through its inbox (DECISIONS I-1766): delivered at once,
	// under the agent's name, as guestd answers. Any other windowless
	// agent is refused in guestd's words.
	if p.Signals != nil && window != "" {
		for _, a := range p.Signals.Agents {
			if a.Window != "" || a.AgentID != window {
				continue
			}
			if a.Agent != "claude" {
				return errf("conflict", "%s runs outside a terminal repose can type into", a.Agent).withDetail(map[string]any{"reason": "no_agent"})
			}
			windows, window, inbox = []string{a.Agent}, a.Agent, true
			break
		}
	}
	switch {
	case window != "" && !slices.Contains(windows, window):
		if len(windows) == 0 {
			return errf("conflict", "no agent is running on this machine").withDetail(map[string]any{"reason": "no_agent"})
		}
		return errf("conflict", "no agent in window %s; the agents here are %s", window, strings.Join(windows, ", ")).
			withDetail(map[string]any{"reason": "no_agent"})
	case window == "" && len(windows) == 0:
		return errf("conflict", "no agent is running on this machine").withDetail(map[string]any{"reason": "no_agent"})
	case window == "" && len(windows) > 1:
		return invalid("%d agents are running: %s. Name one with --agent", len(windows), strings.Join(windows, ", ")).
			withDetail(map[string]any{"reason": "several_agents"})
	case window == "":
		window = windows[0]
	}
	if f.sayDialog != "" && !inbox {
		// internal/guestd/sample/say.go atDialog's words.
		what := "whether you trust the folder it started in"
		if f.sayDialog == "mcp" {
			what = "whether to use an MCP server from the checkout's .mcp.json"
		}
		return errf("conflict", "%s is asking %s, so your message was not typed. Answer it in its terminal, then send the message again", window, what).
			withDetail(map[string]any{"reason": "at_dialog"})
	}

	state := f.sayState
	if state == "" {
		state = "delivered"
	}
	s := Say{
		ID: f.nextID(), ProjectID: p.ID, Window: window, Text: text,
		Sender: userFrom(r).Handle, State: state, Replaced: f.sayReplaced,
		CreatedAt: f.now().UTC(),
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
	if f.sayReply != "" && state == "delivered" {
		f.replyLater(p.ID, window, f.sayReply, f.sayReplyAfter)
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
func (f *Fake) replyLater(projectID, window, text string, after time.Duration) {
	go func() {
		time.Sleep(after)
		agent := window
		if i := strings.IndexByte(agent, '-'); i > 0 {
			agent = agent[:i]
		}
		f.AddEventAs(projectID, f.now(), "completed", agent, window, text)
	}()
}
