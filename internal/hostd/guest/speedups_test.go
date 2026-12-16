package guest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	hnet "github.com/heracraft/repose/internal/hostd/net"
	"github.com/heracraft/repose/internal/hostd/park"
	"github.com/heracraft/repose/internal/hostd/systemd"
)

type memPollSystemd struct {
	systemd.Systemd
	mu     sync.Mutex
	series []uint64
	idx    int
	calls  int
}

func (s *memPollSystemd) Show(ctx context.Context, unit string, props ...string) (map[string]string, error) {
	for _, p := range props {
		if p == "MemoryCurrent" {
			s.mu.Lock()
			s.calls++
			i := s.idx
			if i >= len(s.series) {
				i = len(s.series) - 1
			} else {
				s.idx++
			}
			v := s.series[i]
			s.mu.Unlock()
			return map[string]string{"MemoryCurrent": strconv.FormatUint(v, 10)}, nil
		}
	}
	return s.Systemd.Show(ctx, unit, props...)
}

// I-2353: a guest with --balloon runs compact_memory alongside drop_caches and
// polls MemoryCurrent until RSS stabilizes before calling vm.pause.
func TestPauseBalloonDrainCompactsAndSettlesRSS(t *testing.T) {
	origMax, origMin, origPoll, origStable := BalloonSettleMax, BalloonSettleMin, BalloonSettlePoll, BalloonSettleStable
	BalloonSettleMax = 2 * time.Second
	BalloonSettleMin = 30 * time.Millisecond
	BalloonSettlePoll = 15 * time.Millisecond
	BalloonSettleStable = 30 * time.Millisecond
	defer func() {
		BalloonSettleMax, BalloonSettleMin, BalloonSettlePoll, BalloonSettleStable = origMax, origMin, origPoll, origStable
	}()

	h := newHarness(t, func(c *Config) { c.FreePageReporting = true })
	ms := &memPollSystemd{
		Systemd: h.sd,
		series: []uint64{
			3 << 30, // before drop_caches
			2 << 30, // poll 1: dropping
			1 << 30, // poll 2: still dropping
			1 << 30, // poll 3: stable
			1 << 30, // poll 4: stable -> exits early
		},
	}
	h.m.d.Systemd = ms
	var sawCompact atomic.Bool
	h.gopts.OnExec = func(argv []string) *guestdv1.ExecResult {
		if len(argv) >= 3 && strings.Contains(argv[2], "compact_memory") && strings.Contains(argv[2], "drop_caches") {
			sawCompact.Store(true)
		}
		return &guestdv1.ExecResult{ExitCode: 0}
	}
	h.create(gid1)
	h.pauseOK(gid1)
	if !sawCompact.Load() {
		t.Fatal("pause did not run drop_caches + compact_memory for a ballooned guest")
	}
	ms.mu.Lock()
	calls := ms.calls
	ms.mu.Unlock()
	if calls < 4 {
		t.Fatalf("expected RSS drop polling (>=4 MemoryCurrent reads), got %d", calls)
	}
}

// I-2353: if an SSH session opens while the balloon settles before pause, the
// pause refuses with whyInUse instead of freezing the user mid-keystroke.
func TestPauseRefusesIfSessionOpensDuringBalloonSettle(t *testing.T) {
	origMax, origMin, origPoll, origStable := BalloonSettleMax, BalloonSettleMin, BalloonSettlePoll, BalloonSettleStable
	BalloonSettleMax = 300 * time.Millisecond
	BalloonSettleMin = 20 * time.Millisecond
	BalloonSettlePoll = 10 * time.Millisecond
	BalloonSettleStable = 20 * time.Millisecond
	defer func() {
		BalloonSettleMax, BalloonSettleMin, BalloonSettlePoll, BalloonSettleStable = origMax, origMin, origPoll, origStable
	}()

	h := newHarness(t, func(c *Config) { c.FreePageReporting = true })
	ms := &memPollSystemd{Systemd: h.sd, series: []uint64{2 << 30, 2 << 30}}
	h.m.d.Systemd = ms
	var attached atomic.Bool
	h.gopts.OnSample = func() *guestdv1.SampleResult {
		var ssh uint32
		if attached.Load() {
			ssh = 1
		}
		return &guestdv1.SampleResult{Signals: &hostdv1.GuestSignals{GuestdOk: true, SshSessions: ssh}}
	}
	// Simulate a user attaching during drop_caches/settle.
	h.gopts.OnExec = func(argv []string) *guestdv1.ExecResult {
		if len(argv) >= 3 && strings.Contains(argv[2], "drop_caches") {
			attached.Store(true)
		}
		return &guestdv1.ExecResult{ExitCode: 0}
	}
	h.create(gid1)
	res := h.mustOK(cmd(&hostdv1.PauseGuest{GuestId: gid1, Reason: PauseReasonIdle}))
	if p := res.GetPause(); p.GetPaused() || p.GetWhyNot() != whyInUse {
		t.Fatalf("pause during session open: %+v, want refused %q", p, whyInUse)
	}
}

