// Package questions is the api side of repose-ask (DECISIONS I-244,
// I-245): a guest's question becomes a questions row and an
// agent_question event (whose outbox rows notify the owner), the owner's
// answer comes in from the dashboard, the CLI or a signed reply link, and a
// worker in the grpc process carries every close the guest did not make
// itself back to the waiting guest as an AnswerQuestion command, retrying
// with a fresh command_id until the guest acknowledges it or no longer
// knows the question.
//
// Question and answer text are tenant content: they are stored like an
// event summary and shown to the owner, and never reach a log line.
package questions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/api/resting"
	"github.com/heracraft/repose/internal/api/secrets"
	"github.com/heracraft/repose/internal/api/store"
	connectorkinds "github.com/heracraft/repose/internal/connectors"
	"github.com/heracraft/repose/internal/db"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// States.
const (
	StatePending   = "pending"
	StateAnswered  = "answered"
	StateCancelled = "cancelled"
	StateExpired   = "expired"
	StateNoChannel = "no_channel"
	// StateNoConnector closes a `repose-ask --grant` for a connector that
	// does not exist or that the project may not use; repose-ask exits 8
	// (DECISIONS I-1852).
	StateNoConnector = "no_connector"
	// StateDuplicate closes a `repose-ask --grant` while the same
	// machine's question for that connector is still open; repose-ask
	// exits 7, the asked-not-answered code (critic cr-cn-api finding 6).
	StateDuplicate = "duplicate"
	// StateRateLimited closes a `repose-ask --grant` over the machine's
	// grant ask limit, never shown to the owner; its answer is the
	// seconds to wait, and repose-ask exits 9 (DECISIONS I-2051).
	StateRateLimited = "rate_limited"
)

// A grant question's two options (DECISIONS I-1852) and the answer text
// the guest gets for a grant.
const (
	GrantYes    = "Grant"
	GrantNo     = "Deny"
	GrantAnswer = "granted"
	// grantDenied is the answer text a Deny stores on its cancelled row.
	// A Deny closes that one question; the next ask reaches the owner
	// (DECISIONS I-2051 ended I-1852's ten-minute cool-off).
	grantDenied = "denied"
)

// The grant ask limit (DECISIONS I-2051): a machine (its project) may put
// GrantAskLimit grant asks to the owner, or have them granted at once, in
// any GrantAskWindow, across connectors. The next is closed rate_limited
// with the seconds until the oldest of them leaves the window.
const (
	GrantAskLimit  = 5
	GrantAskWindow = time.Minute
	// RateLimitedKeep is how long a delivered rate_limited row stays
	// before the worker deletes it.
	RateLimitedKeep = 10 * time.Minute
)

// GrantAsk is what the connectors service makes of a `repose-ask --grant`.
type GrantAsk struct {
	ConnectorID uuid.UUID
	Connector   string
	Kind        string
	Scope       string
	DurationS   int
	// Repeat: this project has had a grant of this connector at this
	// scope or wider before, so one tap answers it; a first or wider
	// grant takes the dashboard's confirm (DECISIONS I-1852).
	Repeat bool
	// Unknown: no such connector, or the project may not use it.
	Unknown bool
	// Refused, with Unknown: the connector cannot reach what the scope
	// names, in a sentence the asker prints (ENG-388, DECISIONS I-1948).
	Refused string
	// Auto: granted at once, with nobody asked: an agent's ask for its
	// machine's own GitHub repository while App mode's automatic grant
	// is on (DECISIONS I-1910), an extension the connector's auto-extend
	// gives (AutoExtend, I-2050), or a safe read-only narrow grant
	// approved by auto-read (AutoRead, I-2344).
	Auto       bool
	AutoExtend bool
	AutoRead   bool
	// LiveScope and LiveUntil are the machine's live grant of the
	// connector, which this ask would replace: an extension (I-2048).
	// LiveScope is "" when the machine has none.
	LiveScope string
	LiveUntil time.Time
}

// Grants is internal/api/connectors' side of a grant question. nil closes
// every grant question as no_connector.
type Grants interface {
	ResolveAsk(ctx context.Context, projectID uuid.UUID, name, scope string, durationS int) (GrantAsk, error)
	// IssueFromQuestion issues the grant and returns the UpdateConnectors
	// op it queued (uuid.Nil when none), which the close waits for.
	IssueFromQuestion(ctx context.Context, projectID, questionID, connectorID uuid.UUID, scope string, durationS int, via string) (uuid.UUID, error)
}

// ErrGrantConfirm: a grant of a Confirm scope answered anywhere but the
// dashboard (DECISIONS I-1852).
var ErrGrantConfirm = errors.New("questions: this grant is approved on the dashboard")

// StatusExtended is the one AnswerQuestion status that closes nothing
// (DECISIONS I-1242): a hold, carrying the question's new expiry to the
// guest. It is never a question's state.
const StatusExtended = "extended"

// A hold (DECISIONS I-1242): the owner is at the dashboard's answer field,
// so the question is kept open past the ask's --timeout.
const (
	// HoldFor is how far past now a hold moves expires_at: the page holds
	// every 60 s while the owner is at the field, so a tab that is gone
	// stops holding within this.
	HoldFor = 5 * time.Minute
	// HoldEvery is the least a hold must move expires_at to count: a
	// second hold inside it is a no-op, so a page that holds often
	// changes nothing and sends the guest nothing.
	HoldEvery = 30 * time.Second
	// HoldCap is the longest a held question lives past created_at.
	HoldCap = MaxTimeout + HoldFor
)

// Reasons a guest gives for a close (DECISIONS I-690), and the
// answered_via values two of them store.
const (
	ReasonTerminal    = "terminal"
	ReasonWithdrawn   = "withdrawn"
	ReasonInterrupted = "interrupted"
	ReasonAskerGone   = "asker_gone"
	ViaTerminal       = "terminal"
	ViaAgent          = "agent"
	// ViaToken is a dismissal made with an API token: how the request
	// authenticated, never what its body claimed (critic cr-cn-api).
	ViaToken = "token"
)

// reasonLabel is a close reason for a log line: one of the fixed set, or
// "other".
func reasonLabel(r string) string {
	switch r {
	case ReasonTerminal, ReasonWithdrawn, ReasonInterrupted, ReasonAskerGone, "":
		return r
	}
	return "other"
}

// Limits, matching the guest's (internal/guestd/questions).
const (
	TextCap    = 1 << 10
	AnswerCap  = 1 << 10
	MaxOptions = 3
	OptionCap  = 64
	MaxTimeout = 24 * time.Hour
	// DefaultTimeout covers an old guest that sent none.
	DefaultTimeout = 30 * time.Minute
	// RetryAfter is how long a delivery attempt waits for its result before
	// the worker tries again with a new command_id.
	RetryAfter = 30 * time.Second
	// GiveUpAfter is when the worker stops carrying a close to a guest that
	// never acknowledged it; the ask has timed out on its own long before.
	GiveUpAfter = MaxTimeout + time.Hour
	// ExpireGrace lets the guest's own timeout, which it reports, land
	// before the api declares the question expired.
	ExpireGrace = 30 * time.Second
)

// PushFailed is the answer a secret question's close carries when the
// UpdateSecrets op its answer queued ended in error (I-929): the secret is
// stored, and the machine does not have it. guestd keeps no other answer
// text for a secret question.
const PushFailed = "push_failed"

// Errors the HTTP layer maps to codes.
var (
	ErrClosed    = errors.New("questions: the question is no longer waiting")
	ErrNotOption = errors.New("questions: the answer is not one of the options")
	ErrEmpty     = errors.New("questions: the answer is empty")
	// ErrSecret: a written answer to a question that asks for a secret,
	// or a secret for one that does not (DECISIONS I-929).
	ErrSecret   = errors.New("questions: the question asks for a secret")
	ErrNoSecret = errors.New("questions: the question does not ask for a secret")
	// ErrBusy: another answer to the same secret question is being saved.
	ErrBusy = errors.New("questions: another answer is being saved")
)

// Sender is hostmgr's Send.
type Sender interface {
	Send(ctx context.Context, hostID uuid.UUID, cmd *hostdv1.Command) error
}

// Waker is internal/api/resting's Wake (DECISIONS I-818). A machine that
// rests is woken before a close is carried to it: the answer is the one
// thing a paused agent waiting at `needs_input` is there for, and a
// paused guest answers no vsock call. nil (the admin CLI, the tests that
// do not care) delivers as before; hostd wakes the guest itself for an
// AnswerQuestion, so this is the api's half of the same promise.
type Waker interface {
	Wake(ctx context.Context, projectID uuid.UUID, reason string) (*hostdv1.WakeResult, error)
}

