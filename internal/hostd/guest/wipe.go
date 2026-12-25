package guest

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/hostd/state"
	"github.com/heracraft/repose/internal/hostd/vsockclient"
)

// The wipe (DECISIONS I-2697). A Mac's hypervisor keeps every page a guest
// ever touched, and its balloon offers no free page reporting, so macOS
// has to compress or swap what a guest freed hours ago. Pages of zeros
// cost macOS next to nothing: its compressor stores one as a single word,
// and Apple's save skips it. So on a host that sets Config.WipeFreed,
// hostd has the guest write zeros over its free memory where a Linux host
// has it hand the pages back: before a rest, a freeze and a park, once it
// has been idle, and after each sample while it works. It is one dd in the
// guest through Exec; it leaves nothing behind, so a guest needs no update
// for it and an older hostd has nothing to undo.
const (
	// wipeMinMiB is the least worth a wipe: a boot alone leaves about
	// 300 MiB dirty.
	wipeMinMiB = 512
	// wipeMinWorkMiB is the same in a guest at work, which frees a little
	// all the time.
	wipeMinWorkMiB = 1024
	// wipeVMMiB is what macOS holds for a VM beside its guest's memory.
	wipeVMMiB = 250
	// What a wipe leaves alone: with 300 MiB left the kernel reclaimed
	// nothing from the programs beside it, with 100 it took page cache
	// (the owner's Mac mini, 2026-12-25), which a guest at rest has none of.
	wipeLeaveRestMiB = 100
	wipeLeaveWorkMiB = 512
)

// wipeScript's arguments: what the host holds for the guest's memory in
// MiB, the least worth a wipe, what to leave free, the drop_caches value
// (0 keeps the page cache), and 1 on the first call after a restore so
// /run/repose-wiped is re-anchored to the restored zero pages without
// running dd over them. Dirty is what the host holds beyond what the guest
// has in use, and no more than the guest freed since its last wipe of this
// boot, which /run/repose-wiped remembers as the kernel's count. Only that
// much is written: the kernel hands out the pages it was given back last
// first, so the wipe lands on the dirty ones and not on pages the guest
// never used (2.9 GiB wiped of 4.4 free grew the VM by 0.3). dd fills one
// buffer from /dev/zero and ends, with the kernel told to end it first
// should memory run short meanwhile. The file and the answer also carry
// how much of the free memory is zeros by now.
const wipeScript = `freed() { awk '$1 == "pgfree" { printf "%d", $2 / 256 }' /proc/vmstat; }
mib() { awk -v k="$1:" '$1 == k { printf "%d", $2 / 1024 }' /proc/meminfo; }
save() {
  tmp=/run/repose-wiped.$$
  if printf '%s %s\n' "$1" "$2" > "$tmp" && mv -f "$tmp" /run/repose-wiped; then return 0; fi
  rm -f "$tmp"; return 1
}
if [ "${5:-0}" = 1 ]; then
  free=$(mib MemFree)
  save "$(freed)" "$free" || true
  if [ "$4" = 0 ]; then echo "0 $free"; exit 0; fi
fi
[ "$4" = 0 ] || { sync; echo "$4" > /proc/sys/vm/drop_caches; }
free=$(mib MemFree) last= zero=0
n=$(( $1 - $(mib MemTotal) + free ))
if [ -r /run/repose-wiped ]; then
  read -r rl rz < /run/repose-wiped || true
  case $rl in ''|*[!0-9]*) ;; *) last=$rl ;; esac
  case $rz in ''|*[!0-9]*) ;; *) zero=$rz ;; esac
fi
[ "$zero" -le "$free" ] || zero=$free
if [ -n "$last" ]; then since=$(( $(freed) - last )); [ "$n" -le "$since" ] || n=$since; fi
[ "$n" -le $(( free - $3 )) ] || n=$(( free - $3 ))
if [ "$n" -lt "$2" ]; then echo "0 $zero"; exit 0; fi
( echo 1000 > /proc/self/oom_score_adj && exec dd if=/dev/zero of=/dev/null bs="${n}M" count=1 iflag=fullblock status=none ) || exit 3
zero=$(( zero + n ))
[ "$zero" -le "$free" ] || zero=$free
save "$(freed)" "$zero" || true
echo "$n $zero"
`

// wipeState is what the wipe remembers of each guest between samples.
type wipeState struct {
	mu   sync.Mutex
	busy map[string]chan struct{} // a wipe is running in it; closed at its end
	// zero is how much of what the host holds for the guest is zeros, in
	// bytes: heldNow leaves it out. No entry is a guest not asked since
	// this hostd started.
	zero map[string]uint64
	// restored is non-zero after zeroRestored until the first wipe
	// re-anchors /run/repose-wiped to the restored zero pages.
	restored map[string]uint64
}

