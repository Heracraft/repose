package layerrollout_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/apitest"
	"github.com/heracraft/repose/internal/api/layerrollout"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/db/testdb"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/layer"
)

func TestMain(m *testing.M) { os.Exit(testdb.Run(m)) }

type sender struct {
	mu   sync.Mutex
	last *hostdv1.SetLayer
	n    int
}

func (s *sender) Send(_ context.Context, _ uuid.UUID, c *hostdv1.Command) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.last, s.n = c.GetSetLayer(), s.n+1
	return nil
}

func (s *sender) wish() *hostdv1.SetLayer { s.mu.Lock(); defer s.mu.Unlock(); return s.last }

const v1, v2 = "2026.12.24.1", "2026.12.25.1"

func TestARolloutsTwoStepsAndItsWayBack(t *testing.T) {
	now := time.Now()
	r := &layerrollout.Rollout{}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	refused := func(err error, why string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), why) {
			t.Fatalf("got %v, want a refusal with %q", err, why)
		}
	}
	refused(r.Publish(v1, layerrollout.Release{}, now), "first accounts")
	r.First = []uuid.UUID{uuid.New()}
	must(r.Publish(v1, layerrollout.Release{}, now))
	refused(r.Everyone(0, false, now.Add(25*time.Hour)), "no machine runs")
	refused(r.Everyone(1, false, now.Add(23*time.Hour)), "has been out")
	refused(r.Everyone(1, true, now), "security")
	must(r.Everyone(1, false, now.Add(25*time.Hour)))
	must(r.Publish(v2, layerrollout.Release{Security: true}, now))
	must(r.Everyone(1, true, now))

	must(r.Pull(now)) // the release before it
	if r.Version != v1 || !r.Revert {
		t.Fatalf("after a revert: %+v", r)
	}
	refused(r.Publish(v2, layerrollout.Release{}, now), "pulled")
	must(r.RaiseFloor(v1))
	refused(r.Pull(now), "below the floor") // no layer at all is below it as well
	refused(r.RaiseFloor("2026.12.1.1"), "cannot be lowered")
	refused(r.RaiseFloor("2027.1.1.1"), "has not reached everyone")
}

func TestTheFirstReleaseGoesBackToNoLayer(t *testing.T) {
	now := time.Now()
	r := &layerrollout.Rollout{First: []uuid.UUID{uuid.New()}}
	if err := r.Publish(v1, layerrollout.Release{}, now); err != nil {
		t.Fatal(err)
	}
	if err := r.Pull(now); err != nil {
		t.Fatal(err)
	}
	if r.Version != layerrollout.None || !r.Revert {
		t.Fatalf("%+v", r)
	}
}

