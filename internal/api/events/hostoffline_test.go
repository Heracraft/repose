package events_test

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/api/notify"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db/testdb"
)

// TestHostOfflineNoticesPairAndHoldAcrossRestarts (DECISIONS I-2058,
// ENG-449): an owned host silent past HostOfflineAfter tells its owner
// once, a back notice pairs with it, a flap within the hour tells
// nothing, and a new Ingest (an api restart) resends nothing. A host
// repose runs, a draining host, a host whose owner restarted it and
// silence while the api was down tell nobody.
func TestHostOfflineNoticesPairAndHoldAcrossRestarts(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	t0 := time.Now()
	clock := t0
	newIngest := func() *events.Ingest {
		ing := events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
		ing.SetNow(func() time.Time { return clock })
		return ing
	}
	ing := newIngest()
	started := t0.Add(-24 * time.Hour)
	pid, _, hid := seedOn(t, pool)
	var owner uuid.UUID
	if err := pool.QueryRow(ctx, "select user_id from projects where id = $1", pid).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	run := func(ing *events.Ingest) {
		t.Helper()
		if err := ing.HostNotices(ctx, started); err != nil {
			t.Fatal(err)
		}
	}
	silent := func(id uuid.UUID, d time.Duration) {
		t.Helper()
		if _, err := pool.Exec(ctx, "update hosts set state = 'unreachable', last_heartbeat_at = $2 where id = $1", id, clock.Add(-d)); err != nil {
			t.Fatal(err)
		}
	}
	back := func(id uuid.UUID) {
		t.Helper()
		if _, err := pool.Exec(ctx, "update hosts set state = 'ready', last_heartbeat_at = $2 where id = $1", id, clock); err != nil {
			t.Fatal(err)
		}
	}
	type notice struct{ kind, summary string }
	notices := func() []notice {
		t.Helper()
		rows, err := pool.Query(ctx, "select kind, summary from events where project_id is null and user_id = $1 and kind in ($2, $3) order by ts, kind", owner, events.HostOfflineKind, events.HostBackKind)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []notice
		for rows.Next() {
			var n notice
			if err := rows.Scan(&n.kind, &n.summary); err != nil {
				t.Fatal(err)
			}
			out = append(out, n)
		}
		return out
	}
	kinds := func() string {
		var k []string
		for _, n := range notices() {
			k = append(k, n.kind)
		}
		return strings.Join(k, ",")
	}

	// A host repose runs: nobody is told.
	silent(hid, time.Hour)
	run(ing)
	if got := kinds(); got != "" {
		t.Fatalf("a host repose runs told its tenant: %s", got)
	}
	if _, err := pool.Exec(ctx, "update hosts set name = 'mini', owner_account_id = $2 where id = $1", hid, owner); err != nil {
		t.Fatal(err)
	}

	// Inside the grace (a Mac restart, a hostd update): nothing.
	silent(hid, events.HostOfflineAfter-time.Minute)
	run(ing)
	if got := kinds(); got != "" {
		t.Fatalf("a host silent under the grace was told: %s", got)
	}
	// Silent past the grace, but the api itself only started a minute
	// ago: the silence is the api's, not the host's.
	silent(hid, events.HostOfflineAfter+time.Minute)
	if err := ing.HostNotices(ctx, clock.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := kinds(); got != "" {
		t.Fatalf("silence while the api was down was told: %s", got)
	}
	// A draining host (being removed): nothing.
	if _, err := pool.Exec(ctx, "update hosts set draining = true where id = $1", hid); err != nil {
		t.Fatal(err)
	}
	run(ing)
	if got := kinds(); got != "" {
		t.Fatalf("a draining host was told: %s", got)
	}
	if _, err := pool.Exec(ctx, "update hosts set draining = false where id = $1", hid); err != nil {
		t.Fatal(err)
	}
	// A restart the owner asked for: nothing while it is recent.
	opID := store.NewID()
	if _, err := pool.Exec(ctx, "insert into ops (id, kind, state, host_id, finished_at) values ($1, 'host_restart', 'done', $2, $3)", opID, hid, clock.Add(-2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	run(ing)
	if got := kinds(); got != "" {
		t.Fatalf("a host restart the owner asked for was told: %s", got)
	}
	if _, err := pool.Exec(ctx, "update ops set finished_at = $2 where id = $1", opID, clock.Add(-events.HostRestartQuiet-time.Minute)); err != nil {
		t.Fatal(err)
	}

	// Past the grace: one notice, with a channel row, and the machine's
	// own quiet event.
	run(ing)
	run(ing)
	run(newIngest()) // an api restart resends nothing
	got := notices()
	if len(got) != 1 || got[0].kind != events.HostOfflineKind || !strings.Contains(got[0].summary, "mini") || !strings.Contains(got[0].summary, "1 machine") {
		t.Fatalf("offline notices %+v, want one naming mini and its 1 machine", got)
	}
	var outbox, machineEvents int
	_ = pool.QueryRow(ctx, "select count(*) from events_outbox o join events e on e.id = o.event_id where e.user_id = $1 and e.kind = $2", owner, events.HostOfflineKind).Scan(&outbox)
	_ = pool.QueryRow(ctx, "select count(*) from events where project_id = $1 and kind = $2", pid, events.HostOfflineKind).Scan(&machineEvents)
	if outbox == 0 || machineEvents != 1 {
		t.Fatalf("offline: outbox rows %d, machine events %d; want some and 1", outbox, machineEvents)
	}
	if notify.Subject(notify.Message{Kind: got[0].kind, Summary: got[0].summary}) == notify.Subject(notify.Message{Kind: events.HostBackKind, Summary: got[0].summary}) {
		t.Fatal("offline and back share a subject")
	}

	// Back: one back notice, once.
	clock = clock.Add(10 * time.Minute)
	back(hid)
	run(ing)
	run(newIngest())
	if got := kinds(); got != "host_offline,host_back" {
		t.Fatalf("after the host came back: %s, want host_offline,host_back", got)
	}
	_ = pool.QueryRow(ctx, "select count(*) from events where project_id = $1 and kind = $2", pid, events.HostBackKind).Scan(&machineEvents)
	if machineEvents != 1 {
		t.Fatalf("machine back events %d, want 1", machineEvents)
	}

	// A flap within the hour: no offline notice, so no back notice.
	clock = clock.Add(10 * time.Minute)
	silent(hid, events.HostOfflineAfter+time.Minute)
	run(ing)
	clock = clock.Add(5 * time.Minute)
	back(hid)
	run(ing)
	if got := kinds(); got != "host_offline,host_back" {
		t.Fatalf("a flap within the hour told: %s", got)
	}
	// An outage that outlasts the hour is told once the hour is up, from
	// its own start.
	silent(hid, events.HostOfflineAfter+time.Minute)
	run(ing)
	clock = clock.Add(time.Hour)
	run(ing)
	if got := kinds(); got != "host_offline,host_back,host_offline" {
		t.Fatalf("an outage past the hour: %s, want a second host_offline", got)
	}
	// The same outage another hour on is still told once.
	clock = clock.Add(2 * time.Hour)
	run(ing)
	if got := kinds(); got != "host_offline,host_back,host_offline" {
		t.Fatalf("one outage told twice: %s", got)
	}

	// Removed while offline: cleared, and no back notice.
	if _, err := pool.Exec(ctx, "update hosts set state = 'retired' where id = $1", hid); err != nil {
		t.Fatal(err)
	}
	run(ing)
	var since *time.Time
	_ = pool.QueryRow(ctx, "select offline_since from hosts where id = $1", hid).Scan(&since)
	if got := kinds(); got != "host_offline,host_back,host_offline" || since != nil {
		t.Fatalf("a host removed while offline: %s, offline_since %v; want no back notice and a cleared mark", got, since)
	}
}

// TestHostOfflineOneNoticeForHostsDownTogether (I-2058): two hosts of one
// owner that go silent together are one notice naming both, under the
// plural subject, and an owner with no channel still gets the event.
func TestHostOfflineOneNoticeForHostsDownTogether(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	clock := time.Now()
	ing := events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	ing.SetNow(func() time.Time { return clock })
	pid, _, h1 := seedOn(t, pool)
	var owner uuid.UUID
	if err := pool.QueryRow(ctx, "select user_id from projects where id = $1", pid).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "update users set ntfy_url = null, notify_email = false where id = $1", owner); err != nil {
		t.Fatal(err)
	}
	h2 := store.NewID()
	if _, err := pool.Exec(ctx, "insert into hosts (id, name, state) values ($1, 'mini-2', 'ready')", h2); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "update hosts set owner_account_id = $1, state = 'unreachable', last_heartbeat_at = $3, name = case when name = 'mini-2' then name else 'mini-1' end where id = any($2)",
		owner, []uuid.UUID{h1, h2}, clock.Add(-events.HostOfflineAfter-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := ing.HostNotices(ctx, clock.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	var summaries []string
	rows, err := pool.Query(ctx, "select summary from events where project_id is null and user_id = $1 and kind = $2", owner, events.HostOfflineKind)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		summaries = append(summaries, s)
	}
	rows.Close()
	if len(summaries) != 1 || !strings.Contains(summaries[0], "mini-1") || !strings.Contains(summaries[0], "mini-2") {
		t.Fatalf("notices %q, want one naming mini-1 and mini-2", summaries)
	}
	one := notify.Subject(notify.Message{Kind: events.HostOfflineKind, Summary: events.HostOfflineMessage([]events.OfflineHost{{Name: "mini-1", Since: clock}}, clock)})
	if s := notify.Subject(notify.Message{Kind: events.HostOfflineKind, Summary: summaries[0]}); s == one {
		t.Fatalf("two hosts read under the one-host subject %q", s)
	}
	var outbox int
	_ = pool.QueryRow(ctx, "select count(*) from events_outbox o join events e on e.id = o.event_id where e.user_id = $1", owner).Scan(&outbox)
	if outbox != 0 {
		t.Fatalf("an owner with no channel got %d outbox rows", outbox)
	}
}
