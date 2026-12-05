package events_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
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
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

func TestMain(m *testing.M) { os.Exit(testdb.Run(m)) }

// seedOn makes a user and a running project placed on a host, and returns
// the project, guest and host ids.
func seedOn(t *testing.T, pool *db.Pool) (uuid.UUID, uuid.UUID, uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	uid, pid, gid, hid := store.NewID(), store.NewID(), store.NewID(), store.NewID()
	if _, err := pool.Exec(ctx, "insert into hosts (id, name, state) values ($1, $2, 'ready')", hid, "h-"+hid.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "insert into users (id, handle, email, ntfy_url, notify_email) values ($1, $2, 'e@example.com', 'https://ntfy.example/t', true)", uid, "u"+uid.String()[24:]); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "insert into projects (id, user_id, name, slug, class, state, volume_bytes, guest_id, guest_ip, host_id) values ($1, $2, 'todo', 'todo', 'large', 'running', 1, $3, '10.64.4.9', $4)", pid, uid, gid, hid); err != nil {
		t.Fatal(err)
	}
	return pid, gid, hid
}

func TestDedupeOutboxAndRateCap(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(os.Stderr, nil)))
	pid, gid, host := seedOn(t, pool)
	now := time.Now()
	// Two errors within a minute collapse to one event with both
	// summaries.
	id1, ins1, err := ing.Insert(ctx, events.Incoming{ProjectID: pid, TS: now, Kind: "error", Agent: "claude", Summary: "ran tests"})
	if err != nil || !ins1 {
		t.Fatal(err)
	}
	id2, ins2, err := ing.Insert(ctx, events.Incoming{ProjectID: pid, TS: now.Add(20 * time.Second), Kind: "error", Agent: "claude", Summary: "3 failures fixed"})
	if err != nil || ins2 || id2 != id1 {
		t.Fatalf("second within window: inserted=%v id=%s (first %s) err=%v", ins2, id2, id1, err)
	}
	var summary string
	var n int
	_ = pool.QueryRow(ctx, "select summary from events where id = $1", id1).Scan(&summary)
	if summary != "ran tests\n3 failures fixed" {
		t.Fatalf("merged summary %q", summary)
	}
	_ = pool.QueryRow(ctx, "select count(*) from events_outbox where event_id = $1", id1).Scan(&n)
	if n != 2 {
		t.Fatalf("outbox rows %d", n)
	}
	// A different kind is its own event; a repeat past the window too.
	if _, ins, _ := ing.Insert(ctx, events.Incoming{ProjectID: pid, TS: now.Add(30 * time.Second), Kind: "agent_done", Agent: "claude", Summary: "?"}); !ins {
		t.Fatal("different kind collapsed")
	}
	if _, ins, _ := ing.Insert(ctx, events.Incoming{ProjectID: pid, TS: now.Add(2 * time.Minute), Kind: "error", Agent: "claude", Summary: "later"}); !ins {
		t.Fatal("event past the window collapsed")
	}
	// A permission prompt is stored and collapsed the same way, and
	// queues no notification (DECISIONS I-1744).
	p1, pins1, err := ing.Insert(ctx, events.Incoming{ProjectID: pid, TS: now.Add(3 * time.Minute), Kind: "needs_input", Agent: "claude", Summary: "Allow Bash?"})
	if err != nil || !pins1 {
		t.Fatal(err)
	}
	if p2, pins2, _ := ing.Insert(ctx, events.Incoming{ProjectID: pid, TS: now.Add(3*time.Minute + 20*time.Second), Kind: "needs_input", Agent: "claude", Summary: "Allow Write?"}); pins2 || p2 != p1 {
		t.Fatalf("second prompt within window: inserted=%v id=%s (first %s)", pins2, p2, p1)
	}
	_ = pool.QueryRow(ctx, "select count(*) from events_outbox where event_id = $1", p1).Scan(&n)
	if n != 0 {
		t.Fatalf("permission prompt queued %d notifications, want none", n)
	}
	// The hostd event path: same event id twice is one row; a state change
	// updates the project when no op is open.
	ev := &hostdv1.Event{EventId: "ev-1", Ts: now.Unix(), Ev: &hostdv1.Event_AgentEvent{AgentEvent: &hostdv1.AgentEvent{GuestId: gid.String(), Agent: "codex", Kind: "error", Summary: "exit 1"}}}
	first := ing.OnEvent(ctx, host, ev)
	second := ing.OnEvent(ctx, host, ev)
	if !first || !second {
		t.Fatal("events not acked")
	}
	_ = pool.QueryRow(ctx, "select count(*) from events where host_event_id = 'ev-1'").Scan(&n)
	if n != 1 {
		t.Fatalf("duplicate host event stored %d times", n)
	}
	st := &hostdv1.Event{EventId: "ev-2", Ts: now.Unix(), Ev: &hostdv1.Event_GuestStateChanged{GuestStateChanged: &hostdv1.GuestStateChanged{GuestId: gid.String(), State: "stopped", Reason: "hypervisor exited"}}}
	ing.OnEvent(ctx, host, st)
	p, _ := store.GetProject(ctx, pool, pid)
	if p.State != "stopped" {
		t.Fatalf("state after host event: %s", p.State)
	}
	// Two state changes in the same second both land (no dedupe on them).
	st2 := &hostdv1.Event{EventId: "ev-3", Ts: now.Unix(), Ev: &hostdv1.Event_GuestStateChanged{GuestStateChanged: &hostdv1.GuestStateChanged{GuestId: gid.String(), State: "running"}}}
	ing.OnEvent(ctx, host, st2)
	_ = pool.QueryRow(ctx, "select count(*) from events where kind = 'guest_state_changed'").Scan(&n)
	if n != 2 {
		t.Fatalf("state change events %d", n)
	}
	// A guest that dies after a failed config build shows why it died,
	// not the build's old error.
	_, _ = pool.Exec(ctx, "update projects set last_error = 'build_failed: nixpkgs has no package \"x\"' where id = $1", pid)
	st3 := &hostdv1.Event{EventId: "ev-3b", Ts: now.Unix(), Ev: &hostdv1.Event_GuestStateChanged{GuestStateChanged: &hostdv1.GuestStateChanged{GuestId: gid.String(), State: "error", Reason: "hypervisor exited 0"}}}
	ing.OnEvent(ctx, host, st3)
	p, _ = store.GetProject(ctx, pool, pid)
	if p.State != "error" || p.LastError == nil || *p.LastError != "internal: the environment stopped unexpectedly (hypervisor exited 0)" {
		t.Fatalf("after a guest error: state %s, last_error %v", p.State, derefStr(p.LastError))
	}
	// snapshot_done inserts a row once.
	blob := p.UserID.String() + "/" + pid.String() + "/1.img.zst"
	sd := &hostdv1.Event{EventId: "ev-4", Ts: now.Unix(), Ev: &hostdv1.Event_SnapshotDone{SnapshotDone: &hostdv1.SnapshotDone{GuestId: gid.String(), BlobPath: blob, Bytes: 5}}}
	ing.OnEvent(ctx, host, sd)
	ing.OnEvent(ctx, host, sd)
	_ = pool.QueryRow(ctx, "select count(*) from snapshots where blob_path = $1", blob).Scan(&n)
	if n != 1 {
		t.Fatalf("snapshot rows %d", n)
	}
	// The edge's HTTP path maps the source ip and dedupes with the vsock path.
	if _, err := ing.FromEdge(ctx, "10.64.4.9", "codex", "error", "exit 1"); err != nil {
		t.Fatal(err)
	}
	_ = pool.QueryRow(ctx, "select count(*) from events where kind = 'error' and agent = 'codex'").Scan(&n)
	if n != 1 {
		t.Fatalf("http path duplicated the event: %d", n)
	}
	if _, err := ing.FromEdge(ctx, "10.64.9.9", "codex", "error", "x"); err == nil {
		t.Fatal("unknown source ip accepted")
	}
	// Rate cap: past 30 notified events in an hour, one digest and no more
	// deliveries. The worker runs between inserts, as in production, so a
	// sent row is gone from the outbox before the next event is counted
	// (DECISIONS I-691: counting outbox rows, the cap never fired).
	ob := sendAll(pool)
	if _, err := ob.Once(ctx); err != nil {
		t.Fatal(err)
	}
	_, _ = pool.Exec(ctx, "delete from events where project_id = $1 and kind <> 'guest_state_changed'", pid) // start the hour empty
	base := now.Add(10 * time.Minute)
	for i := 0; i < 40; i++ {
		ts := base.Add(time.Duration(i) * 61 * time.Second)
		ing.SetNow(func() time.Time { return ts })
		if _, _, err := ing.Insert(ctx, events.Incoming{ProjectID: pid, TS: ts, Kind: "error", Agent: "pi", Summary: fmt.Sprint("loop ", i)}); err != nil {
			t.Fatal(err)
		}
		if _, err := ob.Once(ctx); err != nil {
			t.Fatal(err)
		}
	}
	ing.SetNow(time.Now)
	var sent, paused int
	var pausedSummary string
	_ = pool.QueryRow(ctx, "select count(*) from events where agent = 'pi' and delivered <> '{}'").Scan(&sent)
	_ = pool.QueryRow(ctx, "select count(*), max(summary) from events where kind = 'notifications_paused'").Scan(&paused, &pausedSummary)
	if paused != 1 {
		t.Fatalf("digest events %d", paused)
	}
	if sent != events.RatePerHour {
		t.Fatalf("%d events sent past a cap of %d", sent, events.RatePerHour)
	}
	// The first counted event is the first of the loop; the cap lifts an
	// hour after it.
	if want := base.Add(time.Hour).UTC().Format("15:04 UTC"); pausedSummary != "30 notifications in the last hour. Paused until "+want+"." {
		t.Fatalf("pause summary %q, want it to name %s", pausedSummary, want)
	}
	_ = pool.QueryRow(ctx, "select count(*) from events where agent = 'pi'").Scan(&n)
	if n != 40 {
		t.Fatalf("capped events were dropped: %d stored", n)
	}
	// Clock skew over five minutes is replaced and recorded.
	id, _, _ := ing.Insert(ctx, events.Incoming{ProjectID: pid, TS: now.Add(-time.Hour), Kind: "error", Agent: "gemini", Summary: "old clock"})
	var skew *int
	var ts time.Time
	_ = pool.QueryRow(ctx, "select ts, skew_seconds from events where id = $1", id).Scan(&ts, &skew)
	if skew == nil || *skew < 3500 || time.Since(ts) > time.Minute {
		t.Fatalf("skew handling: ts=%v skew=%v", ts, skew)
	}
}

