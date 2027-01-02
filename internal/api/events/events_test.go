package events_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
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
	if actor != "host:"+hostID.String() || target != hostID.String() || detail["serial"] != float64(42) || detail["key_id"] != "operator:alice" || detail["key_fingerprint"] != "SHA256:abc" || detail["host_event_id"] != ev.EventId {
		t.Fatalf("row %s %s %v", actor, target, detail)
	}
	// A plain key (the bootstrap key) still uses the authenticated host actor
	// while keeping the reported fingerprint in detail (ENG-320).
	ev2 := &hostdv1.Event{EventId: store.NewID().String(), Ts: time.Now().Unix(), Ev: &hostdv1.Event_OperatorLogin{OperatorLogin: &hostdv1.OperatorLogin{PamType: "open_session", UserPresent: true, KeyFingerprint: "SHA256:boot"}}}
	if !ing.OnEvent(ctx, hostID, ev2) {
		t.Fatal("second login not acked")
	}
	var detail2 map[string]any
	if err := pool.QueryRow(ctx, "select actor, detail from audit_log where detail->>'host_event_id' = $1", ev2.EventId).Scan(&actor, &detail2); err != nil || actor != "host:"+hostID.String() || detail2["key_fingerprint"] != "SHA256:boot" {
		t.Fatalf("plain-key row %q %v %v", actor, detail2, err)
	}
}

// ENG-320: a compromised owned host cannot forge arbitrary audit actors (such
// as "admin" or another user's actor) via OperatorLogin.KeyId or KeyFingerprint;
// actor is always derived from the authenticated hostID while preserving the
// host-reported key_id in detail. Event deduplication is also scoped per host.
func TestOperatorLoginRejectsHostForgedActor(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(os.Stderr, nil)))
	hostA := store.NewID()
	hostB := store.NewID()
	sharedEventID := store.NewID().String()

	for _, tc := range []struct {
		name  string
		host  uuid.UUID
		evID  string
		keyID string
		fp    string
	}{
		{"forged admin key_id", hostA, sharedEventID, "admin", "SHA256:evil1"},
		{"forged user actor", hostA, store.NewID().String(), "user:00000000-0000-0000-0000-000000000001", "SHA256:evil2"},
		{"forged fingerprint only", hostA, store.NewID().String(), "", "SHA256:evil3"},
		{"other host reusing same event id", hostB, sharedEventID, "operator:bob", "SHA256:bob"},
	} {
		ev := &hostdv1.Event{
			EventId: tc.evID,
			Ts:      time.Now().Unix(),
			Ev: &hostdv1.Event_OperatorLogin{OperatorLogin: &hostdv1.OperatorLogin{
				PamType: "open_session", UserPresent: true, KeyId: tc.keyID, KeyFingerprint: tc.fp,
			}},
		}
		if !ing.OnEvent(ctx, tc.host, ev) {
			t.Fatalf("%s: not acked", tc.name)
		}
		var actor, target string
		var detail map[string]any
		if err := pool.QueryRow(ctx,
			"select actor, target, detail from audit_log where action = 'operator_login' and target = $1 and detail->>'host_event_id' = $2",
			tc.host.String(), tc.evID).Scan(&actor, &target, &detail); err != nil {
			t.Fatalf("%s: query audit_log: %v", tc.name, err)
		}
		wantActor := "host:" + tc.host.String()
		if actor != wantActor {
			t.Fatalf("%s: actor = %q, want %q (host-supplied key_id must not become actor)", tc.name, actor, wantActor)
		}
		if target != tc.host.String() {
			t.Fatalf("%s: target = %q, want %q", tc.name, target, tc.host.String())
		}
		if detail["key_id"] != tc.keyID || detail["key_fingerprint"] != tc.fp {
			t.Fatalf("%s: detail = %v, want key_id=%q key_fingerprint=%q", tc.name, detail, tc.keyID, tc.fp)
		}
	}
}