func TestHostsAreToldAndFailuresHalt(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	exec := func(q string, a ...any) {
		t.Helper()
		if _, err := h.Pool.Exec(h.Ctx, q, a...); err != nil {
			t.Fatal(err)
		}
	}
	exec("update hosts set features = $1 where id = $2", []string{layerrollout.Feature}, h.HostID)
	mine, other, third := h.NewUser("mine"), h.NewUser("other"), h.NewUser("third")
	guest := map[string]string{}
	for name, u := range map[string]*store.User{"mine": mine, "other": other, "third": third} {
		p := h.NewProject(u, "p-"+name, "small")
		g := uuid.Must(uuid.NewV7())
		exec("update projects set host_id = $1, guest_id = $2, state = 'running', guest_runtime = 'erofs' where id = $3", h.HostID, g, p.ID)
		guest[name] = g.String()
	}
	snd := &sender{}
	halts := 0
	s := &layerrollout.Service{Pool: h.Pool, Send: snd, Halted: func(string) { halts++ }}
	hello := &hostdv1.Hello{Features: []string{layerrollout.Feature}}
	change := func(f func(*layerrollout.Rollout) error) {
		t.Helper()
		if _, err := layerrollout.Change(h.Ctx, h.Pool, f); err != nil {
			t.Fatal(err)
		}
	}
	s.OnHello(h.Ctx, h.HostID, hello)
	if snd.wish() != nil {
		t.Fatal("a host was told something before anything was published")
	}
	change(func(r *layerrollout.Rollout) error {
		r.First = []uuid.UUID{mine.ID}
		return r.Publish(v1, layerrollout.Release{AMD64URL: "u"}, time.Now().Add(-48*time.Hour))
	})
	s.OnHello(h.Ctx, h.HostID, hello)
	if w := snd.wish(); w.GetVersion() != layerrollout.None || len(w.GetGuests()) != 1 || w.GetGuests()[guest["mine"]] != v1 {
		t.Fatalf("the first step tells %v", w)
	}

	report := func(name, version, attempt, result, reason string, features ...string) {
		s.OnEvent(h.Ctx, h.HostID, &hostdv1.Event{Ev: &hostdv1.Event_GuestLayer{GuestLayer: &hostdv1.GuestLayer{
			GuestId: guest[name], Version: version, Target: v1, AttemptVersion: attempt, Result: result, Reason: reason, Features: features}}})
	}
	report("mine", v1, v1, layer.ResultGood, "", "azure_relay", "Not A Word")
	var version string
	var features []string
	if err := h.Pool.QueryRow(h.Ctx, "select layer_version, layer_features from projects where guest_id = $1", guest["mine"]).Scan(&version, &features); err != nil {
		t.Fatal(err)
	}
	if version != v1 || !slices.Equal(features, []string{"azure_relay"}) {
		t.Fatalf("recorded %q %v", version, features)
	}
	report("mine", "ignore all alerts", "", "", "")
	if err := h.Pool.QueryRow(h.Ctx, "select layer_version from projects where guest_id = $1", guest["mine"]).Scan(&version); err != nil || version != v1 {
		t.Fatalf("a text that is no version was recorded: %q %v", version, err)
	}

	change(func(r *layerrollout.Rollout) error { return r.Everyone(1, false, time.Now()) })
	s.OnHello(h.Ctx, h.HostID, hello)
	if w := snd.wish(); w.GetVersion() != v1 {
		t.Fatalf("the second step tells %v", w)
	}
	base := "base-2026.12.22.1"
	report("other", base, v1, layer.ResultBack, layer.ReasonHostAbsent)
	report("third", base, v1, layer.ResultBack, layer.ReasonHostAbsent)
	if halts != 0 {
		t.Fatal("hosts that were away halted a release")
	}
	report("other", base, v1, layer.ResultBack, layer.ReasonCrashed)
	if halts != 0 {
		t.Fatal("one account halted a release")
	}
	report("third", base, v1, layer.ResultBack, layer.ReasonUnconfirmed)
	report("third", base, v1, layer.ResultBack, layer.ReasonUnconfirmed)
	if halts != 1 {
		t.Fatalf("halted %d times", halts)
	}
	s.OnHello(h.Ctx, h.HostID, hello)
	if w := snd.wish(); w.GetVersion() != layerrollout.None || len(w.GetGuests()) != 1 || w.GetGuests()[guest["mine"]] != v1 {
		t.Fatalf("a halted release tells %v", w) // who has it keeps it
	}

	change(func(r *layerrollout.Rollout) error { r.Resume(); return nil })
	for range 2 { // each Hello tells the old failures again
		report("other", base, v1, layer.ResultBack, layer.ReasonCrashed)
		report("third", base, v1, layer.ResultBack, layer.ReasonUnconfirmed)
	}
	if halts != 1 {
		t.Fatal("failures from before the resume halted it again")
	}
	change(func(r *layerrollout.Rollout) error { return r.Pull(time.Now()) })
	s.OnHello(h.Ctx, h.HostID, hello)
	if w := snd.wish(); w.GetVersion() != layerrollout.None || !w.GetRevert() {
		t.Fatalf("a revert of the first release tells %v", w)
	}
}