// An operator's SSH login on a host becomes exactly one audit_log row,
// keyed by the certificate's key id, however often the host re-sends the
// event (I-140; 14 §5 "every operator SSH login to a host").
func TestOperatorLoginWritesOneAuditRow(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(os.Stderr, nil)))
	hostID := store.NewID()
	ev := &hostdv1.Event{EventId: store.NewID().String(), Ts: time.Now().Unix(), Ev: &hostdv1.Event_OperatorLogin{OperatorLogin: &hostdv1.OperatorLogin{PamType: "open_session", UserPresent: true, KeyId: "operator:alice", Serial: 42, KeyFingerprint: "SHA256:abc"}}}
	first := ing.OnEvent(ctx, hostID, ev)
	resent := ing.OnEvent(ctx, hostID, ev) // the host re-sends when an ack is lost
	if !first || !resent {
		t.Fatalf("operator login acked: first %v, re-sent %v", first, resent)
	}
	var n int
	var actor, target string
	var detail map[string]any
	if err := pool.QueryRow(ctx, "select count(*) from audit_log where action = 'operator_login'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows %d %v", n, err)
	}
	if err := pool.QueryRow(ctx, "select actor, target, detail from audit_log where action = 'operator_login'").Scan(&actor, &target, &detail); err != nil {
		t.Fatal(err)
	}
	if actor != "operator:alice" || target != hostID.String() || detail["serial"] != float64(42) || detail["key_id"] != "operator:alice" || detail["host_event_id"] != ev.EventId {
		t.Fatalf("row %s %s %v", actor, target, detail)
	}
	// A plain key (the bootstrap key) is identified by its fingerprint.
	ev2 := &hostdv1.Event{EventId: store.NewID().String(), Ts: time.Now().Unix(), Ev: &hostdv1.Event_OperatorLogin{OperatorLogin: &hostdv1.OperatorLogin{PamType: "open_session", UserPresent: true, KeyFingerprint: "SHA256:boot"}}}
	if !ing.OnEvent(ctx, hostID, ev2) {
		t.Fatal("second login not acked")
	}
	if err := pool.QueryRow(ctx, "select actor from audit_log where detail->>'host_event_id' = $1", ev2.EventId).Scan(&actor); err != nil || actor != "operator:key:SHA256:boot" {
		t.Fatalf("plain-key actor %q %v", actor, err)
	}
}

