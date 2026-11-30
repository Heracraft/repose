// Package relay is the agent relay (DECISIONS I-1786,
// docs/proposals/2026-11-30-agent-relay.md): one agent on the machine
// sends another a message and hears back. Delivery is `repose say`'s own
// path (sample.Watcher.Say) with an agent as the sender; this package
// adds what say has not: the sender named from the caller's process
// tree, a mailbox per sender, subscriptions to the target's turn end, a
// waker that brings the mailbox to an idle sender, a hop budget, rate and
// pair limits, a machine switch, and msg_ids kept across a guestd
// restart.
//
// Text is tenant content. It is kept in memory only, never written to
// disk, and never logged; log lines carry ids, agents, codes, sizes and
// durations.
package relay

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/guestd/sample"
	"github.com/heracraft/repose/internal/guestd/sysdep"
	"github.com/heracraft/repose/internal/obs"
)

// Limits (I-1786). Variables so tests can shorten the clocks.
var (
	// MaxHops is the longest chain of agent_send deliveries: a turn a
	// person started is hop 0, a turn an agent_send started has that
	// send's hop, and a send is its sender's hop plus one.
	MaxHops = 6
	// PairPerHour bounds deliveries between two sessions, both ways
	// counted together.
	PairPerHour = 30
	// SenderPerMinute bounds one session's sends.
	SenderPerMinute = 30
	// MailboxCap and EventTTL bound a sender's mailbox.
	MailboxCap = 64
	EventTTL   = 30 * time.Minute
	// WakeAfter is how long an event waits for an agent_wait before the
	// waker brings it to its sender; WakeRetry is how long an offered
	// wake waits for the sender's prompt before it is offered again.
	WakeAfter = 15 * time.Second
	WakeRetry = 10 * time.Minute
	// ArmTTL is how long a delivery waits for the prompt hook that
	// starts the target's turn on it.
	ArmTTL = 10 * time.Minute
	// MaxWait caps one agent_wait; the MCP server caps it lower per
	// client (each client's own tool timeout).
	MaxWait = 600 * time.Second
	// IDsKept is how many msg_ids are remembered across a restart.
	IDsKept = 1000
	// Tick is the waker's period.
	Tick = 5 * time.Second
)

// TextCap is a message's cap: say's, less room for say's prefix and the
// reply line the relay adds.
const TextCap = sample.SayTextCap - 256

// Refusal codes, beside sysdep's not_found and invalid_argument.
const (
	CodeOff        = "relay_off"
	CodeNoSender   = "no_sender"
	CodeTrigger    = "trigger_run"
	CodeSelf       = "self"
	CodeHops       = "hop_budget"
	CodePair       = "pair_budget"
	CodeRate       = "rate"
	CodeBusy       = "busy"
	CodeAtDialog   = sample.CodeAtDialog
	CodeNoReach    = "no_reach"
	CodeReplaced   = "replaced"
	CodeRestarted  = "relay_restarted"
	CodeUsedID     = "msg_id_used"
	CodeNotFound   = sysdep.CodeNotFound
	CodeInvalidArg = sysdep.CodeInvalidArgument
)

// Event kinds in a mailbox.
const (
	KindMessage      = "message"
	KindTurnEnded    = "turn_ended"
	KindNeedsInput   = "needs_input"
	KindError        = "error"
	KindQuestion     = "question"
	KindNotDelivered = "not_delivered"
	KindTimeout      = "timeout"
)

// Refusal is an answer the caller reads: a code and one plain sentence.
type Refusal struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (r *Refusal) Error() string { return r.Message }

func refuse(code, format string, args ...any) error {
	return &Refusal{Code: code, Message: fmt.Sprintf(format, args...)}
}

// AsRefusal turns any error into the refusal the caller is shown.
func AsRefusal(err error) *Refusal {
	var r *Refusal
	if errors.As(err, &r) {
		return r
	}
	return &Refusal{Code: sysdep.CodeOf(err), Message: err.Error()}
}

// Source is what the relay reads of the machine: the agents (the
// watcher's windows and registry records), who waits on a window, and
// delivery (say).
type Source interface {
	RelayAgents() []sample.RelayAgent
	PendingSayFrom(window string) (string, bool)
	Say(ctx context.Context, r sample.SayRequest) (sample.SayOutcome, error)
}

// Config builds a Relay.
type Config struct {
	Source Source
	// ProcRoot is where callers' process trees are read (/proc).
	ProcRoot string
	// IDsFile keeps msg_ids and their answers (no text) across a guestd
	// restart; "" keeps them in memory only.
	IDsFile string
	// Enabled is the machine switch; nil is on.
	Enabled func() bool
	Now     func() time.Time
	// Emit records an agent_prompted event (the machine's delivery
	// event, I-1144) for a message the relay hands to an agent itself,
	// straight into its agent_wait or with a wake, as say emits one for
	// what it types: summary is the sender's name, never the text.
	Emit func(agent, window, agentID, summary string)
	Log  *slog.Logger
}