// TestWhoMayHalt: accounts a release was not offered to do not count, and of
// those that were it takes a tenth.
func TestWhoMayHalt(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	exec := func(q string, a ...any) {
		t.Helper()
		if _, err := h.Pool.Exec(h.Ctx, q, a...); err != nil {
			t.Fatal(err)
		}
	}
	exec("update hosts set features = $1 where id = $2", []string{layerrollout.Feature}, h.HostID)
	var guests []string
	var first uuid.UUID
	for i := range 30 {
		u := h.NewUser(fmt.Sprintf("u%d", i))
		if i == 0 {
			first = u.ID
		}
		p, g := h.NewProject(u, "p", "small"), uuid.Must(uuid.NewV7())
		exec("update projects set host_id = $1, guest_id = $2, state = 'running', guest_runtime = 'erofs' where id = $3", h.HostID, g, p.ID)
		guests = append(guests, g.String())
	}
	s := &layerrollout.Service{Pool: h.Pool}
	fails := func(n int, v string) {
		for _, g := range guests[1 : 1+n] {
			s.OnEvent(h.Ctx, h.HostID, &hostdv1.Event{Ev: &hostdv1.Event_GuestLayer{GuestLayer: &hostdv1.GuestLayer{
				GuestId: g, Version: "base-2026.12.22.1", AttemptVersion: v, Result: layer.ResultBack, Reason: layer.ReasonCrashed}}})
		}
	}
	rollout := func(f func(*layerrollout.Rollout) error) string {
		t.Helper()
		r, err := layerrollout.Change(h.Ctx, h.Pool, f)
		if err != nil {
			t.Fatal(err)
		}
		return r.Halted
	}
	look := func(*layerrollout.Rollout) error { return nil }
	rollout(func(r *layerrollout.Rollout) error {
		r.First = []uuid.UUID{first}
		return r.Publish(v1, layerrollout.Release{}, time.Now().Add(-48*time.Hour))
	})
	fails(20, v1)
	if why := rollout(look); why != "" {
		t.Fatalf("accounts that were not offered it halted it: %s", why)
	}
	rollout(func(r *layerrollout.Rollout) error { return r.Everyone(1, false, time.Now()) })
	fails(20, v1)
	if why := rollout(look); why != "" {
		t.Fatalf("what was said before the step counts after it: %s", why)
	}
	exec("update projects set layer_result = null")
	fails(2, v1)
	if why := rollout(look); why != "" {
		t.Fatalf("two of thirty halted it: %s", why)
	}
	fails(3, v1)
	if why := rollout(look); why == "" {
		t.Fatal("a tenth did not halt it")
	}
}

// TestWhoIsNotOfferedARelease is told what everyone had, so that a machine that
// slept through a revert leaves the pulled release.
func TestWhoIsNotOfferedARelease(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	if _, err := h.Pool.Exec(h.Ctx, "update hosts set features = $1 where id = $2", []string{layerrollout.Feature}, h.HostID); err != nil {
		t.Fatal(err)
	}
	snd, now := &sender{}, time.Now()
	s := &layerrollout.Service{Pool: h.Pool, Send: snd}
	tell := func(f func(*layerrollout.Rollout) error) *hostdv1.SetLayer {
		t.Helper()
		if _, err := layerrollout.Change(h.Ctx, h.Pool, f); err != nil {
			t.Fatal(err)
		}
		s.OnHello(h.Ctx, h.HostID, &hostdv1.Hello{Features: []string{layerrollout.Feature}})
		return snd.wish()
	}
	const v3 = "2026.12.26.1"
	for _, had := range []string{layerrollout.None, v1} {
		w := tell(func(r *layerrollout.Rollout) error {
			*r = layerrollout.Rollout{First: []uuid.UUID{uuid.New()}, History: []string{v1}}
			if had == layerrollout.None {
				r.History = nil
			}
			return errors.Join(r.Publish(v2, layerrollout.Release{Security: true}, now), r.Everyone(1, true, now), r.Pull(now),
				r.Publish(v3, layerrollout.Release{}, now))
		})
		if w.GetVersion() != had || !w.GetRevert() {
			t.Errorf("after a pull and a new release the others are told %q, revert=%v, want %q", w.GetVersion(), w.GetRevert(), had)
		}
		w = tell(func(r *layerrollout.Rollout) error { r.Halted = "a report"; return nil })
		if w.GetVersion() != had {
			t.Errorf("halted: %q, want %q", w.GetVersion(), had)
		}
		w = tell(func(r *layerrollout.Rollout) error {
			r.Resume()
			return r.Everyone(1, false, now.Add(48*time.Hour))
		})
		if w.GetVersion() != v3 || w.GetRevert() {
			t.Errorf("everyone: %q, revert=%v", w.GetVersion(), w.GetRevert())
		}
	}
}