// I-2353: wake steps the clock in-process via PingClock when guestd supports
// it (zero Exec forks), and falls back to Exec date on older guestd.
func TestWakeFastClockStepSkipsExecAndFallsBack(t *testing.T) {
	t.Run("in-process ping clock skips exec", func(t *testing.T) {
		h := newHarness(t, nil)
		var stepped atomic.Int64
		h.gopts.ClockStep = true
		h.gopts.OnClockStep = func(ns int64) { stepped.Store(ns) }
		var clockExecs atomic.Int32
		h.gopts.OnExec = func(argv []string) *guestdv1.ExecResult {
			if len(argv) >= 3 && strings.Contains(argv[2], "date -u -s") {
				clockExecs.Add(1)
			}
			return &guestdv1.ExecResult{ExitCode: 0}
		}
		h.create(gid1)
		h.pauseOK(gid1)
		h.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"}))
		if clockExecs.Load() != 0 {
			t.Fatalf("expected 0 clock Exec calls on new guestd, got %d", clockExecs.Load())
		}
		if stepped.Load() == 0 {
			t.Fatal("PingClock did not carry clock_unix_ns")
		}
	})

	t.Run("older guestd falls back to exec date", func(t *testing.T) {
		h := newHarness(t, nil)
		h.gopts.ClockStep = false
		var clockExecs atomic.Int32
		h.gopts.OnExec = func(argv []string) *guestdv1.ExecResult {
			if len(argv) >= 3 && strings.Contains(argv[2], "date -u -s") {
				clockExecs.Add(1)
			}
			return &guestdv1.ExecResult{ExitCode: 0}
		}
		h.create(gid1)
		h.pauseOK(gid1)
		h.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"}))
		if clockExecs.Load() != 1 {
			t.Fatalf("expected 1 fallback clock Exec call on old guestd, got %d", clockExecs.Load())
		}
	})
}

type barrierSealer struct {
	park.Sealer
	arrived chan struct{}
	goAhead chan struct{}
}

