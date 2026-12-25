package guest

import (
	"context"
	"errors"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/state"
)

// Memory commit on a host whose VMs keep what they touch (a Mac, VZ:
// nothing comes back while a machine runs, DECISIONS I-1666). Three 12 GiB
// machines on a 24 GB Mac each filled their memory with a build's page
// cache, macOS swapped 5.6-8.0 GB and the builds stalled (d2-lab,
// 2026-11-26 21:59Z). So the machines' configured memory together stays
// within Config.CommitMemMiB: a start gets the class's memory when it
// fits, less when the running machines have taken some, and is refused
// below MinCommitMiB.

// MinCommitMiB is the least memory a machine starts with when the host is
// nearly committed.
const MinCommitMiB = 2048

// committedMiB is what the guests holding memory, other than except, were
// started with: running, starting, stopping or resting (a guest resting as
// a save holds none now, but takes it back at its wake).
func (m *Manager) committedMiB(except string) uint64 {
	gs, err := m.d.State.ListGuests()
	if err != nil {
		return 0
	}
	res := m.reservations()
	var n uint64
	for id, r := range res {
		if id != except {
			n += r.mib
		}
	}
	for _, g := range gs {
		if _, held := res[g.GuestID]; g.GuestID == except || held {
			continue
		}
		if m.restSaved(g) {
			// Resting as a save file: macOS has all of its memory
			// (DECISIONS I-1712). It takes it back at its wake, which
			// checks for room first (restoreRest).
			continue
		}
		switch g.State {
		case StateRunning, StateStarting, StateStopping:
			n += m.guestMemMiB(g)
		}
	}
	return n
}

// guestMemMiB is the memory a guest was started with.
func (m *Manager) guestMemMiB(g *state.Guest) uint64 {
	if g.MemMiB > 0 {
		return g.MemMiB
	}
	return m.classOf(g.Class).MemMiB
}

// commitSize is the memory g starts with now.
func (m *Manager) commitSize(g *state.Guest) (uint64, *Error) {
	want := m.classOf(g.Class).MemMiB
	used := m.committedMiB(g.GuestID)
	left := uint64(0)
	if m.cfg.CommitMemMiB > used {
		left = m.cfg.CommitMemMiB - used
	}
	size := min(want, left)
	size -= size % 128
	if size < MinCommitMiB {
		// Not the words "not enough free memory": the api turns those into
		// its free-memory sentence, which would name macOS's free figure,
		// not what the running machines hold.
		return 0, errf(CodeInsufficientCapacity, "the machines running on this host hold %d of the %d MiB it gives its machines, and one starts with at least %d MiB: stop one first", used, m.cfg.CommitMemMiB, MinCommitMiB)
	}
	return size, nil
}

// commitRoom refuses a create or a start, before anything is done, that
// commitSize would refuse at the boot: the guest stays as it was.
func (m *Manager) commitRoom(guestID, class string) *Error {
	if m.cfg.CommitMemMiB == 0 {
		return nil
	}
	g := &state.Guest{GuestID: guestID, Class: class}
	_, e := m.commitSize(g)
	if e != nil && m.saveForRoom(context.Background()) > 0 {
		_, e = m.commitSize(g)
	}
	return e
}

// saveForRoom saves the guests resting by pause, whatever their rest's
// length, when a start would be refused for the commit: a saved guest
// holds none of it (I-1712), so the start gets the memory the resting
// ones held instead of a refusal (DECISIONS I-1726: the early save "when
// macOS is short" never fired, because macOS counts a paused VM's pages
// as reclaimable, 91-93 percent free with 13.6 GB held; the refusal is
// the signal that is true). It needs the session a save needs
// (RestBySave), so on a locked Mac it saves nothing.
func (m *Manager) saveForRoom(ctx context.Context) int {
	if m.d.RestBySave == nil {
		return 0
	}
	n := m.saveRests(ctx, true)
	if n > 0 {
		m.d.Log.Info("resting machines saved to make room for a start", "event", "guest_resting", "guests", n)
	}
	return n
}

// ReportedFreeBytes is the free memory hostd reports to the api (Hello,
// Heartbeat) and to `hostd status`: FreeMemBytes, and on a host that
// commits memory (a Mac) no more than the commit has left, because that
// is what the next machine gets. macOS's free figure alone read "13.8 GB
// free" in `repose host ls` while a third machine was cut to 4 GB of its
// 8 (review-mac 2026-12-06, ENG-416, DECISIONS I-2012). A guest resting
// by pause counts as free when this host saves rests, as a start saves
// it for room (saveForRoom). The guards and pressure checks keep reading
// FreeMemBytes.
func (m *Manager) ReportedFreeBytes() uint64 {
	free := m.FreeMemBytes()
	if m.cfg.CommitMemMiB == 0 {
		return free
	}
	used := m.committedMiB("")
	if m.d.RestBySave != nil {
		used -= min(used, m.pausedRestMiB())
	}
	if used >= m.cfg.CommitMemMiB {
		return 0
	}
	return min(free, (m.cfg.CommitMemMiB-used)<<20)
}

