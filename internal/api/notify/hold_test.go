package notify_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/api/notify"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/db/testdb"
)

// outboxEnv is a project with ntfy only, an ingest, and an outbox whose
// clock the test moves.
type outboxEnv struct {
	t    *testing.T
	pool *db.Pool
	ctx  context.Context
	pid  uuid.UUID
	ing  *events.Ingest
	ob   *notify.Outbox
	m    *metrics.M
	sent *recorder
	now  time.Time
}

func newOutboxEnv(t *testing.T) *outboxEnv {
	t.Helper()
	pool := testdb.Open(t)
	ctx := context.Background()
	log := slog.New(slog.DiscardHandler)
	m := metrics.NewNop()
	_, pid := seed(t, pool, "https://ntfy.example/topic")
	if _, err := pool.Exec(ctx, "update users set notify_email = false"); err != nil {
		t.Fatal(err)
	}
	h := &outboxEnv{t: t, pool: pool, ctx: ctx, pid: mustUUID(pid), ing: events.New(pool, m, log), sent: &recorder{}, now: time.Now(), m: m}
	h.ob = notify.New(pool, map[string]notify.Sender{"ntfy": h.sent}, m, log)
	h.ob.Now = func() time.Time { return h.now }
	if err := db.EnsurePartitions(ctx, pool, h.now); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *outboxEnv) insert(kind, window string) uuid.UUID {
	h.t.Helper()
	return h.insertAs("claude", kind, window)
}

func (h *outboxEnv) insertAs(agent, kind, window string) uuid.UUID {
	h.t.Helper()
	id, ins, err := h.ing.Insert(h.ctx, events.Incoming{ProjectID: h.pid, TS: h.now, Kind: kind, Agent: agent, Window: window, Summary: kind})
	if err != nil || !ins {
		h.t.Fatalf("insert %s: %v %v", kind, ins, err)
	}
	h.queued(id)
	return id
}

// queued puts the event's outbox rows on the env's clock.
func (h *outboxEnv) queued(id uuid.UUID) {
	h.t.Helper()
	if _, err := h.pool.Exec(h.ctx, "update events_outbox set next_at = $2 where event_id = $1", id, h.now); err != nil {
		h.t.Fatal(err)
	}
}

// pass runs the outbox at the env's clock.
func (h *outboxEnv) pass(at time.Time) {
	h.t.Helper()
	h.now = at
	if _, err := h.ob.Once(h.ctx); err != nil {
		h.t.Fatal(err)
	}
}

func (h *outboxEnv) delivered(id uuid.UUID) string {
	var d map[string]string
	_ = h.pool.QueryRow(h.ctx, "select delivered from events where id = $1", id).Scan(&d)
	return d["ntfy"]
}

func (h *outboxEnv) outbox(id uuid.UUID) (attempts int, next time.Time, ok bool) {
	err := h.pool.QueryRow(h.ctx, "select attempts, next_at from events_outbox where event_id = $1", id).Scan(&attempts, &next)
	return attempts, next, err == nil
}

// TestAgentReportSentImmediately (DECISIONS I-2753): an agent report goes out
// immediately even when a fresh meter sample shows an active session.
func TestAgentReportSentImmediately(t *testing.T) {
	h := newOutboxEnv(t)
	start := h.now
	if _, err := h.pool.Exec(h.ctx, `insert into meter_samples (ts, project_id, state, class, tmux_clients, ssh_sessions) values ($1, $2, 'running', 'large', 1, 1)`, start, h.pid); err != nil {
		t.Fatal(err)
	}
	done := h.insert("agent_done", "main")
	msg := h.insert("agent_message", "main")
	h.pass(start.Add(time.Second))
	if len(h.sent.sent) != 2 {
		t.Fatalf("sent %d, want 2", len(h.sent.sent))
	}
	if got := h.delivered(done); got == "" {
		t.Fatalf("agent_done not marked delivered")
	}
	if got := h.delivered(msg); got == "" {
		t.Fatalf("agent_message not marked delivered")
	}
}

