// Package questions holds the questions `repose-ask` is waiting on inside a
// guest (DECISIONS I-244). A question is opened from the hook socket, sent
// up to hostd as a Question notify, and closed by hostd's AnswerQuestion
// request, by the asker giving up, or by its own timeout.
//
// Each open question is a file under /run/repose/questions, so a guestd
// restart keeps every question an asker is still waiting on; a reboot
// clears the tmpfs, and an asker that reconnects after one gets not found.
// The question and answer text are tenant content: they go to hostd and
// into these root-only files, and never into a log line.
package questions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Limits (docs/interfaces/guest-conventions.md, "Messages and questions").
const (
	// TextCap is the cap on a question's text and on a notify message, the
	// same 1 KB as an AgentEvent summary.
	TextCap = 1 << 10
	// AnswerCap is the cap on an answer.
	AnswerCap = 1 << 10
	// MaxOptions is how many fixed answers a question may offer: ntfy
	// shows at most three action buttons.
	MaxOptions = 3
	// OptionCap is the cap on one option.
	OptionCap = 64
	// MaxOpen is how many questions one guest may have open at once.
	MaxOpen = 16
	// DefaultTimeout is how long an ask waits without --timeout.
	DefaultTimeout = 30 * time.Minute
	// MaxTimeout is the longest an ask may wait.
	MaxTimeout = 24 * time.Hour
	// Keep is how long a closed question stays readable, so an asker that
	// was reconnecting when the answer arrived still gets it, and how long
	// a close made on this side is re-sent on each new hostd connection.
	Keep = 10 * time.Minute
	// OrphanAfter is how long an open question may go without a poll
	// before it closes as asker_gone (DECISIONS I-690). repose-ask polls
	// every 25 s and retries a lost guestd for 2 minutes, during which
	// the poll time does not move; a restarted guestd starts every open
	// question's clock at its load.
	OrphanAfter = 90 * time.Second
)

// Reasons a question closes on this side (DECISIONS I-690), sent up as
// Question.reason. The api stores terminal as answered in the terminal and
// withdrawn as withdrawn by the agent; the rest as a plain cancel.
const (
	ReasonTerminal    = "terminal"
	ReasonWithdrawn   = "withdrawn"
	ReasonInterrupted = "interrupted"
	ReasonAskerGone   = "asker_gone"
)

// Reasons is the fixed set of close reasons.
var Reasons = map[string]bool{ReasonTerminal: true, ReasonWithdrawn: true, ReasonInterrupted: true, ReasonAskerGone: true}

// States. "" (open) is never written as a status; the rest are the status
// values of the AnswerQuestion request and the Question notify.
const (
	StateOpen      = "open"
	StateAnswered  = "answered"
	StateCancelled = "cancelled"
	StateExpired   = "expired"
	StateNoChannel = "no_channel"
	// StateNoConnector closes a grant question whose connector the api
	// does not know or the project may not use (DECISIONS I-1852);
	// repose-ask --grant exits 8.
	StateNoConnector = "no_connector"
	// StateDuplicate closes a grant question while another for the same
	// connector is open on the api (DECISIONS I-1852); repose-ask --grant
	// exits 7, the other question still waits.
	StateDuplicate = "duplicate"
	// StateRateLimited closes a grant question over the machine's grant
	// ask limit (DECISIONS I-2051); the answer is the seconds to wait,
	// and repose-ask --grant exits 9. The owner never saw it.
	StateRateLimited = "rate_limited"
)

// StatusExtended is the one AnswerQuestion status that closes nothing
// (DECISIONS I-1242): the owner is answering on the dashboard, and the
// request carries the question's new deadline. It is never a state.
const StatusExtended = "extended"

// PushFailed is the only answer a secret question keeps (I-929): the
// owner set the secret, and the push that carries it to this machine
// failed.
const PushFailed = "push_failed"

// SecretTimeout is how long `repose-ask --secret` waits without
// --timeout: long enough to sign in to a provider on a phone.
const SecretTimeout = 2 * time.Hour

// Errors.
var (
	ErrNotFound = errors.New("questions: no such question")
	ErrTooMany  = errors.New("questions: too many open questions")
	ErrInvalid  = errors.New("questions: invalid question")
	// ErrGrantOpen: a grant question for the connector at another scope is
	// open; the returned question is that one.
	ErrGrantOpen = errors.New("questions: a grant question for this connector is open")
)

// secretName is what a named secret may be called, the api's rule
// (internal/api/secrets): [A-Z][A-Z0-9_]{0,63}.
var secretName = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

