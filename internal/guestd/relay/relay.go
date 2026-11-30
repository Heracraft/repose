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
	Log     *slog.Logger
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

	at      time.Time
	offered time.Time
}

// arm is a delivery waiting for the prompt hook that starts the
// target's turn on it.
type arm struct {
	sub, msgID string
	hop        int
	at         time.Time
}

// sub is a sender waiting for a target's turn to end.
type sub struct {
	key, msgID string
}

// idRecord is what a msg_id is answered with on a resend.
type idRecord struct {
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

// Relay is the machine's relay.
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
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.ProcRoot == "" {
		cfg.ProcRoot = "/proc"
	}
	r := &Relay{cfg: cfg, log: cfg.Log, now: cfg.Now,
		hops: map[string]int{}, arms: map[string][]arm{}, subs: map[string][]sub{},
		mail: map[string][]*Event{}, waiters: map[string]*waiter{}, sends: map[string][]time.Time{},
		pairs: map[string][]time.Time{}, ids: map[string]idRecord{}, names: map[string][2]string{}}
	r.loadIDs()
	return r
}

func (r *Relay) enabled() bool { return r.cfg.Enabled == nil || r.cfg.Enabled() }

func errOff() error {
	return refuse(CodeOff, "the agent relay is off for this machine")
}

