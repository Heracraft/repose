package guestd

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
)

// I-2353: Ping with clock_unix_ns > 0 steps the guest clock in-process and
// refreshes /run/repose/desktop/{last-client,last-cdp} without forking a shell.
func TestPingStepsClockAndTouchesDesktopStamps(t *testing.T) {
	h := newHarness(t)
	desktopDir := filepath.Join(h.paths.RunDir(), "desktop")
	mustMkdir(t, desktopDir)
	var stepped int64
	h.srv.cfg.StepClock = func(ns int64) error {
		stepped = ns
		return nil
	}

	// Plain Ping without clock_unix_ns does not step the clock.
	resp := h.do(t, &guestdv1.Request{Req: &guestdv1.Request_Ping{Ping: &guestdv1.Ping{}}})
	if !resp.GetOk() || resp.GetPing().GetClockSet() {
		t.Fatalf("plain ping: ok=%v clock_set=%v", resp.GetOk(), resp.GetPing().GetClockSet())
	}
	if stepped != 0 {
		t.Fatalf("plain ping stepped clock to %d", stepped)
	}

	// Ping with clock_unix_ns steps the clock and updates desktop stamp mtimes.
	want := time.Date(2026, 12, 16, 4, 30, 0, 123456000, time.UTC)
	resp = h.do(t, &guestdv1.Request{Req: &guestdv1.Request_Ping{Ping: &guestdv1.Ping{ClockUnixNs: want.UnixNano()}}})
	if !resp.GetOk() || !resp.GetPing().GetClockSet() {
		t.Fatalf("clock ping: ok=%v clock_set=%v", resp.GetOk(), resp.GetPing().GetClockSet())
	}
	if stepped != want.UnixNano() {
		t.Fatalf("stepped=%d, want %d", stepped, want.UnixNano())
	}
	for _, name := range []string{"last-client", "last-cdp"} {
		fi, err := os.Stat(filepath.Join(desktopDir, name))
		if err != nil {
			t.Fatalf("stat %s: %v", name, err)
		}
		if fi.ModTime().UTC().Truncate(time.Second) != want.Truncate(time.Second) {
			t.Fatalf("%s mtime %v, want %v", name, fi.ModTime().UTC(), want)
		}
	}

	// A failing StepClock reports clock_set=false so hostd falls back.
	h.srv.cfg.StepClock = func(int64) error { return errors.New("eperm") }
	resp = h.do(t, &guestdv1.Request{Req: &guestdv1.Request_Ping{Ping: &guestdv1.Ping{ClockUnixNs: want.UnixNano()}}})
	if !resp.GetOk() || resp.GetPing().GetClockSet() {
		t.Fatalf("failed clock ping: ok=%v clock_set=%v", resp.GetOk(), resp.GetPing().GetClockSet())
	}
}
