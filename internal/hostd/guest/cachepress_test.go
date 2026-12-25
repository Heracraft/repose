package guest

import (
	"context"
	"strings"
	"testing"
	"time"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
)

// On a host short of memory the machine that grew drops its page cache, and
// then the one that holds the most. One that gives back nothing is let
// alone and the next is asked; with room again nobody is (I-2696).
func TestAShortHostAsksForPageCache(t *testing.T) {
	o := newOwnedHarness(t)
	asked := make(chan string, 16)
	answer := func(id string, left uint64) {
		o.gopts.OnExec = func(argv []string) *guestdv1.ExecResult {
			if len(argv) == 3 && strings.Contains(argv[2], "drop_caches") {
				o.guestMem.Store(id, left)
				asked <- id
			}
			return nil
		}
		o.createClass(id, "large")
	}
	answer(gid1, 3<<30)
	answer(gid2, 5<<30) // all of it its programs'
	answer(gid3, 1<<30)
	o.guestMem.Store(gid1, uint64(4<<30))
	o.guestMem.Store(gid2, uint64(5<<30))
	o.guestMem.Store(gid3, uint64(1<<30))
	t0 := time.Unix(1_800_000_000, 0)
	at := func(d time.Duration) { o.clock.Store(t0.Add(d).UnixNano()); o.m.guardTick(context.Background()) }
	next := func(want string) {
		t.Helper()
		select {
		case got := <-asked:
			if got != want {
				t.Fatalf("%s was asked, want %s", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s was not asked", want)
		}
	}
	at(0)
	if len(asked) != 0 {
		t.Fatal("asked on a host with room")
	}
	o.avail.Store(3 << 30)
	o.guestMem.Store(gid3, uint64(2<<30)) // it writes
	at(time.Second)
	next(gid3)
	at(2 * time.Second) // its turn
	time.Sleep(50 * time.Millisecond)
	if len(asked) != 0 {
		t.Fatal("another machine paid while the writer let go")
	}
	o.guestMem.Store(gid3, uint64(512<<20))
	at(40 * time.Second) // nobody takes memory now
	time.Sleep(50 * time.Millisecond)
	if len(asked) != 0 {
		t.Fatal("a machine that took nothing was asked while half the room was left")
	}
	o.avail.Store(1 << 30)
	at(41 * time.Second)
	next(gid2)
	at(42 * time.Second)
	next(gid1)
	o.avail.Store(12 << 30)
	at(80 * time.Second)
	time.Sleep(50 * time.Millisecond)
	if len(asked) != 0 {
		t.Fatal("asked again with room")
	}
}
