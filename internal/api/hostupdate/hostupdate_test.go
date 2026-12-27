package hostupdate_test

import (
	"context"
	"io"
	"log/slog"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/heracraft/repose/internal/api/apitest"
	"github.com/heracraft/repose/internal/api/hostupdate"
	"github.com/heracraft/repose/internal/db/testdb"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

func TestMain(m *testing.M) { os.Exit(testdb.Run(m)) }

type sender struct {
	mu   sync.Mutex
	sent []*hostdv1.Command
}

func (s *sender) Send(_ context.Context, _ uuid.UUID, cmd *hostdv1.Command) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, cmd)
	return nil
}

func (s *sender) holds() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []int64
	for _, c := range s.sent {
		out = append(out, c.GetSetUpdateHold().GetUntilUnix())
	}
	return out
}

// Hello records the version and the last install once, counts a refused
// install once, and the hold the row asks for reaches the host once, then
// its clearing (DECISIONS I-2065, I-2066).
func TestHelloRecordsAndTheHoldIsDelivered(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	u := h.NewUser("holder")
	if _, err := h.Pool.Exec(h.Ctx, "update hosts set owner_account_id = $1, features = '{update_hold}' where id = $2", u.ID, h.HostID); err != nil {
		t.Fatal(err)
	}
	snd := &sender{}
	refused := prometheus.NewCounterVec(prometheus.CounterOpts{Name: "x"}, []string{"result"})
	s := &hostupdate.Service{Pool: h.Pool, Send: snd, Rollbacks: refused, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}

	hello := &hostdv1.Hello{HostdVersion: "2026.12.2", Features: []string{hostupdate.FeatureUpdateHold},
		LastUpdate: &hostdv1.UpdateReport{Outcome: "rolled_back", Version: "2026.12.3", From: "2026.12.2", At: 1796680000}}
	s.OnHello(h.Ctx, h.HostID, hello)
	s.OnHello(h.Ctx, h.HostID, hello) // the same report again: not a second rollback
	var version, outcome string
	if err := h.Pool.QueryRow(h.Ctx, "select hostd_version, update_outcome from hosts where id = $1", h.HostID).Scan(&version, &outcome); err != nil {
		t.Fatal(err)
	}
	if version != "2026.12.2" || outcome != "rolled_back" {
		t.Fatalf("row: version %q outcome %q", version, outcome)
	}
	if n := testutil.ToFloat64(refused.WithLabelValues("rolled_back")); n != 1 {
		t.Fatalf("rolled_back counted %v times, want 1", n)
	}
	if len(snd.holds()) != 0 {
		t.Fatalf("a host with no hold was sent %v", snd.holds())
	}

	until := time.Now().Add(24 * time.Hour).Truncate(time.Second)
	if err := s.SetHold(h.Ctx, h.HostID, &until); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(h.Ctx)
	s.Interval = 50 * time.Millisecond
	go s.Run(ctx)
	defer cancel()
	waitFor(t, func() bool { return len(snd.holds()) == 1 })
	if got := snd.holds()[0]; got != until.Unix() {
		t.Fatalf("sent hold %d, want %d", got, until.Unix())
	}
	time.Sleep(200 * time.Millisecond)
	if n := len(snd.holds()); n != 1 {
		t.Fatalf("the hold was sent %d times, want once", n)
	}
	// The host restarts and reports no hold: it is sent again.
	s.OnHello(h.Ctx, h.HostID, &hostdv1.Hello{Features: []string{hostupdate.FeatureUpdateHold}})
	waitFor(t, func() bool { return len(snd.holds()) == 2 })
	if err := s.SetHold(h.Ctx, h.HostID, nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { h := snd.holds(); return len(h) == 3 && h[2] == 0 })
}

