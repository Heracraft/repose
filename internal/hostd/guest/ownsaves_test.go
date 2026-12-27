package guest

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/park"
)

// own makes the harness a server of the account's own that says choice.
func (fh *parkHarness) own(choice string) *OwnFreeze {
	fh.t.Helper()
	o := &OwnFreeze{Key: &park.HostKey{Path: filepath.Join(fh.t.TempDir(), "key"), HasTPM: func() bool { return false },
		Run: func(_ context.Context, in []byte, _ ...string) ([]byte, error) { return in, nil }},
		Path: filepath.Join(fh.t.TempDir(), "choice"), Tools: func() bool { return true }}
	if err := o.Key.Ready(); err != nil {
		fh.t.Fatal(err)
	}
	if choice != "" {
		if err := o.set(choice); err != nil {
			fh.t.Fatal(err)
		}
	}
	fh.m.d.Park.Own = o
	return o
}

// A server that saves nothing now still brings back what it saved before
// (DECISIONS I-2721, I-2722): it thaws the frozen machine and restores the
// parked one, and freezes and parks nothing.
func TestAServerThatSavesNothingBringsBackWhatItSaved(t *testing.T) {
	fh := newFreezeHarness(t)
	fh.create(gid1)
	fh.create(gid2)
	fh.pauseOK(gid1)
	fh.pastFreezeLine(gid1)
	if n := fh.m.SaveRests(context.Background()); n != 1 {
		t.Fatalf("froze %d", n)
	}
	for _, r := range fh.m.ParkAll(context.Background(), ParkShutdown) {
		if r.GuestID == gid2 && r.Outcome != "parked" {
			t.Fatalf("park: %+v", r)
		}
	}
	fh.own(HeldOff)
	fh.nextStart("boot-b")
	if res := fh.m.UnparkAll(context.Background()); !fh.unitActive(gid2) {
		t.Fatalf("the parked machine was not restored: %+v", res)
	}
	if err := fh.m.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if fh.m.canFreeze() {
		t.Fatal("it says it can freeze")
	}
	if r := fh.mustOK(cmd(&hostdv1.FreezeGuest{GuestId: gid2, Reason: "user"})).GetFreeze(); r.GetFrozen() || r.GetWhyNot() != HeldOff {
		t.Fatalf("it froze: %+v", r)
	}
	if got := fh.m.ParkAll(context.Background(), ParkShutdown); len(got) != 0 {
		t.Fatalf("it parked: %+v", got)
	}
	if r := fh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"})); !r.GetWake().GetWasResting() || !fh.unitActive(gid1) {
		t.Fatalf("thaw: %+v", r)
	}
}

// A thaw on a server of the account's own needs the memory the machine had,
// and leaves the save alone when it is not there (DECISIONS I-2721).
func TestAThawOnAnOwnedHostNeedsTheMemoryTheMachineHad(t *testing.T) {
	fh := newFreezeHarness(t)
	fh.create(gid1)
	fh.pauseOK(gid1)
	fh.pastFreezeLine(gid1)
	if n := fh.m.SaveRests(context.Background()); n != 1 {
		t.Fatalf("froze %d", n)
	}
	rec := fh.restRecord(gid1)
	rec.MemoryBytes = 3 << 30
	if err := fh.m.restRecords().Put(rec); err != nil {
		t.Fatal(err)
	}
	fh.own(HeldOff)
	fh.m.cfg.Owned, fh.m.cfg.HostReserveBytes = true, OwnedReserveBytes
	free := uint64(3 << 30)
	fh.m.d.MemInfo = func() (uint64, uint64, error) { return 16 << 30, free, nil }
	r := fh.run(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"}))
	if r.GetOk() || !strings.Contains(r.GetError().GetMessage(), "not enough free memory") || !fh.m.restSaved(fh.guest(gid1)) {
		t.Fatalf("a wake with 3 GB free for a machine that had 3 GB: %+v", r)
	}
	free = 4 << 30
	fh.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "connect"}))
}

