package app

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/hostd/guest"
	"github.com/heracraft/repose/internal/hostd/park"
)

// hangingSealer is a vault that never answers.
type hangingSealer struct{ refreshed chan struct{} }

func (h *hangingSealer) Ready() error { return nil }
func (h *hangingSealer) Refresh(ctx context.Context) error {
	<-ctx.Done()
	close(h.refreshed)
	return ctx.Err()
}
func (h *hangingSealer) Wrap([]byte) ([]byte, string, error) { return nil, "", nil }
func (h *hangingSealer) Unwrap(context.Context, []byte, string) ([]byte, error) {
	return nil, nil
}

// The start's key fetch does not hold the reconcile, and so Hello, back:
// with the vault unreachable the restore's own 90 s unwrap bound is the
// whole wait (host-stg-01, 2026-10-12: the fetch added 30 s).
func TestKeyFetchAtStartDoesNotBlock(t *testing.T) {
	s := &hangingSealer{refreshed: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	start := time.Now()
	refreshKeyAtStart(ctx, s, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if d := time.Since(start); d > time.Second {
		t.Fatalf("refreshKeyAtStart held the start for %s", d)
	}
	cancel()
	select {
	case <-s.refreshed:
	case <-time.After(5 * time.Second):
		t.Fatal("the fetch never ended after hostd's context did")
	}
}

// cr-idle P1-1: reading saves and making them are switched apart. Every
// Linux hostd reads and settles the saves under <state>/rest; only the
// idle pause, a freeze line and the park's key make new ones.
func TestFreezeSetupReadsSavesWhateverTheSwitch(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	key := &hangingSealer{refreshed: make(chan struct{})}
	for _, c := range []struct {
		name               string
		pause, park, mac   bool
		after              time.Duration
		sealer             bool
		wantLoop, wantRead bool
	}{
		{"on", true, true, false, time.Hour, true, true, true},
		{"freeze-after 0", true, true, false, 0, true, false, true},
		{"pause rolled back", false, true, false, time.Hour, true, false, true},
		{"no key", true, false, false, time.Hour, false, false, true},
		{"mac", true, true, true, time.Hour, true, false, false},
	} {
		o := Options{StateDir: "/var/lib/repose/hostd", PauseIdle: c.pause, FreezeAfter: c.after}
		cfg := guest.Config{Park: guest.ParkConfig{Enabled: c.park}}
		d := guest.Deps{Park: guest.ParkDeps{Image: &park.Image{}}}
		if c.sealer {
			d.Park.Sealer = key
		}
		loop := freezeSetup(o, c.mac, &cfg, &d, log)
		read := d.RestEncrypted && cfg.Park.RestRecordDir == "/var/lib/repose/hostd/rest"
		if loop != c.wantLoop || read != c.wantRead || (d.RestBySave != nil) != c.wantLoop {
			t.Errorf("%s: loop %v read %v freezes %v; want loop %v read %v", c.name, loop, read, d.RestBySave != nil, c.wantLoop, c.wantRead)
		}
	}
}
