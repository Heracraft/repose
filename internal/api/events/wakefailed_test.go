package events_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/api/metrics"
	"github.com/heracraft/repose/internal/db/testdb"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// The owner of a frozen machine that did not wake hears it once in
// WakeFailedEvery, however often it is tried (I-2733). An older hostd's
// warning names no guest and stays the operator's.
func TestAFailedWakeIsToldOnce(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	ing := events.New(pool, metrics.NewNop(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	pid, gid, hid := seedOn(t, pool)
	warn := func(id, guest string, want int) {
		t.Helper()
		if !ing.OnEvent(ctx, hid, &hostdv1.Event{EventId: id, Ts: time.Now().Unix(), Ev: &hostdv1.Event_HostWarning{HostWarning: &hostdv1.HostWarning{Kind: "guest_wake_failed", GuestId: guest}}}) {
			t.Fatal("not acked")
		}
		var n int
		if err := pool.QueryRow(ctx, "select count(*) from events where project_id = $1 and kind = $2", pid, events.WakeFailedKind).Scan(&n); err != nil || n != want {
			t.Fatalf("%s: told %d times, want %d (%v)", id, n, want, err)
		}
	}
	warn("w0", "", 0)
	warn("w1", gid.String(), 1)
	warn("w2", gid.String(), 1)
	if _, err := pool.Exec(ctx, "update events set ts = ts - interval '7 hours' where project_id = $1", pid); err != nil {
		t.Fatal(err)
	}
	warn("w3", gid.String(), 2)
}