// shellNames are the names the guest's command loader uses (DECISIONS
// I-475), which the api refuses to store.
var shellNames = map[string]bool{"BASH_ENV": true, "ENV": true, "REPOSE_ENV_GEN": true}

// ValidSecretName reports whether a `repose-ask --secret` may ask for name:
// one the api would store.
func ValidSecretName(name string) bool { return secretName.MatchString(name) && !shellNames[name] }

// Question is one ask.
type Question struct {
	ID       string    `json:"id"`
	Agent    string    `json:"agent"`
	Window   string    `json:"window,omitempty"`
	Text     string    `json:"text"`
	Options  []string  `json:"options,omitempty"`
	TimeoutS uint32    `json:"timeout_s"`
	Created  time.Time `json:"created"`
	Expires  time.Time `json:"expires"`
	State    string    `json:"state"`
	Answer   string    `json:"answer,omitempty"`
	Closed   time.Time `json:"closed,omitempty"`
	// Reason is why this side closed it, one of Reasons; "" for an
	// expiry and for a close hostd sent.
	Reason string `json:"reason,omitempty"`
	// AgentProc is the asker's agent process as "pid:starttime", "" when
	// the asker runs under no agent. It stays in the guest: a prompt in
	// that process closes the question (I-690).
	AgentProc string `json:"agent_proc,omitempty"`
	// GuestClosed marks a close made on this side, which is re-sent on a
	// new hostd connection until Keep has passed.
	GuestClosed bool `json:"guest_closed,omitempty"`
	// Secret is the named secret the question asks for (DECISIONS
	// I-929). Its value never reaches this side through the question:
	// an answer to it is stored empty.
	Secret string `json:"secret,omitempty"`
	// LinkURL and LinkLabel are the ask's `--link` (DECISIONS I-931),
	// checked by the caller with internal/msglink.
	LinkURL   string `json:"link_url,omitempty"`
	LinkLabel string `json:"link_label,omitempty"`
	// RequestID is the asker's own id for the open, which makes opening
	// idempotent: an asker whose POST got no answer retries it, and the
	// same RequestID returns this question instead of putting the
	// question to the owner a second time (DECISIONS I-1404). "" from an
	// asker that sends none.
	RequestID string `json:"request_id,omitempty"`
	// Grant is the connector a `repose-ask --grant` asks for (DECISIONS
	// I-1852), with the scope (empty is the kind's default) and the
	// duration in seconds (0 is the default). The answer that closes it
	// carries no value: the grant reaches the machine as a connector push.
	Grant          string `json:"grant,omitempty"`
	GrantScope     string `json:"grant_scope,omitempty"`
	GrantDurationS uint32 `json:"grant_duration_s,omitempty"`
}

// GrantTimeout is how long `repose-ask --grant` waits without --timeout:
// a first grant is confirmed on the dashboard.
const GrantTimeout = 2 * time.Hour

// MaxGrantDuration is the longest grant an ask may name: 24 h.
const MaxGrantDuration = 24 * time.Hour

// grantName is a connector's name (internal/connectors.ValidName).
var grantName = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)

// grantScope is a scope's characters: a preset's name or a narrow scope
// (DECISIONS I-1912, I-2337); guestd and the api check it against the connector.
var grantScope = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.:,/ #+=@-]{0,511}$`) // connectors.ValidScopeText

// ValidGrant reports whether a `repose-ask --grant` names a connector and
// scope in the right shape.
func ValidGrant(name, scope string) bool {
	return grantName.MatchString(name) && (scope == "" || grantScope.MatchString(scope))
}

// Open reports whether the question is still waiting.
func (q Question) Open() bool { return q.State == StateOpen }

// Emitter is told about a question when it opens, when it is re-announced
// on a new hostd connection, and when the guest side closes it.
type Emitter func(q Question)

type entry struct {
	q    Question
	done chan struct{}
	// lastPoll is when an asker last polled; polling counts the polls
	// in progress. Neither is persisted.
	lastPoll time.Time
	polling  int
}

// Store is the set of questions of this guest.
type Store struct {
	dir  string
	emit Emitter
	log  *slog.Logger
	now  func() time.Time

	mu sync.Mutex
	qs map[string]*entry
	// byRequest maps an asker's RequestID to the question it opened, so
	// a retried open returns the stored question (DECISIONS I-1404).
	byRequest map[string]string
}

// New builds a store over dir and loads what a previous guestd left there.
func New(dir string, emit Emitter, log *slog.Logger, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	s := &Store{dir: dir, emit: emit, log: log, now: now, qs: map[string]*entry{}, byRequest: map[string]string{}}
	s.load()
	return s
}