func (b *barrierSealer) Unwrap(ctx context.Context, w []byte, id string) ([]byte, error) {
	close(b.arrived)
	select {
	case <-b.goAhead:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return b.Sealer.Unwrap(ctx, w, id)
}

type barrierNet struct {
	hnet.Net
	arrived chan struct{}
	goAhead chan struct{}
	failTap error
}

func (b *barrierNet) AddTap(ctx context.Context, tap string) error {
	if b.failTap != nil {
		return b.failTap
	}
	if b.arrived != nil {
		close(b.arrived)
		select {
		case <-b.goAhead:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return b.Net.AddTap(ctx, tap)
}

// I-2353: thawRest executes Sealer.Unwrap + Image.Open concurrently with
// restoreSurroundingsPrepared (tap/nft/tc/virtiofsd). A mutual barrier proves
// true concurrency (serial execution would deadlock until timeout).
func TestThawRunsUnwrapOpenAndSurroundingsConcurrently(t *testing.T) {
	fh := newFreezeHarness(t)
	fh.create(gid1)
	fh.pauseOK(gid1)
	fh.pastFreezeLine(gid1)
	if n := fh.m.SaveRests(context.Background()); n != 1 {
		t.Fatalf("SaveRests %d, want 1", n)
	}

	sealerArrived, netArrived := make(chan struct{}), make(chan struct{})
	release := make(chan struct{})
	fh.m.d.Park.Sealer = &barrierSealer{Sealer: fh.sealer, arrived: sealerArrived, goAhead: release}
	fh.m.d.Net = &barrierNet{Net: fh.net, arrived: netArrived, goAhead: release}

	done := make(chan *hostdv1.Result, 1)
	go func() {
		done <- fh.run(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"}))
	}()

	// Wait for BOTH goroutines to enter concurrently; serial code cannot reach both.
	select {
	case <-sealerArrived:
	case <-time.After(3 * time.Second):
		t.Fatal("Sealer.Unwrap did not start")
	}
	select {
	case <-netArrived:
	case <-time.After(3 * time.Second):
		t.Fatal("restoreSurroundings did not run concurrently with Sealer.Unwrap")
	}
	close(release)

	res := <-done
	if !res.GetOk() {
		t.Fatalf("parallel thaw failed: %+v", res.GetError())
	}
}

// I-2353: if restoreSurroundings fails after Image.Open succeeds, thawRest
// closes the image volume and keeps the save intact for a retry.
func TestThawParallelFailureClosesOpenedImageAndKeepsSave(t *testing.T) {
	fh := newFreezeHarness(t)
	fh.create(gid1)
	fh.pauseOK(gid1)
	fh.pastFreezeLine(gid1)
	if n := fh.m.SaveRests(context.Background()); n != 1 {
		t.Fatalf("SaveRests %d, want 1", n)
	}
	fh.m.d.Net = &barrierNet{Net: fh.net, failTap: errors.New("tap failed")}
	res := fh.run(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"}))
	if res.GetOk() {
		t.Fatal("expected thaw to fail when tap setup fails")
	}
	fh.img.mu.Lock()
	stillOpen := fh.img.open[restImageName(gid1)]
	stillHasVol := fh.img.vols[restImageName(gid1)] != ""
	fh.img.mu.Unlock()
	if stillOpen {
		t.Fatal("image volume left open after parallel surroundings failure")
	}
	if !stillHasVol || !fh.m.restSaved(fh.guest(gid1)) {
		t.Fatal("transient surroundings failure lost the rest save")
	}
}

type blockingRemoveImage struct {
	ParkImage
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingRemoveImage) Remove(ctx context.Context, id, dir string) error {
	if strings.HasPrefix(id, restImagePrefix) {
		b.once.Do(func() { close(b.started) })
		select {
		case <-b.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return b.ParkImage.Remove(ctx, id, dir)
}

// I-2353: post-thaw Image.Remove runs asynchronously off the wake critical
// path, while a subsequent re-freeze waits cleanly for it to finish.
func TestThawAsyncDiscardDoesNotBlockWakeAndSerializesRefreeze(t *testing.T) {
	fh := newFreezeHarness(t)
	fh.create(gid1)
	fh.pauseOK(gid1)
	fh.pastFreezeLine(gid1)
	if n := fh.m.SaveRests(context.Background()); n != 1 {
		t.Fatalf("SaveRests %d, want 1", n)
	}

	blk := &blockingRemoveImage{
		ParkImage: fh.img,
		started:   make(chan struct{}),
		release:   make(chan struct{}),
	}
	fh.m.d.Park.Image = blk

	// WakeGuest must return while Image.Remove is still blocked!
	wakeDone := make(chan *hostdv1.Result, 1)
	go func() {
		wakeDone <- fh.run(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"}))
	}()
	select {
	case res := <-wakeDone:
		if !res.GetOk() {
			t.Fatalf("wake failed: %+v", res.GetError())
		}
	case <-time.After(5 * time.Second):
		close(blk.release)
		t.Fatal("WakeGuest blocked on async Image.Remove")
	}
	select {
	case <-blk.started:
	case <-time.After(2 * time.Second):
		close(blk.release)
		t.Fatal("async Image.Remove did not start")
	}
	// Record was deleted synchronously even though volume removal is in flight.
	if fh.m.restSaved(fh.guest(gid1)) {
		close(blk.release)
		t.Fatal("restSaved still true after thaw")
	}

	// Pause again and attempt re-freeze: SaveRests must wait for blk.release.
	fh.pauseOK(gid1)
	fh.pastFreezeLine(gid1)
	refreezeDone := make(chan int, 1)
	go func() {
		refreezeDone <- fh.m.SaveRests(context.Background())
	}()
	select {
	case n := <-refreezeDone:
		close(blk.release)
		t.Fatalf("re-freeze ran before prior async discard finished (n=%d)", n)
	case <-time.After(80 * time.Millisecond):
	}
	close(blk.release)
	select {
	case n := <-refreezeDone:
		if n != 1 {
			t.Fatalf("re-freeze returned %d, want 1", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("re-freeze did not complete after async discard released")
	}
}

// I-2353: settleRestSaves reaps any rest.removing-* directories left behind by
// a crash during async Mac save-directory deletion.
func TestSettleRestSavesReapsLeftoverRemovingDirs(t *testing.T) {
	fh := newFreezeHarness(t)
	fh.create(gid1)
	stale := filepath.Join(fh.m.guestDir(gid1), "rest.removing-12345")
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	fh.m.settleRestSaves(context.Background())
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("leftover removing dir still exists: %v", err)
	}
}