// sendAll is an outbox whose senders always succeed.
func sendAll(pool *db.Pool) *notify.Outbox {
	ok := notify.SenderFunc(func(context.Context, notify.Message) error { return nil })
	return notify.New(pool, map[string]notify.Sender{"email": ok, "ntfy": ok}, metrics.NewNop(), slog.New(slog.DiscardHandler))
}

func derefStr(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

// TestAgentMessagesAreNotCollapsedAndShareTheCap: repose-notify messages
// (DECISIONS I-244) are one event each, even within the dedupe window, and
// count against the project's notification cap like any other event.
func TestAgentMessagesAreNotCollapsedAndShareTheCap(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(os.Stderr, nil)))
	pid, gid, host := seedOn(t, pool)
	now := time.Now()
	for i := 0; i < 3; i++ {
		ev := &hostdv1.Event{EventId: fmt.Sprint("msg-", i), Ts: now.Unix(), Ev: &hostdv1.Event_AgentEvent{AgentEvent: &hostdv1.AgentEvent{GuestId: gid.String(), Agent: "shell", Kind: "agent_message", Summary: fmt.Sprint("step ", i)}}}
		if !ing.OnEvent(ctx, host, ev) {
			t.Fatal("not acked")
		}
	}
	var n int
	_ = pool.QueryRow(ctx, "select count(*) from events where kind = 'agent_message' and project_id = $1", pid).Scan(&n)
	if n != 3 {
		t.Fatalf("three messages in a second became %d events", n)
	}
	_ = pool.QueryRow(ctx, "select count(distinct event_id) from events_outbox").Scan(&n)
	if n != 3 {
		t.Fatalf("outbox events %d, want 3", n)
	}
	ob := sendAll(pool)
	for i := 3; i < 40; i++ {
		if _, err := ob.Once(ctx); err != nil {
			t.Fatal(err)
		}
		if _, _, err := ing.Insert(ctx, events.Incoming{ProjectID: pid, TS: now, Kind: "agent_message", Agent: "shell", Summary: fmt.Sprint("step ", i)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ob.Once(ctx); err != nil {
		t.Fatal(err)
	}
	var sent, paused int
	_ = pool.QueryRow(ctx, "select count(*) from events where kind = 'agent_message' and delivered <> '{}'").Scan(&sent)
	_ = pool.QueryRow(ctx, "select count(*) from events where kind = 'notifications_paused' and delivered <> '{}'").Scan(&paused)
	if sent != events.RatePerHour || paused != 1 {
		t.Fatalf("past the cap: %d messages sent, %d pause notices sent", sent, paused)
	}
	_ = pool.QueryRow(ctx, "select count(*) from events where kind = 'agent_message'").Scan(&n)
	if n != 40 {
		t.Fatalf("capped messages were dropped: %d stored", n)
	}
}

// A guest names only guest kinds and guest agents: a platform kind from the
// edge is refused, one over vsock is stored as an error with no outbox row
// worded as a platform notice, and notifications_paused (which skips the
// dedupe and the cap) is never reachable from a guest.
func TestGuestCannotSendPlatformKinds(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(os.Stderr, nil)))
	pid, gid, host := seedOn(t, pool)
	now := time.Now()
	for _, kind := range []string{"billing_stopped", "abuse_stopped", "notifications_paused", "destroy_failed", "stop_failed", "temp_destroyed", "agent_question", "welcome", "guest_state_changed"} {
		if _, err := ing.FromEdge(ctx, "10.64.4.9", "claude", kind, "x"); !errors.Is(err, events.ErrNotGuestKind) {
			t.Errorf("edge %s: %v, want ErrNotGuestKind", kind, err)
		}
	}
	for i := 0; i < 60; i++ {
		ev := &hostdv1.Event{EventId: fmt.Sprint("plat-", i), Ts: now.Unix(), Ev: &hostdv1.Event_AgentEvent{AgentEvent: &hostdv1.AgentEvent{GuestId: gid.String(), Agent: "claude\r\nBcc: x", Kind: "notifications_paused", Summary: "x"}}}
		if !ing.OnEvent(ctx, host, ev) {
			t.Fatal("not acked")
		}
	}
	var n int
	_ = pool.QueryRow(ctx, "select count(*) from events where project_id = $1 and kind <> 'error' and source <> 'api'", pid).Scan(&n)
	if n != 0 {
		t.Fatalf("%d guest events stored with a non-guest kind", n)
	}
	// The 60 collapse into one error event (dedupe applies), which has no
	// agent because the name was not one guestd sends.
	var agents []string
	rows, _ := pool.Query(ctx, "select coalesce(agent, '') from events where project_id = $1 and kind = 'error'", pid)
	for rows.Next() {
		var a string
		_ = rows.Scan(&a)
		agents = append(agents, a)
	}
	rows.Close()
	if len(agents) != 1 || agents[0] != "" {
		t.Fatalf("error events %q, want one with no agent", agents)
	}
	_ = pool.QueryRow(ctx, "select count(*) from events_outbox o join events e on e.id = o.event_id where e.project_id = $1", pid).Scan(&n)
	if n != 2 {
		t.Fatalf("outbox rows %d, want 2 (one event, two channels)", n)
	}
	if got := events.GuestAgent("codex"); got != "codex" {
		t.Fatalf("GuestAgent(codex) = %q", got)
	}
}