func TestHeartbeatReportingAllowlistAndCache(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	u := h.NewUser("hb-holder")
	if _, err := h.Pool.Exec(h.Ctx, "update hosts set owner_account_id = $1, features = '{update_hold}' where id = $2", u.ID, h.HostID); err != nil {
		t.Fatal(err)
	}
	snd := &sender{}
	rollbacks := prometheus.NewCounterVec(prometheus.CounterOpts{Name: "test_refused_hb"}, []string{"result"})
	s := &hostupdate.Service{Pool: h.Pool, Send: snd, Rollbacks: rollbacks, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), ChannelCacheTTL: time.Minute}

	// Forged outcome and far-future timestamp must be ignored (no Prometheus label explosion, no frozen update_at).
	now := time.Now().Unix()
	s.OnHeartbeat(h.Ctx, h.HostID, &hostdv1.Heartbeat{LastUpdate: &hostdv1.UpdateReport{Outcome: "forged_label_dos", Version: "2026.12.2", At: now}})
	s.OnHeartbeat(h.Ctx, h.HostID, &hostdv1.Heartbeat{LastUpdate: &hostdv1.UpdateReport{Outcome: "rolled_back", Version: "2026.12.2", At: now + 86400}})
	if got := testutil.ToFloat64(rollbacks.WithLabelValues("forged_label_dos")); got != 0 {
		t.Fatalf("forged outcome counted: %v", got)
	}
	if got := testutil.ToFloat64(rollbacks.WithLabelValues("rolled_back")); got != 0 {
		t.Fatalf("far-future report counted: %v", got)
	}

	// Legitimate selftest_failed delivered via Heartbeat (no hostd restart) is recorded and counted.
	s.OnHeartbeat(h.Ctx, h.HostID, &hostdv1.Heartbeat{LastUpdate: &hostdv1.UpdateReport{Outcome: "selftest_failed", Version: "2026.12.3", From: "2026.12.2", At: now}})
	if got := testutil.ToFloat64(rollbacks.WithLabelValues("selftest_failed")); got != 1 {
		t.Fatalf("selftest_failed count = %v, want 1", got)
	}

	// Channel in-memory cache returns stored value without hitting Postgres within TTL.
	if b, err := s.Channel(h.Ctx); err != nil || b != nil {
		t.Fatalf("initial channel = %q, %v", b, err)
	}
	if _, err := h.Pool.Exec(h.Ctx, "insert into settings (key, value) values ($1, $2) on conflict (key) do update set value = excluded.value", hostupdate.ChannelSetting, `{"seq":1}`); err != nil {
		t.Fatal(err)
	}
	if b, err := s.Channel(h.Ctx); err != nil || b != nil {
		t.Fatalf("expected cached nil within TTL, got %q (%v)", b, err)
	}
	s.InvalidateChannelCache()
	if b, err := s.Channel(h.Ctx); err != nil || string(b) != `{"seq":1}` {
		t.Fatalf("after invalidate got %q (%v)", b, err)
	}

	// OnResult(!ok) clears update_hold_sent so the next deliver retries.
	until := time.Now().Add(time.Hour).Truncate(time.Second)
	if err := s.SetHold(h.Ctx, h.HostID, &until); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Pool.Exec(h.Ctx, "update hosts set update_hold_sent = $2 where id = $1", h.HostID, until.Unix()); err != nil {
		t.Fatal(err)
	}
	if !s.OnResult(h.Ctx, h.HostID, &hostdv1.Result{CommandId: hostupdate.HoldPrefix + "1", Ok: false, Error: &hostdv1.Error{Code: "internal"}}) {
		t.Fatal("OnResult returned false for hold command")
	}
	var sent *int64
	if err := h.Pool.QueryRow(h.Ctx, "select update_hold_sent from hosts where id = $1", h.HostID).Scan(&sent); err != nil || sent != nil {
		t.Fatalf("update_hold_sent = %v (%v), want nil so retry triggers", sent, err)
	}
}

