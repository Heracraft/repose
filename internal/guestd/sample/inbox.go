package sample

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"time"

	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// `repose say` to a Claude Code with no terminal (DECISIONS I-1766,
// ENG-256): Claude Desktop's session, or any claude the registry knows
// with an inbox. The message is posted to the session's own inbox
// socket, the path its hooks see in CLAUDE_CODE_MESSAGING_SOCKET, which
// the registry keeps per record (I-1676). Claude Code checks the
// sender's uid, so guestd posts it through its own binary run as dev
// (`guestd claude-inbox`, cmd/guestd); the token is read there, from
// dev's ~/.claude/sessions, and never passes through guestd.

// InboxFrom is the sender address the message carries. Claude Code shows
// it to the user in a held message's dialog ("from uds:..."), so it names
// repose. Nothing listens on it: Claude Code sends no status back for a
// message, held or delivered (measured on 2.1.332), and the agent answers
// in its own session.
const InboxFrom = "uds:/run/repose/say.sock"

// InboxSubcommand is the guestd subcommand that posts one message.
const InboxSubcommand = "claude-inbox"

// InboxExitGone is the subcommand's exit code when the session is gone:
// no key file, or nothing listens on the socket.
const InboxExitGone = 3

// DeliveredWithin is how long after an inbox delivery the agent's next
// prompt hook is taken as that message (TakeDelivered): Claude Code
// starts the turn within a second when idle, and at its next tool round
// when busy.
const DeliveredWithin = 2 * time.Minute

// DeliveredSettle is how long a delivery's mark survives a turn end
// (KindCompleted) that comes after it. Measured on Claude Code 2.1.330
// and 2.1.332 (cr-relay P3-9): a message delivered mid-turn fires its own
// UserPromptSubmit at the next tool round, before that turn's Stop, and
// one delivered to an idle session fires it at once. So a Stop with the
// mark still armed means the prompt is not coming, unless the Stop raced
// the delivery, which these seconds allow for.
const DeliveredSettle = 10 * time.Second

// InboxRequest is what guestd hands `guestd claude-inbox` on stdin.
type InboxRequest struct {
	Socket string `json:"socket"`
	PID    int    `json:"pid"`
	MsgID  string `json:"msg_id"`
	From   string `json:"from"`
	Text   string `json:"text"`
}

// inboxTarget is the record a message goes to, copied out under the lock.
type inboxTarget struct {
	proc, agent, socket string
	pid                 int
}

// AgentEventIDEmitter is an Emitter that also carries an agent's id with
// an event (guestd's server is one). Without it an inbox delivery's
// agent_prompted goes out with no id.
type AgentEventIDEmitter interface {
	AgentEventOf(agent, window, agentID, kind, summary string)
}

// SetSelf sets the guestd binary that `claude-inbox` runs from. Unset,
// it is os.Executable.
func (w *Watcher) SetSelf(path string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.self = path
}

func (w *Watcher) selfPath() string {
	w.mu.Lock()
	p := w.self
	w.mu.Unlock()
	if p != "" {
		return p
	}
	p, _ = os.Executable()
	return p
}

// sayInbox posts r to the session to.socket. A delivery is final at once
// (`delivered`): Claude Code queues the message and reads it at its next
// tool round, or starts a turn on it when idle. The record is marked so
// its next prompt hook is known as this message (TakeDelivered).
func (w *Watcher) sayInbox(ctx context.Context, r SayRequest, to inboxTarget) (SayOutcome, error) {
	id := r.ID
	if id == "" {
		b := make([]byte, 16)
		_, _ = rand.Read(b)
		id = hex.EncodeToString(b)
	}
	stdin, err := json.Marshal(InboxRequest{Socket: to.socket, PID: to.pid, MsgID: id, From: InboxFrom, Text: SayText(r)})
	if err != nil {
		return SayOutcome{}, sysdep.Errf(sysdep.CodeInternal, "the message could not be encoded")
	}
	res, err := w.tmux.client.run.Run(ctx, sysdep.RunSpec{
		Argv:      []string{w.selfPath(), InboxSubcommand},
		User:      "dev",
		Env:       sysdep.DevEnv(w.paths, "dev"),
		Stdin:     stdin,
		MaxOutput: 4 << 10,
	})
	agentID := w.WireID(to.proc)
	switch {
	case err == nil && res.ExitCode == 0:
	case err == nil && res.ExitCode == InboxExitGone:
		w.log.Info("message not delivered", "event", "agent_prompted", "agent", to.agent, "agent_id", agentID, "reason", "inbox_gone")
		return SayOutcome{}, sysdep.NotFound("%s is no longer running", to.agent)
	default:
		w.log.Warn("message not delivered", "event", "agent_prompted", "agent", to.agent, "agent_id", agentID, "reason", "inbox_failed")
		return SayOutcome{}, sysdep.Errf(sysdep.CodeInternal, "%s's session did not take the message", to.agent)
	}

	now := w.now()
	w.mu.Lock()
	if rec := w.agents[to.proc]; rec != nil {
		rec.said++
		rec.saidAt = now
	}
	w.mu.Unlock()
	w.log.Info("message delivered", "event", "agent_prompted", "agent", to.agent, "agent_id", agentID, "via", "inbox")
	if e, ok := w.emit.(AgentEventIDEmitter); ok {
		e.AgentEventOf(to.agent, to.agent, agentID, KindAgentPrompted, r.Sender)
	} else {
		w.emit.AgentEvent(to.agent, to.agent, KindAgentPrompted, r.Sender)
	}
	return SayOutcome{State: SayDelivered, Window: to.agent}, nil
}

// TakeDelivered reports whether a prompt hook at at from the agent
// process proc ("pid:starttime") is a message repose posted to its inbox
// (`repose say`, and later the relay) rather than a prompt someone typed.
// Claude Code's UserPromptSubmit for such a message carries the raw text
// and nothing that says where it came from (measured on 2.1.332), so the
// registry remembers the delivery instead. Each delivery answers true
// once, and only within DeliveredWithin of it. The notification hold's
// presence (ENG-257, I-1272) counts a windowless prompt only when this is
// false.
func (w *Watcher) TakeDelivered(proc string, at time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	r := w.agents[proc]
	if r == nil || r.said == 0 {
		return false
	}
	if at.Sub(r.saidAt) > DeliveredWithin {
		r.said = 0
		return false
	}
	r.said--
	return true
}