// TestAPermissionPromptNotifiesNobody (I-1744): a `needs_input` is stored,
// and no channel hears of it.
func TestAPermissionPromptNotifiesNobody(t *testing.T) {
	h := newOutboxEnv(t)
	start := h.now
	prompt := h.insert("needs_input", "main")
	var rows int
	if err := h.pool.QueryRow(h.ctx, "select count(*) from events_outbox where event_id = $1", prompt).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("%d outbox rows for a permission prompt, want none", rows)
	}
	h.pass(start.Add(time.Second))
	if len(h.sent.sent) != 0 {
		t.Fatalf("sent %v, want nothing", h.sent.sent)
	}
	if got := h.delivered(prompt); got != "" {
		t.Fatalf("delivered %q, want nothing recorded: no notification was due", got)
	}
}

// TestAPromptQueuedBeforeI1744IsDropped: a row an older api queued for a
// permission prompt is removed on its first pick, never sent, and leaves
// no delivery line on the event.
func TestAPromptQueuedBeforeI1744IsDropped(t *testing.T) {
	h := newOutboxEnv(t)
	start := h.now
	prompt := h.insert("needs_input", "main")
	if _, err := h.pool.Exec(h.ctx, "insert into events_outbox (event_id, channel, next_at) values ($1, 'ntfy', $2)", prompt, start); err != nil {
		t.Fatal(err)
	}
	if _, err := h.pool.Exec(h.ctx, `update events set delivered = '{"ntfy": "error: 502"}' where id = $1`, prompt); err != nil {
		t.Fatal(err)
	}
	h.pass(start.Add(time.Second))
	if len(h.sent.sent) != 0 {
		t.Fatalf("sent %v, want the old row dropped", h.sent.sent)
	}
	if got := h.delivered(prompt); got != "" {
		t.Fatalf("delivered %q, want no delivery line", got)
	}
	if _, _, ok := h.outbox(prompt); ok {
		t.Fatal("the old row is still in the outbox")
	}
}

// TestQuestionAnsweredBeforeSendIsDropped: a question already answered in the
// terminal before its first send is dropped with "dropped: resolved", while a
// pending question goes out.
func TestQuestionAnsweredBeforeSendIsDropped(t *testing.T) {
	h := newOutboxEnv(t)
	start := h.now
	qid, eid := store.NewID(), store.NewID()
	answered, aeid := store.NewID(), store.NewID()
	for _, q := range []struct{ q, e uuid.UUID }{{qid, eid}, {answered, aeid}} {
		if _, err := h.pool.Exec(h.ctx, `insert into questions (id, project_id, guest_id, event_id, agent, text, options, state, expires_at, created_at) values ($1, $2, $3, $4, 'claude', 'ok?', '{}', 'pending', $5, $6)`,
			q.q, h.pid, store.NewID(), q.e, start.Add(time.Hour), start); err != nil {
			t.Fatal(err)
		}
		if _, _, err := h.ing.Insert(h.ctx, events.Incoming{ID: q.e, ProjectID: h.pid, TS: start, Kind: "agent_question", Agent: "claude", Summary: "ok?"}); err != nil {
			t.Fatal(err)
		}
		h.queued(q.e)
	}
	if _, err := h.pool.Exec(h.ctx, "update questions set state = 'answered', answered_via = 'terminal' where id = $1", answered); err != nil {
		t.Fatal(err)
	}
	h.pass(start.Add(time.Second))
	if len(h.sent.sent) != 1 || h.sent.sent[0].EventID != eid {
		t.Fatalf("sent %v, want the pending question alone", h.sent.sent)
	}
	if h.delivered(aeid) != notify.DeliveredDropped {
		t.Fatalf("question answered before its send: %q, want dropped", h.delivered(aeid))
	}
	if got := testutil.ToFloat64(h.m.NotifyTotal.WithLabelValues("ntfy", "dropped")); got != 1 {
		t.Fatalf("dropped counted %v, want 1", got)
	}
	var rows int
	_ = h.pool.QueryRow(h.ctx, "select count(*) from events_outbox").Scan(&rows)
	if rows != 0 {
		t.Fatalf("%d outbox rows left", rows)
	}
}