// Agent is one row of agents_list.
type Agent struct {
	ID       string `json:"id"`
	Agent    string `json:"agent"`
	Name     string `json:"name"`
	Terminal string `json:"terminal"`
	State    string `json:"state"`
	Reach    string `json:"reach"`
	CanSend  bool   `json:"can_send"`
	Self     bool   `json:"self,omitempty"`
}

// SendRequest is agent_send.
type SendRequest struct {
	To    string `json:"to"`
	Text  string `json:"text"`
	MsgID string `json:"msg_id,omitempty"`
}

// SendResult is agent_send's answer.
type SendResult struct {
	MsgID string `json:"msg_id"`
	To    string `json:"to"`
	State string `json:"state"`
}

// WaitRequest is agent_wait.
type WaitRequest struct {
	From     string `json:"from,omitempty"`
	TimeoutS int    `json:"timeout_s,omitempty"`
}

// Event is one thing a sender hears.
type Event struct {
	Kind     string `json:"kind"`
	From     string `json:"from"`
	FromName string `json:"from_name"`
	MsgID    string `json:"msg_id,omitempty"`
	ReplyTo  string `json:"reply_to,omitempty"`
	Text     string `json:"text,omitempty"`
	Summary  string `json:"summary,omitempty"`
	Message  string `json:"message,omitempty"`

	at time.Time
	// hop is a message's place in its chain; whoever takes the message
	// (its agent_wait, or the turn a wake starts) carries it on.
	hop int
	// wake is the say id of the wake that is bringing this event to its
	// sender; offered is when that wake went in. An agent_wait takes
	// neither, so no event is handed over twice.
	wake    string
	offered time.Time
}

// arm is a delivery waiting for the prompt hook that starts the
// target's turn on it. It is set when the message goes in (say's
// SayTyped), not when it is queued.
type arm struct {
	sub, msgID string
	hop        int
	at         time.Time
	// sayID is the say that is typing it, so a drop takes it back.
	sayID string
}

// sub is a sender waiting for a target's turn to end.
type sub struct {
	key, msgID string
}

// pend is a send say holds: typed later at its target's turn end, or
// dropped.
type pend struct {
	from, to   string // keys
	fromName   string
	toID       string
	msgID      string
	hop        int
	idKey      string
	targetName string
}