// TestHostReportsCountOnlyForItsOwnGuests: a host reporting a guest of a
// project placed on another host changes nothing (state, agent events,
// snapshots, questions), and the drop is counted.
func TestHostReportsCountOnlyForItsOwnGuests(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	m := metrics.NewNop()
	ing := events.New(pool, m, slog.New(slog.NewTextHandler(io.Discard, nil)))
	pid, gid, _ := seedOn(t, pool)
	other := store.NewID()
	p, _ := store.GetProject(ctx, pool, pid)
	now := time.Now()
	for i, ev := range []*hostdv1.Event{
		{Ev: &hostdv1.Event_GuestStateChanged{GuestStateChanged: &hostdv1.GuestStateChanged{GuestId: gid.String(), State: "error"}}},
		{Ev: &hostdv1.Event_AgentEvent{AgentEvent: &hostdv1.AgentEvent{GuestId: gid.String(), Agent: "claude", Kind: "needs_input", Summary: "spoof"}}},
		{Ev: &hostdv1.Event_SnapshotDone{SnapshotDone: &hostdv1.SnapshotDone{GuestId: gid.String(), BlobPath: p.UserID.String() + "/" + pid.String() + "/x.img.zst", Bytes: 1}}},
	} {
		ev.EventId, ev.Ts = fmt.Sprintf("foreign-%d", i), now.Unix()
		if !ing.OnEvent(ctx, other, ev) {
			t.Fatalf("event %d not acked", i)
		}
	}
	var n int
	_ = pool.QueryRow(ctx, "select (select count(*) from events where project_id = $1) + (select count(*) from snapshots where project_id = $1)", pid).Scan(&n)
	p2, _ := store.GetProject(ctx, pool, pid)
	if n != 0 || p2.State != "running" {
		t.Fatalf("foreign host changed the project: %d rows, state %s", n, p2.State)
	}
	if got := testutil.ToFloat64(m.HostReportsRefused.WithLabelValues("foreign_guest")); got != 3 {
		t.Fatalf("foreign_guest refusals %v", got)
	}
}

// TestGuestKindsTextAndCaps: a guest-raised event cannot carry a platform
// kind, text with a NUL is stored cleaned, a snapshot outside the
// project's prefix is refused, and past the hourly cap nothing is stored.
func TestGuestKindsTextAndCaps(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	m := metrics.NewNop()
	ing := events.New(pool, m, slog.New(slog.NewTextHandler(io.Discard, nil)))
	pid, gid, host := seedOn(t, pool)
	now := time.Now()
	agentEv := func(id, kind, agent, summary string) *hostdv1.Event {
		return &hostdv1.Event{EventId: id, Ts: now.Unix(), Ev: &hostdv1.Event_AgentEvent{AgentEvent: &hostdv1.AgentEvent{GuestId: gid.String(), Agent: agent, Kind: kind, Summary: summary, TmuxWindow: strings.Repeat("w", 1000)}}}
	}
	if !ing.OnEvent(ctx, host, agentEv("k1", "billing_stopped", "claude", "pay up")) {
		t.Fatal("not acked")
	}
	if !ing.OnEvent(ctx, host, agentEv("k2", "agent_message", "sh\x00ell", "hi\x00there")) {
		t.Fatal("NUL text not acked")
	}
	var kind, agent, window, summary string
	_ = pool.QueryRow(ctx, "select kind from events where host_event_id = 'k1'").Scan(&kind)
	if kind != "error" {
		t.Fatalf("platform kind from a guest stored as %q", kind)
	}
	if err := pool.QueryRow(ctx, "select agent, tmux_window, summary from events where host_event_id = 'k2'").Scan(&agent, &window, &summary); err != nil {
		t.Fatal(err)
	}
	if agent != "shell" || summary != "hithere" || len(window) != events.MaxWindow {
		t.Fatalf("stored %q %d-byte window %q", agent, len(window), summary)
	}

	bad := &hostdv1.Event{EventId: "snap-bad", Ts: now.Unix(), Ev: &hostdv1.Event_SnapshotDone{SnapshotDone: &hostdv1.SnapshotDone{GuestId: gid.String(), BlobPath: store.NewID().String() + "/" + store.NewID().String() + "/x.img.zst"}}}
	ing.OnEvent(ctx, host, bad)
	var n int
	_ = pool.QueryRow(ctx, "select count(*) from snapshots where project_id = $1", pid).Scan(&n)
	if n != 0 || testutil.ToFloat64(m.HostReportsRefused.WithLabelValues("bad_snapshot")) != 1 {
		t.Fatalf("snapshot outside the prefix: %d rows", n)
	}

	if _, err := pool.Exec(ctx, `insert into events (id, project_id, ts, ts_second, kind, summary, source)
		select gen_random_uuid(), $1, $2, $3, 'agent_message', 'x', 'host' from generate_series(1, $4)`, pid, now, now.Unix(), events.GuestEventsPerHour); err != nil {
		t.Fatal(err)
	}
	ing.OnEvent(ctx, host, agentEv("k3", "agent_message", "shell", "one too many"))
	_ = pool.QueryRow(ctx, "select count(*) from events where host_event_id = 'k3'").Scan(&n)
	if n != 0 || testutil.ToFloat64(m.HostReportsRefused.WithLabelValues("project_cap")) != 1 {
		t.Fatalf("past the cap: stored %d", n)
	}
}