// key is how the relay keeps a session: its process when known, so a
// window whose process is found later keeps its mailbox only once found;
// else its id.
func key(a sample.RelayAgent) string {
	if a.Proc != "" {
		return a.Proc
	}
	return a.ID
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

// canSend reports whether a session can call agent_send itself (P2-c): a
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
// one agent's.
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
		// The short id a message's prefix shows.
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
	if req.MsgID != "" {
		r.mu.Lock()
		rec, seen := r.ids[req.MsgID]
		r.mu.Unlock()
		if seen {
			if rec.Code != "" {
				return SendResult{MsgID: rec.ID, To: rec.To}, &Refusal{Code: rec.Code, Message: rec.Message}
			}
			return SendResult{MsgID: rec.ID, To: rec.To, State: rec.State}, nil
		}
	} else {
		req.MsgID = newID()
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
	res := SendResult{MsgID: req.MsgID, To: to.ID}
	if to.ID == from.ID {
		return res, refuse(CodeSelf, "that is this agent's own id")
	}
	if to.Reach == sample.ReachNone {
		return res, r.remember(req.MsgID, to.ID, "", refuse(CodeNoReach, "%s has no terminal repose can type into and no inbox", label(to)))
	}
	fk, tk := key(from), key(to)
	now := r.now()

	r.mu.Lock()
	r.names[fk] = [2]string{label(from), from.ID}
	r.names[tk] = [2]string{label(to), to.ID}
	hop := r.hops[fk] + 1
	r.sends[fk] = prune(r.sends[fk], now, time.Minute)
	pk := pairKey(fk, tk)
	r.pairs[pk] = prune(r.pairs[pk], now, time.Hour)
	nSends, nPair := len(r.sends[fk]), len(r.pairs[pk])
	r.mu.Unlock()

	switch {
	case hop > MaxHops:
		return res, refuse(CodeHops, "this chain of agent messages is %d long; a person has to start the next one", MaxHops)
	case nPair >= PairPerHour:
		return res, refuse(CodePair, "%s and %s have sent each other %d messages this hour", name(from), name(to), PairPerHour)
	case nSends >= SenderPerMinute:
		return res, refuse(CodeRate, "this agent sent %d messages in the last minute; wait a minute", SenderPerMinute)
	}
	// Say's prefix names the sender ("[from claude w1 (a1b2c3d4e)] "),
	// and the event the delivery emits carries the same name; one line
	// after the text says how the answer comes back (cr-relay P2-c).
	sender := label(from)
	text := req.Text + "\n\n(reply with agent_send to " + from.ID + ")"
	if !canSend(to, all) {
		text = req.Text + "\n\n(" + name(from) + " hears when this turn ends)"
	}
	if to.Window != "" {
		if who, waiting := r.cfg.Source.PendingSayFrom(to.Window); waiting && who != sender {
			return res, refuse(CodeBusy, "%s already has a message waiting; send again when it has taken that one", name(to))
		}
	}
	r.mu.Lock()
	if w := r.waiters[tk]; w != nil && (w.from == "" || w.from == from.ID) {
		// The target is inside agent_wait: the message is its answer,
		// with no turn and nothing typed.
		r.postLocked(tk, &Event{Kind: KindMessage, From: from.ID, FromName: label(from), MsgID: req.MsgID, Text: req.Text, at: now})
		r.sends[fk] = append(r.sends[fk], now)
		r.pairs[pk] = append(r.pairs[pk], now)
		r.mu.Unlock()
		res.State = sample.SayDelivered
		return res, r.remember(req.MsgID, to.ID, res.State, nil)
	}
	r.mu.Unlock()
	window := to.Window
	if window == "" {
		window = to.ID // an inbox record, by its agent_id (I-1766)
	}
	out, err := r.cfg.Source.Say(ctx, sample.SayRequest{ID: "relay-" + req.MsgID, Window: window, Text: text, Sender: sender})
	if err != nil {
		if sysdep.CodeOf(err) == CodeAtDialog {
			// Say's sentence tells a person to answer the dialog; the
			// sender is an agent in another terminal (cr-relay P3-7).
			err = refuse(CodeAtDialog, "%s is showing a dialog, so the message was not typed; its user has to answer it", name(to))
		}
		if AsRefusal(err).Code == CodeAtDialog {
			return res, err // not remembered: a resend reads the screen again
		}
		return res, r.remember(req.MsgID, to.ID, "", err)
	}
	res.State = out.State

	r.mu.Lock()
	r.sends[fk] = append(r.sends[fk], now)
	r.pairs[pk] = append(r.pairs[pk], now)
	// Every delivery arms its target, and the target's next prompt hook
	// takes the arm: a typed message's own prompt, and an inbox message's
	// UserPromptSubmit, which Claude Code fires at once when idle and at
	// the next tool round mid-turn (measured on 2.1.330 and 2.1.332,
	// cr-relay P3-9, ENG-256), so the turn reported is the message's.
	r.arms[tk] = append(r.arms[tk], arm{sub: fk, msgID: req.MsgID, hop: hop, at: now})
	r.mu.Unlock()
	return res, r.remember(req.MsgID, to.ID, out.State, nil)
}

// remember keeps a msg_id's answer, persisted without the text, and
// passes err through.
func (r *Relay) remember(id, to, state string, err error) error {
	rec := idRecord{ID: id, To: to, State: state}
	if err != nil {
		ref := AsRefusal(err)
		rec.Code, rec.Message, rec.State = ref.Code, ref.Message, ""
	}
	r.mu.Lock()
	if _, seen := r.ids[id]; !seen {
		r.idOrder = append(r.idOrder, id)
	}
	r.ids[id] = rec
	for len(r.idOrder) > IDsKept {
		delete(r.ids, r.idOrder[0])
		r.idOrder = r.idOrder[1:]
	}
	r.saveIDsLocked()
	r.mu.Unlock()
	return err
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
	if json.Unmarshal(b, &f) != nil || f.Version != 1 {
		return
	}
	for _, rec := range f.IDs {
		if rec.ID == "" {
			continue
		}
		if _, seen := r.ids[rec.ID]; !seen {
			r.idOrder = append(r.idOrder, rec.ID)
		}
		r.ids[rec.ID] = rec
	}
}

func (r *Relay) saveIDsLocked() {
	if r.cfg.IDsFile == "" {
		return
	}
	f := idsFile{Version: 1, IDs: make([]idRecord, 0, len(r.idOrder))}
	for _, id := range r.idOrder {
		f.IDs = append(f.IDs, r.ids[id])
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
		woken := r.takeOfferedLocked(k)
		switch {
		case armed:
			r.hops[k] = hop
		case woken:
			// A wake is not a hop (cr-relay pass 2): the hop stays.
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

// postLocked hands ev to k's open agent_wait, or keeps it in k's mailbox.
func (r *Relay) postLocked(k string, ev *Event) {
	if w := r.waiters[k]; w != nil && (w.from == "" || w.from == ev.From) {
		select {
		case w.ch <- *ev:
			delete(r.waiters, k)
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

// takeOfferedLocked removes the events a wake offered to k, which its
// prompt hook now says it read, and reports whether there were any.
func (r *Relay) takeOfferedLocked(k string) bool {
	box := r.mail[k]
	kept := box[:0]
	took := false
	for _, e := range box {
		if !e.offered.IsZero() {
			took = true
			continue
		}
		kept = append(kept, e)
	}
	r.mail[k] = kept
	return took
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
		if req.From == "" || e.From == req.From {
			r.mail[k] = append(r.mail[k][:i], r.mail[k][i+1:]...)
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
	select {
	case ev := <-w.ch:
		return ev, nil
	case <-w.done:
		return Event{}, refuse(CodeReplaced, "another agent_wait from this agent took over")
	case <-t.C:
	case <-ctx.Done():
	}
	r.mu.Lock()
	if r.waiters[k] == w {
		delete(r.waiters, k)
	}
	r.mu.Unlock()
	select {
	case ev := <-w.ch: // posted just as the wait ended
		return ev, nil
	default:
	}
	return Event{Kind: KindTimeout}, nil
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
// not take to its sender, through say, as one message, while the sender
// is idle; a busy sender gets it at its turn's end, as a say. A wake is
// not a hop.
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
		for _, e := range r.mail[k] {
			fresh := e.offered.IsZero() && now.Sub(e.at) >= WakeAfter
			stale := !e.offered.IsZero() && now.Sub(e.offered) >= WakeRetry
			if fresh || stale {
				due = true
			}
		}
		if !due {
			continue
		}
		evs := append([]*Event(nil), r.mail[k]...)
		wakes = append(wakes, wake{to: to, evs: evs, text: wakeText(evs)})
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
		_, err := r.cfg.Source.Say(ctx, sample.SayRequest{ID: "relay-wake-" + newID(), Window: window, Text: w.text, Sender: WakeSender})
		if err != nil {
			r.log.Info("relay wake not delivered", "event", "relay_wake", "to_id", w.to.ID, "outcome", AsRefusal(err).Code)
			continue
		}
		r.mu.Lock()
		for _, e := range w.evs {
			e.offered = now
		}
		r.mu.Unlock()
		r.log.Info("relay wake", "event", "relay_wake", "to_id", w.to.ID, "events", len(w.evs))
	}
}

// WakeSender is the prefix a wake is typed under: "[from the agent
// relay] ...".
const WakeSender = "the agent relay"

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