// ENG-320: concurrent duplicate deliveries of the same (hostID, host_event_id)
// OperatorLogin event must atomically deduplicate to exactly one audit_log row.
func TestOperatorLoginConcurrentDeliveriesWriteOneAuditRow(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(os.Stderr, nil)))
	hostID := store.NewID()
	ev := &hostdv1.Event{
		EventId: store.NewID().String(),
		Ts:      time.Now().Unix(),
		Ev: &hostdv1.Event_OperatorLogin{OperatorLogin: &hostdv1.OperatorLogin{
			PamType: "open_session", UserPresent: true, KeyId: "operator:alice", Serial: 99, KeyFingerprint: "SHA256:conc",
		}},
	}

	const workers = 16
	start := make(chan struct{})
	acked := make([]bool, workers)
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			acked[idx] = ing.OnEvent(ctx, hostID, ev)
		}(w)
	}
	close(start)
	wg.Wait()

	for i, ok := range acked {
		if !ok {
			t.Fatalf("worker %d not acked", i)
		}
	}
	var n int
	if err := pool.QueryRow(ctx,
		"select count(*) from audit_log where action = 'operator_login' and target = $1 and detail->>'host_event_id' = $2",
		hostID.String(), ev.EventId).Scan(&n); err != nil || n != 1 {
		t.Fatalf("concurrent operator_login rows = %d (err %v), want 1", n, err)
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

// TestSameSecondWindowlessAndTmuxEventsDoNotCollide verifies Pass 2 P1-1
// (migration 0090_events_dedupe_agent_id + events.go dedupe): a windowless
// agy completed event (agent_id="a...") and a same-named tmux window "agy"
// completed event (agent_id="") firing in the exact same second are BOTH
// inserted without colliding on events_dedupe.
func TestSameSecondWindowlessAndTmuxEventsDoNotCollide(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	pid, _, _ := seedOn(t, pool)

	ts := time.Now().UTC().Truncate(time.Second)
	id1, ins1, err := ing.Insert(ctx, events.Incoming{
		ProjectID: pid, TS: ts, Kind: "completed",
		Agent: "agy", Window: "agy", AgentID: "a0000000000000001",
		Summary: "windowless done", Source: "hook",
	})
	if err != nil || !ins1 || id1 == uuid.Nil {
		t.Fatalf("insert windowless: id=%v ins=%v err=%v", id1, ins1, err)
	}
	id2, ins2, err := ing.Insert(ctx, events.Incoming{
		ProjectID: pid, TS: ts, Kind: "completed",
		Agent: "agy", Window: "agy", AgentID: "",
		Summary: "tmux done", Source: "hook",
	})
	if err != nil || !ins2 || id2 == uuid.Nil || id2 == id1 {
		t.Fatalf("insert same-second tmux: id=%v ins=%v err=%v (windowless id=%v)", id2, ins2, err, id1)
	}
	var count int
	if err := pool.QueryRow(ctx, "select count(*) from events where project_id = $1 and kind = 'completed' and ts_second = $2", pid, ts.Unix()).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("same-second events count = %d, want 2", count)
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

// TestCompletedEventsDoNotMergeAcrossWindows: two completed turns for the same
// agent in different tmux windows within the dedupe window (including in the
// same second) stay separate events, while two completed turns in the same
// window still coalesce.
func TestCompletedEventsDoNotMergeAcrossWindows(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	pid, _, _ := seedOn(t, pool)
	now := time.Now().Truncate(time.Second)

	// Two different windows 5s apart stay separate.
	id1, ins1, err := ing.Insert(ctx, events.Incoming{
		ProjectID: pid, TS: now, Kind: "completed", Agent: "claude",
		Window: "t-e2e-headless", Summary: "headless turn done",
	})
	if err != nil || !ins1 {
		t.Fatalf("first completed: ins=%v err=%v", ins1, err)
	}
	id2, ins2, err := ing.Insert(ctx, events.Incoming{
		ProjectID: pid, TS: now.Add(5 * time.Second), Kind: "completed", Agent: "claude",
		Window: "t-e2e-inter", Summary: "interactive turn done",
	})
	if err != nil || !ins2 || id2 == id1 {
		t.Fatalf("different window 5s later merged: ins=%v id2=%s id1=%s err=%v", ins2, id2, id1, err)
	}

	// Two different windows in the exact same second also stay separate.
	id3, ins3, err := ing.Insert(ctx, events.Incoming{
		ProjectID: pid, TS: now, Kind: "completed", Agent: "claude",
		Window: "t-e2e-other", Summary: "same second other window",
	})
	if err != nil || !ins3 || id3 == id1 || id3 == id2 {
		t.Fatalf("different window same second dropped/merged: ins=%v id3=%s err=%v", ins3, id3, err)
	}

	// Same agent + same window within 60s still coalesces.
	id4, ins4, err := ing.Insert(ctx, events.Incoming{
		ProjectID: pid, TS: now.Add(20 * time.Second), Kind: "completed", Agent: "claude",
		Window: "t-e2e-headless", Summary: "second headless turn",
	})
	if err != nil || ins4 || id4 != id1 {
		t.Fatalf("same window did not coalesce: ins=%v id4=%s want=%s err=%v", ins4, id4, id1, err)
	}

	type row struct {
		window  string
		summary string
	}
	got := map[uuid.UUID]row{}
	rows, err := pool.Query(ctx, "select id, coalesce(tmux_window, ''), summary from events where project_id = $1 and kind = 'completed'", pid)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var r row
		if err := rows.Scan(&id, &r.window, &r.summary); err != nil {
			t.Fatal(err)
		}
		got[id] = r
	}
	if len(got) != 3 {
		t.Fatalf("got %d completed events, want 3: %+v", len(got), got)
	}
	if got[id1] != (row{"t-e2e-headless", "headless turn done\nsecond headless turn"}) {
		t.Errorf("id1 = %+v", got[id1])
	}
	if got[id2] != (row{"t-e2e-inter", "interactive turn done"}) {
		t.Errorf("id2 = %+v", got[id2])
	}
	if got[id3] != (row{"t-e2e-other", "same second other window"}) {
		t.Errorf("id3 = %+v", got[id3])
	}
}

// TestDiskGuardStopIsNamedOnAnOwnedHost (DECISIONS I-1992, ENG-395): a
// machine hostd's disk guard stopped for filling the pool of a host the
// user owns is stopped with a last_error naming the host and the
// machine, and a disk_stopped event that notifies; a machine that ran
// while the pool was full gets a disk_errors last_error while it runs.
// The same from a host repose runs changes the state only.
func TestDiskGuardStopIsNamedOnAnOwnedHost(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	stop := func(host uuid.UUID, gid uuid.UUID, id string) {
		t.Helper()
		ev := &hostdv1.Event{EventId: id, Ts: time.Now().Unix(), Ev: &hostdv1.Event_GuestStateChanged{GuestStateChanged: &hostdv1.GuestStateChanged{GuestId: gid.String(), State: "stopped", Reason: events.DiskFullReason}}}
		if !ing.OnEvent(ctx, host, ev) {
			t.Fatal("disk stop not acked")
		}
	}
	count := func(pid uuid.UUID, kind string) (n, outbox int) {
		_ = pool.QueryRow(ctx, "select count(*) from events where project_id = $1 and kind = $2", pid, kind).Scan(&n)
		_ = pool.QueryRow(ctx, "select count(*) from events_outbox o join events e on e.id = o.event_id where e.project_id = $1 and e.kind = $2", pid, kind).Scan(&outbox)
		return n, outbox
	}

	pid, gid, hid := seedOn(t, pool)
	stop(hid, gid, "disk-fleet")
	p, _ := store.GetProject(ctx, pool, pid)
	if n, _ := count(pid, events.DiskStoppedKind); p.State != "stopped" || p.LastError != nil || n != 0 {
		t.Fatalf("fleet host: state %s, last_error %v, %d events", p.State, derefStr(p.LastError), n)
	}

	pool = testdb.Open(t)
	ing = events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	pid, gid, hid = seedOn(t, pool)
	if _, err := pool.Exec(ctx, "update hosts set name = 'review-x86', owner_account_id = (select user_id from projects where id = $2) where id = $1", hid, pid); err != nil {
		t.Fatal(err)
	}
	// disk_errors on the running machine first.
	warn := &hostdv1.Event{EventId: "disk-errors", Ts: time.Now().Unix(), Ev: &hostdv1.Event_HostWarning{HostWarning: &hostdv1.HostWarning{Kind: "disk_errors", GuestId: gid.String()}}}
	if !ing.OnEvent(ctx, hid, warn) {
		t.Fatal("disk_errors not acked")
	}
	p, _ = store.GetProject(ctx, pool, pid)
	if p.LastError == nil || !strings.HasPrefix(*p.LastError, events.DiskErrorsKind+": ") || !strings.Contains(*p.LastError, "review-x86") || !strings.Contains(*p.LastError, "repose restart todo") {
		t.Fatalf("disk_errors: last_error %q", derefStr(p.LastError))
	}
	if n, outbox := count(pid, events.DiskErrorsKind); n != 1 || outbox == 0 {
		t.Fatalf("disk_errors events %d, outbox %d", n, outbox)
	}
	stop(hid, gid, "disk-own")
	p, _ = store.GetProject(ctx, pool, pid)
	if p.State != "stopped" || p.LastError == nil || !strings.HasPrefix(*p.LastError, events.DiskStoppedKind+": ") ||
		!strings.Contains(*p.LastError, "review-x86") || !strings.Contains(*p.LastError, "repose start todo") {
		t.Fatalf("owned host: state %s, last_error %q", p.State, derefStr(p.LastError))
	}
	if n, outbox := count(pid, events.DiskStoppedKind); n != 1 || outbox == 0 {
		t.Fatalf("disk_stopped events %d, outbox %d", n, outbox)
	}
}

// TestHostDiskHighTellsTheOwnerOnceADay (DECISIONS I-1992, ENG-403):
// hostd's pool_high from a host the user owns tells the owner, naming the
// host and its figures, once a day while it repeats every 10 minutes; a
// host repose runs tells nobody.
func TestHostDiskHighTellsTheOwnerOnceADay(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	t0 := time.Now()
	clock := t0
	ing.SetNow(func() time.Time { return clock })
	pid, _, hid := seedOn(t, pool)
	high := func(id string) {
		t.Helper()
		ev := &hostdv1.Event{EventId: id, Ts: clock.Unix(), Ev: &hostdv1.Event_HostWarning{HostWarning: &hostdv1.HostWarning{Kind: "pool_high", Detail: "72% of the thin pool is used"}}}
		if !ing.OnEvent(ctx, hid, ev) {
			t.Fatalf("%s not acked", id)
		}
	}
	notices := func() []string {
		rows, err := pool.Query(ctx, "select summary from events where project_id is null and kind = $1 order by ts", events.HostDiskHighKind)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			_ = rows.Scan(&s)
			out = append(out, s)
		}
		return out
	}
	if _, err := pool.Exec(ctx, "update hosts set pool_bytes = $2, pool_free_bytes = $3 where id = $1", hid, int64(100<<30), int64(28<<30)); err != nil {
		t.Fatal(err)
	}
	high("fleet")
	if got := notices(); len(got) != 0 {
		t.Fatalf("a host repose runs told its tenants: %q", got)
	}
	if _, err := pool.Exec(ctx, "update hosts set name = 'review-x86', owner_account_id = (select user_id from projects where id = $2) where id = $1", hid, pid); err != nil {
		t.Fatal(err)
	}
	high("h1")
	clock = t0.Add(10 * time.Minute)
	high("h2")
	got := notices()
	if len(got) != 1 || !strings.Contains(got[0], "review-x86") || !strings.Contains(got[0], "72%") || !strings.Contains(got[0], "100 GB") {
		t.Fatalf("notices %q, want one naming review-x86, 72%% and 100 GB", got)
	}
	clock = t0.Add(25 * time.Hour)
	high("h3")
	if got := notices(); len(got) != 2 {
		t.Fatalf("a day later: %d notices, want 2", len(got))
	}
}