// pausedRestMiB is the memory of the guests resting by pause that a start
// would save to make room: saveRests' choice, the session included. A
// locked Mac saves nothing, and counting those guests as free told the
// user of 7.2 GB while every start was refused (Mac mini, 2026-12-24).
func (m *Manager) pausedRestMiB() uint64 {
	gs, err := m.d.State.ListGuests()
	if err != nil {
		return 0
	}
	res := m.reservations()
	var n uint64
	for _, g := range gs {
		if _, held := res[g.GuestID]; held {
			continue
		}
		if g.Resting == nil || g.Resting.StayPaused || g.State != StateRunning || m.restSaved(g) || !m.d.RestBySave(context.Background(), g.GuestID) {
			continue
		}
		n += m.guestMemMiB(g)
	}
	return n
}

// CommitFull reports whether the machines holding the commit leave no
// room for one more machine of the host's size (I-1726).
func (m *Manager) CommitFull() bool {
	if m.cfg.CommitMemMiB == 0 {
		return false
	}
	return m.committedMiB("")+m.classOf("").MemMiB > m.cfg.CommitMemMiB
}

// MinCommitVCPUs is the fewest vCPUs a machine starts with when the
// host's cores are taken: it still starts, a little over the budget,
// rather than being refused for CPU.
const MinCommitVCPUs = 2

// committedVCPUs is what the guests holding a VM, other than except, were
// started with.
func (m *Manager) committedVCPUs(except string) uint32 {
	gs, err := m.d.State.ListGuests()
	if err != nil {
		return 0
	}
	res := m.reservations()
	var n uint32
	for id, r := range res {
		if id != except {
			n += r.vcpus
		}
	}
	for _, g := range gs {
		if _, held := res[g.GuestID]; g.GuestID == except || held {
			continue
		}
		if m.restSaved(g) {
			continue
		}
		switch g.State {
		case StateRunning, StateStarting, StateStopping:
			if g.VCPUs > 0 {
				n += g.VCPUs
			} else {
				n += m.classOf(g.Class).VCPUs
			}
		}
	}
	return n
}

// commitVCPUs is the vCPUs g starts with now: want, or what the running
// machines leave of CommitVCPUs, never fewer than MinCommitVCPUs.
func (m *Manager) commitVCPUs(g *state.Guest, want uint32) uint32 {
	used := m.committedVCPUs(g.GuestID)
	left := uint32(0)
	if m.cfg.CommitVCPUs > used {
		left = m.cfg.CommitVCPUs - used
	}
	return max(min(want, left), MinCommitVCPUs)
}

// vmSize is what g's VM was booted with and what it gets with the host to
// itself, on a host that sizes each start (DECISIONS I-1680); nil
// elsewhere, where a machine is its class, and for a guest that is not
// running.
func (m *Manager) vmSize(g *state.Guest) *hostdv1.VmSize {
	if m.cfg.CommitMemMiB == 0 && m.cfg.CommitVCPUs == 0 {
		return nil
	}
	if g.State != StateRunning {
		return nil
	}
	full := m.classOf(g.Class)
	v := &hostdv1.VmSize{Vcpus: full.VCPUs, MemMib: full.MemMiB, FullVcpus: full.VCPUs, FullMemMib: full.MemMiB}
	if m.cfg.CommitVCPUs > 0 && g.VCPUs > 0 {
		v.Vcpus = g.VCPUs
	}
	if m.cfg.CommitMemMiB > 0 && g.MemMiB > 0 {
		v.MemMib = g.MemMiB
	}
	return v
}

// restoreRoom says whether g, resting as a save, fits back in the memory
// commit with spare MiB left over (DECISIONS I-1712): a restore takes
// the VM's whole configured memory, whatever it used before its rest.
func (m *Manager) restoreRoom(g *state.Guest, spare uint64) bool {
	if m.cfg.CommitMemMiB == 0 {
		return true
	}
	return m.committedMiB(g.GuestID)+m.guestMemMiB(g)+spare <= m.cfg.CommitMemMiB
}

// ErrNoRoomToRestore is a wake of a guest resting as a save that does not
// fit back: the machines running on the host hold the memory it would
// take (DECISIONS I-1712).
var ErrNoRoomToRestore = errors.New("the machines running on this host hold the memory this machine comes back with; stopping one of them frees room")

// reservation is the share of the commit a boot holds while it runs,
// before its record says starting (DECISIONS I-1712).
type reservation struct {
	mib   uint64
	vcpus uint32
}

// reserve sets a boot's share; zero for both removes it.
func (m *Manager) reserve(id string, mib uint64, vcpus uint32) {
	m.resMu.Lock()
	defer m.resMu.Unlock()
	if m.reserved == nil {
		m.reserved = map[string]reservation{}
	}
	if mib == 0 && vcpus == 0 {
		delete(m.reserved, id)
		return
	}
	m.reserved[id] = reservation{mib: mib, vcpus: vcpus}
}

func (m *Manager) reservations() map[string]reservation {
	m.resMu.Lock()
	defer m.resMu.Unlock()
	out := make(map[string]reservation, len(m.reserved))
	for k, v := range m.reserved {
		out[k] = v
	}
	return out
}