func TestWhetherAnOwnServerSaves(t *testing.T) {
	yes, no := func() bool { return true }, func() bool { return false }
	for name, c := range map[string]struct {
		tpm, seals, tools, tpmTools bool
		choice, want                string
		wantTPM                     bool
	}{
		"a TPM":                              {true, true, true, true, "", OwnFreezeOn, true},
		"a TPM, turned off":                  {true, true, true, true, HeldOff, HeldOff, true},
		"no TPM":                             {false, false, true, false, "", HeldNoTPM, false},
		"no TPM, turned on":                  {false, false, true, false, OwnFreezeOn, OwnFreezeOn, false},
		"a TPM without its library":          {true, false, true, false, "", HeldNoTools, false},
		"that, turned on":                    {true, false, true, false, OwnFreezeOn, HeldNoTools, false},
		"a TPM that takes no key":            {true, false, true, true, "", HeldNoTPM, false},
		"a TPM that takes no key, turned on": {true, false, true, true, OwnFreezeOn, OwnFreezeOn, false},
		"set up before it needed cryptsetup": {true, true, false, true, "", HeldNoTools, true},
		"that, turned on too":                {true, true, false, true, OwnFreezeOn, HeldNoTools, true},
		"no TPM, lacking cryptsetup":         {false, false, false, false, "", HeldNoTools, false},
		"no TPM, lacking cryptsetup, on":     {false, false, false, false, OwnFreezeOn, HeldNoTools, false},
	} {
		f := func(b bool) func() bool {
			if b {
				return yes
			}
			return no
		}
		k := &park.HostKey{Path: filepath.Join(t.TempDir(), "key"), HasTPM: f(c.tpm), HasTPMTools: f(c.tpmTools), Run: func(_ context.Context, in []byte, args ...string) ([]byte, error) {
			if strings.Contains(strings.Join(args, " "), "tpm2") && !c.seals {
				return nil, context.Canceled
			}
			return in, nil
		}}
		o := &OwnFreeze{Key: k, Path: filepath.Join(t.TempDir(), "choice"), Tools: f(c.tools)}
		if c.tools && c.choice != HeldOff && o.State() != HeldNoKey {
			t.Errorf("%s: saves with no key", name)
		}
		if o.TPM() {
			t.Errorf("%s: reports TPM before key loaded", name)
		}
		if err := k.Ready(); err != nil {
			t.Fatal(err)
		}
		if c.choice != "" {
			if err := o.set(c.choice); err != nil {
				t.Fatal(err)
			}
		}
		if got := o.State(); got != c.want {
			t.Errorf("%s: state %q, want %q", name, got, c.want)
		}
		if got := o.TPM(); got != c.wantTPM {
			t.Errorf("%s: tpm %v, want %v", name, got, c.wantTPM)
		}
		if again := (&OwnFreeze{Path: o.Path}).Choice(); again != c.choice {
			t.Errorf("%s: after a restart the choice is %q", name, again)
		}
	}
}

// An owned x86 server always advertises FeatureFreeze alongside FeatureHostFreeze
// in Hello (even while saves are held by no_tpm, no_tools, off or no_key), so
// explicit FreezeGuest reaches hostd for its real refusal reason and works at
// once after SetHostFreeze("on") without waiting for a reconnect (I-2722).
func TestOwnServerAdvertisesFreezeFeatureAndRefusesLive(t *testing.T) {
	fh := newFreezeHarness(t)
	var kicks atomic.Int32
	fh.m.d.HeartbeatKick = func() { kicks.Add(1) }
	fh.create(gid1)
	fh.own("") // no TPM, no choice -> no_tpm

	hello := fh.m.Hello()
	if !slices.Contains(hello.Features, FeatureFreeze) || !slices.Contains(hello.Features, FeatureHostFreeze) {
		t.Fatalf("Hello.Features = %v, want both %q and %q", hello.Features, FeatureFreeze, FeatureHostFreeze)
	}
	if hello.FreezeState != HeldNoTPM || hello.FreezeTpm {
		t.Fatalf("Hello freeze = state:%q tpm:%v, want no_tpm/false", hello.FreezeState, hello.FreezeTpm)
	}
	if fh.m.canFreeze() {
		t.Fatal("canFreeze() must stay false while savesHeld() != \"\"")
	}
	// Explicit FreezeGuest returns the real no_tpm refusal.
	if r := fh.mustOK(cmd(&hostdv1.FreezeGuest{GuestId: gid1, Reason: "user"})).GetFreeze(); r.GetFrozen() || r.GetWhyNot() != HeldNoTPM {
		t.Fatalf("freeze while no_tpm: %+v, want why_not=no_tpm", r)
	}
	// Turning freezing on kicks an immediate heartbeat and allows FreezeGuest
	// immediately with no reconnect.
	fh.mustOK(&hostdv1.Command{CommandId: "set-freeze-on", Cmd: &hostdv1.Command_SetHostFreeze{SetHostFreeze: &hostdv1.SetHostFreeze{Freeze: OwnFreezeOn}}})
	if kicks.Load() != 1 {
		t.Fatalf("HeartbeatKick count = %d, want 1", kicks.Load())
	}
	hb := fh.m.Heartbeat()
	if hb.FreezeState != OwnFreezeOn || hb.FreezeChoice != OwnFreezeOn || hb.FreezeTpm {
		t.Fatalf("Heartbeat after SetHostFreeze(on) = state:%q choice:%q tpm:%v", hb.FreezeState, hb.FreezeChoice, hb.FreezeTpm)
	}
	if r := fh.mustOK(cmd(&hostdv1.FreezeGuest{GuestId: gid1, Reason: "user"})).GetFreeze(); !r.GetFrozen() {
		t.Fatalf("freeze after SetHostFreeze(on): %+v, want frozen=true", r)
	}
}