// TestRestoreInPlaceWritesNoDestroyEvent is ENG-425: a restore over a
// stopped project destroys the old guest on the host, and the project's
// history read "machine destroyed" for a project that was not. The
// destroy of the project itself still writes it.
func TestRestoreInPlaceWritesNoDestroyEvent(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	pid, gid, hid := seedOn(t, pool)
	send := func(id, state string) {
		t.Helper()
		ev := &hostdv1.Event{EventId: id, Ts: time.Now().Unix(), Ev: &hostdv1.Event_GuestStateChanged{GuestStateChanged: &hostdv1.GuestStateChanged{GuestId: gid.String(), State: state}}}
		if !ing.OnEvent(ctx, hid, ev) {
			t.Fatalf("%s not acked", state)
		}
	}
	count := func(state string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, "select count(*) from events where project_id = $1 and kind = 'guest_state_changed' and summary = $2", pid, state).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	op := store.NewID()
	if _, err := pool.Exec(ctx, "insert into ops (id, project_id, kind, state, params) values ($1, $2, 'restore', 'running', '{}')", op, pid); err != nil {
		t.Fatal(err)
	}
	send("r-destroying", "destroying")
	send("r-destroyed", "destroyed")
	send("r-restoring", "restoring")
	if d, dd, r := count("destroying"), count("destroyed"), count("restoring"); d != 0 || dd != 0 || r != 1 {
		t.Fatalf("restore in place: destroying %d, destroyed %d, restoring %d; want 0, 0, 1", d, dd, r)
	}
	if _, err := pool.Exec(ctx, "update ops set state = 'done' where id = $1", op); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "insert into ops (id, project_id, kind, state, params) values ($1, $2, 'destroy', 'running', '{}')", store.NewID(), pid); err != nil {
		t.Fatal(err)
	}
	send("d-destroyed", "destroyed")
	if n := count("destroyed"); n != 1 {
		t.Fatalf("destroy: %d destroyed events, want 1", n)
	}
}