// Question is a questions row as the routes show it.
type Question struct {
	ID          uuid.UUID  `json:"id"`
	ProjectID   uuid.UUID  `json:"project_id"`
	Project     string     `json:"project"`
	Agent       string     `json:"agent"`
	Window      string     `json:"window,omitempty"`
	Text        string     `json:"text"`
	Options     []string   `json:"options"`
	State       string     `json:"state"`
	Answer      *string    `json:"answer"`
	AnsweredVia *string    `json:"answered_via"`
	CreatedAt   time.Time  `json:"created_at"`
	ExpiresAt   time.Time  `json:"expires_at"`
	AnsweredAt  *time.Time `json:"answered_at"`
	// Secret is the named secret the question asks for (DECISIONS I-929),
	// absent on a question that takes a written answer. Its answer is
	// the secret's value, which is stored as that secret and never here,
	// so Answer stays null.
	Secret string `json:"secret,omitempty"`
	// Link is the agent's `--link` (DECISIONS I-931), kept on the
	// question's event: {url, label}, absent when there is none.
	Link map[string]string `json:"link,omitempty"`
	// Grant is a `repose-ask --grant` (DECISIONS I-1852), absent on every
	// other question. Its answer is Grant or Deny; a grant's Answer is
	// "granted".
	Grant *GrantInfo `json:"grant,omitempty"`
}

// GrantInfo is what a grant question asks for.
type GrantInfo struct {
	ConnectorID      string `json:"connector_id"`
	Connector        string `json:"connector"`
	Kind             string `json:"kind"`
	Scope            string `json:"scope"`
	ScopeDescription string `json:"scope_description,omitempty"`
	DurationS        int    `json:"duration_s"`
	// Confirm: the scope is approved only on the dashboard (I-1876).
	Confirm bool `json:"confirm"`
	// Repeat is !Confirm, kept one release for older clients: one tap
	// answers it.
	Repeat bool `json:"repeat"`
	// RecentGrants is how many grants of this connector the project had
	// in the last 30 days (the old proposal's §5.6 facts).
	RecentGrants int `json:"recent_grants"`
	// Repo is the one repository a GitHub grant reaches (owner/repo), the
	// project's own; Repos, when Repo is empty, how many it reaches
	// (DECISIONS I-1882). Both empty for any other kind.
	Repo  string `json:"repo,omitempty"`
	Repos int    `json:"repos,omitempty"`
	// LiveScope and LiveUntil are the machine's grant of the connector
	// when the agent asked, which this one replaces: the ask is an
	// extension (DECISIONS I-2048). Absent otherwise.
	LiveScope string     `json:"live_scope,omitempty"`
	LiveUntil *time.Time `json:"live_until,omitempty"`
}

// grantReach is what a GitHub grant of scope reaches for a project with
// remote, from the connector's repositories (connectors.github_repos).
func grantReach(kind, scope, remote string, reposJSON []byte) (repo string, count int) {
	if kind != string(connectorkinds.KindGitHub) {
		return "", 0
	}
	// A narrow GitHub scope (repo:read:owner/repo, repo:edit:owner/repo)
	// already names its exact repositories in scope; GitHubReach is for
	// preset scopes only (DECISIONS I-2088).
	if d := connectorkinds.Lookup(connectorkinds.KindGitHub); d != nil && d.IsNarrow(scope) {
		return "", 0
	}
	var refs []connectorkinds.RepoRef
	_ = json.Unmarshal(reposJSON, &refs)
	repo, _, count = connectorkinds.GitHubReach(remote, scope, refs)
	if repo != "" {
		return repo, 0
	}
	return "", count
}

// Service is the question store and its delivery worker.
type Service struct {
	pool   *db.Pool
	events *events.Ingest
	send   Sender
	log    *slog.Logger
	// Now is the clock (tests).
	Now func() time.Time
	// Interval is the worker's pass interval.
	Interval time.Duration
	// Waker wakes a resting machine before a delivery; set in app.go.
	Waker Waker
	// Grants resolves and issues grant questions (DECISIONS I-1852).
	Grants Grants

	// holds are the AnswerQuestion commands Hold sent and has heard no
	// result of yet, command id to question id and send time, so the
	// result's code reaches a log line (I-1242).
	// Metrics, when set, counts a result refused because it came from a
	// host the command was not sent to (DECISIONS I-1368).
	Metrics *metrics.M

	mu    sync.Mutex
	holds map[uuid.UUID]holdSent
}

type holdSent struct {
	question uuid.UUID
	at       time.Time
	// host is the host the hold went to (DECISIONS I-1368).
	host uuid.UUID
}

// New builds the service.
func New(pool *db.Pool, ev *events.Ingest, send Sender, log *slog.Logger) *Service {
	return &Service{pool: pool, events: ev, send: send, log: log.With("component", "api"), Now: time.Now, Interval: 2 * time.Second, holds: map[uuid.UUID]holdSent{}}
}

// clean trims s and makes it storable (no NUL or other control character
// but newline and tab, valid UTF-8), at most n bytes. It also drops the
// bidi controls and zero-width characters (I-929): a question, a secret
// question's reason above all, is text an agent wrote for the owner to
// trust, and those would let it show the owner one thing and say another.
func clean(s string, n int) string {
	return store.CleanText(strings.TrimSpace(strings.Map(dropHidden, s)), n)
}

// dropHidden removes the Unicode bidi embeddings, overrides and isolates,
// and the zero-width space and marks. The zero-width joiner stays: emoji
// sequences use it.
func dropHidden(r rune) rune {
	switch {
	case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069, r == 0x200b, r == 0x200e, r == 0x200f, r == 0x2060, r == 0xfeff:
		return -1
	}
	return r
}