// wipe asks a guest to zero its free memory and reports whether the
// guest's script ran to its end, which it also does when there was too
// little to wipe. drop is the drop_caches value written first, 0 to keep
// the page cache; footprint is what the host holds for the guest's VM, 0
// to ask; leave is the MiB it does not touch and least the MiB worth a
// wipe. A second wipe of the same guest waits for the first.
func (m *Manager) wipe(ctx context.Context, g *state.Guest, sess vsockclient.Session, why string, footprint uint64, drop, leave, least int) bool {
	wctx, cancel := context.WithTimeout(ctx, PrepareTimeout)
	defer cancel()
	w := &m.wiped
	w.mu.Lock()
	for w.busy[g.GuestID] != nil {
		other := w.busy[g.GuestID]
		w.mu.Unlock()
		select {
		case <-other:
		case <-wctx.Done():
			return false
		}
		w.mu.Lock()
	}
	done := make(chan struct{})
	w.busy[g.GuestID] = done
	restoredGen := w.restored[g.GuestID]
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		delete(w.busy, g.GuestID)
		w.mu.Unlock()
		close(done)
	}()

	if footprint == 0 && m.d.HeldBytes != nil {
		footprint, _ = m.d.HeldBytes(wctx, g.GuestID)
	}
	// Unknown reads as all of it: the wipe is then only less sparing.
	held := m.guestMemMiB(g)
	if footprint > 0 {
		held = min(held, max(footprint>>20, wipeVMMiB)-wipeVMMiB)
	}
	reset := "0"
	if restoredGen > 0 {
		reset = "1"
	}
	t0 := m.d.Now()
	r, err := sess.Exec(wctx, []string{"/bin/sh", "-c", wipeScript, "repose-wipe",
		strconv.FormatUint(held, 10), strconv.Itoa(least), strconv.Itoa(leave), strconv.Itoa(drop), reset}, uint32(PrepareTimeout/time.Second), "")
	if err != nil || r.GetExitCode() != 0 {
		m.log(g).Warn("guest free memory not wiped", "event", "guest_reclaim", "reason", why, "exit_code", r.GetExitCode())
		return false
	}
	// Guest-written: counts for the log and the guest's own held figure.
	var n, zero uint64
	_, _ = fmt.Sscan(string(r.GetStdout()), &n, &zero)
	w.mu.Lock()
	if restoredGen > 0 && w.restored[g.GuestID] == restoredGen {
		delete(w.restored, g.GuestID)
	}
	if restoredGen == 0 || zero > 0 || n > 0 {
		w.zero[g.GuestID] = min(zero, m.guestMemMiB(g)) << 20
	}
	w.mu.Unlock()
	log := m.log(g).Info
	if n == 0 {
		log = m.log(g).Debug
	}
	log("guest free memory wiped", "event", "guest_reclaim", "reason", why, "held_mib", held, "wiped_mib", n, "took_ms", m.d.Now().Sub(t0).Milliseconds())
	return true
}

func (m *Manager) setZero(id string, b uint64) {
	m.wiped.mu.Lock()
	m.wiped.zero[id] = b
	m.wiped.mu.Unlock()
}

// zeroRestored notes that a guest came back from a save: the VM then
// holds its whole size, and all the guest does not use is zeros, since a
// wipe runs before each save and a page the save lacks reads as zeros.
func (m *Manager) zeroRestored(id string) {
	if m.cfg.WipeFreed {
		m.wiped.mu.Lock()
		m.wiped.zero[id] = math.MaxUint64
		if m.wiped.restored == nil {
			m.wiped.restored = map[string]uint64{}
		}
		m.wiped.restored[id]++
		m.wiped.mu.Unlock()
	}
}

// forgetWipes drops what is remembered of a guest whose VM ended.
func (m *Manager) forgetWipes(id string) {
	m.wiped.mu.Lock()
	defer m.wiped.mu.Unlock()
	delete(m.wiped.zero, id)
	delete(m.wiped.restored, id)
}

// heldNow is what the host gives up for g, whose VM it holds footprint
// bytes for and which uses used bytes itself: without the zeros, which
// macOS packs to nothing when it needs the room, and never less than the
// guest uses, since some of its free memory it may not have touched yet.
// After a restore macOS's footprint passes the VM's size (9.7 GB for a VM
// of 8); it cannot hold more than that.
func (m *Manager) heldNow(g *state.Guest, footprint, used uint64) uint64 {
	size := m.guestMemMiB(g) << 20
	footprint = min(footprint, size+wipeVMMiB<<20)
	m.wiped.mu.Lock()
	defer m.wiped.mu.Unlock()
	z, ok := m.wiped.zero[g.GuestID]
	if !ok {
		return footprint
	}
	z = min(z, size-min(size, used))
	m.wiped.zero[g.GuestID] = z
	return max(footprint-min(z, footprint), min(footprint, used+wipeVMMiB<<20))
}

// wiping reports whether a wipe is running in the guest.
func (m *Manager) wiping(id string) bool {
	m.wiped.mu.Lock()
	defer m.wiped.mu.Unlock()
	return m.wiped.busy[id] != nil
}

// wipeWorking asks each guest of this sample to wipe what it freed, given
// what the host holds for it. A guest with too little to wipe answers in a
// millisecond, with how much of its memory is still zeros. Each is its own
// goroutine: the sampler never waits on a guest.
func (m *Manager) wipeWorking(ctx context.Context, held map[string]uint64) {
	if !m.cfg.WipeFreed {
		return
	}
	for id, b := range held {
		if !m.wiping(id) {
			go m.wipeByID(ctx, id, "working", b, 0, wipeLeaveWorkMiB, wipeMinWorkMiB)
		}
	}
}

// wipeByID is wipe for a guest that may have gone or rest by now.
func (m *Manager) wipeByID(ctx context.Context, id, why string, held uint64, drop, leave, least int) {
	g, err := m.d.State.GetGuest(id)
	if err != nil || g.State != StateRunning || m.restingMark(id) != nil {
		return
	}
	if sess, serr := m.session(id); serr == nil {
		m.wipe(ctx, g, sess, why, held, drop, leave, least)
	}
}