func waitFor(t *testing.T, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !f() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A unified --fleet host (owner_account_id is null, features includes
// update_hold) receives SetUpdateHold commands, while a NixOS fleet host
// (no update_hold feature) is never sent a hold (DECISIONS I-2595).
func TestFleetHostHoldDeliveryFollowsFeature(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	if _, err := h.Pool.Exec(h.Ctx, "update hosts set owner_account_id = null, features = '{update_hold}' where id = $1", h.HostID); err != nil {
		t.Fatal(err)
	}
	nixosID := uuid.New()
	if _, err := h.Pool.Exec(h.Ctx, "insert into hosts (id, name, provider, state, features) values ($1, 'nixos-fleet', 'azure', 'ready', '{}')", nixosID); err != nil {
		t.Fatal(err)
	}
	snd := &sender{}
	s := &hostupdate.Service{Pool: h.Pool, Send: snd, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}

	until := time.Now().Add(6 * time.Hour).Truncate(time.Second)
	if err := s.SetHold(h.Ctx, h.HostID, &until); err != nil {
		t.Fatal(err)
	}
	if err := s.SetHold(h.Ctx, nixosID, &until); err != nil {
		t.Fatal(err)
	}
	// OnHello delivers the pending hold for the unified fleet host; NixOS host
	// does not advertise update_hold so OnHello delivers nothing to it.
	s.OnHello(h.Ctx, h.HostID, &hostdv1.Hello{HostdVersion: "2026.12.17", Features: []string{hostupdate.FeatureUpdateHold}})
	s.OnHello(h.Ctx, nixosID, &hostdv1.Hello{HostdVersion: "2026.12.17"})

	if holds := snd.holds(); len(holds) != 1 || holds[0] != until.Unix() {
		t.Fatalf("delivered holds = %v, want [%d] for unified fleet host only", holds, until.Unix())
	}
}

// The owner's freeze setting reaches the host once, is sent again when the
// host could not keep it, and what the host says is what the api shows
// (DECISIONS I-2722).
func TestTheFreezeSettingIsDelivered(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	u := h.NewUser("freezer")
	if _, err := h.Pool.Exec(h.Ctx, "update hosts set owner_account_id = $1, features = '{host_freeze}' where id = $2", u.ID, h.HostID); err != nil {
		t.Fatal(err)
	}
	snd := &sender{}
	s := &hostupdate.Service{Pool: h.Pool, Send: snd, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	hello := func(state, choice string, tpm bool) {
		s.OnHello(h.Ctx, h.HostID, &hostdv1.Hello{Features: []string{hostupdate.FeatureHostFreeze}, FreezeState: state, FreezeChoice: choice, FreezeTpm: tpm})
	}
	sent := func(want ...string) {
		t.Helper()
		snd.mu.Lock()
		defer snd.mu.Unlock()
		var got []string
		for _, c := range snd.sent {
			got = append(got, c.GetSetHostFreeze().GetFreeze())
		}
		if !slices.Equal(got, want) {
			t.Fatalf("sent %v, want %v", got, want)
		}
	}
	state := func() (st string, tpm bool) {
		t.Helper()
		if err := h.Pool.QueryRow(h.Ctx, "select freeze_state, freeze_tpm from hosts where id = $1", h.HostID).Scan(&st, &tpm); err != nil {
			t.Fatal(err)
		}
		return st, tpm
	}
	hello("no_tpm", "", false)
	sent()
	if err := s.SetFreeze(h.Ctx, h.HostID, "on"); err != nil {
		t.Fatal(err)
	}
	hello("no_tpm", "", false)
	sent("on")
	s.OnHeartbeat(h.Ctx, h.HostID, &hostdv1.Heartbeat{FreezeState: "on", FreezeChoice: "on", FreezeTpm: false})
	if st, tpm := state(); st != "on" || tpm {
		t.Fatalf("state %q tpm %v, want on/false", st, tpm)
	}
	hello("on", "on", false)
	sent("on")
	if !s.OnResult(h.Ctx, h.HostID, &hostdv1.Result{CommandId: hostupdate.FreezePrefix + "x", Error: &hostdv1.Error{Code: "internal"}}) {
		t.Fatal("not this package's result")
	}
	hello("no_tpm", "", false) // it lost the setting
	sent("on", "on")
	hello("rubbish", "on", true)
	if st, tpm := state(); st != "no_tpm" || tpm {
		t.Fatalf("a word nobody knows was stored: %q tpm=%v", st, tpm)
	}
	s.OnHeartbeat(h.Ctx, h.HostID, &hostdv1.Heartbeat{FreezeState: "on", FreezeChoice: "on", FreezeTpm: true})
	if st, tpm := state(); st != "on" || !tpm {
		t.Fatalf("after TPM heartbeat: state %q tpm %v, want on/true", st, tpm)
	}
}