// OnQuestion records a guest's question (events.QuestionHandler). A repeat
// of a known id is ignored; a guest-side close (state cancelled|expired)
// closes the row without anything to deliver back. Both act only on the
// sending guest's own project's questions: an id another project holds is
// ignored (DECISIONS I-447).
func (s *Service) OnQuestion(ctx context.Context, ts time.Time, q *hostdv1.AgentQuestion) error {
	id, err := uuid.Parse(q.QuestionId)
	if err != nil {
		return nil // nothing to store and nothing a resend would fix
	}
	gid, err := uuid.Parse(q.GuestId)
	if err != nil {
		return nil
	}
	p, err := store.GetProjectByGuest(ctx, s.pool, gid)
	if errors.Is(err, db.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if q.State != "" {
		st := q.State
		if st != StateCancelled && st != StateExpired {
			return nil
		}
		// The guest says why it closed (DECISIONS I-690): the owner
		// answered the agent in the terminal, or the agent withdrew it.
		// An older hostd drops the reason, and the close stays a cancel.
		var via any
		var answeredAt any
		switch q.GetReason() {
		case ReasonTerminal:
			st, via, answeredAt = StateAnswered, ViaTerminal, s.Now()
		case ReasonWithdrawn:
			via, answeredAt = ViaAgent, s.Now()
		}
		tag, err := s.pool.Exec(ctx, `update questions set state = $2, answered_via = coalesce($4, answered_via), answered_at = coalesce($5, answered_at), delivered_at = now(), delivery = 'guest'
			where id = $1 and project_id = $3 and state = 'pending'`, id, st, p.ID, via, answeredAt)
		if err == nil && tag.RowsAffected() > 0 {
			s.log.Info("question closed by the guest", "event", "agent_question", "question_id", id.String(), "state", st, "reason", reasonLabel(q.GetReason()))
			s.replyInChat(ctx, "", id)
		}
		return err
	}
	var known bool
	var eventID, owner uuid.UUID
	err = s.pool.QueryRow(ctx, "select event_id, project_id from questions where id = $1", id).Scan(&eventID, &owner)
	switch {
	case err == nil:
		if owner != p.ID {
			s.log.Warn("question id held by another project", "event", "agent_question", "question_id", id.String(), "project_id", p.ID.String())
			return nil
		}
		known = true
	case !db.IsNoRows(err):
		return err
	}
	if !known {
		text := clean(q.Text, TextCap)
		if text == "" {
			return nil
		}
		// A secret question names a secret the api would store (I-929);
		// another name is not one a guest could have asked for.
		var secret any
		if n := q.GetSecret(); n != "" {
			if !secrets.ValidName(n) || secrets.IsShellName(n) || len(q.Options) > 0 {
				return nil
			}
			secret = n
		}
		opts := []string{}
		for _, o := range q.Options {
			if o = clean(o, OptionCap); o != "" && len(opts) < MaxOptions {
				opts = append(opts, o)
			}
		}
		// A grant question (DECISIONS I-1852, I-1876): the connector
		// resolved for this project; Grant and Deny, one tap in every
		// channel, first grant or repeat; Deny alone for a scope its
		// definition marks Confirm, which is approved on the dashboard.
		var grantID, grantScope, grantDur, refused, liveScope, liveUntil any
		closeAs := ""
		// closeAnswer: a rate_limited close's seconds to wait (I-2051).
		var closeAnswer any
		// auto: granted at once with nobody asked (DECISIONS I-1910,
		// I-2050, I-2344).
		auto := false
		autoRead := false
		if n := q.GetGrantConnector(); n != "" {
			if secret != nil || len(opts) > 0 {
				return nil
			}
			ask := GrantAsk{Unknown: true}
			if s.Grants != nil {
				ask, err = s.Grants.ResolveAsk(ctx, p.ID, n, q.GetGrantScope(), int(q.GetGrantDurationS()))
				if err != nil {
					return err
				}
			}
			if ask.Unknown {
				closeAs = StateNoConnector
				if ask.Refused != "" {
					refused = ask.Refused
				}
			} else {
				grantID, grantScope, grantDur = ask.ConnectorID, ask.Scope, ask.DurationS
				auto = ask.Auto
				autoRead = ask.AutoRead
				// The live grant is kept for an ask the owner sees, and for
				// an automatic extension's or auto-read's notice; App mode's
				// automatic GitHub ask is told to nobody (I-1910).
				if ask.LiveScope != "" && (!ask.Auto || ask.AutoExtend || ask.AutoRead) {
					liveScope, liveUntil = ask.LiveScope, ask.LiveUntil
				}
				opts = []string{GrantYes, GrantNo}
				if d := connectorkinds.Lookup(connectorkinds.Kind(ask.Kind)); d != nil && d.Confirms(ask.Scope) {
					opts = []string{GrantNo}
				}
				// One open grant question per machine per connector
				// (closed duplicate, exit 7), then the ask limit (closed
				// rate_limited, exit 9; DECISIONS I-2051).
				var open bool
				if err := s.pool.QueryRow(ctx, `select exists (select 1 from questions where project_id = $1 and grant_connector_id = $2 and state = 'pending' and expires_at > now())`,
					p.ID, ask.ConnectorID).Scan(&open); err != nil {
					return err
				}
				if open {
					closeAs = StateDuplicate
				} else {
					wait, err := s.grantAskWait(ctx, p.ID)
					if err != nil {
						return err
					}
					if wait > 0 {
						closeAs, closeAnswer = StateRateLimited, strconv.Itoa(wait)
					}
				}
			}
		}
		timeout := time.Duration(q.TimeoutS) * time.Second
		if timeout <= 0 {
			timeout = DefaultTimeout
		}
		if timeout > MaxTimeout {
			timeout = MaxTimeout
		}
		now := s.Now()
		if ts.IsZero() || ts.Sub(now).Abs() > 5*time.Minute {
			ts = now
		}
		// The ask limit counts grant asks by created_at, so a grant
		// question takes the api's clock, which a guest cannot move.
		if q.GetGrantConnector() != "" {
			ts = now
		}
		channels, err := events.Channels(ctx, s.pool, p.UserID)
		if err != nil {
			return err
		}
		state := StatePending
		var nextAt any
		if len(channels) == 0 && !auto {
			// Nobody would hear it: the ask fails at once with its own
			// exit code instead of waiting out the timeout.
			state, nextAt = StateNoChannel, now
		}
		if closeAs != "" {
			state, nextAt = closeAs, now
		}
		eventID = store.NewID()
		agent := events.GuestAgent(store.CleanText(q.Agent, events.MaxAgent))
		if agent == "" {
			agent = "shell"
		}
		var window *string
		if w := store.CleanText(strings.Map(dropHidden, q.TmuxWindow), events.MaxWindow); w != "" {
			window = &w
		}
		// An automatic one is marked at once, so a resend finds it so.
		var autoVia any
		if auto && state == StatePending {
			autoVia = connectorkinds.ViaAutomatic
		}
		// The answer column at insert: a no_connector close's reason, or
		// a rate_limited close's wait; never both.
		answerCol := refused
		if closeAnswer != nil {
			answerCol = closeAnswer
		}
		if _, err := s.pool.Exec(ctx, `insert into questions (id, project_id, guest_id, event_id, agent, tmux_window, text, options, state, expires_at, deliver_next_at, created_at, secret_name, grant_connector_id, grant_scope, grant_duration_s, answered_via, answer, grant_live_scope, grant_live_until, grant_auto_read)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21) on conflict (id) do nothing`,
			id, p.ID, gid, eventID, agent, window, text, opts, state, ts.Add(timeout), nextAt, ts, secret, grantID, grantScope, grantDur, autoVia, answerCol, liveScope, liveUntil, autoRead); err != nil {
			return err
		}
		// Whatever row won a race, its event id is the one to use; a row
		// another project won is not this guest's to announce.
		if err := s.pool.QueryRow(ctx, "select event_id, project_id from questions where id = $1", id).Scan(&eventID, &owner); err != nil {
			return err
		}
		if owner != p.ID {
			return nil
		}
		s.log.Info("question opened", "event", "agent_question", "question_id", id.String(), "project_id", p.ID.String(), "agent", agent, "state", state, "options", len(opts), "has_secret", secret != nil, "has_grant", q.GetGrantConnector() != "", "text_bytes", len(text))
	}
	// An automatic grant question is answered here and makes no event: no
	// channel hears of it (DECISIONS I-1910). A resend answers it again,
	// which the claim makes a no-op.
	var st string
	var via *string
	if err := s.pool.QueryRow(ctx, "select state, answered_via from questions where id = $1", id).Scan(&st, &via); err != nil {
		return err
	}
	if via != nil && *via == connectorkinds.ViaAutomatic {
		if st == StatePending {
			if err := s.autoGrant(ctx, id); err != nil {
				return err
			}
		}
		// An automatic extension is told to the owner (DECISIONS I-2050);
		// the notice has the question's event id, so a resend after a
		// crash between the grant and the notice sends it once.
		return s.extendedNotice(ctx, id, p.ID, p.Slug)
	}
	// An ask over the limit reaches nobody (DECISIONS I-2051).
	if st == StateRateLimited {
		return nil
	}
	// The event is inserted last and by a fixed id, so a failure between
	// the two inserts is repaired by the host's resend.
	var row struct {
		agent, text string
		window      *string
		created     time.Time
	}
	var g struct {
		connector, scope *string
		durationS        *int
		kind, account    string
		remote           string
		repos            []byte
		liveScope        *string
		liveUntil        *time.Time
	}
	if err := s.pool.QueryRow(ctx, `select q.agent, q.tmux_window, q.text, q.created_at, c.name, q.grant_scope, q.grant_duration_s,
		coalesce(c.kind, ''), coalesce(c.inputs->>'account', ''), coalesce(pr.remote_url, pr.checkout_remote, ''), coalesce(c.github_repos, '[]'::jsonb),
		q.grant_live_scope, q.grant_live_until
		from questions q join projects pr on pr.id = q.project_id left join connectors c on c.id = q.grant_connector_id
		where q.id = $1 and q.project_id = $2`, id, p.ID).Scan(&row.agent, &row.window, &row.text, &row.created, &g.connector, &g.scope, &g.durationS,
		&g.kind, &g.account, &g.remote, &g.repos, &g.liveScope, &g.liveUntil); err != nil {
		return err
	}
	if g.connector != nil && g.scope != nil && g.durationS != nil {
		// Every channel leads with repose's own words for what is asked;
		// the agent's sentence follows (DECISIONS I-1876). A GitHub grant
		// names what it reaches, in a few words (I-1882).
		reach := ""
		if repo, n := grantReach(g.kind, *g.scope, g.remote, g.repos); repo != "" || n > 0 {
			reach = connectorkinds.GitHubReachText(repo, n, g.account)
		}
		facts := GrantFacts(*g.connector, *g.scope, reach, p.Slug, *g.durationS)
		if g.liveScope != nil && g.liveUntil != nil {
			facts = ExtendFacts(*g.connector, *g.scope, reach, p.Slug, *g.durationS, *g.liveScope, *g.liveUntil)
		}
		row.text = facts + "\n\n" + row.text
	}
	w := ""
	if row.window != nil {
		w = *row.window
	}
	_, _, err = s.events.Insert(ctx, events.Incoming{ID: eventID, ProjectID: p.ID, TS: row.created, Kind: "agent_question", Agent: row.agent, Window: w, Summary: row.text, Source: "host",
		LinkURL: q.GetLinkUrl(), LinkLabel: q.GetLinkLabel()})
	return err
}

// grantAskWait is the ask limit (DECISIONS I-2051): 0 when the project
// may ask for another grant now, else the whole seconds (at least 1) until
// the oldest counted ask leaves the window. It counts the grant asks put
// to the owner or granted at once, whatever became of them: a question
// inserted pending (now answered, cancelled, expired or still open). It
// leaves out what was closed at insert and reached nobody: duplicate,
// no_connector, no_channel and its own rate_limited.
func (s *Service) grantAskWait(ctx context.Context, projectID uuid.UUID) (int, error) {
	now := s.Now()
	rows, err := s.pool.Query(ctx, `select created_at from questions
		where project_id = $1 and grant_connector_id is not null and created_at > $2
		and state in ('pending', 'answered', 'cancelled', 'expired')
		order by created_at desc limit $3`, projectID, now.Add(-GrantAskWindow), GrantAskLimit)
	if err != nil {
		return 0, err
	}
	times, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
	if err != nil || len(times) < GrantAskLimit {
		return 0, err
	}
	// The last of the newest GrantAskLimit: when it leaves the window,
	// one more ask fits.
	left := times[GrantAskLimit-1].Add(GrantAskWindow).Sub(now)
	wait := int((left + time.Second - 1) / time.Second)
	if wait < 1 {
		wait = 1
	}
	return wait, nil
}

// GrantFacts is the line a grant's notification opens with: connector,
// scope, what it reaches when that is known (a GitHub repository, or "all
// 107 repositories"), project and how long.
func GrantFacts(connector, scope, reach, project string, durationS int) string {
	on := ""
	if reach != "" {
		on = " on " + reach
	}
	return "Grant " + connector + " " + scope + on + " to " + project + " for " + grantLength(durationS) + "?"
}

// ExtendFacts is GrantFacts for an ask that would replace the machine's
// live grant (DECISIONS I-2048): it names the live grant and its end.
func ExtendFacts(connector, scope, reach, project string, durationS int, liveScope string, liveUntil time.Time) string {
	on := ""
	if reach != "" {
		on = " on " + reach
	}
	if scope == liveScope {
		return "Extend " + connector + " " + scope + on + " on " + project + " to " + grantLength(durationS) + " from now? " + project + " has it until " + UTCTime(liveUntil) + "."
	}
	return "Grant " + connector + " " + scope + on + " to " + project + " for " + grantLength(durationS) + ", in place of " + liveScope + "? " + project + " has " + liveScope + " until " + UTCTime(liveUntil) + "."
}

// UTCTime is a grant's end as a notification says it: "Dec 7 06:55 UTC",
// the words repose-ask prints.
func UTCTime(t time.Time) string { return t.UTC().Format("Jan 2 15:04") + " UTC" }

// KindGrantExtended is the notice an automatic extension sends
// (DECISIONS I-2050).
const KindGrantExtended = "grant_extended"

// KindGrantAutoRead is the quiet notice an auto-approved safe read grant
// writes to the project's event log without waking channels (DECISIONS I-2344).
const KindGrantAutoRead = "grant_auto_read"

// extendedNotice writes the notice of an automatic extension or auto-read
// grant, once, under the question's own event id: an automatic question makes
// no agent_question event, so the id is free. A question that neither extended
// nor auto-read (App mode's GitHub grant, I-1910, or a grant not issued) sends
// none.
func (s *Service) extendedNotice(ctx context.Context, id, projectID uuid.UUID, slug string) error {
	var eventID uuid.UUID
	var state, text, connector, scope string
	var liveScope *string
	var liveUntil, until *time.Time
	var autoRead bool
	err := s.pool.QueryRow(ctx, `select q.event_id, q.state, q.text, coalesce(c.name, ''), coalesce(q.grant_scope, ''), q.grant_live_scope, q.grant_live_until, q.grant_auto_read,
		(select g.expires_at from connector_grants g where g.question_id = q.id order by g.created_at desc limit 1)
		from questions q left join connectors c on c.id = q.grant_connector_id where q.id = $1 and q.project_id = $2`, id, projectID).
		Scan(&eventID, &state, &text, &connector, &scope, &liveScope, &liveUntil, &autoRead, &until)
	if err != nil || state != StateAnswered || until == nil {
		return err
	}
	if autoRead {
		summary := AutoReadText(connector, scope, slug, *until) + "\n\n" + text
		_, _, err = s.events.Insert(ctx, events.Incoming{ID: eventID, ProjectID: projectID, TS: s.Now(), Kind: KindGrantAutoRead, Summary: summary, Source: "api"})
		return err
	}
	if liveScope == nil || liveUntil == nil {
		return nil
	}
	summary := ExtendedText(connector, scope, slug, *until, *liveUntil) + "\n\n" + text
	_, _, err = s.events.Insert(ctx, events.Incoming{ID: eventID, ProjectID: projectID, TS: s.Now(), Kind: KindGrantExtended, Summary: summary, Source: "api"})
	return err
}

// ExtendedText opens an automatic extension's notice: what the machine
// has now, and when the grant it replaced was to end.
func ExtendedText(connector, scope, project string, until, was time.Time) string {
	return "You turned on auto-extend for " + connector + ". " + project + " has " + connector + " " + scope + " until " + UTCTime(until) + ", in place of " + UTCTime(was) + "."
}

// AutoReadText opens an auto-read grant's quiet event notice.
func AutoReadText(connector, scope, project string, until time.Time) string {
	return "You turned on auto-read for " + connector + ". " + project + " has " + connector + " " + scope + " until " + UTCTime(until) + "."
}

func grantLength(s int) string {
	switch {
	case s <= 0:
		return "the default time"
	case s%3600 == 0 && s >= 3600:
		if s == 3600 {
			return "1 hour"
		}
		return fmt.Sprintf("%d hours", s/3600)
	case s%60 == 0:
		if s == 60 {
			return "1 minute"
		}
		return fmt.Sprintf("%d minutes", s/60)
	}
	return fmt.Sprintf("%d seconds", s)
}

// GuestStopped cancels the pending questions of a project whose guest
// stopped (events.QuestionHandler). Nothing is delivered: the asker is gone.
func (s *Service) GuestStopped(ctx context.Context, projectID uuid.UUID) error {
	ids, err := closedIDs(s.pool.Query(ctx, "update questions set state = 'cancelled', delivered_at = now(), delivery = 'gone' where project_id = $1 and state = 'pending' returning id", projectID))
	if err == nil && len(ids) > 0 {
		s.log.Info("questions cancelled with their guest", "event", "agent_question", "project_id", projectID.String(), "count", len(ids))
		s.replyInChat(ctx, closedMachineStopped, ids...)
	}
	return err
}

// closedIDs collects the ids an update ... returning id closed.
func closedIDs(rows pgx.Rows, err error) ([]uuid.UUID, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

const selectCols = `q.id, q.project_id, p.slug, q.agent, coalesce(q.tmux_window, ''), q.text, q.options, q.state, q.answer, q.answered_via, q.created_at, q.expires_at, q.answered_at, coalesce(q.secret_name, ''),
	(select e.link_url from events e where e.id = q.event_id), (select e.link_label from events e where e.id = q.event_id),
	q.grant_connector_id, coalesce(q.grant_scope, ''), coalesce(q.grant_duration_s, 0),
	coalesce((select c.name from connectors c where c.id = q.grant_connector_id), ''), coalesce((select c.kind from connectors c where c.id = q.grant_connector_id), ''),
	(select count(*) from connector_grants g where g.connector_id = q.grant_connector_id and g.project_id = q.project_id and g.created_at > now() - interval '30 days'),
	coalesce(p.remote_url, p.checkout_remote, ''), coalesce((select c.github_repos from connectors c where c.id = q.grant_connector_id), '[]'::jsonb),
	coalesce(q.grant_live_scope, ''), q.grant_live_until`

func scan(r interface{ Scan(...any) error }) (Question, error) {
	var q Question
	var linkURL, linkLabel *string
	var grantID *uuid.UUID
	var g GrantInfo
	var remote string
	var repos []byte
	err := r.Scan(&q.ID, &q.ProjectID, &q.Project, &q.Agent, &q.Window, &q.Text, &q.Options, &q.State, &q.Answer, &q.AnsweredVia, &q.CreatedAt, &q.ExpiresAt, &q.AnsweredAt, &q.Secret, &linkURL, &linkLabel,
		&grantID, &g.Scope, &g.DurationS, &g.Connector, &g.Kind, &g.RecentGrants, &remote, &repos, &g.LiveScope, &g.LiveUntil)
	q.Link = store.EventLink(linkURL, linkLabel)
	if grantID != nil {
		g.ConnectorID = grantID.String()
		if d := connectorkinds.Lookup(connectorkinds.Kind(g.Kind)); d != nil {
			g.Confirm = d.Confirms(g.Scope)
			for _, sc := range d.Scopes {
				if sc.Name == g.Scope {
					g.ScopeDescription = sc.Description
				}
			}
		}
		g.Repeat = !g.Confirm
		g.Repo, g.Repos = grantReach(g.Kind, g.Scope, remote, repos)
		q.Grant = &g
	}
	if q.Options == nil {
		q.Options = []string{}
	}
	return q, err
}

// List returns a user's questions, newest first: pending ones only, or the
// latest of every state. projectID narrows it to one project.
func (s *Service) List(ctx context.Context, userID uuid.UUID, projectID *uuid.UUID, pendingOnly bool, limit int) ([]Question, error) {
	// An automatic grant question asked nobody: it is the grant's, in the
	// connector's history, not the owner's (DECISIONS I-1910). A
	// rate_limited one reached nobody either (I-2051).
	sql := `select ` + selectCols + ` from questions q join projects p on p.id = q.project_id
		where p.user_id = $1 and p.destroyed_at is null and ($2::uuid is null or q.project_id = $2)
		and q.answered_via is distinct from 'automatic' and q.state <> 'rate_limited'`
	if pendingOnly {
		sql += ` and q.state = 'pending' and q.expires_at > now()`
	}
	sql += ` order by (q.state = 'pending') desc, q.created_at desc limit $3`
	rows, err := s.pool.Query(ctx, sql, userID, projectID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Question{}
	for rows.Next() {
		q, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

// Get returns one question; userID, when not nil, must own its project.
func (s *Service) Get(ctx context.Context, userID *uuid.UUID, id uuid.UUID) (*Question, error) {
	q, err := scan(s.pool.QueryRow(ctx, `select `+selectCols+` from questions q join projects p on p.id = q.project_id
		where q.id = $1 and ($2::uuid is null or p.user_id = $2)`, id, userID))
	if db.IsNoRows(err) {
		return nil, db.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &q, nil
}

// normalise checks an answer against the question's options and returns it
// in the option's own spelling.
func normalise(q *Question, answer string) (string, error) {
	answer = clean(answer, AnswerCap)
	if answer == "" {
		return "", ErrEmpty
	}
	if len(q.Options) == 0 {
		return answer, nil
	}
	for _, o := range q.Options {
		if strings.EqualFold(o, answer) {
			return o, nil
		}
	}
	return "", ErrNotOption
}

// Answer records the owner's answer. userID nil means a signed reply link,
// which the caller has verified. The first answer wins: a second one, or an
// answer after the question closed, is ErrClosed with the question as it
// stands.
func (s *Service) Answer(ctx context.Context, userID *uuid.UUID, id uuid.UUID, answer, via string) (*Question, error) {
	q, err := s.Get(ctx, userID, id)
	if err != nil {
		return nil, err
	}
	if q.State == StatePending && !q.ExpiresAt.After(s.Now()) {
		q.State = StateExpired // the worker writes it at its next pass
	}
	if q.State != StatePending {
		return q, ErrClosed
	}
	if q.Secret != "" {
		// A written answer would put the value in this row and in the
		// guest's answer: refused, whatever came in (I-929).
		return q, ErrSecret
	}
	if q.Grant != nil {
		return s.answerGrant(ctx, userID, q, answer, via)
	}
	a, err := normalise(q, answer)
	if err != nil {
		return q, err
	}
	tag, err := s.pool.Exec(ctx, `update questions set state = 'answered', answer = $2, answered_via = $3, answered_at = now(), deliver_next_at = now()
		where id = $1 and state = 'pending' and expires_at > now()`, id, a, via)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		q, err = s.Get(ctx, userID, id)
		if err != nil {
			return nil, err
		}
		return q, ErrClosed
	}
	s.log.Info("question answered", "event", "agent_question", "question_id", id.String(), "via", via)
	s.replyInChat(ctx, "", id)
	return s.Get(ctx, userID, id)
}

// answerGrant answers a grant question (DECISIONS I-1852): Grant issues
// the grant, then closes the question answered "granted"; Deny closes it
// cancelled. A scope marked Confirm is granted only from the dashboard
// (DECISIONS I-1876).
func (s *Service) answerGrant(ctx context.Context, userID *uuid.UUID, q *Question, answer, via string) (*Question, error) {
	yes := strings.EqualFold(strings.TrimSpace(answer), GrantYes)
	no := strings.EqualFold(strings.TrimSpace(answer), GrantNo)
	if !yes && !no {
		return q, ErrNotOption
	}
	if no {
		tag, err := s.pool.Exec(ctx, `update questions set state = 'cancelled', answer = $3, answered_via = $2, answered_at = now(), deliver_next_at = now()
			where id = $1 and state = 'pending' and expires_at > now()`, q.ID, via, grantDenied)
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() == 0 {
			q, err = s.Get(ctx, userID, q.ID)
			if err != nil {
				return nil, err
			}
			return q, ErrClosed
		}
		s.log.Info("grant question denied", "event", "agent_question", "question_id", q.ID.String(), "via", via)
		s.replyInChat(ctx, "", q.ID)
		return s.Get(ctx, userID, q.ID)
	}
	// An automatic answer passes the confirm: the api marked it so, for
	// an ask the owner switched on (I-1910, I-2050), never a tap.
	if q.Grant.Confirm && via != "dashboard" && via != connectorkinds.ViaAutomatic {
		return q, ErrGrantConfirm
	}
	if s.Grants == nil {
		return q, ErrClosed
	}
	cid, err := uuid.Parse(q.Grant.ConnectorID)
	if err != nil {
		return q, err
	}
	// Claim the question first, so two taps issue one grant. The close is
	// held a minute: the update below pulls it to now once the grant's push
	// is queued, and if this process dies in between, the close still goes
	// out after the minute instead of never (critic cr-cn-api N1).
	tag, err := s.pool.Exec(ctx, `update questions set state = 'answered', answer = $2, answered_via = $3, answered_at = now(), deliver_next_at = now() + interval '1 minute'
		where id = $1 and state = 'pending' and expires_at > now()`, q.ID, GrantAnswer, via)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		q, err = s.Get(ctx, userID, q.ID)
		if err != nil {
			return nil, err
		}
		return q, ErrClosed
	}
	grantVia := via
	if via != "dashboard" && via != "cli" && via != connectorkinds.ViaAutomatic {
		grantVia = "link"
	}
	op, err := s.Grants.IssueFromQuestion(ctx, q.ProjectID, q.ID, cid, q.Grant.Scope, q.Grant.DurationS, grantVia)
	if err != nil {
		// No grant: the asker hears cancelled, not granted.
		// An automatic one stays marked, so a resend makes no event.
		var keep any
		if via == connectorkinds.ViaAutomatic {
			keep = via
		}
		// The refusal's own sentence goes to the asker with the close
		// (ENG-388, DECISIONS I-1948); a failure on repose's side has none.
		var why any
		var r interface{ Refusal() string }
		if errors.As(err, &r) && r.Refusal() != "" {
			why = r.Refusal()
		}
		_, _ = s.pool.Exec(ctx, "update questions set state = 'cancelled', answer = $3, answered_via = $2, answered_at = null, deliver_next_at = now() where id = $1", q.ID, keep, why)
		s.log.Warn("grant not issued for an answered question", "event", "agent_question", "question_id", q.ID.String(), "err", err.Error())
		return q, err
	}
	// The close reaches the machine once the push carrying the grant has
	// finished (critic cr-cn-api finding 4), as a secret answer waits for
	// its UpdateSecrets (I-929).
	var opArg any
	if op != uuid.Nil {
		opArg = op
	}
	if _, err := s.pool.Exec(ctx, "update questions set grant_op_id = $2, deliver_next_at = now() where id = $1", q.ID, opArg); err != nil {
		return nil, err
	}
	s.log.Info("grant question granted", "event", "agent_question", "question_id", q.ID.String(), "via", via)
	s.replyInChat(ctx, "", q.ID)
	return s.Get(ctx, userID, q.ID)
}

// autoGrant answers an automatic grant question as a Grant tap would:
// the grant is recorded as automatic, and the close reaches the machine
// once the grant's push has finished (DECISIONS I-1910).
func (s *Service) autoGrant(ctx context.Context, id uuid.UUID) error {
	q, err := s.Get(ctx, nil, id)
	if err != nil {
		return err
	}
	// A grant not issued closes the question cancelled, which the machine
	// hears; nothing a resend would fix.
	if _, err := s.answerGrant(ctx, nil, q, GrantYes, connectorkinds.ViaAutomatic); err != nil && !errors.Is(err, ErrClosed) {
		s.log.Warn("automatic grant not issued", "event", "agent_question", "question_id", id.String(), "err", err.Error())
		return nil
	}
	s.log.Info("grant question granted automatically", "event", "agent_question", "question_id", id.String())
	return nil
}

// AnswerOption answers with the option a reply link names.
func (s *Service) AnswerOption(ctx context.Context, id uuid.UUID, opt int, via string) (*Question, error) {
	q, err := s.Get(ctx, nil, id)
	if err != nil {
		return nil, err
	}
	if opt < 0 || opt >= len(q.Options) {
		return q, ErrNotOption
	}
	return s.Answer(ctx, nil, id, q.Options[opt], via)
}

// SecretPut stores a secret question's value as the project's named
// secret, inside the transaction that holds the question and on its
// connection (Secrets.PutTx), and returns the
// UpdateSecrets op it queued, nil when the machine is not running. It is
// the http layer's secrets PUT, so the value takes the one path every
// named secret takes (DECISIONS I-929).
type SecretPut func(ctx context.Context, tx db.Tx, projectID uuid.UUID, name string) (*uuid.UUID, error)

// AnswerSecret answers a question that asks for a secret: put stores the
// value, and the question closes answered with no answer text, in one
// commit. The row is locked for the length of the put, so of two answers
// at once one stores its value and closes the question, and the other is
// ErrClosed at once (nowait) without storing anything. The worker carries the close to the guest once the
// op put returns has finished (Once).
func (s *Service) AnswerSecret(ctx context.Context, userID uuid.UUID, id uuid.UUID, via string, put SecretPut) (*Question, error) {
	if via != "cli" {
		via = "dashboard"
	}
	q, err := s.Get(ctx, &userID, id)
	if err != nil {
		return nil, err
	}
	if q.Secret == "" {
		return q, ErrNoSecret
	}
	var closed bool
	var twins []uuid.UUID
	err = db.InTx(ctx, s.pool, func(tx db.Tx) error {
		var state string
		var live bool
		// nowait: a second answer racing the first does not hold a pool
		// connection while it waits for the lock; it is refused at once.
		err := tx.QueryRow(ctx, "select state, expires_at > now() from questions where id = $1 for update nowait", id).Scan(&state, &live)
		if db.IsLockNotAvailable(err) {
			// The failed statement aborted the transaction: roll it back.
			return ErrBusy
		}
		if err != nil {
			return err
		}
		if state != StatePending || !live {
			closed = true
			return nil
		}
		op, err := put(ctx, tx, q.ProjectID, q.Secret)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `update questions set state = 'answered', answer = null, answered_via = $2, answered_at = now(), deliver_next_at = now(), secret_op_id = $3
			where id = $1`, id, via, op)
		if err != nil {
			return err
		}
		// Another agent of the project waiting on the same name has it
		// now too: its question closes with this one, on the same push.
		twins, err = closedIDs(tx.Query(ctx, `update questions set state = 'answered', answer = null, answered_via = $3, answered_at = now(), deliver_next_at = now(), secret_op_id = $4
			where project_id = $1 and secret_name = $2 and state = 'pending' and expires_at > now() and id <> $5 returning id`, q.ProjectID, q.Secret, via, op, id))
		return err
	})
	if errors.Is(err, ErrBusy) {
		return q, ErrBusy
	}
	if err != nil {
		return nil, err
	}
	if closed {
		if q, err = s.Get(ctx, &userID, id); err != nil {
			return nil, err
		}
		if q.State == StatePending {
			q.State = StateExpired // the worker writes it at its next pass
		}
		return q, ErrClosed
	}
	s.log.Info("question answered with a secret", "event", "agent_question", "question_id", id.String(), "via", via, "count", 1+len(twins))
	s.replyInChat(ctx, "", append([]uuid.UUID{id}, twins...)...)
	return s.Get(ctx, &userID, id)
}

// Hold keeps a pending question open while the owner answers it on the
// dashboard (DECISIONS I-1242): expires_at becomes now + HoldFor when that
// is later than it is, never past created_at + HoldCap. A hold that would
// move it by less than HoldEvery is a no-op that still returns the
// question, so the page's every-60-s hold sends the guest at most one
// command per 30 s. A question no longer pending is ErrClosed with the
// question as it stands, as Answer is. A hold that took is carried to
// the guest as AnswerQuestion status extended, so repose-ask's own
// deadline moves too. The hold arrives on the http process, which holds
// no host's stream (I-1162), so it is handed over in the row
// (hold_pending, DECISIONS I-1770) and the worker's next pass, in the
// process that holds the streams, sends it; that delivery is best
// effort, logged by reason and never retried, since the next hold
// carries the newer deadline.
func (s *Service) Hold(ctx context.Context, userID uuid.UUID, id uuid.UUID) (*Question, error) {
	q, err := s.Get(ctx, &userID, id)
	if err != nil {
		return nil, err
	}
	now := s.Now()
	if q.State == StatePending && !q.ExpiresAt.After(now) {
		q.State = StateExpired // the worker writes it at its next pass
	}
	if q.State != StatePending {
		return q, ErrClosed
	}
	until := now.Add(HoldFor)
	if capAt := q.CreatedAt.Add(HoldCap); until.After(capAt) {
		until = capAt
	}
	tag, err := s.pool.Exec(ctx, `update questions set expires_at = $2, hold_pending = true where id = $1 and state = 'pending' and expires_at > $3 and expires_at <= $4`,
		id, until, now, until.Add(-HoldEvery))
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		// Held less than HoldEvery ago, past the cap, or closed meanwhile.
		q, err = s.Get(ctx, &userID, id)
		if err != nil {
			return nil, err
		}
		if q.State != StatePending || !q.ExpiresAt.After(now) {
			if q.State == StatePending {
				q.State = StateExpired
			}
			return q, ErrClosed
		}
		return q, nil
	}
	s.log.Info("question held", "event", "agent_question", "question_id", id.String())
	return s.Get(ctx, &userID, id)
}

// tellGuest sends a hold's new deadline to the guest as AnswerQuestion
// status extended, through the host's stream, waking a resting machine
// first as a delivery does (I-818): the owner is answering. Every failure
// is logged by reason and left there; a guestd from before I-1242 answers
// invalid_argument, which OnResult logs the same way, and the question
// then expires on the guest at the ask's own timeout as before.
func (s *Service) tellGuest(ctx context.Context, id uuid.UUID, until time.Time) {
	var guestID uuid.UUID
	var projectID uuid.UUID
	var hostID *uuid.UUID
	var paused bool
	err := s.pool.QueryRow(ctx, `select q.guest_id, p.id, p.host_id, p.resting_since is not null from questions q join projects p on p.id = q.project_id and p.guest_id = q.guest_id
		where q.id = $1`, id).Scan(&guestID, &projectID, &hostID, &paused)
	reason := ""
	switch {
	case db.IsNoRows(err):
		reason = "guest_gone"
	case err != nil:
		reason = "lookup_failed"
	case hostID == nil:
		reason = "no_host"
	case s.send == nil:
		reason = "no_sender" // the admin CLI's service sends nothing
	}
	if reason == "" && paused && s.Waker != nil {
		if _, err := s.Waker.Wake(ctx, projectID, resting.ReasonAnswer); err != nil {
			reason = "wake_failed"
		}
	}
	if reason != "" {
		s.log.Info("question hold not delivered", "event", "agent_question", "question_id", id.String(), "reason", reason)
		return
	}
	cmdID := store.NewID()
	s.mu.Lock()
	for k, h := range s.holds {
		if s.Now().Sub(h.at) > 2*time.Minute {
			delete(s.holds, k) // a result that never came
		}
	}
	s.holds[cmdID] = holdSent{question: id, at: s.Now(), host: *hostID}
	s.mu.Unlock()
	cmd := &hostdv1.Command{CommandId: cmdID.String(), Cmd: &hostdv1.Command_AnswerQuestion{AnswerQuestion: &hostdv1.AnswerQuestion{
		GuestId: guestID.String(), QuestionId: id.String(), Status: StatusExtended, ExpiresUnix: until.Unix(),
	}}}
	if err := s.send.Send(ctx, *hostID, cmd); err != nil {
		s.mu.Lock()
		delete(s.holds, cmdID)
		s.mu.Unlock()
		s.log.Info("question hold not delivered", "event", "agent_question", "question_id", id.String(), "reason", "host_not_connected")
	}
}

// Cancel dismisses a pending question; the waiting ask exits cancelled.
// via is where the owner dismissed it: cli or dashboard.
func (s *Service) Cancel(ctx context.Context, userID uuid.UUID, id uuid.UUID, via string) (*Question, error) {
	if via != "cli" && via != ViaToken {
		via = "dashboard"
	}
	q, err := s.Get(ctx, &userID, id)
	if err != nil {
		return nil, err
	}
	tag, err := s.pool.Exec(ctx, "update questions set state = 'cancelled', answered_via = $2, answered_at = now(), deliver_next_at = now() where id = $1 and state = 'pending'", id, via)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return q, ErrClosed
	}
	s.log.Info("question dismissed", "event", "agent_question", "question_id", id.String(), "via", via)
	s.replyInChat(ctx, "", id)
	return s.Get(ctx, &userID, id)
}

// Run is the delivery worker; it runs in the process that holds the host
// streams, under an advisory lock so one replica runs it.
func (s *Service) Run(ctx context.Context) {
	for {
		release, ok, err := db.TryLock(ctx, s.pool, db.LockQuestions)
		if err != nil && ctx.Err() == nil {
			s.log.Error("questions lock", "event", "agent_question", "err", err.Error())
		}
		if ok {
			t := time.NewTicker(s.Interval)
			for {
				if err := s.Once(ctx); err != nil && ctx.Err() == nil {
					s.log.Error("questions pass", "event", "agent_question", "err", err.Error())
				}
				select {
				case <-ctx.Done():
					t.Stop()
					release()
					return
				case <-t.C:
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

type pendingDelivery struct {
	id        uuid.UUID
	projectID uuid.UUID
	guestID   uuid.UUID
	state     string
	answer    *string
	hostID    *uuid.UUID
	created   time.Time
	// resting: the api believes the machine is paused, so the delivery
	// wakes it first (I-818).
	resting bool
	// pushFailed: the UpdateSecrets op a secret answer queued ended in
	// error (I-929).
	pushFailed bool
}

// Once expires overdue questions and sends every due delivery.
func (s *Service) Once(ctx context.Context) error {
	now := s.Now()
	expired, err := closedIDs(s.pool.Query(ctx, "update questions set state = 'expired', delivered_at = now(), delivery = 'guest' where state = 'pending' and expires_at < $1 returning id", now.Add(-ExpireGrace)))
	if err != nil {
		return err
	}
	s.replyInChat(ctx, "", expired...)
	if _, err := s.pool.Exec(ctx, "update questions set delivered_at = now(), delivery = 'given_up' where state <> 'pending' and delivered_at is null and created_at < $1", now.Add(-GiveUpAfter)); err != nil {
		return err
	}
	// A rate_limited ask reached nobody and is never listed (I-2051):
	// once its close has reached the guest, or been given up, the row is
	// spent, so an agent that asks in a loop leaves no trail of them.
	if _, err := s.pool.Exec(ctx, "delete from questions where state = 'rate_limited' and delivered_at is not null and created_at < $1", now.Add(-RateLimitedKeep)); err != nil {
		return err
	}
	var due []pendingDelivery
	err = db.InTx(ctx, s.pool, func(tx db.Tx) error {
		rows, err := tx.Query(ctx, `select q.id, q.project_id, q.guest_id, q.state, q.answer, p.host_id, q.created_at, p.resting_since is not null,
			coalesce((select o.state = 'error' from ops o where o.id = q.secret_op_id), false)
			from questions q join projects p on p.id = q.project_id and p.guest_id = q.guest_id
			where q.state <> 'pending' and q.delivered_at is null and q.deliver_next_at <= $1
			and (q.secret_op_id is null or exists (select 1 from ops o where o.id = q.secret_op_id and o.state in ('done', 'error')))
			and (q.grant_op_id is null or exists (select 1 from ops o where o.id = q.grant_op_id and o.state in ('done', 'error')))
			order by q.deliver_next_at limit 50 for update of q skip locked`, now)
		if err != nil {
			return err
		}
		for rows.Next() {
			var d pendingDelivery
			if err := rows.Scan(&d.id, &d.projectID, &d.guestID, &d.state, &d.answer, &d.hostID, &d.created, &d.resting, &d.pushFailed); err != nil {
				rows.Close()
				return err
			}
			due = append(due, d)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		// A close for a guest the project no longer has (destroyed,
		// restored elsewhere) has nobody to reach.
		if _, err := tx.Exec(ctx, `update questions q set delivered_at = now(), delivery = 'gone' from projects p
			where p.id = q.project_id and q.state <> 'pending' and q.delivered_at is null and (p.guest_id is distinct from q.guest_id)`); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, d := range due {
		s.deliver(ctx, now, d)
	}
	return s.sendHolds(ctx, now)
}

// sendHolds tells the guests the deadlines the holds since the last pass
// set (DECISIONS I-1770). The flag is cleared before the send: a hold is
// best effort and the owner's next one, a minute later, carries a newer
// deadline. A question no longer pending has nothing to extend.
func (s *Service) sendHolds(ctx context.Context, now time.Time) error {
	rows, err := s.pool.Query(ctx, `with h as (select id from questions where hold_pending order by id limit 50 for update skip locked)
		update questions q set hold_pending = false from h where q.id = h.id
		returning q.id, q.state = 'pending' and q.expires_at > $1, q.expires_at`, now)
	if err != nil {
		return err
	}
	type hold struct {
		id    uuid.UUID
		open  bool
		until time.Time
	}
	var holds []hold
	for rows.Next() {
		var h hold
		if err := rows.Scan(&h.id, &h.open, &h.until); err != nil {
			rows.Close()
			return err
		}
		holds = append(holds, h)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, h := range holds {
		if h.open {
			s.tellGuest(ctx, h.id, h.until)
		}
	}
	return nil
}

func (s *Service) deliver(ctx context.Context, now time.Time, d pendingDelivery) {
	cmdID := store.NewID()
	if _, err := s.pool.Exec(ctx, "update questions set deliver_command_id = $2, deliver_attempts = deliver_attempts + 1, deliver_next_at = $3 where id = $1", d.id, cmdID, now.Add(RetryAfter)); err != nil {
		s.log.Error("question delivery record", "event", "agent_question", "question_id", d.id.String(), "err", err.Error())
		return
	}
	if d.hostID == nil {
		return // no host now; retried when one is
	}
	// Wake first (I-818): a paused agent is only safe to leave at
	// `needs_input` because the answer wakes it. A wake that fails leaves
	// the delivery to the next pass, which is what RetryAfter is for.
	if d.resting && s.Waker != nil {
		if _, err := s.Waker.Wake(ctx, d.projectID, resting.ReasonAnswer); err != nil {
			s.log.Info("question delivery deferred", "event", "agent_question", "question_id", d.id.String(), "reason", "wake_failed")
			return
		}
	}
	answer := ""
	if d.answer != nil && d.state == StateAnswered {
		answer = *d.answer
	}
	if d.answer != nil && (d.state == StateNoConnector || d.state == StateCancelled) && *d.answer != grantDenied {
		// Why a grant question closed unanswered (ENG-388, DECISIONS
		// I-1948); a machine before it keeps no answer on these closes.
		answer = *d.answer
	}
	if d.pushFailed && d.state == StateAnswered {
		// The secret is stored but did not reach the machine: the one
		// answer text a secret question carries (I-929).
		answer = PushFailed
	}
	status := d.state
	if d.state == StateRateLimited && d.answer != nil {
		// The answer is the seconds to wait (I-2051). A guestd from
		// before the state refused it, and OnResult made the answer the
		// sentence: that guest gets cancelled, which it knows (exit 5),
		// and one with I-1948 prints the sentence.
		answer = *d.answer
		if _, err := strconv.Atoi(answer); err != nil {
			status = StateCancelled
		}
	}
	cmd := &hostdv1.Command{CommandId: cmdID.String(), Cmd: &hostdv1.Command_AnswerQuestion{AnswerQuestion: &hostdv1.AnswerQuestion{
		GuestId: d.guestID.String(), QuestionId: d.id.String(), Status: status, Answer: answer,
	}}}
	if err := s.send.Send(ctx, *d.hostID, cmd); err != nil {
		// Not connected: the next pass after RetryAfter tries again.
		s.log.Info("question delivery deferred", "event", "agent_question", "question_id", d.id.String(), "reason", "host_not_connected")
	}
}

// OnResult takes the result of an AnswerQuestion command and reports
// whether it was one. ok and not_found (the guest no longer knows the
// question) are final; anything else is retried by the worker, including
// invalid_argument, which is what a hostd older than I-244 answers to a
// command it does not know: the answer waits for the host switch.
func (s *Service) OnResult(ctx context.Context, hostID uuid.UUID, r *hostdv1.Result) bool {
	cmdID, err := uuid.Parse(r.CommandId)
	if err != nil {
		return false
	}
	s.mu.Lock()
	h, held := s.holds[cmdID]
	if held && h.host == hostID {
		delete(s.holds, cmdID)
	}
	s.mu.Unlock()
	// A result counts only from the host the command went to (DECISIONS
	// I-1368): a host the operator does not own could otherwise mark
	// another project's answer delivered, and the worker would never send
	// it again.
	if held && h.host != hostID {
		s.foreign(hostID, r.CommandId)
		return true
	}
	if held {
		// A hold's result (I-1242): nothing to store, the code to log.
		code := r.GetError().GetCode()
		if r.Ok {
			code = "ok"
		}
		s.log.Info("question hold result", "event", "command_result", "command_id", r.CommandId, "question_id", h.question.String(), "host_id", hostID.String(), "result", code)
		return true
	}
	var qid uuid.UUID
	var sentTo *uuid.UUID
	err = s.pool.QueryRow(ctx, "select q.id, p.host_id from questions q join projects p on p.id = q.project_id where q.deliver_command_id = $1", cmdID).Scan(&qid, &sentTo)
	if db.IsNoRows(err) {
		return false
	}
	if err != nil {
		s.log.Error("question result lookup", "event", "command_result", "command_id", r.CommandId, "err", err.Error())
		return false
	}
	if sentTo == nil || *sentTo != hostID {
		s.foreign(hostID, r.CommandId)
		return true
	}
	code := r.GetError().GetCode()
	switch {
	case r.Ok:
		code = "ok"
		_, err = s.pool.Exec(ctx, "update questions set delivered_at = now(), delivery = 'ok' where id = $1 and delivered_at is null", qid)
	case code == "not_found":
		_, err = s.pool.Exec(ctx, "update questions set delivered_at = now(), delivery = 'gone' where id = $1 and delivered_at is null", qid)
	case code == "invalid_argument":
		// A guestd from before rate_limited (I-2051) refuses the status:
		// the next pass, at once, sends it cancelled with the wait in a
		// sentence instead.
		_, err = s.pool.Exec(ctx, `update questions set answer = $2 || answer || ' s', deliver_next_at = now()
			where id = $1 and state = 'rate_limited' and answer ~ '^[0-9]+$' and delivered_at is null`,
			qid, fmt.Sprintf("this machine asked for %d grants in the last minute; ask again in ", GrantAskLimit))
	}
	if err != nil {
		s.log.Error("question result store", "event", "command_result", "command_id", r.CommandId, "err", err.Error())
	}
	s.log.Info("question delivery result", "event", "command_result", "command_id", r.CommandId, "question_id", qid.String(), "host_id", hostID.String(), "result", code)
	return true
}

// foreign logs and counts a result from a host the command was not sent
// to; the ids are the whole line (DECISIONS I-1368).
func (s *Service) foreign(hostID uuid.UUID, commandID string) {
	if s.Metrics != nil {
		s.Metrics.HostReportsRefused.WithLabelValues("foreign_command").Inc()
	}
	s.log.Warn("result from a host the command was not sent to", "event", "foreign_command", "host_id", hostID.String(), "command_id", commandID)
}

// Describe is a one-line state for messages (the reply page, the CLI).
func Describe(q *Question) string {
	switch q.State {
	case StateAnswered:
		if q.AnsweredVia != nil && *q.AnsweredVia == ViaTerminal {
			return "answered in the terminal"
		}
		if q.Secret != "" {
			return "already answered: " + q.Secret + " is saved"
		}
		if q.Answer != nil {
			return fmt.Sprintf("already answered: %s", *q.Answer)
		}
		return "already answered"
	case StateExpired:
		return "this question has expired"
	case StateCancelled:
		if q.AnsweredVia != nil && *q.AnsweredVia == ViaAgent {
			return "withdrawn by the agent"
		}
		return "this question was cancelled"
	case StateNoChannel:
		return "this question was closed"
	}
	if q.State == StatePending {
		return "waiting for an answer"
	}
	return q.State
}

// closedMachineStopped is GuestStopped's close: the asker went with its
// machine.
const closedMachineStopped = "Closed: the machine stopped"

// viaWords says where an answer came from, after "Answered".
var viaWords = map[string]string{
	"dashboard": "from the dashboard",
	"cli":       "from the CLI",
	"email":     "by email",
	"ntfy":      "in ntfy",
	"gchat":     "in Google Chat",
	"slack":     "in Slack",
}

// CloseLine says how a closed question closed, in the words of the reply
// in its Google Chat thread (DECISIONS I-692): "Answered yes from the
// dashboard", "Answered in the terminal", "Withdrawn by the agent".
func CloseLine(q *Question) string {
	via := ""
	if q.AnsweredVia != nil {
		via = *q.AnsweredVia
	}
	switch q.State {
	case StateAnswered:
		if via == "terminal" || (q.Answer == nil && q.Secret == "") {
			return "Answered in the terminal"
		}
		where := viaWords[via]
		if where == "" {
			where = "from " + via
		}
		if q.Secret != "" {
			return "Saved " + q.Secret + " " + where
		}
		if len(q.Options) > 0 {
			return "Answered " + *q.Answer + " " + where
		}
		a := *q.Answer
		if len(a) > 300 {
			cut := 300
			for cut > 0 && (a[cut]&0xC0) == 0x80 {
				cut--
			}
			a = a[:cut] + "..."
		}
		return "Answered " + where + ": " + a
	case StateCancelled:
		// Only a refused grant stores an answer other than a Deny's.
		if q.Answer != nil && *q.Answer != grantDenied {
			return "Not granted: " + *q.Answer
		}
		switch via {
		case "agent":
			return "Withdrawn by the agent"
		case "dashboard", "cli":
			return "Dismissed " + viaWords[via]
		}
		return "The agent stopped waiting"
	case StateExpired:
		return "Expired without an answer"
	}
	return "Closed"
}

// ReplyIfClosed is notify.Outbox.QuestionCardPosted: a question that
// closed while its Google Chat card or Slack message was still queued or
// in flight got no close then, because the message had not posted; it
// gets it now.
// InsertQuestionClosed sends one reply per question, so a close racing
// this call sends no second one.
func (s *Service) ReplyIfClosed(ctx context.Context, id uuid.UUID) {
	var state string
	var stopped bool
	err := s.pool.QueryRow(ctx, "select state, state = 'cancelled' and delivery = 'gone' and answered_via is null from questions where id = $1", id).Scan(&state, &stopped)
	if err != nil || state == StatePending {
		return
	}
	how := ""
	if stopped {
		how = closedMachineStopped
	}
	s.replyInChat(ctx, how, id)
}

// replyInChat queues, for each question whose message reached Google
// Chat or Slack, the close on those channels: a reply in its Chat thread
// (a webhook cannot edit the card that asked it) and the Slack message
// updated in place (I-1800). how overrides CloseLine. Best effort: a
// failure is logged and the close stands.
func (s *Service) replyInChat(ctx context.Context, how string, ids ...uuid.UUID) {
	for _, id := range ids {
		var userID uuid.UUID
		var gchat, slack bool
		err := s.pool.QueryRow(ctx, `select p.user_id, coalesce(e.delivered->>'gchat', '') ~ '^[0-9]{4}-', coalesce(e.delivered->>'slack', '') ~ '^[0-9]{4}-'
			from questions q join projects p on p.id = q.project_id join events e on e.id = q.event_id where q.id = $1`, id).Scan(&userID, &gchat, &slack)
		if db.IsNoRows(err) || (err == nil && !gchat && !slack) {
			continue
		}
		line := how
		if err == nil && line == "" {
			var q *Question
			if q, err = s.Get(ctx, nil, id); err == nil {
				line = CloseLine(q)
			}
		}
		if err == nil {
			var chans []string
			if gchat {
				chans = append(chans, events.ChannelGChat)
			}
			if slack {
				chans = append(chans, events.ChannelSlack)
			}
			_, err = events.InsertQuestionClosed(ctx, s.pool, userID, s.Now(), events.QuestionClosed{QuestionID: id, Text: line}, chans...)
		}
		if err != nil {
			s.log.Error("question close reply", "event", "agent_question", "question_id", id.String(), "err", err.Error())
		}
	}
}
