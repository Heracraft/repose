package guest

import (
	"context"
	"os"
	"testing"
)

// A Mac re-added after `repose host rm --local` (review-mac 2026-12-06,
// ENG-407): the old machines' launchd jobs still ran, the new hostd knew
// neither their records nor their directories, and it only logged
// "orphan guest unit", so the fresh host started 9.7 GB short. A guest
// unit with no record and no directory is one nothing can manage or
// adopt: Reconcile stops it and its memory comes back.
func TestReconcileStopsAnOrphanItCannotAdopt(t *testing.T) {
	h := newHarness(t, nil)
	h.create(gid1) // a guest this hostd knows, its directory where it reads it
	const orphan = "01a24b74-0000-7000-8000-000000000001"
	if err := h.sd.Run(context.Background(), GuestUnit(orphan), nil, []string{"cloud-hypervisor"}); err != nil {
		t.Fatal(err)
	}
	if err := h.m.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	active, _ := h.sd.IsActive(context.Background(), GuestUnit(orphan))
	t.Logf("orphan unit active after reconcile: %v; ops %v", active, h.sd.Ops)
	if active {
		t.Fatal("an orphan guest unit with nothing to adopt still runs after reconcile")
	}
}

// A hostd that reads the wrong state or the wrong guests directory sees
// every running guest as an orphan with no directory: after an upgrade
// that moves either, or with the guests directory unmounted, stopping
// them would kill every tenant VM on the host (day-2 review of I-2010,
// r20261207-1). Reconcile stops an orphan only when the state lists
// guests and at least one of their directories is where it reads them;
// otherwise it leaves every unit running.
func TestReconcileNeverStopsGuestsItCannotSee(t *testing.T) {
	const a = "01a24b74-0000-7000-8000-00000000000a"
	const b = "01a24b74-0000-7000-8000-00000000000b"
	ctx := context.Background()
	run := func(t *testing.T, h *harness, ids ...string) {
		t.Helper()
		for _, id := range ids {
			if err := h.sd.Run(ctx, GuestUnit(id), nil, []string{"cloud-hypervisor"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	running := func(t *testing.T, h *harness, ids ...string) {
		t.Helper()
		for _, id := range ids {
			if on, _ := h.sd.IsActive(ctx, GuestUnit(id)); !on {
				t.Fatalf("reconcile stopped %s, a guest it could not see: %v", id, h.sd.Ops)
			}
		}
	}

	t.Run("an empty state", func(t *testing.T) {
		// A fresh or moved state file: no record of anything, every
		// unit an orphan.
		h := newHarness(t, nil)
		run(t, h, a, b)
		if err := h.m.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
		running(t, h, a, b)
	})
	t.Run("a guests directory that is not there", func(t *testing.T) {
		// The state knows gid1; its directory and the whole guests
		// directory are gone (unmounted, or moved by an upgrade).
		h := newHarness(t, nil)
		h.create(gid1)
		run(t, h, a)
		if err := os.RemoveAll(h.cfg.GuestsDir); err != nil {
			t.Fatal(err)
		}
		if err := h.m.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
		running(t, h, a)
	})
	t.Run("a guests directory without the known guests", func(t *testing.T) {
		// An empty directory where the guests directory was (a mount
		// point left bare): known guests' directories are missing too.
		h := newHarness(t, nil)
		h.create(gid1)
		run(t, h, a)
		if err := os.RemoveAll(h.cfg.GuestsDir); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(h.cfg.GuestsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := h.m.Reconcile(ctx); err != nil {
			t.Fatal(err)
		}
		running(t, h, a)
	})
}