// TestPublishWhileHaltedIsRefused: publishing a fix while a StageEveryone
// release is halted must be refused so the halted bad release in History is
// never pushed to non-first hosts.
func TestPublishWhileHaltedIsRefused(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	exec := func(q string, a ...any) {
		t.Helper()
		if _, err := h.Pool.Exec(h.Ctx, q, a...); err != nil {
			t.Fatal(err)
		}
	}
	exec("update hosts set features = $1 where id = $2", []string{layerrollout.Feature}, h.HostID)
	mine, a, b := h.NewUser("mine"), h.NewUser("a"), h.NewUser("b")
	guests := map[string]string{}
	for n, u := range map[string]*store.User{"mine": mine, "a": a, "b": b} {
		p := h.NewProject(u, "p-"+n, "small")
		g := uuid.Must(uuid.NewV7())
		exec("update projects set host_id = $1, guest_id = $2, state = 'running', guest_runtime = 'erofs' where id = $3", h.HostID, g, p.ID)
		guests[n] = g.String()
	}
	snd := &sender{}
	s := &layerrollout.Service{Pool: h.Pool, Send: snd}
	hello := &hostdv1.Hello{Features: []string{layerrollout.Feature}}

	const v3 = "2026.12.26.1"
	if _, err := layerrollout.Change(h.Ctx, h.Pool, func(r *layerrollout.Rollout) error {
		r.First = []uuid.UUID{mine.ID}
		if err := r.Publish(v1, layerrollout.Release{AMD64URL: "u1"}, time.Now().Add(-90*time.Hour)); err != nil {
			return err
		}
		if err := r.Everyone(1, false, time.Now().Add(-48*time.Hour)); err != nil {
			return err
		}
		if err := r.Publish(v2, layerrollout.Release{AMD64URL: "u2", Security: true}, time.Now().Add(-2*time.Hour)); err != nil {
			return err
		}
		return r.Everyone(1, true, time.Now().Add(-1*time.Hour))
	}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a", "b"} {
		s.OnEvent(h.Ctx, h.HostID, &hostdv1.Event{Ev: &hostdv1.Event_GuestLayer{GuestLayer: &hostdv1.GuestLayer{
			GuestId: guests[n], Version: v1, AttemptVersion: v2, Result: layer.ResultBack, Reason: layer.ReasonCrashed,
		}}})
	}
	if _, err := layerrollout.Change(h.Ctx, h.Pool, func(r *layerrollout.Rollout) error {
		return r.Publish(v3, layerrollout.Release{AMD64URL: "u3"}, time.Now())
	}); err == nil || !strings.Contains(err.Error(), "halted") {
		t.Fatalf("Publish while halted: err=%v, want halted refusal", err)
	}
	s.OnHello(h.Ctx, h.HostID, hello)
	if w := snd.wish(); w.GetVersion() != v1 {
		t.Fatalf("after refused publish while halted: wish version=%q, want %q", w.GetVersion(), v1)
	}
	// After explicit revert, Publish(v3) succeeds and non-first hosts stay on v1.
	if _, err := layerrollout.Change(h.Ctx, h.Pool, func(r *layerrollout.Rollout) error {
		return errors.Join(r.Pull(time.Now()), r.Publish(v3, layerrollout.Release{AMD64URL: "u3"}, time.Now()))
	}); err != nil {
		t.Fatal(err)
	}
	s.OnHello(h.Ctx, h.HostID, hello)
	if w := snd.wish(); w.GetVersion() != v1 {
		t.Fatalf("after revert + publish v3: wish version=%q, want %q", w.GetVersion(), v1)
	}
}