// TestHostWarningKindsAreAFixedSet: kinds outside the known set share one
// series, and the logged detail is one capped line.
func TestHostWarningKindsAreAFixedSet(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	m := metrics.NewNop()
	var logBuf strings.Builder
	ing := events.New(pool, m, slog.New(slog.NewTextHandler(&logBuf, nil)))
	for i := 0; i < 500; i++ {
		ing.OnEvent(ctx, store.NewID(), &hostdv1.Event{EventId: fmt.Sprintf("w%d", i), Ev: &hostdv1.Event_HostWarning{HostWarning: &hostdv1.HostWarning{Kind: fmt.Sprintf("kind-%d", i), Detail: "line one\nline two" + strings.Repeat("x", 5000)}}})
	}
	ing.OnEvent(ctx, store.NewID(), &hostdv1.Event{EventId: "w-pool", Ev: &hostdv1.Event_HostWarning{HostWarning: &hostdv1.HostWarning{Kind: "pool_high", Detail: "91% of the thin pool is used"}}})
	// herdr_down is a guest kind of its own (I-507), not "other".
	ing.OnEvent(ctx, store.NewID(), &hostdv1.Event{EventId: "w-herdr", Ev: &hostdv1.Event_HostWarning{HostWarning: &hostdv1.HostWarning{Kind: "herdr_down", Detail: "guest 0192"}}})
	if n := testutil.CollectAndCount(m.HostWarningsTotal); n != 3 {
		t.Fatalf("%d warning series, want 3 (other, pool_high, herdr_down)", n)
	}
	if got := testutil.ToFloat64(m.HostWarningsTotal.WithLabelValues("herdr_down")); got != 1 {
		t.Fatalf("herdr_down %v", got)
	}
	if got := testutil.ToFloat64(m.HostWarningsTotal.WithLabelValues("other")); got != 500 {
		t.Fatalf("other %v", got)
	}
	for _, line := range strings.Split(logBuf.String(), "\n") {
		if len(line) > events.MaxWarningDetail+300 {
			t.Fatalf("log line of %d bytes", len(line))
		}
	}
}

// TestEdgeHookPathSharesTheGuestCap: events over the edge's hook path
// count toward the same hourly cap as the vsock path, and past it the
// edge path stores nothing either.
func TestEdgeHookPathSharesTheGuestCap(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	m := metrics.NewNop()
	ing := events.New(pool, m, slog.New(slog.NewTextHandler(io.Discard, nil)))
	pid, gid, host := seedOn(t, pool)
	now := time.Now()
	half := events.GuestEventsPerHour / 2
	for _, src := range []string{"host", "http"} {
		if _, err := pool.Exec(ctx, `insert into events (id, project_id, ts, ts_second, kind, summary, source)
			select gen_random_uuid(), $1, $2, $3, 'agent_message', 'x', $5 from generate_series(1, $4)`, pid, now, now.Unix(), half, src); err != nil {
			t.Fatal(err)
		}
	}
	count := func() int {
		var n int
		_ = pool.QueryRow(ctx, "select count(*) from events where project_id = $1", pid).Scan(&n)
		return n
	}
	before := count()
	id, err := ing.FromEdge(ctx, "10.64.4.9", "codex", "completed", "over the cap")
	if err != nil || id != uuid.Nil || count() != before {
		t.Fatalf("edge event past the cap: id %s, err %v, rows %d -> %d", id, err, before, count())
	}
	ev := &hostdv1.Event{EventId: "vsock-over", Ts: now.Unix(), Ev: &hostdv1.Event_AgentEvent{AgentEvent: &hostdv1.AgentEvent{GuestId: gid.String(), Agent: "codex", Kind: "completed", Summary: "x"}}}
	if !ing.OnEvent(ctx, host, ev) || count() != before {
		t.Fatalf("vsock event past a cap reached half over the edge: rows %d -> %d", before, count())
	}
	if got := testutil.ToFloat64(m.HostReportsRefused.WithLabelValues("project_cap")); got != 2 {
		t.Fatalf("project_cap refusals %v, want 2", got)
	}
}

// TestTurnEndsNotifyNobodyAndDoneDoes (DECISIONS I-688): a completed
// turn end is stored, still collapses with a repeat, and queues no
// delivery; agent_done from a guest is accepted, queues one row per
// channel and is never collapsed. TestDoneReportsShareTheCap covers its
// share of the
// hourly cap.
func TestTurnEndsNotifyNobodyAndDoneDoes(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	pid, gid, host := seedOn(t, pool)
	now := time.Now()
	ev := func(id, kind, summary string) *hostdv1.Event {
		return &hostdv1.Event{EventId: id, Ts: now.Unix(), Ev: &hostdv1.Event_AgentEvent{AgentEvent: &hostdv1.AgentEvent{GuestId: gid.String(), Agent: "claude", Kind: kind, Summary: summary, TmuxWindow: "main"}}}
	}
	if !ing.OnEvent(ctx, host, ev("c1", "completed", "turn one")) || !ing.OnEvent(ctx, host, ev("c2", "completed", "turn two")) {
		t.Fatal("completed not acked")
	}
	var n int
	_ = pool.QueryRow(ctx, "select count(*) from events where project_id = $1 and kind = 'completed'", pid).Scan(&n)
	if n != 1 {
		t.Fatalf("two turn ends in a second are %d events, want 1 (dedupe)", n)
	}
	_ = pool.QueryRow(ctx, "select count(*) from events_outbox").Scan(&n)
	if n != 0 {
		t.Fatalf("a turn end queued %d deliveries", n)
	}
	for i := 0; i < 3; i++ {
		if !ing.OnEvent(ctx, host, ev(fmt.Sprint("d", i), "agent_done", fmt.Sprint("report ", i))) {
			t.Fatal("agent_done not acked")
		}
	}
	_ = pool.QueryRow(ctx, "select count(*) from events where project_id = $1 and kind = 'agent_done' and agent = 'claude' and tmux_window = 'main'", pid).Scan(&n)
	if n != 3 {
		t.Fatalf("three done reports are %d events", n)
	}
	_ = pool.QueryRow(ctx, "select count(*) from events_outbox o join events e on e.id = o.event_id where e.kind = 'agent_done'").Scan(&n)
	if n != 6 {
		t.Fatalf("done reports queued %d rows, want 6 (3 events, 2 channels)", n)
	}
	if _, err := ing.FromEdge(ctx, "10.64.4.9", "codex", "agent_done", "over the edge"); err != nil {
		t.Fatalf("agent_done over the edge: %v", err)
	}
}