// The review's second pass (P1-1, the e2fsck bound): a machine stopped
// by the disk guard again within the hour sets its last_error each time
// and notifies once; the sentence says the space comes back with a trim,
// not with a delete alone. A machine whose disk check ran out of time is
// told so, and a Mac's disk notice names no guard it does not have.
func TestDiskNoticesTellTheTruthOnce(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	t0 := time.Now()
	clock := t0
	ing.SetNow(func() time.Time { return clock })
	pid, gid, hid := seedOn(t, pool)
	if _, err := pool.Exec(ctx, "update hosts set name = 'review-x86', owner_account_id = (select user_id from projects where id = $2) where id = $1", hid, pid); err != nil {
		t.Fatal(err)
	}
	send := func(id string, ev *hostdv1.Event) {
		t.Helper()
		ev.EventId, ev.Ts = id, clock.Unix()
		if !ing.OnEvent(ctx, hid, ev) {
			t.Fatalf("%s not acked", id)
		}
	}
	stop := func(id string) {
		send(id, &hostdv1.Event{Ev: &hostdv1.Event_GuestStateChanged{GuestStateChanged: &hostdv1.GuestStateChanged{GuestId: gid.String(), State: "stopped", Reason: events.DiskFullReason}}})
	}
	stop("s1")
	clock = t0.Add(10 * time.Minute)
	if _, err := pool.Exec(ctx, "update projects set state = 'running', last_error = null where id = $1", pid); err != nil {
		t.Fatal(err)
	}
	stop("s2")
	var n int
	_ = pool.QueryRow(ctx, "select count(*) from events where project_id = $1 and kind = $2", pid, events.DiskStoppedKind).Scan(&n)
	p, _ := store.GetProject(ctx, pool, pid)
	if n != 1 || p.LastError == nil || !strings.Contains(*p.LastError, "fstrim") {
		t.Fatalf("two stops in ten minutes: %d events, last_error %q", n, derefStr(p.LastError))
	}

	if _, err := pool.Exec(ctx, "update projects set state = 'running', last_error = null where id = $1", pid); err != nil {
		t.Fatal(err)
	}
	send("unchecked", &hostdv1.Event{Ev: &hostdv1.Event_HostWarning{HostWarning: &hostdv1.HostWarning{Kind: "disk_errors", GuestId: gid.String(), Detail: events.DiskCheckTimedOut}}})
	p, _ = store.GetProject(ctx, pool, pid)
	if p.LastError == nil || !strings.Contains(*p.LastError, "ran out of time") {
		t.Fatalf("a check that ran out: last_error %q", derefStr(p.LastError))
	}

	if _, err := pool.Exec(ctx, "update hosts set provider = 'mac', pool_bytes = $2, pool_free_bytes = $3 where id = $1", hid, int64(100<<30), int64(25<<30)); err != nil {
		t.Fatal(err)
	}
	send("mac-high", &hostdv1.Event{Ev: &hostdv1.Event_HostWarning{HostWarning: &hostdv1.HostWarning{Kind: "pool_high"}}})
	var summary string
	if err := pool.QueryRow(ctx, "select summary from events where project_id is null and kind = $1", events.HostDiskHighKind).Scan(&summary); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(summary, "90%") {
		t.Fatalf("a Mac's notice names the guard: %q", summary)
	}
}