// idRecord is what a msg_id is answered with on a resend.
type idRecord struct {
	Key     string `json:"key"` // sender key + msg_id
	ID      string `json:"id"`
	To      string `json:"to,omitempty"`
	State   string `json:"state,omitempty"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

type waiter struct {
	from string
	ch   chan Event
	done chan struct{}
}

// Relay is the machine's relay. One lock covers every check and every
// counter it moves.
type Relay struct {
	cfg Config
	log *slog.Logger
	now func() time.Time

	mu      sync.Mutex
	hops    map[string]int
	arms    map[string][]arm
	subs    map[string][]sub
	mail    map[string][]*Event
	waiters map[string]*waiter
	sends   map[string][]time.Time
	pairs   map[string][]time.Time
	pends   map[string]pend // by say id
	wakes   map[string]string
	ids     map[string]idRecord
	idOrder []string
	// names: a session's name and id by key, kept so an event from an
	// agent that has since gone still names it.
	names map[string][2]string
	// questions are the question ids already taken (ObserveQuestion).
	questions map[string]bool
}

// New builds a relay and reads the msg_ids an earlier guestd kept.
func New(cfg Config) *Relay {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = obs.Nop(obs.ComponentGuestd)
	}
	if cfg.ProcRoot == "" {
		cfg.ProcRoot = "/proc"
	}
	r := &Relay{cfg: cfg, log: cfg.Log, now: cfg.Now,
		hops: map[string]int{}, arms: map[string][]arm{}, subs: map[string][]sub{},
		mail: map[string][]*Event{}, waiters: map[string]*waiter{}, sends: map[string][]time.Time{},
		pairs: map[string][]time.Time{}, pends: map[string]pend{}, wakes: map[string]string{},
		ids: map[string]idRecord{}, names: map[string][2]string{}}
	r.loadIDs()
	return r
}

func (r *Relay) enabled() bool { return r.cfg.Enabled == nil || r.cfg.Enabled() }

func errOff() error {
	return refuse(CodeOff, "the agent relay is off for this machine")
}

// key is how the relay keeps a session: a window by its name, which
// stays the same when the watcher finds the window's process later
// (cr-relay pass 3), and an agent with no terminal by its process.
func key(a sample.RelayAgent) string {
	if a.Window != "" {
		return "w:" + a.Window
	}
	return a.Proc
}

// name is the label a session is shown by: its window, else its agent.
func name(a sample.RelayAgent) string {
	if a.Window != "" {
		return a.Window
	}
	return a.Agent
}

func short(id string) string {
	if len(id) > 9 {
		return id[:9]
	}
	return id
}

// label names a session in a message's prefix and in refusals:
// "codex w2 (a1b2c3d4e)".
func label(a sample.RelayAgent) string {
	n := name(a)
	if n == a.Agent {
		return fmt.Sprintf("%s (%s)", a.Agent, short(a.ID))
	}
	return fmt.Sprintf("%s %s (%s)", a.Agent, n, short(a.ID))
}

// canSend reports whether a session can call agent_send itself: a
// trigger run may not, and a codex or opencode whose MCP servers run in a
// process shared with another window cannot be named as a sender.
func canSend(a sample.RelayAgent, all []sample.RelayAgent) bool {
	if a.Trigger {
		return false
	}
	if shared[a.Agent] {
		n := 0
		for _, b := range all {
			if b.Agent == a.Agent && b.Window != "" {
				n++
			}
		}
		return n <= 1
	}
	return true
}

// shared are the agents whose MCP servers can run in one process for
// several sessions: Codex's app-server daemon (I-547), opencode's
// background service (I-1562).
var shared = map[string]bool{"codex": true, "opencode": true}

// List is agents_list for the caller at pid.
func (r *Relay) List(pid int) ([]Agent, error) {
	if !r.enabled() {
		return nil, errOff()
	}
	all := r.cfg.Source.RelayAgents()
	self, _ := r.senderOf(pid, all)
	names := map[string]int{}
	out := make([]Agent, 0, len(all))
	for _, a := range all {
		n := name(a)
		names[n]++
		if names[n] > 1 {
			n = fmt.Sprintf("%s-%d", n, names[n])
		}
		out = append(out, Agent{ID: a.ID, Agent: a.Agent, Name: n, Terminal: a.Terminal, State: a.State,
			Reach: a.Reach, CanSend: canSend(a, all), Self: self != nil && a.ID == self.ID})
	}
	return out, nil
}

// target finds to among the agents: an id first, then a name that is
// one agent's, then a short id of 6 or more characters.
func target(to string, all []sample.RelayAgent) (sample.RelayAgent, error) {
	to = strings.TrimSpace(to)
	if to == "" {
		return sample.RelayAgent{}, refuse(CodeInvalidArg, "no agent named; agents_list gives their ids")
	}
	for _, a := range all {
		if a.ID == to {
			return a, nil
		}
	}
	var hit []sample.RelayAgent
	for _, a := range all {
		if a.Window == to || (a.Window == "" && a.Agent == to) {
			hit = append(hit, a)
		}
	}
	if len(hit) == 0 && len(to) >= 6 {
		for _, a := range all {
			if strings.HasPrefix(a.ID, to) {
				hit = append(hit, a)
			}
		}
	}
	switch len(hit) {
	case 1:
		return hit[0], nil
	case 0:
		return sample.RelayAgent{}, refuse(CodeNotFound, "no agent %s on this machine; agents_list gives their ids", to)
	}
	return sample.RelayAgent{}, refuse(CodeInvalidArg, "%d agents are called %s; send to one by its id", len(hit), to)
}

func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// prune drops times older than d.
func prune(ts []time.Time, now time.Time, d time.Duration) []time.Time {
	i := 0
	for i < len(ts) && now.Sub(ts[i]) >= d {
		i++
	}
	return ts[i:]
}

func pairKey(a, b string) string {
	if a > b {
		a, b = b, a
	}
	return a + "|" + b
}

// Send is agent_send from the caller at pid.
func (r *Relay) Send(ctx context.Context, pid int, req SendRequest) (SendResult, error) {
	start := r.now()
	res, err := r.send(ctx, pid, req)
	outcome := res.State
	if err != nil {
		outcome = AsRefusal(err).Code
	}
	r.log.Info("relay send", "event", "relay_send", "to_id", res.To, "outcome", outcome,
		"bytes", len(req.Text), "duration_ms", r.now().Sub(start).Milliseconds())
	return res, err
}

// awaits reports whether the session k is waiting to hear from the
// session from: it sent to from and that send's turn has not ended.
// The caller holds the lock.
func (r *Relay) awaitsLocked(k, from string) bool {
	for _, s := range r.subs[from] {
		if s.key == k {
			return true
		}
	}
	for _, a := range r.arms[from] {
		if a.sub == k {
			return true
		}
	}
	for _, p := range r.pends {
		if p.from == k && p.to == from {
			return true
		}
	}
	return false
}

func (r *Relay) send(ctx context.Context, pid int, req SendRequest) (SendResult, error) {
	if !r.enabled() {
		return SendResult{}, errOff()
	}
	if strings.TrimSpace(req.Text) == "" {
		return SendResult{}, refuse(CodeInvalidArg, "a message with nothing in it")
	}
	if len(req.Text) > TextCap {
		return SendResult{}, refuse(CodeInvalidArg, "a message of %d bytes; at most %d", len(req.Text), TextCap)
	}
	all := r.cfg.Source.RelayAgents()
	fromp, err := r.senderOf(pid, all)
	if err != nil {
		return SendResult{MsgID: req.MsgID}, err
	}
	from := *fromp
	if from.Trigger {
		return SendResult{MsgID: req.MsgID}, refuse(CodeTrigger, "a trigger run cannot message other agents")
	}
	to, err := target(req.To, all)
	if err != nil {
		return SendResult{MsgID: req.MsgID}, err
	}
	fk, tk := key(from), key(to)
	if req.MsgID == "" {
		req.MsgID = newID()
	}
	res := SendResult{MsgID: req.MsgID, To: to.ID}
	// A msg_id is the sender's own: another agent's id never answers
	// for this one, and a resend must name the same agent.
	idKey := fk + "\x00" + req.MsgID
	sender := label(from)
	now := r.now()

	r.mu.Lock()
	if rec, seen := r.ids[idKey]; seen {
		r.mu.Unlock()
		if rec.To != to.ID {
			return res, refuse(CodeUsedID, "this agent already used msg_id %s for another agent", req.MsgID)
		}
		if rec.Code != "" {
			return res, &Refusal{Code: rec.Code, Message: rec.Message}
		}
		res.State = rec.State
		return res, nil
	}
	if to.ID == from.ID {
		r.mu.Unlock()
		return res, refuse(CodeSelf, "that is this agent's own id")
	}
	r.names[fk] = [2]string{sender, from.ID}
	r.names[tk] = [2]string{label(to), to.ID}
	hop := r.hops[fk] + 1
	r.sends[fk] = prune(r.sends[fk], now, time.Minute)
	pk := pairKey(fk, tk)
	r.pairs[pk] = prune(r.pairs[pk], now, time.Hour)
	switch {
	case hop > MaxHops:
		r.mu.Unlock()
		return res, refuse(CodeHops, "this chain of agent messages is %d long; a person has to start the next one", MaxHops)
	case len(r.pairs[pk]) >= PairPerHour:
		r.mu.Unlock()
		return res, refuse(CodePair, "%s and %s have sent each other %d messages this hour", name(from), name(to), PairPerHour)
	case len(r.sends[fk]) >= SenderPerMinute:
		r.mu.Unlock()
		return res, refuse(CodeRate, "this agent sent %d messages in the last minute; wait a minute", SenderPerMinute)
	}
	ev := &Event{Kind: KindMessage, From: from.ID, FromName: sender, MsgID: req.MsgID, Text: req.Text, at: now, hop: hop}

	// The target is inside agent_wait: the message is its answer, with no
	// turn and nothing typed.
	if w := r.waiters[tk]; w != nil && (w.from == "" || w.from == from.ID) {
		r.sends[fk] = append(r.sends[fk], now)
		r.pairs[pk] = append(r.pairs[pk], now)
		r.postLocked(tk, ev)
		res.State = sample.SayDelivered
		r.rememberLocked(idKey, req.MsgID, to.ID, res.State, nil)
		r.mu.Unlock()
		r.emit(to, sender)
		return res, nil
	}
	if to.Reach == sample.ReachNone {
		err := refuse(CodeNoReach, "%s has no terminal repose can type into and no inbox", label(to))
		r.rememberLocked(idKey, req.MsgID, to.ID, "", err)
		r.mu.Unlock()
		return res, err
	}
	// An answer to an agent that is waiting to hear from this one, while
	// it works or has a message waiting: it goes to its mailbox, and the
	// next wake brings it with whatever else came (cr-relay pass 3 P2-3).
	busy := false
	if to.Window != "" {
		who, waiting := r.cfg.Source.PendingSayFrom(to.Window)
		busy = waiting && who != sender
	}
	if r.awaitsLocked(tk, fk) && (busy || to.State == sample.StateWorking) {
		r.sends[fk] = append(r.sends[fk], now)
		r.pairs[pk] = append(r.pairs[pk], now)
		r.postLocked(tk, ev)
		res.State = sample.SayWaiting
		r.rememberLocked(idKey, req.MsgID, to.ID, res.State, nil)
		r.mu.Unlock()
		return res, nil
	}
	if busy {
		r.mu.Unlock()
		return res, refuse(CodeBusy, "%s already has a message waiting; send again when it has taken that one", name(to))
	}
	r.sends[fk] = append(r.sends[fk], now)
	r.pairs[pk] = append(r.pairs[pk], now)
	sayID := "relay-" + newID()
	r.pends[sayID] = pend{from: fk, to: tk, fromName: sender, toID: to.ID, msgID: req.MsgID, hop: hop, idKey: idKey, targetName: name(to)}
	r.mu.Unlock()

	// Say's prefix names the sender ("[from claude w1 (a1b2c3d4e)] "),
	// and the event a delivery emits carries the same name; one line
	// after the text says how the answer comes back.
	text := req.Text + "\n\n(reply with agent_send to " + from.ID + ")"
	if !canSend(to, all) {
		text = req.Text + "\n\n(" + name(from) + " hears when this turn ends)"
	}
	window := to.Window
	if window == "" {
		window = to.ID // an inbox record, by its agent_id (I-1766)
	}
	out, err := r.cfg.Source.Say(ctx, sample.SayRequest{ID: sayID, Window: window, Text: text, Sender: sender})
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		if p, ok := r.pends[sayID]; ok {
			r.disarmLocked(sayID, p)
		}
		delete(r.pends, sayID)
		switch sysdep.CodeOf(err) {
		case CodeAtDialog:
			// Say's sentence tells a person to answer the dialog; the
			// sender is an agent in another terminal. Not remembered: a
			// resend reads the screen again.
			return res, refuse(CodeAtDialog, "%s is showing a dialog, so the message was not typed; its user has to answer it", name(to))
		case CodeNotFound, CodeInvalidArg:
			r.rememberLocked(idKey, req.MsgID, to.ID, "", err)
			return res, err
		}
		// Anything else may pass: a resend tries again.
		return res, err
	}
	res.State = out.State
	if out.State == sample.SayDelivered {
		delete(r.pends, sayID)
	}
	r.rememberLocked(idKey, req.MsgID, to.ID, out.State, nil)
	return res, nil
}

// emit records the delivery event for a message the relay handed over
// itself.
func (r *Relay) emit(to sample.RelayAgent, sender string) {
	if r.cfg.Emit == nil {
		return
	}
	window := to.Window
	if window == "" {
		window = to.Agent
	}
	r.cfg.Emit(to.Agent, window, to.ID, sender)
}

// SayTyping is say telling the relay a message is going in now: its
// target's prompt hook may fire before the typing returns (cr-relay pass
// 4, the order presence measured), so the arm is set here, before, and
// only here, so a person's prompt typed before it takes nothing. A wake
// marks its events offered for the same reason.
func (r *Relay) SayTyping(sayID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	if p, ok := r.pends[sayID]; ok {
		r.arms[p.to] = append(r.arms[p.to], arm{sub: p.from, msgID: p.msgID, hop: p.hop, at: now, sayID: sayID})
		return
	}
	if k, ok := r.wakes[sayID]; ok {
		for _, e := range r.mail[k] {
			if e.wake == sayID {
				e.offered = now
			}
		}
	}
}

// SayTyped is say telling the relay the message went in: the arm
// SayTyping set stands, and its msg_id answers delivered.
func (r *Relay) SayTyped(sayID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if p, ok := r.pends[sayID]; ok {
		delete(r.pends, sayID)
		if rec, seen := r.ids[p.idKey]; seen && rec.Code == "" {
			rec.State = sample.SayDelivered
			r.ids[p.idKey] = rec
			r.saveIDsLocked()
		}
		return
	}
	delete(r.wakes, sayID)
}

// disarmLocked takes back what SayTyping set for a say that did not go
// in: its arm, or, when a prompt hook already took the arm, the
// subscription it made.
func (r *Relay) disarmLocked(sayID string, p pend) {
	arms := r.arms[p.to][:0]
	for _, a := range r.arms[p.to] {
		if a.sayID != sayID {
			arms = append(arms, a)
		}
	}
	r.arms[p.to] = arms
	subs := r.subs[p.to][:0]
	for _, x := range r.subs[p.to] {
		if !(x.key == p.from && x.msgID == p.msgID) {
			subs = append(subs, x)
		}
	}
	r.subs[p.to] = subs
}

// SayDropped is say telling the relay a waiting message never went in.
// The sender hears not_delivered with the sentence; a wake's events wait
// for the next wake.
func (r *Relay) SayDropped(sayID, why string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if p, ok := r.pends[sayID]; ok {
		delete(r.pends, sayID)
		r.disarmLocked(sayID, p)
		r.postLocked(p.from, &Event{Kind: KindNotDelivered, From: p.toID, FromName: r.names[p.to][0], ReplyTo: p.msgID, Message: why, at: r.now()})
		if rec, seen := r.ids[p.idKey]; seen {
			rec.State, rec.Code, rec.Message = "", KindNotDelivered, why
			r.ids[p.idKey] = rec
			r.saveIDsLocked()
		}
		return
	}
	if k, ok := r.wakes[sayID]; ok {
		delete(r.wakes, sayID)
		for _, e := range r.mail[k] {
			if e.wake == sayID {
				e.wake, e.offered = "", time.Time{}
			}
		}
	}
}

// rememberLocked keeps a msg_id's answer, persisted without the text.
func (r *Relay) rememberLocked(idKey, id, to, state string, err error) {
	rec := idRecord{Key: idKey, ID: id, To: to, State: state}
	if err != nil {
		ref := AsRefusal(err)
		rec.Code, rec.Message, rec.State = ref.Code, ref.Message, ""
	}
	if _, seen := r.ids[idKey]; !seen {
		r.idOrder = append(r.idOrder, idKey)
	}
	r.ids[idKey] = rec
	for len(r.idOrder) > IDsKept {
		delete(r.ids, r.idOrder[0])
		r.idOrder = r.idOrder[1:]
	}
	r.saveIDsLocked()
}

type idsFile struct {
	Version int        `json:"version"`
	IDs     []idRecord `json:"ids"`
}

func (r *Relay) loadIDs() {
	if r.cfg.IDsFile == "" {
		return
	}
	b, err := os.ReadFile(r.cfg.IDsFile)
	if err != nil {
		return
	}
	var f idsFile
	if json.Unmarshal(b, &f) != nil || f.Version != 2 {
		return // version 1 keyed ids machine-wide; it is dropped
	}
	for _, rec := range f.IDs {
		if rec.Key == "" || (rec.Code == "" && rec.State == sample.SayWaiting) {
			// A message still waiting when guestd stopped was dropped with
			// it; its id is unknown again, so a resend goes (pass 4 P3-3).
			continue
		}
		if _, seen := r.ids[rec.Key]; !seen {
			r.idOrder = append(r.idOrder, rec.Key)
		}
		r.ids[rec.Key] = rec
	}
}

func (r *Relay) saveIDsLocked() {
	if r.cfg.IDsFile == "" {
		return
	}
	f := idsFile{Version: 2, IDs: make([]idRecord, 0, len(r.idOrder))}
	for _, k := range r.idOrder {
		f.IDs = append(f.IDs, r.ids[k])
	}
	b, err := json.Marshal(f)
	if err != nil {
		return
	}
	tmp := r.cfg.IDsFile + ".tmp"
	if os.MkdirAll(filepath.Dir(r.cfg.IDsFile), 0o755) != nil || os.WriteFile(tmp, b, 0o600) != nil {
		return
	}
	_ = os.Rename(tmp, r.cfg.IDsFile)
}

// Observe takes a hook from an agent: window for a tmux window's agent,
// proc ("pid:starttime") for a registry record. A prompt starts a turn
// (on the deliveries armed for it, or a person's turn at hop 0); a
// completion or an error ends one and tells its subscribers; needs_input
// and a question tell them and keep them.
func (r *Relay) Observe(window, proc, kind, summary string) {
	var a *sample.RelayAgent
	for _, x := range r.cfg.Source.RelayAgents() {
		if (window != "" && x.Window == window) || (window == "" && proc != "" && x.Proc == proc) {
			x := x
			a = &x
			break
		}
	}
	if a == nil {
		return
	}
	k := key(*a)
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.names[k] = [2]string{label(*a), a.ID}
	switch kind {
	case sample.KindPrompt:
		arms := r.arms[k]
		delete(r.arms, k)
		hop, armed := 0, false
		for _, x := range arms {
			if now.Sub(x.at) > ArmTTL {
				continue
			}
			armed = true
			r.subs[k] = append(r.subs[k], sub{key: x.sub, msgID: x.msgID})
			if x.hop > hop {
				hop = x.hop
			}
		}
		woken, wokenHop := r.takeOfferedLocked(k)
		switch {
		case armed:
			r.hops[k] = max(hop, wokenHop)
		case woken:
			// A wake is not a hop (cr-relay pass 2); a message it brought
			// carries its own.
			r.hops[k] = max(r.hops[k], wokenHop)
		default:
			r.hops[k] = 0
		}
	case sample.KindResume:
		// Claude's own turn after a background task: same chain.
	case sample.KindCompleted, sample.KindError, sample.KindNeedsInput, KindQuestion:
		ev := KindTurnEnded
		switch kind {
		case sample.KindError:
			ev = KindError
		case sample.KindNeedsInput:
			ev = KindNeedsInput
		case KindQuestion:
			ev = KindQuestion
		}
		for _, s := range r.subs[k] {
			r.postLocked(s.key, &Event{Kind: ev, From: a.ID, FromName: label(*a), ReplyTo: s.msgID,
				Summary: truncate(summary, sample.SayTextCap/4), at: now})
		}
		if kind == sample.KindCompleted || kind == sample.KindError {
			delete(r.subs, k)
		}
	}
}

// ObserveQuestion takes a `repose-ask` that opened, from a window or a
// registry record's process: its subscribers hear the question. guestd
// sends an open question again on every hostd connection, so each id is
// taken once.
func (r *Relay) ObserveQuestion(id, window, proc, text string) {
	r.mu.Lock()
	if r.questions == nil {
		r.questions = map[string]bool{}
	}
	if r.questions[id] {
		r.mu.Unlock()
		return
	}
	if len(r.questions) >= IDsKept {
		r.questions = map[string]bool{}
	}
	r.questions[id] = true
	r.mu.Unlock()
	r.Observe(window, proc, KindQuestion, text)
}

// postLocked hands ev to k's open agent_wait, or keeps it in k's mailbox.
func (r *Relay) postLocked(k string, ev *Event) {
	if w := r.waiters[k]; w != nil && (w.from == "" || w.from == ev.From) {
		select {
		case w.ch <- *ev:
			delete(r.waiters, k)
			r.takeHopLocked(k, ev)
			return
		default:
		}
	}
	box := append(r.mail[k], ev)
	if len(box) > MailboxCap {
		box = box[len(box)-MailboxCap:]
	}
	r.mail[k] = box
}

// takeHopLocked carries a message's hop to the session that took it.
func (r *Relay) takeHopLocked(k string, ev *Event) {
	if ev.Kind == KindMessage && ev.hop > r.hops[k] {
		r.hops[k] = ev.hop
	}
}

// requeueLocked puts back an event its agent_wait could not hand over
// (the caller went away as it came).
func (r *Relay) requeueLocked(k string, ev Event) {
	e := ev
	r.mail[k] = append([]*Event{&e}, r.mail[k]...)
}

// takeOfferedLocked removes the events a wake offered to k, which its
// prompt hook now says it read, and reports whether there were any and
// the highest hop among the messages.
func (r *Relay) takeOfferedLocked(k string) (bool, int) {
	box := r.mail[k]
	kept := box[:0]
	took, hop := false, 0
	for _, e := range box {
		if !e.offered.IsZero() {
			took = true
			if e.Kind == KindMessage && e.hop > hop {
				hop = e.hop
			}
			continue
		}
		kept = append(kept, e)
	}
	r.mail[k] = kept
	return took, hop
}

// Wait is agent_wait for the caller at pid.
func (r *Relay) Wait(ctx context.Context, pid int, req WaitRequest) (Event, error) {
	start := r.now()
	ev, err := r.wait(ctx, pid, req)
	outcome := ev.Kind
	if err != nil {
		outcome = AsRefusal(err).Code
	}
	r.log.Info("relay wait", "event", "relay_wait", "from_id", ev.From, "outcome", outcome,
		"duration_ms", r.now().Sub(start).Milliseconds())
	return ev, err
}

func (r *Relay) wait(ctx context.Context, pid int, req WaitRequest) (Event, error) {
	if !r.enabled() {
		return Event{}, errOff()
	}
	from, err := r.senderOf(pid, r.cfg.Source.RelayAgents())
	if err != nil {
		return Event{}, err
	}
	k := key(*from)
	d := time.Duration(req.TimeoutS) * time.Second
	if d <= 0 || d > MaxWait {
		d = MaxWait
		if req.TimeoutS <= 0 {
			d = 120 * time.Second
		}
	}
	r.mu.Lock()
	r.expireLocked(k, r.now())
	for i, e := range r.mail[k] {
		if e.wake != "" || !e.offered.IsZero() {
			continue // a wake is bringing it; it is not handed over twice
		}
		if req.From == "" || e.From == req.From {
			r.mail[k] = append(r.mail[k][:i], r.mail[k][i+1:]...)
			r.takeHopLocked(k, e)
			r.mu.Unlock()
			return *e, nil
		}
	}
	if old := r.waiters[k]; old != nil {
		close(old.done) // one waiter per sender: the first ends replaced
	}
	w := &waiter{from: req.From, ch: make(chan Event, 1), done: make(chan struct{})}
	r.waiters[k] = w
	r.mu.Unlock()

	t := time.NewTimer(d)
	defer t.Stop()
	var got *Event
	select {
	case ev := <-w.ch:
		got = &ev
	case <-w.done:
		return Event{}, refuse(CodeReplaced, "another agent_wait from this agent took over")
	case <-t.C:
	case <-ctx.Done():
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.waiters[k] == w {
		delete(r.waiters, k)
	}
	if got == nil {
		select {
		case ev := <-w.ch: // posted just as the wait ended
			got = &ev
		default:
		}
	}
	if got == nil {
		return Event{Kind: KindTimeout}, nil
	}
	if ctx.Err() != nil {
		// The caller is gone (the client cancelled the call): the event
		// goes back for the next agent_wait or wake (cr-relay P2-1).
		r.requeueLocked(k, *got)
		return Event{Kind: KindTimeout}, nil
	}
	return *got, nil
}

func (r *Relay) expireLocked(k string, now time.Time) {
	box := r.mail[k]
	kept := box[:0]
	for _, e := range box {
		if now.Sub(e.at) < EventTTL {
			kept = append(kept, e)
		}
	}
	r.mail[k] = kept
}

// Run is the waker: every Tick it brings each mailbox an agent_wait did
// not take to its sender, through say, as one message; a busy sender
// gets it at its turn's end, as a say. A wake is not a hop.
func (r *Relay) Run(ctx context.Context) {
	t := time.NewTicker(Tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.Wake(ctx)
		}
	}
}

// WakeSender is the prefix a wake is typed under: "[from the agent
// relay] ...".
const WakeSender = "the agent relay"

// Wake runs one waker pass (Run's, and tests').
func (r *Relay) Wake(ctx context.Context) {
	if !r.enabled() {
		return
	}
	all := r.cfg.Source.RelayAgents()
	byKey := map[string]sample.RelayAgent{}
	for _, a := range all {
		byKey[key(a)] = a
	}
	now := r.now()
	type wake struct {
		to   sample.RelayAgent
		k    string
		text string
		evs  []*Event
	}
	var wakes []wake
	r.mu.Lock()
	keys := make([]string, 0, len(r.mail))
	for k := range r.mail {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		r.expireLocked(k, now)
		if r.waiters[k] != nil {
			continue
		}
		to, ok := byKey[k]
		if !ok || to.Reach == sample.ReachNone {
			continue
		}
		due := false
		var evs []*Event
		for _, e := range r.mail[k] {
			if !e.offered.IsZero() && now.Sub(e.offered) >= WakeRetry {
				e.offered = time.Time{} // offered and never read: again
				e.wake = ""
			}
			if !e.offered.IsZero() {
				continue
			}
			if e.wake == "" && now.Sub(e.at) >= WakeAfter {
				due = true
			}
			evs = append(evs, e)
		}
		if !due {
			continue
		}
		wakes = append(wakes, wake{to: to, k: k, evs: evs, text: wakeText(evs)})
	}
	r.mu.Unlock()

	for _, w := range wakes {
		if w.to.Window != "" {
			if who, waiting := r.cfg.Source.PendingSayFrom(w.to.Window); waiting && who != WakeSender {
				continue // another sender's message waits; next pass
			}
		}
		window := w.to.Window
		if window == "" {
			window = w.to.ID
		}
		sayID := "relay-wake-" + newID()
		r.mu.Lock()
		r.wakes[sayID] = w.k
		for _, e := range w.evs {
			e.wake = sayID
		}
		r.mu.Unlock()
		_, err := r.cfg.Source.Say(ctx, sample.SayRequest{ID: sayID, Window: window, Text: w.text, Sender: WakeSender})
		if err != nil {
			r.SayDropped(sayID, "")
			r.log.Info("relay wake not delivered", "event", "relay_wake", "to_id", w.to.ID, "outcome", AsRefusal(err).Code)
			continue
		}
		for _, e := range w.evs {
			if e.Kind == KindMessage {
				r.emit(w.to, e.FromName)
			}
		}
		r.log.Info("relay wake", "event", "relay_wake", "to_id", w.to.ID, "events", len(w.evs))
	}
}

// wakeText is the events as one message, under say's cap with its
// prefix: a line each, summaries cut to share what is left.
func wakeText(evs []*Event) string {
	budget := sample.SayTextCap - len("[from "+WakeSender+"] ") - 64
	per := budget / max(1, len(evs))
	var b strings.Builder
	for _, e := range evs {
		line := e.FromName + " "
		switch e.Kind {
		case KindMessage:
			line += "says: " + e.Text
		case KindTurnEnded:
			line += "finished its turn: " + e.Summary
		case KindNeedsInput:
			line += "needs input: " + e.Summary
		case KindError:
			line += "stopped with an error: " + e.Summary
		case KindQuestion:
			line += "is asking its user: " + e.Summary
		case KindNotDelivered:
			line += "did not get your message: " + e.Message
		}
		b.WriteString(truncate(line, per))
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// truncate cuts s to at most n bytes on a rune boundary.
func truncate(s string, n int) string {
	if n <= 0 || len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}