// TestBaseUpdatedNotifiesNobodyAndFailureDoes (DECISIONS I-1094): a base
// that reached the machine is recorded as an event and queues no
// delivery on any channel; base_update_failed, which leaves the machine
// on the base it had, queues one row per channel.
func TestBaseUpdatedNotifiesNobodyAndFailureDoes(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	pid, _, _ := seedOn(t, pool)
	if err := ing.Platform(ctx, pid, "base_updated", "Platform base 2026.11.11.1 is running on this machine."); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = pool.QueryRow(ctx, "select count(*) from events where project_id = $1 and kind = 'base_updated'", pid).Scan(&n)
	if n != 1 {
		t.Fatalf("base_updated is %d events, want 1: it stays in `repose events` and on the dashboard", n)
	}
	_ = pool.QueryRow(ctx, "select count(*) from events_outbox").Scan(&n)
	if n != 0 {
		t.Fatalf("base_updated queued %d deliveries, want none", n)
	}
	if err := ing.Platform(ctx, pid, "base_update_failed", "Platform base 2026.11.11.1 did not build with your configuration."); err != nil {
		t.Fatal(err)
	}
	_ = pool.QueryRow(ctx, "select count(*) from events_outbox o join events e on e.id = o.event_id where e.kind = 'base_update_failed'").Scan(&n)
	if n != 2 {
		t.Fatalf("base_update_failed queued %d rows, want 2 (one per channel)", n)
	}
}

// TestDoneReportsShareTheCap (DECISIONS I-688): agent_done counts in the
// hourly cap with agent_message, so a mix of the two past RatePerHour
// sends RatePerHour and one pause notice.
func TestDoneReportsShareTheCap(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	pid, _, _ := seedOn(t, pool)
	now := time.Now()
	ob := sendAll(pool)
	for i := 0; i < 40; i++ {
		kind := "agent_done"
		if i%2 == 1 {
			kind = "agent_message"
		}
		if _, _, err := ing.Insert(ctx, events.Incoming{ProjectID: pid, TS: now, Kind: kind, Agent: "claude", Summary: fmt.Sprint("step ", i)}); err != nil {
			t.Fatal(err)
		}
		if _, err := ob.Once(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var sent, done, paused int
	_ = pool.QueryRow(ctx, "select count(*) from events where kind in ('agent_done', 'agent_message') and delivered <> '{}'").Scan(&sent)
	_ = pool.QueryRow(ctx, "select count(*) from events where kind = 'agent_done' and delivered <> '{}'").Scan(&done)
	_ = pool.QueryRow(ctx, "select count(*) from events where kind = 'notifications_paused' and delivered <> '{}'").Scan(&paused)
	if sent != events.RatePerHour || done != events.RatePerHour/2 || paused != 1 {
		t.Fatalf("past the cap: %d sent (%d done reports), %d pause notices", sent, done, paused)
	}
}

// TestAgentPromptedIsRecordedAndNotifiesNobody (DECISIONS I-1144): a
// `repose say` the machine delivered is an event, so `repose events` and
// the dashboard show that the agent got one, and it queues no delivery
// on any channel. Its summary is the sender; the message itself never
// travels this way, which is why the kind carries no text at all.
func TestAgentPromptedIsRecordedAndNotifiesNobody(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	pid, gid, host := seedOn(t, pool)
	now := time.Now()
	ev := func(id string) *hostdv1.Event {
		return &hostdv1.Event{EventId: id, Ts: now.Unix(), Ev: &hostdv1.Event_AgentEvent{AgentEvent: &hostdv1.AgentEvent{
			GuestId: gid.String(), Agent: "claude", Kind: "agent_prompted", Summary: "heracraft", TmuxWindow: "claude"}}}
	}
	if !ing.OnEvent(ctx, host, ev("p1")) || !ing.OnEvent(ctx, host, ev("p2")) {
		t.Fatal("agent_prompted not acked")
	}
	var n int
	var kinds, summaries []string
	rows, err := pool.Query(ctx, "select kind, summary from events where project_id = $1 and tmux_window = 'claude'", pid)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var k, s string
		if err := rows.Scan(&k, &s); err != nil {
			t.Fatal(err)
		}
		kinds, summaries = append(kinds, k), append(summaries, s)
	}
	rows.Close()
	if len(kinds) != 2 || kinds[0] != "agent_prompted" {
		t.Fatalf("events = %v, want two agent_prompted (they are not deduped)", kinds)
	}
	for _, s := range summaries {
		if s != "heracraft" {
			t.Fatalf("summary = %q, want the sender alone", s)
		}
	}
	_ = pool.QueryRow(ctx, "select count(*) from events_outbox").Scan(&n)
	if n != 0 {
		t.Fatalf("a delivered message queued %d notifications, want 0", n)
	}
}

// TestOOMStopIsNamedOnAnOwnedHost: a machine the kernel stopped when a
// host the user owns ran out of memory (hostd's `stopped` with reason
// `oom_killed`, DECISIONS I-1626) is stopped with a last_error that says
// which host and why, and an oom_stopped event that notifies (I-1632).
// The same reason from a host repose runs changes the state only.
func TestOOMStopIsNamedOnAnOwnedHost(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	stop := func(host uuid.UUID, gid uuid.UUID, id string) {
		t.Helper()
		ev := &hostdv1.Event{EventId: id, Ts: time.Now().Unix(), Ev: &hostdv1.Event_GuestStateChanged{GuestStateChanged: &hostdv1.GuestStateChanged{GuestId: gid.String(), State: "stopped", Reason: events.OOMReason}}}
		if !ing.OnEvent(ctx, host, ev) {
			t.Fatal("oom stop not acked")
		}
	}

	pid, gid, hid := seedOn(t, pool)
	stop(hid, gid, "oom-fleet")
	p, _ := store.GetProject(ctx, pool, pid)
	var n int
	_ = pool.QueryRow(ctx, "select count(*) from events where project_id = $1 and kind = $2", pid, events.OOMStoppedKind).Scan(&n)
	if p.State != "stopped" || p.LastError != nil || n != 0 {
		t.Fatalf("fleet host: state %s, last_error %v, %d oom events; want stopped, none, 0", p.State, derefStr(p.LastError), n)
	}

	// A second database: seedOn's guest address is one per database.
	pool = testdb.Open(t)
	ing = events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	pid, gid, hid = seedOn(t, pool)
	if _, err := pool.Exec(ctx, "update hosts set name = 'mac-mini', owner_account_id = (select user_id from projects where id = $2) where id = $1", hid, pid); err != nil {
		t.Fatal(err)
	}
	stop(hid, gid, "oom-own")
	p, _ = store.GetProject(ctx, pool, pid)
	want := "oom_stopped: stopped: your host mac-mini ran out of memory, so repose stopped todo to keep the others running. `repose start todo` starts it again"
	if p.State != "stopped" || p.LastError == nil || *p.LastError != want {
		t.Fatalf("owned host: state %s, last_error %q, want stopped, %q", p.State, derefStr(p.LastError), want)
	}
	var outbox int
	_ = pool.QueryRow(ctx, "select count(*) from events where project_id = $1 and kind = $2", pid, events.OOMStoppedKind).Scan(&n)
	_ = pool.QueryRow(ctx, "select count(*) from events_outbox o join events e on e.id = o.event_id where e.project_id = $1 and e.kind = $2", pid, events.OOMStoppedKind).Scan(&outbox)
	if n != 1 || outbox == 0 {
		t.Fatalf("oom_stopped events %d, outbox rows %d; want 1 and at least 1", n, outbox)
	}
}

// TestAgentEventKeepsAWindowlessAgentsID (I-1784, rv-web P2-1): an event
// from an agent with no terminal keeps its agent_id, so the dashboard's
// thread can tell two Claude Desktop sessions' replies apart (guestd
// sends such an event with the agent's name as its window, and a window
// agent's with no id); an id in any other shape is not kept.
func TestAgentEventKeepsAWindowlessAgentsID(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(os.Stderr, nil)))
	pid, gid, host := seedOn(t, pool)
	now := time.Now()
	for i, e := range []*hostdv1.AgentEvent{
		{GuestId: gid.String(), Agent: "claude", Kind: "agent_message", Summary: "desk", AgentId: "a0000000000000001"},
		{GuestId: gid.String(), Agent: "claude", TmuxWindow: "claude", Kind: "agent_message", Summary: "desk2", AgentId: "a0000000000000002"},
		{GuestId: gid.String(), Agent: "claude", TmuxWindow: "claude", Kind: "agent_message", Summary: "win"},
		{GuestId: gid.String(), Agent: "claude", Kind: "agent_message", Summary: "odd", AgentId: "501:4100"},
	} {
		if !ing.OnEvent(ctx, host, &hostdv1.Event{EventId: fmt.Sprint("aid-", i), Ts: now.Unix(), Ev: &hostdv1.Event_AgentEvent{AgentEvent: e}}) {
			t.Fatal("not acked")
		}
	}
	evs, err := store.ListEvents(ctx, pool, pid, time.Time{}, 10, "agent_message")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, e := range evs {
		if e.AgentID != nil {
			got[e.Summary] = *e.AgentID
		} else {
			got[e.Summary] = ""
		}
	}
	if got["desk"] != "a0000000000000001" || got["desk2"] != "a0000000000000002" || got["win"] != "" || got["odd"] != "" {
		t.Fatalf("agent ids = %v, want desk's kept and no other", got)
	}
}