// TestACrashingMachineIsToldOnce (DECISIONS I-2683): the first crash_loop
// notifies, a later try that did not last changes the sentence only, a
// resend of the same event adds nothing, and running again clears it.
func TestACrashingMachineIsToldOnce(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	pid, gid, hid := seedOn(t, pool)
	say := func(id, state, reason string) {
		t.Helper()
		ev := &hostdv1.Event{EventId: id, Ts: time.Now().Unix(), Ev: &hostdv1.Event_GuestStateChanged{GuestStateChanged: &hostdv1.GuestStateChanged{GuestId: gid.String(), State: state, Reason: reason}}}
		if !ing.OnEvent(ctx, hid, ev) {
			t.Fatalf("%s %s not acked", state, reason)
		}
	}
	check := func(when string, told int, lastError bool) {
		t.Helper()
		var n int
		_ = pool.QueryRow(ctx, "select count(*) from events where project_id = $1 and kind = $2", pid, events.MachineCrashedKind).Scan(&n)
		p, err := store.GetProject(ctx, pool, pid)
		if err != nil {
			t.Fatal(err)
		}
		if has := p.LastError != nil && (strings.HasPrefix(*p.LastError, events.MachineCrashedKind+": ") || strings.HasPrefix(*p.LastError, events.CrashedDownCode+": ")); n != told || has != lastError {
			t.Fatalf("%s: told %d times, last_error %q", when, n, derefStr(p.LastError))
		}
	}
	say("c1", "error", events.CrashLoopReason)
	say("c1", "error", events.CrashLoopReason)
	check("three quick crashes", 1, true)
	say("c2", "starting", "")
	say("c3", "error", "create: step 10 (ready) failed")
	say("c4", "error", events.CrashedAgainReason)
	check("a later try", 1, true)
	say("c5", "running", "")
	check("running again", 1, false)
	// Later, past the window that joins two events of one kind.
	if _, err := pool.Exec(ctx, "update events set ts = ts - interval '1 hour' where project_id = $1", pid); err != nil {
		t.Fatal(err)
	}
	say("c6", "error", events.CrashGaveUpReason)
	check("no more tries", 2, true)
}