// On an owned host, every guest boots with ownedClass() equal to the host's
// whole RAM. freezeRoom must sum actual RSS (memoryBytes) rather than class
// MemMiB so 3-4 machines with tens of GB free in the pool can still freeze
// (DECISIONS I-2722).
func TestOwnHostFreezeRoomWithMultipleMachines(t *testing.T) {
	cases := []struct {
		name      string
		ramGB     uint64
		poolGB    uint64
		poolFree  uint64
		machines  int
		rssMiB    uint64
		wantFroze bool
	}{
		{"16GB_3machines", 16, 40, 32, 3, 512, true},
		{"32GB_4machines", 32, 100, 88, 4, 512, true},
		{"64GB_4machines", 64, 160, 140, 4, 512, true},
		{"tight_pool_refuses", 16, 40, 8, 3, 512, false},
	}
	gids := []string{
		"11111111-1111-1111-1111-111111111111",
		"22222222-2222-2222-2222-222222222222",
		"33333333-3333-3333-3333-333333333333",
		"44444444-4444-4444-4444-444444444444",
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fh := newFreezeHarness(t)
			fh.own(OwnFreezeOn)
			fh.m.cfg.Owned = true
			fh.m.cfg.TotalMemBytes = tc.ramGB << 30
			fh.m.cfg.HostReserveBytes = OwnedReserveBytes
			fh.m.cfg.HostVCPUs = 8
			fh.m.d.MemInfo = func() (uint64, uint64, error) { return tc.ramGB << 30, (tc.ramGB - 2) << 30, nil }

			for i := 0; i < tc.machines; i++ {
				fh.create(gids[i])
				fh.sd.Units[GuestUnit(gids[i])].MemBytes = tc.rssMiB << 20
			}
			fh.lvm.PoolSize = tc.poolGB << 30
			fh.lvm.PoolFree = tc.poolFree << 30
			room := fh.m.freezeRoom(context.Background(), gids[0])
			if tc.wantFroze {
				if room < int64(tc.rssMiB<<20) {
					t.Fatalf("freezeRoom = %d, want >= %d", room, tc.rssMiB<<20)
				}
				// Idle freeze succeeds.
				fh.pauseOK(gids[0])
				fh.pastFreezeLine(gids[0])
				if n := fh.m.SaveRests(context.Background()); n != 1 {
					t.Fatalf("SaveRests froze %d, want 1 (held=%q)", n, fh.sampleOf(gids[0]).GetFreezeHeld())
				}
				// Explicit FreezeGuest on a second machine succeeds.
				if r := fh.mustOK(cmd(&hostdv1.FreezeGuest{GuestId: gids[1], Reason: "user"})).GetFreeze(); !r.GetFrozen() {
					t.Fatalf("explicit FreezeGuest: %+v, want frozen=true", r)
				}
			} else {
				if room != 0 {
					t.Fatalf("freezeRoom on tight pool = %d, want 0", room)
				}
				if r := fh.mustOK(cmd(&hostdv1.FreezeGuest{GuestId: gids[0], Reason: "user"})).GetFreeze(); r.GetFrozen() || r.GetWhyNot() != HeldNoRoom {
					t.Fatalf("explicit FreezeGuest on tight pool: %+v, want why_not=no_room", r)
				}
			}
		})
	}
}

// The pool of a server without a disk to spare is a file that starts empty:
// the pool has room, and the disk under it may not (DECISIONS I-2722).
func TestAFreezeLeavesRoomOnTheDiskUnderThePool(t *testing.T) {
	for name, c := range map[string]struct {
		free, unwritten uint64
		froze           int
	}{
		"5 GB free":                          {5 << 30, 50 << 30, 0},
		"enough free":                        {40 << 30, 50 << 30, 1},
		"5 GB free, the file has its blocks": {5 << 30, 0, 1},
	} {
		fh := newFreezeHarness(t)
		fh.own(OwnFreezeOn)
		fh.m.d.PoolFile = func() (uint64, uint64, bool) { return c.free, c.unwritten, true }
		fh.create(gid1)
		fh.pauseOK(gid1)
		fh.pastFreezeLine(gid1)
		if n := fh.m.SaveRests(context.Background()); n != c.froze {
			t.Errorf("%s: froze %d", name, n)
		}
		if held := fh.sampleOf(gid1).GetFreezeHeld(); c.froze == 0 && held != HeldNoRoom {
			t.Errorf("%s: held %q", name, held)
		}
	}
}

// A server nobody measured learns how fast it writes from its own saves.
func TestAnOwnServerLearnsItsRate(t *testing.T) {
	r := saveRate{path: filepath.Join(t.TempDir(), ".rate")}
	r.saw(100<<20, time.Second) // too small to say anything
	if r.get() != 0 {
		t.Fatalf("rate %d", r.get())
	}
	r.saw(3_000_000_000, 10*time.Second)
	r.saw(5_000_000_000, 10*time.Second)
	if again := (&saveRate{path: r.path}); again.get() != 400_000_000 {
		t.Fatalf("after a restart: %d", again.get())
	}
}