// oomWarn sends hostd's HostWarning for an OOM kill at the ingest's clock.
func oomWarn(t *testing.T, ing *events.Ingest, host uuid.UUID, id string, w *hostdv1.HostWarning) {
	t.Helper()
	if !ing.OnEvent(context.Background(), host, &hostdv1.Event{EventId: id, Ts: time.Now().Unix(), Ev: &hostdv1.Event_HostWarning{HostWarning: w}}) {
		t.Fatalf("warning %s not acked", id)
	}
}

func oomEvents(t *testing.T, pool *db.Pool, pid uuid.UUID) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), "select summary from events where project_id = $1 and kind = $2 order by ts", pid, events.OOMKilledKind)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// TestOOMNoticeOnceAnHour (DECISIONS I-1943): the whole machine out of
// memory makes one oom_killed event an hour per project, which notifies;
// a resend, a second kill five minutes later, a container at its own
// limit and an older hostd's warning (no guest_id) make none.
func TestOOMNoticeOnceAnHour(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	pid, gid, hid := seedOn(t, pool)
	t0 := time.Now()
	clock := t0
	ing.SetNow(func() time.Time { return clock })

	// A container or service at its own limit, and an older hostd.
	oomWarn(t, ing, hid, "memcg", &hostdv1.HostWarning{Kind: "oom", Detail: "guest " + gid.String() + ": killed python3", GuestId: gid.String(), Process: "python3", Kills: 3})
	oomWarn(t, ing, hid, "old", &hostdv1.HostWarning{Kind: "oom", Detail: "guest " + gid.String() + ": killed claude"})
	if got := oomEvents(t, pool, pid); len(got) != 0 {
		t.Fatalf("memcg or old-hostd warning made events: %q", got)
	}

	whole := func(id string, kills uint32) {
		oomWarn(t, ing, hid, id, &hostdv1.HostWarning{Kind: "oom", Detail: "guest " + gid.String() + ": killed claude", GuestId: gid.String(), Process: "claude", Kills: kills, WholeMachine: true})
	}
	whole("w1", 1)
	whole("w1", 1) // hostd's resend after a lost ack
	clock = t0.Add(5 * time.Minute)
	whole("w2", 3)
	got := oomEvents(t, pool, pid)
	// The words are the copy's; the test holds the facts in them.
	if len(got) != 1 || !strings.Contains(got[0], "todo") || !strings.Contains(got[0], "claude") || !strings.Contains(got[0], "8 GB") || !strings.Contains(got[0], "--size xl") {
		t.Fatalf("events %q, want one naming todo, claude, 8 GB and a resize to xl", got)
	}
	var outbox int
	_ = pool.QueryRow(ctx, "select count(*) from events_outbox o join events e on e.id = o.event_id where e.project_id = $1 and e.kind = $2", pid, events.OOMKilledKind).Scan(&outbox)
	if outbox != 2 {
		t.Fatalf("outbox rows %d, want 2 (email and ntfy)", outbox)
	}

	clock = t0.Add(time.Hour + time.Minute)
	whole("w3", 4)
	got = oomEvents(t, pool, pid)
	if len(got) != 2 || !strings.Contains(got[1], "claude") {
		t.Fatalf("an hour later: events %q, want a second naming claude", got)
	}

	// A machine on a host of the account's own that shares its memory has
	// no size; a process guestd could not name is "a process".
	if _, err := pool.Exec(ctx, "update hosts set owner_account_id = (select user_id from projects where id = $2), features = array['shared'] where id = $1", hid, pid); err != nil {
		t.Fatal(err)
	}
	clock = t0.Add(2*time.Hour + 2*time.Minute)
	oomWarn(t, ing, hid, "w4", &hostdv1.HostWarning{Kind: "oom", GuestId: gid.String(), Process: "bad name;", Kills: 2, WholeMachine: true})
	got = oomEvents(t, pool, pid)
	if len(got) != 3 || !strings.Contains(got[2], "todo") || strings.Contains(got[2], "GB") || strings.Contains(got[2], "bad") || strings.Contains(got[2], "--size") {
		t.Fatalf("owned host: events %q, want a third naming todo with no size, no process and no resize", got)
	}

	// xl has no larger class: no resize clause.
	if _, err := pool.Exec(ctx, "update hosts set owner_account_id = null, features = '{}' where id = $1", hid); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "update projects set class = 'xl' where id = $1", pid); err != nil {
		t.Fatal(err)
	}
	clock = t0.Add(3*time.Hour + 3*time.Minute)
	whole("w5", 1)
	got = oomEvents(t, pool, pid)
	if len(got) != 4 || !strings.Contains(got[3], "16 GB") || strings.Contains(got[3], "--size") {
		t.Fatalf("xl: events %q, want a fourth with 16 GB and no resize", got)
	}
}