// TestABlockedMachineIsToldOnceADay (DECISIONS I-2714): hostd says it again
// after each of its own restarts; the owner hears it once a day.
func TestABlockedMachineIsToldOnceADay(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	pid, gid, hid := seedOn(t, pool)
	told := func(id string) (n int) {
		t.Helper()
		if !ing.OnEvent(ctx, hid, &hostdv1.Event{EventId: id, Ts: time.Now().Unix(), Ev: &hostdv1.Event_HostWarning{HostWarning: &hostdv1.HostWarning{Kind: events.ConsoleBlockedKind, GuestId: gid.String()}}}) {
			t.Fatalf("%s not acked", id)
		}
		if err := pool.QueryRow(ctx, "select count(*) from events where project_id = $1 and kind = $2 and summary like '%repose restart%'", pid, events.ConsoleBlockedKind).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := told("b1"); n != 1 {
		t.Fatalf("told %d times", n)
	}
	if _, err := pool.Exec(ctx, "update events set ts = ts - interval '2 hours' where project_id = $1", pid); err != nil {
		t.Fatal(err)
	}
	if n := told("b2"); n != 1 {
		t.Fatalf("two hours later: told %d times", n)
	}
	if _, err := pool.Exec(ctx, "update events set ts = ts - interval '1 day' where project_id = $1", pid); err != nil {
		t.Fatal(err)
	}
	if n := told("b3"); n != 2 {
		t.Fatalf("a day later: told %d times", n)
	}
}

func TestSnapshotDoneIncrementalAndUnchanged(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	pid, gid, hid := seedOn(t, pool)
	p, err := store.GetProject(ctx, pool, pid)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()

	// 1. Unchanged=true does not insert a snapshot row.
	if !ing.OnEvent(ctx, hid, &hostdv1.Event{
		EventId: "snap-unchanged",
		Ts:      now.Unix(),
		Ev: &hostdv1.Event_SnapshotDone{SnapshotDone: &hostdv1.SnapshotDone{
			GuestId:   gid.String(),
			Unchanged: true,
		}},
	}) {
		t.Fatal("unchanged snapshot_done not acked")
	}
	snaps, err := store.ListSnapshots(ctx, pool, pid)
	if err != nil || len(snaps) != 0 {
		t.Fatalf("after unchanged snapshot_done: snaps=%v err=%v", snaps, err)
	}
	pAfter, err := store.GetProject(ctx, pool, pid)
	if err != nil || pAfter.LastSnapshotCheckAt == nil {
		t.Fatalf("expected last_snapshot_check_at after unchanged snapshot_done: %+v err=%v", pAfter, err)
	}

	// 2. Chunked snapshot persists format, uploaded_bytes, valid packs, and skips foreign pack paths.
	blob := p.UserID.String() + "/" + pid.String() + "/2026-12-17T12-00-00Z.img.zst"
	goodPack := p.UserID.String() + "/" + pid.String() + "/packs/01900000000070008000000000000011.pack"
	foreignPack := store.NewID().String() + "/" + store.NewID().String() + "/packs/01900000000070008000000000000022.pack"
	if !ing.OnEvent(ctx, hid, &hostdv1.Event{
		EventId: "snap-chunked",
		Ts:      now.Unix(),
		Ev: &hostdv1.Event_SnapshotDone{SnapshotDone: &hostdv1.SnapshotDone{
			GuestId:       gid.String(),
			BlobPath:      blob,
			Bytes:         1024,
			Sha256:        "abc123",
			Format:        "chunked-v1",
			UploadedBytes: 65536,
			Packs: []*hostdv1.SnapshotPackInfo{
				{BlobPath: goodPack, Bytes: 65536, Sha256: "packsha1"},
				{BlobPath: foreignPack, Bytes: 999, Sha256: "evilsha"},
			},
		}},
	}) {
		t.Fatal("chunked snapshot_done not acked")
	}
	snaps, err = store.ListSnapshots(ctx, pool, pid)
	if err != nil || len(snaps) != 1 {
		t.Fatalf("snaps=%v err=%v", snaps, err)
	}
	if snaps[0].Format != "chunked-v1" || snaps[0].UploadedBytes == nil || *snaps[0].UploadedBytes != 65536 {
		t.Fatalf("snapshot format=%q uploaded=%v, want chunked-v1 / 65536", snaps[0].Format, snaps[0].UploadedBytes)
	}
	var refCount int
	if err := pool.QueryRow(ctx, `select count(*) from snapshot_pack_refs r join snapshot_packs pk on pk.id = r.pack_id where r.snapshot_id = $1 and pk.blob_path = $2 and pk.bytes = 65536 and pk.sha256 = 'packsha1'`, snaps[0].ID, goodPack).Scan(&refCount); err != nil || refCount != 1 {
		t.Fatalf("good pack refCount=%d err=%v, want 1", refCount, err)
	}
	var foreignCount int
	if err := pool.QueryRow(ctx, `select count(*) from snapshot_packs where blob_path = $1`, foreignPack).Scan(&foreignCount); err != nil || foreignCount != 0 {
		t.Fatalf("foreign pack must not be persisted: count=%d err=%v", foreignCount, err)
	}
}

func TestSnapshotDoneBYOStore(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	pid, gid, hid := seedOn(t, pool)
	now := time.Now()
	p, err := store.GetProject(ctx, pool, pid)
	if err != nil {
		t.Fatal(err)
	}
	storeID := store.NewID()
	if _, err := pool.Exec(ctx, `insert into snapshot_stores (id, account_id, bucket, region, access_key_ciphertext, secret_key_ciphertext, wrapped_dek, dek_version, access_key_hint)
		values ($1, $2, 'ev-bkt', 'us-east-1', '\x01', '\x02', '\x03', 'v1', '...ABCD')`, storeID, p.UserID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "update hosts set owner_account_id = $1, snapshot_store_id = $2 where id = $3", p.UserID, storeID, hid); err != nil {
		t.Fatal(err)
	}
	blob := p.UserID.String() + "/" + pid.String() + "/2027-01-01T12-00-00Z.img.zst"
	pack := p.UserID.String() + "/" + pid.String() + "/packs/01900000000070008000000000000033.pack"
	if !ing.OnEvent(ctx, hid, &hostdv1.Event{
		EventId: "snap-byo",
		Ts:      now.Unix(),
		Ev: &hostdv1.Event_SnapshotDone{SnapshotDone: &hostdv1.SnapshotDone{
			GuestId:       gid.String(),
			BlobPath:      blob,
			Bytes:         2048,
			Sha256:        "byosha",
			Format:        "chunked-v1",
			UploadedBytes: 4096,
			Packs: []*hostdv1.SnapshotPackInfo{
				{BlobPath: pack, Bytes: 4096, Sha256: "packbyosha"},
			},
		}},
	}) {
		t.Fatal("byo snapshot_done not acked")
	}
	snaps, err := store.ListSnapshots(ctx, pool, pid)
	if err != nil || len(snaps) != 1 {
		t.Fatalf("snaps=%v err=%v", snaps, err)
	}
	if snaps[0].SnapshotStoreID == nil || *snaps[0].SnapshotStoreID != storeID || snaps[0].StorageBackend == nil || *snaps[0].StorageBackend != "byo_s3" {
		t.Fatalf("snapshot byo metadata = (store=%v backend=%v), want (%s, byo_s3)", snaps[0].SnapshotStoreID, snaps[0].StorageBackend, storeID)
	}
	var packStore *uuid.UUID
	var packBackend *string
	if err := pool.QueryRow(ctx, "select snapshot_store_id, storage_backend from snapshot_packs where blob_path = $1", pack).Scan(&packStore, &packBackend); err != nil {
		t.Fatal(err)
	}
	if packStore == nil || *packStore != storeID || packBackend == nil || *packBackend != "byo_s3" {
		t.Fatalf("pack byo metadata = (store=%v backend=%v), want (%s, byo_s3)", packStore, packBackend, storeID)
	}
}