// TestQuestionClosedWhileQueuedOnItsLane: the "is it over" check reads the
// question at send time. A question row picked while pending that waits on
// its lane behind a slower send, and whose question closes meanwhile, is
// dropped, not sent with answer buttons.
func TestQuestionClosedWhileQueuedOnItsLane(t *testing.T) {
	h := newOutboxEnv(t)
	start := h.now
	qid, eid := store.NewID(), store.NewID()
	if _, err := h.pool.Exec(h.ctx, `insert into questions (id, project_id, guest_id, event_id, agent, text, options, state, expires_at, created_at) values ($1, $2, $3, $4, 'claude', 'ok?', '{}', 'pending', $5, $6)`,
		qid, h.pid, store.NewID(), eid, start.Add(time.Hour), start); err != nil {
		t.Fatal(err)
	}
	first := h.insert("agent_done", "main")
	h.now = start.Add(time.Millisecond)
	if _, _, err := h.ing.Insert(h.ctx, events.Incoming{ID: eid, ProjectID: h.pid, TS: h.now, Kind: "agent_question", Agent: "claude", Summary: "ok?"}); err != nil {
		t.Fatal(err)
	}
	h.queued(eid)
	h.ob = notify.New(h.pool, map[string]notify.Sender{"ntfy": notify.SenderFunc(func(ctx context.Context, m notify.Message) error {
		if m.EventID == first {
			if _, err := h.pool.Exec(ctx, "update questions set state = 'answered', answered_via = 'terminal' where id = $1", qid); err != nil {
				return err
			}
		}
		return h.sent.Send(ctx, m)
	})}, h.m, slog.New(slog.DiscardHandler))
	h.ob.Now = func() time.Time { return h.now }
	h.pass(start.Add(time.Second))
	if len(h.sent.sent) != 1 || h.sent.sent[0].EventID != first {
		t.Fatalf("sent %d, want only the done report", len(h.sent.sent))
	}
	if got := h.delivered(eid); got != notify.DeliveredDropped {
		t.Fatalf("question %q, want dropped", got)
	}
}

// TestSlowLaneKeepsLagAtZero (I-691): rows waiting on a lane behind slow
// sends to one user's server are not due, so the lag that pages stays 0
// while the lane works through them, and grows for an unpicked due row.
func TestSlowLaneKeepsLagAtZero(t *testing.T) {
	h := newOutboxEnv(t)
	start := h.now
	for i := 0; i < 5; i++ {
		h.insert("agent_done", "main")
	}
	var lags []float64
	h.ob = notify.New(h.pool, map[string]notify.Sender{"ntfy": notify.SenderFunc(func(ctx context.Context, m notify.Message) error {
		h.now = h.now.Add(40 * time.Second) // a slow server
		h.ob.Gauges(ctx)
		lags = append(lags, testutil.ToFloat64(h.m.OutboxLagSeconds))
		return h.sent.Send(ctx, m)
	})}, h.m, slog.New(slog.DiscardHandler))
	h.ob.Now = func() time.Time { return h.now }
	h.pass(start.Add(time.Second))
	if len(h.sent.sent) != 5 {
		t.Fatalf("sent %d, want 5", len(h.sent.sent))
	}
	for i, lag := range lags {
		if lag != 0 {
			t.Fatalf("send %d: lag %v while the rows wait on a working lane", i, lag)
		}
	}
	_, next, _ := h.outbox(h.insertAs("", "snapshot_failed", ""))
	h.now = next.Add(7 * time.Minute)
	h.ob.Gauges(h.ctx)
	if lag := testutil.ToFloat64(h.m.OutboxLagSeconds); lag < 400 {
		t.Fatalf("due row 7m old gave lag %v, want >= 400", lag)
	}
}