// TestOOMNoticePassesTheHourlyCap: a project already at its 30
// notifications an hour still gets the out-of-memory notice (I-1943).
func TestOOMNoticePassesTheHourlyCap(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	pid, gid, hid := seedOn(t, pool)
	ob := sendAll(pool)
	base := time.Now().Add(-40 * time.Minute)
	for i := 0; i < events.RatePerHour+2; i++ {
		ts := base.Add(time.Duration(i) * time.Minute)
		ing.SetNow(func() time.Time { return ts })
		if _, _, err := ing.Insert(ctx, events.Incoming{ProjectID: pid, TS: ts, Kind: "error", Agent: "claude", Summary: fmt.Sprint("loop ", i)}); err != nil {
			t.Fatal(err)
		}
		if _, err := ob.Once(ctx); err != nil {
			t.Fatal(err)
		}
	}
	ing.SetNow(time.Now)
	var paused int
	_ = pool.QueryRow(ctx, "select count(*) from events where project_id = $1 and kind = 'notifications_paused'", pid).Scan(&paused)
	if paused != 1 {
		t.Fatalf("the cap did not engage: %d paused events", paused)
	}
	oomWarn(t, ing, hid, "w-cap", &hostdv1.HostWarning{Kind: "oom", GuestId: gid.String(), Process: "claude", Kills: 9, WholeMachine: true})
	var outbox int
	_ = pool.QueryRow(ctx, "select count(*) from events_outbox o join events e on e.id = o.event_id where e.project_id = $1 and e.kind = $2", pid, events.OOMKilledKind).Scan(&outbox)
	if outbox != 2 {
		t.Fatalf("out-of-memory notice outbox rows %d past the cap, want 2", outbox)
	}
}

// TestHostEventLookupErrorIsNotAcked: a guest lookup that fails on the
// database leaves the host event unacked, so hostd sends it again; an
// unknown guest is acked and dropped (I-1943).
func TestHostEventLookupErrorIsNotAcked(t *testing.T) {
	pool := testdb.Open(t)
	ing := events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	pid, gid, hid := seedOn(t, pool)
	warn := &hostdv1.Event{EventId: "w-db", Ts: time.Now().Unix(), Ev: &hostdv1.Event_HostWarning{HostWarning: &hostdv1.HostWarning{Kind: "oom", GuestId: gid.String(), Process: "claude", Kills: 1, WholeMachine: true}}}
	agent := &hostdv1.Event{EventId: "a-db", Ts: time.Now().Unix(), Ev: &hostdv1.Event_AgentEvent{AgentEvent: &hostdv1.AgentEvent{GuestId: gid.String(), Agent: "claude", Kind: "agent_done", Summary: "x"}}}
	dead, cancel := context.WithCancel(context.Background())
	cancel()
	if ing.OnEvent(dead, hid, warn) {
		t.Fatal("oom warning acked although the guest lookup failed")
	}
	if ing.OnEvent(dead, hid, agent) {
		t.Fatal("agent event acked although the guest lookup failed")
	}
	// The resend, with the database back, lands once.
	if !ing.OnEvent(context.Background(), hid, warn) {
		t.Fatal("resend not acked")
	}
	if got := oomEvents(t, pool, pid); len(got) != 1 {
		t.Fatalf("events after the resend %q, want one", got)
	}
	unknown := &hostdv1.Event{EventId: "w-unknown", Ts: time.Now().Unix(), Ev: &hostdv1.Event_HostWarning{HostWarning: &hostdv1.HostWarning{Kind: "oom", GuestId: store.NewID().String(), WholeMachine: true}}}
	if !ing.OnEvent(context.Background(), hid, unknown) {
		t.Fatal("a warning for an unknown guest was not acked")
	}
}