func (s *Store) load() {
	now := s.now()
	ents, err := os.ReadDir(s.dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(s.dir, e.Name()))
		if err != nil {
			continue
		}
		var q Question
		if json.Unmarshal(b, &q) != nil || q.ID == "" {
			continue
		}
		en := &entry{q: q, done: make(chan struct{}), lastPoll: now}
		if !q.Open() {
			close(en.done)
		}
		s.qs[q.ID] = en
		if q.RequestID != "" {
			s.byRequest[q.RequestID] = q.ID
		}
	}
}

// Clean normalises a text field: valid UTF-8, trimmed, capped at n bytes on
// a rune boundary.
func Clean(s string, n int) string {
	s = strings.ToValidUTF8(strings.TrimSpace(s), "?")
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// Open starts a question and announces it. proc is the asker's agent
// process key ("" for none).
func (s *Store) Open(agent, window, proc, text string, options []string, timeout time.Duration) (Question, error) {
	q, _, err := s.open(Question{Agent: agent, Window: window, AgentProc: proc, Text: text, Options: options}, timeout)
	return q, err
}

// OpenAsk starts the question q describes, as POST /ask sends it: its
// agent, window, process key, text, options or secret, and link. The rest
// of q is ignored.
// repeat is true when q.RequestID named a question this store already
// holds, which is the answer to a retried open rather than a new one.
func (s *Store) OpenAsk(q Question, timeout time.Duration) (Question, bool, error) {
	if q.Secret != "" {
		if len(q.Options) > 0 || !ValidSecretName(q.Secret) {
			return Question{}, false, fmt.Errorf("%w: secret names match [A-Z][A-Z0-9_]{0,63}, with no options", ErrInvalid)
		}
		if timeout <= 0 {
			timeout = SecretTimeout
		}
	}
	if q.Grant != "" {
		if len(q.Options) > 0 || q.Secret != "" || !ValidGrant(q.Grant, q.GrantScope) || time.Duration(q.GrantDurationS)*time.Second > MaxGrantDuration {
			return Question{}, false, fmt.Errorf("%w: a grant names a connector, an optional scope and at most 24h, with no options", ErrInvalid)
		}
		if timeout <= 0 {
			timeout = GrantTimeout
		}
		// One open grant question per connector (proposal §9): a second
		// ask waits on the first one's answer.
		if held, ok := s.openGrant(q.Grant); ok {
			if held.GrantScope != q.GrantScope {
				// A wider ask must not ride on a narrower question.
				return held, false, ErrGrantOpen
			}
			return held, true, nil
		}
	}
	if q.RequestID != "" {
		if held, ok := s.opened(q.RequestID); ok {
			return held, true, nil
		}
	}
	return s.open(q, timeout)
}

// openGrant is the open grant question for connector, if there is one.
func (s *Store) openGrant(connector string) (Question, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.qs {
		if e.q.Open() && e.q.Grant == connector {
			return e.q, true
		}
	}
	return Question{}, false
}

// opened is the question an earlier open with this request id made, if
// this store still holds it.
func (s *Store) opened(requestID string) (Question, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.qs[s.byRequest[requestID]]
	if e == nil {
		return Question{}, false
	}
	return e.q, true
}

// OpenSecret starts a question that asks the owner for the named secret
// name, with text saying what it is for (DECISIONS I-929). It takes no
// options: the owner answers with the value, on the dashboard or with
// `repose reply`, and the value reaches the guest as a secret.
func (s *Store) OpenSecret(agent, window, proc, name, text string, timeout time.Duration) (Question, error) {
	if !ValidSecretName(name) {
		return Question{}, fmt.Errorf("%w: secret names match [A-Z][A-Z0-9_]{0,63}", ErrInvalid)
	}
	if timeout <= 0 {
		timeout = SecretTimeout
	}
	q, _, err := s.open(Question{Agent: agent, Window: window, AgentProc: proc, Secret: name, Text: text}, timeout)
	return q, err
}

// open returns repeat true when in.RequestID named a question this store
// already held, which a retried open does; nothing is opened and the
// owner is not told again.
func (s *Store) open(in Question, timeout time.Duration) (Question, bool, error) {
	agent, window, proc, secret, options := in.Agent, in.Window, in.AgentProc, in.Secret, in.Options
	text := Clean(in.Text, TextCap)
	if text == "" {
		return Question{}, false, fmt.Errorf("%w: the question is empty", ErrInvalid)
	}
	var opts []string
	seen := map[string]bool{}
	for _, o := range options {
		o = Clean(o, OptionCap)
		if o == "" || seen[strings.ToLower(o)] {
			continue
		}
		seen[strings.ToLower(o)] = true
		opts = append(opts, o)
	}
	if len(opts) > MaxOptions {
		return Question{}, false, fmt.Errorf("%w: at most %d options", ErrInvalid, MaxOptions)
	}
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	if timeout > MaxTimeout {
		timeout = MaxTimeout
	}
	now := s.now().UTC()
	q := Question{
		ID: uuid.Must(uuid.NewV7()).String(), Agent: agent, Window: window, Text: text, Options: opts,
		TimeoutS: uint32(timeout / time.Second), Created: now, Expires: now.Add(timeout), State: StateOpen,
		AgentProc: proc, Secret: secret, LinkURL: in.LinkURL, LinkLabel: in.LinkLabel,
		RequestID: in.RequestID, Grant: in.Grant, GrantScope: in.GrantScope, GrantDurationS: in.GrantDurationS,
	}
	s.mu.Lock()
	open := 0
	for _, e := range s.qs {
		if e.q.Open() {
			open++
		}
	}
	if open >= MaxOpen {
		s.mu.Unlock()
		return Question{}, false, ErrTooMany
	}
	// A retry that raced this one past the byRequest check finds it here,
	// under the lock, and is answered with this question.
	if q.RequestID != "" {
		if held := s.qs[s.byRequest[q.RequestID]]; held != nil {
			out := held.q
			s.mu.Unlock()
			return out, true, nil
		}
		s.byRequest[q.RequestID] = q.ID
	}
	s.qs[q.ID] = &entry{q: q, done: make(chan struct{}), lastPoll: s.now()}
	s.persist(q)
	s.mu.Unlock()
	s.emit(q)
	return q, false, nil
}

// Get returns a question.
func (s *Store) Get(id string) (Question, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.qs[id]
	if e == nil {
		return Question{}, ErrNotFound
	}
	return e.q, nil
}

// Wait returns the question once it is closed, or as it stands when ctx
// ends first. A wait is a poll: the orphan sweep leaves the question
// alone while one is in progress and for OrphanAfter after it.
func (s *Store) Wait(ctx context.Context, id string) (Question, error) {
	s.mu.Lock()
	e := s.qs[id]
	if e != nil {
		e.lastPoll = s.now()
		e.polling++
	}
	s.mu.Unlock()
	if e == nil {
		return Question{}, ErrNotFound
	}
	select {
	case <-e.done:
	case <-ctx.Done():
	}
	s.mu.Lock()
	e.lastPoll = s.now()
	e.polling--
	s.mu.Unlock()
	return s.Get(id)
}

// Answer closes a question from hostd's AnswerQuestion. A repeat for a
// question already closed is a no-op, so the api may resend.
func (s *Store) Answer(id, status, answer string) error {
	switch status {
	case StateAnswered, StateCancelled, StateExpired, StateNoChannel, StateNoConnector, StateDuplicate, StateRateLimited:
	default:
		return fmt.Errorf("%w: unknown status %q", ErrInvalid, status)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.closeLocked(id, status, Clean(answer, AnswerCap), "", false)
	return err
}

// Extend moves an open question's deadline to until, from hostd's
// AnswerQuestion with status extended (DECISIONS I-1242): the owner is
// typing an answer on the dashboard, so the ask's --timeout stops being a
// wall. The deadline only moves forward; an until before the one it has,
// or a question already closed, changes nothing. The repose-ask waiting
// on it needs no telling: it polls until the question closes.
func (s *Store) Extend(id string, until time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.qs[id]
	if e == nil {
		return ErrNotFound
	}
	if !e.q.Open() || !until.After(e.q.Expires) {
		return nil
	}
	e.q.Expires = until.UTC()
	s.persist(e.q)
	return nil
}

// Cancel closes a question from the guest side (the asker gave up or took
// it back, or the timeout passed) and tells hostd. reason is one of
// Reasons, or "" (an expiry).
func (s *Store) Cancel(id, state, reason string) error {
	if reason != "" && !Reasons[reason] {
		return fmt.Errorf("%w: unknown reason %q", ErrInvalid, reason)
	}
	s.mu.Lock()
	q, err := s.closeLocked(id, state, "", reason, true)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if q != nil {
		s.emit(*q)
	}
	return nil
}

// CloseWhere cancels every open question match accepts, with reason, tells
// hostd about each, and returns how many it closed. A reason outside
// Reasons closes nothing.
func (s *Store) CloseWhere(match func(Question) bool, reason string) int {
	if !Reasons[reason] {
		return 0
	}
	var closed []Question
	s.mu.Lock()
	for id, e := range s.qs {
		if !e.q.Open() || !match(e.q) {
			continue
		}
		if q, err := s.closeLocked(id, StateCancelled, "", reason, true); err == nil && q != nil {
			closed = append(closed, *q)
		}
	}
	s.mu.Unlock()
	for _, q := range closed {
		s.emit(q)
	}
	return len(closed)
}

// List returns the open questions match accepts, oldest first.
func (s *Store) List(match func(Question) bool) []Question {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Question
	for _, e := range s.qs {
		if e.q.Open() && match(e.q) {
			out = append(out, e.q)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out
}

// closeLocked marks a question closed and returns it, or nil if it was
// already; called with mu held.
func (s *Store) closeLocked(id, state, answer, reason string, guest bool) (*Question, error) {
	e := s.qs[id]
	if e == nil {
		return nil, ErrNotFound
	}
	if !e.q.Open() {
		return nil, nil
	}
	e.q.State = state
	if (state == StateAnswered && (e.q.Secret == "" || answer == PushFailed)) || state == StateRateLimited {
		e.q.Answer = answer
	}
	if (state == StateNoConnector || state == StateCancelled) && e.q.Grant != "" {
		// Why a grant question closed unanswered, in the api's words
		// (ENG-388, DECISIONS I-1948); empty when it gave none.
		e.q.Answer = answer
	}
	e.q.Reason = reason
	e.q.GuestClosed = guest
	e.q.Closed = s.now().UTC()
	close(e.done)
	s.persist(e.q)
	q := e.q
	return &q, nil
}

// Pending lists, oldest first, what is announced again on a new hostd
// connection: the open questions, and the closes made on this side in the
// last Keep. The api applies a close only to a pending row, so a close it
// already has changes nothing; one lost on the way (a full queue, a hostd
// restart) arrives this way (DECISIONS I-690).
func (s *Store) Pending() []Question {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	var out []Question
	for _, e := range s.qs {
		if e.q.Open() || (e.q.GuestClosed && now.Sub(e.q.Closed) <= Keep) {
			out = append(out, e.q)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out
}

// OpenInWindow reports whether a question asked from that window is
// still waiting for the owner. A trigger run's clock stops while one is:
// a `repose-ask` at 02:00 waits for a person, and the run's timeout must
// not kill the primitive that makes leaving an agent alone safe
// (DECISIONS I-1256).
func (s *Store) OpenInWindow(window string) bool {
	if window == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.qs {
		if e.q.Open() && e.q.Window == window {
			return true
		}
	}
	return false
}

// Sweep expires open questions past their deadline, closes those nobody
// has polled for OrphanAfter (asker_gone), and forgets closed ones older
// than Keep.
func (s *Store) Sweep() {
	now := s.now()
	var expired, orphaned []string
	s.mu.Lock()
	for id, e := range s.qs {
		switch {
		case e.q.Open() && !now.Before(e.q.Expires):
			expired = append(expired, id)
		case e.q.Open() && e.polling == 0 && now.Sub(e.lastPoll) > OrphanAfter:
			orphaned = append(orphaned, id)
		case !e.q.Open() && now.Sub(e.q.Closed) > Keep:
			delete(s.qs, id)
			if e.q.RequestID != "" {
				delete(s.byRequest, e.q.RequestID)
			}
			_ = os.Remove(s.file(id)) // a leftover file is reloaded as closed and swept again
		}
	}
	s.mu.Unlock()
	for _, id := range expired {
		_ = s.Cancel(id, StateExpired, "") // gone meanwhile is fine
	}
	for _, id := range orphaned {
		_ = s.Cancel(id, StateCancelled, ReasonAskerGone)
	}
}

// Run sweeps every few seconds until ctx ends.
func (s *Store) Run(ctx context.Context) {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Sweep()
		}
	}
}

func (s *Store) file(id string) string { return filepath.Join(s.dir, id+".json") }

// persist writes the question file; called with mu held. A failure is
// logged by reason only and the question lives on in memory.
func (s *Store) persist(q Question) {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		s.log.Warn("could not create the questions directory", "event", "agent_question", "reason", "mkdir")
		return
	}
	b, _ := json.Marshal(q) // plain struct
	tmp := s.file(q.ID) + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		s.log.Warn("could not write a question", "event", "agent_question", "reason", "write")
		return
	}
	if err := os.Rename(tmp, s.file(q.ID)); err != nil {
		s.log.Warn("could not write a question", "event", "agent_question", "reason", "rename")
	}
}