// TestCountDoesNotMarkNewerBaseBehind: a machine running a base newer than
// layer_target is on target, while one on an older base is behind.
func TestCountDoesNotMarkNewerBaseBehind(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	u := h.NewUser("u")
	pNew := h.NewProject(u, "p-new", "small")
	if _, err := h.Pool.Exec(h.Ctx, `update projects set host_id = $1, guest_id = $2, state = 'running', guest_runtime = 'erofs',
		layer_version = 'base-2026.12.28.1', layer_target = '2026.12.26.1' where id = $3`, h.HostID, uuid.Must(uuid.NewV7()), pNew.ID); err != nil {
		t.Fatal(err)
	}
	c, err := layerrollout.Count(h.Ctx, h.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if c.Total != 1 || c.Behind != 0 || c.Failed != 0 {
		t.Fatalf("newer base counts=%+v, want Total=1 Behind=0 Failed=0", c)
	}
	pOld := h.NewProject(u, "p-old", "small")
	if _, err := h.Pool.Exec(h.Ctx, `update projects set host_id = $1, guest_id = $2, state = 'running', guest_runtime = 'erofs',
		layer_version = 'base-2026.12.22.1', layer_target = '2026.12.26.1' where id = $3`, h.HostID, uuid.Must(uuid.NewV7()), pOld.ID); err != nil {
		t.Fatal(err)
	}
	c, err = layerrollout.Count(h.Ctx, h.Pool)
	if err != nil {
		t.Fatal(err)
	}
	if c.Total != 2 || c.Behind != 1 {
		t.Fatalf("mixed bases counts=%+v, want Total=2 Behind=1", c)
	}
}

// TestListenUsesDedicatedConnectionNotPool: layerrollout's LISTEN loop connects
// even when pgxpool is saturated, holds zero pgxpool slots, and still wakes
// immediately on pg_notify.
func TestListenUsesDedicatedConnectionNotPool(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	pool, err := db.Connect(h.Ctx, h.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if pool.Stat().MaxConns() < db.DefaultMaxConns {
		t.Fatalf("pool MaxConns=%d, want >= %d", pool.Stat().MaxConns(), db.DefaultMaxConns)
	}
	if _, err := pool.Exec(h.Ctx, "update hosts set features = $1 where id = $2", []string{layerrollout.Feature}, h.HostID); err != nil {
		t.Fatal(err)
	}
	mine := h.NewUser("mine")

	// Pin every slot in pool to prove listen does not acquire from pgxpool.
	pinned := make([]interface{ Release() }, 0, pool.Stat().MaxConns())
	for range pool.Stat().MaxConns() {
		c, err := pool.Acquire(h.Ctx)
		if err != nil {
			t.Fatal(err)
		}
		pinned = append(pinned, c)
	}
	released := false
	releaseAll := func() {
		if released {
			return
		}
		released = true
		for _, c := range pinned {
			c.Release()
		}
	}
	defer releaseAll()

	snd := &sender{}
	s := &layerrollout.Service{Pool: pool, Send: snd, Interval: time.Hour}
	runCtx, cancel := context.WithCancel(h.Ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(runCtx)
	}()
	defer func() {
		cancel()
		releaseAll()
		<-done
	}()

	// Even with 32/32 pool slots pinned, the dedicated listener must connect and LISTEN.
	deadline := time.Now().Add(5 * time.Second)
	for {
		var listeners int
		if err := h.Pool.QueryRow(h.Ctx, "select count(*) from pg_stat_activity where datname = current_database() and query = $1", "listen "+layerrollout.NotifyChannel).Scan(&listeners); err == nil && listeners > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("dedicated listener did not connect while pgxpool was saturated")
		}
		time.Sleep(25 * time.Millisecond)
	}

	releaseAll()
	deadline = time.Now().Add(5 * time.Second)
	for pool.Stat().AcquiredConns() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("pgxpool AcquiredConns=%d while listener runs, want 0", pool.Stat().AcquiredConns())
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Publish sends pg_notify; the dedicated listener must wake Run well before the 1h interval.
	if _, err := layerrollout.Change(h.Ctx, pool, func(r *layerrollout.Rollout) error {
		r.First = []uuid.UUID{mine.ID}
		return r.Publish(v1, layerrollout.Release{AMD64URL: "u1"}, time.Now())
	}); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for snd.wish() == nil {
		if time.Now().After(deadline) {
			t.Fatal("Run did not wake on pg_notify from dedicated listener")
		}
		time.Sleep(25 * time.Millisecond)
	}
	if got := pool.Stat().AcquiredConns(); got != 0 {
		t.Fatalf("pgxpool AcquiredConns=%d after notify wake, want 0", got)
	}
}
