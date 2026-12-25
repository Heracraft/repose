package guest

import (
	"context"
	"errors"
	"strconv"
	"time"

	"google.golang.org/protobuf/proto"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/hostinfo"
	"github.com/heracraft/repose/internal/hostd/lvm"
	"github.com/heracraft/repose/internal/hostd/state"
	"github.com/heracraft/repose/internal/hostd/virtiofs"
	"github.com/heracraft/repose/internal/obs"
)

// levelNotice sits between Info and Warn, for audit lines. obs owns the
// level and the name the JSON carries (NOTICE); this is the local spelling so
// the call sites read the same as before.
const levelNotice = obs.LevelNotice

// sampleCursor is a running guest's last reading of its cumulative
// counters: the hypervisor unit's CPU time and its tap's bytes, its nft
// egress counter (DECISIONS I-1063), and the two CPU pressure totals
// (DECISIONS I-493), each with its own seen flag since either can be
// missing while the others read.
type sampleCursor struct {
	cpu, rx, tx  uint64
	seen         bool
	egress       uint64
	egressSeen   bool
	pressure     uint64
	pressureSeen bool
	wait         uint64
	waitSeen     bool
}

// maxPressureDelta bounds the guest-written pressure counter's move in one
// sample. PSI cannot pass wall time and samples are a minute apart, so five
// minutes is room for a late tick, and a guest that writes a huge total
// moves nobody's chart past it (the bound of I-446 for this field).
const maxPressureDelta = 300_000_000

// maxBurstDelta bounds one sample's burst nanoseconds: the class's cores
// above its base, for 66 seconds. Samples are a minute apart and the six
// seconds are room for a late tick, the same shape as maxPressureDelta.
// A figure past it is a counter that moved in a way the controller cannot
// have produced, and billing must not read it (DECISIONS I-1126).
func maxBurstDelta(class string) uint64 {
	c := Classes[class]
	if c.CeilingVCPUs <= c.VCPUs {
		return 0
	}
	return uint64(c.CeilingVCPUs-c.VCPUs) * 66 * 1_000_000_000
}

// maxGuestMem bounds the guest-written memory figure: no class comes near
// a tebibyte, so a larger value is a guest's invention.
const maxGuestMem = 1 << 40

// boundRootFS keeps the guest-written root filesystem figures (DECISIONS
// I-567) when they can be true: a size no larger than the volume, and used
// no larger than the size. Anything else is a guest's invention and both
// go as 0, which the api reads as "the guest did not say".
func boundRootFS(used, size, volume uint64) (uint64, uint64) {
	if size == 0 || size > volume || used > size {
		return 0, 0
	}
	return used, size
}

// advancePressure moves a guest's CPU pressure cursor to total, the
// guest's /proc/pressure/cpu "some" total, and returns the bounded delta.
// The first reading after hostd starts sets the baseline. A zero total is
// a guest without PSI and leaves the cursor alone.
func (m *Manager) advancePressure(guestID string, total uint64) uint64 {
	if total == 0 {
		return 0
	}
	m.curMu.Lock()
	defer m.curMu.Unlock()
	cur := m.last[guestID]
	var d uint64
	if cur.pressureSeen {
		d = min(counterDelta(cur.pressure, total), maxPressureDelta)
	}
	cur.pressure, cur.pressureSeen = total, true
	m.last[guestID] = cur
	return d
}

// advanceWait moves a guest's host CPU wait cursor to total, the
// hypervisor unit cgroup's cpu.pressure "some" total, and returns the delta.
func (m *Manager) advanceWait(guestID string, total uint64) uint64 {
	m.curMu.Lock()
	defer m.curMu.Unlock()
	cur := m.last[guestID]
	var d uint64
	if cur.waitSeen {
		d = counterDelta(cur.wait, total)
	}
	cur.wait, cur.waitSeen = total, true
	m.last[guestID] = cur
	return d
}

// guestFigures is the last reading a guest wrote itself, kept so a
// resting guest's sample can repeat it (S4): it is paused, so these are
// still true of it. cpu_ns_delta and the net deltas are not here -- they
// are the host's own counters, read every tick, and a resting guest's
// read about zero, which is the point of the feature.
type guestFigures struct {
	signals  *hostdv1.GuestSignals
	memUsed  uint64
	rootUsed uint64
	rootSize uint64
}

// keepGuestFigures records what a successful Sample read.
func (m *Manager) keepGuestFigures(guestID string, gsm *hostdv1.GuestSample) {
	m.curMu.Lock()
	defer m.curMu.Unlock()
	m.lastGuest[guestID] = guestFigures{
		signals:  proto.Clone(gsm.Signals).(*hostdv1.GuestSignals),
		memUsed:  gsm.GuestMemUsedBytes,
		rootUsed: gsm.RootUsedBytes,
		rootSize: gsm.RootSizeBytes,
	}
}

// fillResting repeats the last figures the guest wrote on a resting
// guest's sample, with guestd_ok true. With none kept (hostd restarted
// under a resting guest) the signals are zero but still guestd_ok: an
// idle machine is what they would say anyway, and `not guestd_ok` must
// never be what a rest looks like.
func (m *Manager) fillResting(guestID string, gsm *hostdv1.GuestSample) {
	m.curMu.Lock()
	f, ok := m.lastGuest[guestID]
	m.curMu.Unlock()
	if ok && f.signals != nil {
		gsm.Signals = proto.Clone(f.signals).(*hostdv1.GuestSignals)
		gsm.GuestMemUsedBytes, gsm.RootUsedBytes, gsm.RootSizeBytes = f.memUsed, f.rootUsed, f.rootSize
	}
	gsm.Signals.GuestdOk = true
}

// counterDelta is how far a cumulative counter moved since prev. A reading
// below prev is a counter that started again from zero (a new tap or a new
// unit) and counts in full.
func counterDelta(prev, cur uint64) uint64 {
	if cur >= prev {
		return cur - prev
	}
	return cur
}

// resetCursor starts a guest's counters at zero when its tap is created, so
// its first sample counts every byte since boot instead of setting a
// baseline (DECISIONS I-448).
func (m *Manager) resetCursor(guestID string) {
	m.curMu.Lock()
	m.last[guestID] = sampleCursor{seen: true}
	m.curMu.Unlock()
}

// advanceNet reads a guest's tap counters and moves its cursor past them,
// returning what the guest received and sent since the previous reading.
// The read and the move happen under curMu, so a tick and the final
// reading at teardown never count the same bytes twice. ok is false when
// the tap could not be read; a cursor not yet seen (hostd restarted under
// a running guest) takes the reading as its baseline.
func (m *Manager) advanceNet(guestID, tap string) (drx, dtx uint64, ok bool) {
	m.curMu.Lock()
	defer m.curMu.Unlock()
	rx, tx, err := m.d.Net.TapStats(tap)
	if err != nil {
		return 0, 0, false
	}
	cur := m.last[guestID]
	if cur.seen {
		drx, dtx = counterDelta(cur.rx, rx), counterDelta(cur.tx, tx)
	}
	cur.rx, cur.tx, cur.seen = rx, tx, true
	m.last[guestID] = cur
	return drx, dtx, true
}

// egressLocked moves a guest's egress cursor to total, its nft egress
// counter, and returns the bytes it sent to the internet since the last
// reading; the caller holds curMu. Billing reads this, not the tap: the
// tap also carries what the guest sends the edge (SSH, port forwards,
// hooks, the browser view) and the host's caches, none of which is
// egress (DECISIONS I-1063). A cursor not yet seen takes the reading as
// its baseline, as the tap's does.
func (m *Manager) egressLocked(guestID string, total uint64) uint64 {
	cur := m.last[guestID]
	var d uint64
	if cur.egressSeen {
		d = counterDelta(cur.egress, total)
	}
	cur.egress, cur.egressSeen = total, true
	m.last[guestID] = cur
	return d
}

// egressDeltas reads every guest's egress counter and moves the running
// guests' cursors past it, all under curMu, so a stop's final reading,
// a boot's baseline and this tick cannot interleave: a reading taken
// before a restart and applied after its baseline would have counted the
// guest's whole lifetime. When the counters cannot be read, or a guest
// has none, its egress this tick is 0 and its cursor stays, so the next
// reading counts those bytes once.
func (m *Manager) egressDeltas(ctx context.Context, gs []*state.Guest) map[string]uint64 {
	m.curMu.Lock()
	defer m.curMu.Unlock()
	counters, err := m.d.Net.EgressBytes(ctx)
	if err != nil {
		m.d.Log.Warn("samples: egress counters unread", "event", "samples", "err", err.Error())
	}
	out := map[string]uint64{}
	for _, g := range gs {
		if g.State != StateRunning {
			continue
		}
		if m.restSaved(g) {
			// A frozen guest has no hypervisor or tap until its thaw
			// (DECISIONS I-1818, I-2098); report zero without warning.
			out[g.GuestID] = 0
			continue
		}
		v, ok := counters[g.GuestID]
		if err == nil && !ok {
			m.d.Log.Warn("samples: guest has no egress counter", "event", "samples", "guest_id", g.GuestID)
		}
		if err != nil || !ok {
			out[g.GuestID] = 0
			continue
		}
		out[g.GuestID] = m.egressLocked(g.GuestID, v)
	}
	return out
}

// baselineEgress sets a booting guest's egress cursor to its counter's
// current value. The counter outlives a stop (destroy deletes it), so
// unlike the tap it does not start at zero; without the counter's value
// the first tick takes the baseline instead.
func (m *Manager) baselineEgress(ctx context.Context, guestID string) {
	v, err := m.d.Net.CounterBytes(ctx, guestID)
	if err != nil {
		m.d.Log.Warn("egress baseline unread", "event", "samples", "guest_id", guestID, "err", err.Error())
		return
	}
	m.curMu.Lock()
	cur := m.last[guestID]
	cur.egress, cur.egressSeen = v, true
	m.last[guestID] = cur
	m.curMu.Unlock()
}

// advanceCPU moves a guest's CPU cursor to cpu and returns the delta.
func (m *Manager) advanceCPU(guestID string, cpu uint64) uint64 {
	m.curMu.Lock()
	defer m.curMu.Unlock()
	cur := m.last[guestID]
	var d uint64
	if cur.seen {
		d = counterDelta(cur.cpu, cpu)
	}
	cur.cpu, cur.seen = cpu, true
	m.last[guestID] = cur
	return d
}

// sampleTs is the timestamp for a Samples message: now, but never at or
// before the last one sent, since the api keys samples on (project, second)
// and drops a second row for the same second (DECISIONS I-448).
func (m *Manager) sampleTs() int64 {
	m.curMu.Lock()
	defer m.curMu.Unlock()
	ts := m.d.Now().Unix()
	if ts <= m.lastTs {
		ts = m.lastTs + 1
	}
	m.lastTs = ts
	return ts
}

// finalSample reads a guest's tap and egress counter one last time before
// teardown deletes the tap, and sends what the guest received, sent, and
// sent to the internet since the last tick, so bytes between the last
// tick and the stop are metered (DECISIONS I-448, I-1063). The
// sample's state is stopping: the api's hours count running samples only.
// The cursor goes with the tap; the next boot starts a new one.
func (m *Manager) finalSample(g *state.Guest) {
	drx, dtx, ok := m.advanceNet(g.GuestID, g.Tap)
	// The counter is read under curMu with the cursor's delete, so a tick
	// cannot move the cursor in between.
	var egress *uint64
	v, cerr := m.d.Net.CounterBytes(context.Background(), g.GuestID)
	m.curMu.Lock()
	if cerr == nil && m.last[g.GuestID].egressSeen {
		egress = proto.Uint64(m.egressLocked(g.GuestID, v))
	}
	delete(m.last, g.GuestID)
	m.curMu.Unlock()
	if cerr != nil {
		m.d.Log.Warn("samples: egress counter unread at stop", "event", "samples", "guest_id", g.GuestID, "err", cerr.Error())
	}
	if !ok {
		drx, dtx = 0, 0
	}
	if (drx == 0 && dtx == 0 && (egress == nil || *egress == 0)) || m.d.Emit == nil {
		return
	}
	m.d.Emit.Samples(&hostdv1.Samples{Ts: m.sampleTs(), Guests: []*hostdv1.GuestSample{{
		GuestId: g.GuestID, State: StateStopping, Class: g.Class, DiskAllocBytes: g.VolumeBytes,
		NetRxBytesDelta: drx, NetTxBytesDelta: dtx, NetEgressBytesDelta: egress, Signals: &hostdv1.GuestSignals{},
	}}, Host: m.hostSample()})
	if m.d.Metrics != nil {
		m.d.Metrics.GuestNetBytesTotal.WithLabelValues("rx").Add(float64(drx))
		m.d.Metrics.GuestNetBytesTotal.WithLabelValues("tx").Add(float64(dtx))
	}
}

func (m *Manager) hostSample() *hostdv1.HostSample {
	hs := &hostdv1.HostSample{PoolFree: m.PoolFreeBytes()}
	if m.d.MemInfo != nil {
		if _, avail, err := m.d.MemInfo(); err == nil {
			hs.MemFree = avail
		}
	}
	if m.d.Load1 != nil {
		hs.Load1 = m.d.Load1()
	}
	m.mu.Lock()
	hs.BuildsRunning = uint32(m.buildRun)
	m.mu.Unlock()
	return hs
}

// CollectSamples builds one Samples message for every guest on the host.
func (m *Manager) CollectSamples(ctx context.Context) *hostdv1.Samples {
	s := &hostdv1.Samples{Ts: m.sampleTs(), Host: m.hostSample()}
	gs, err := m.d.State.ListGuests()
	if err != nil {
		m.d.Log.Error("samples: state read failed", "event", "samples", "err", err.Error())
		return s
	}
	lost := 0
	egress := m.egressDeltas(ctx, gs)
	// Each answering guest's CPU over the sample, for an owned host's
	// reclaim (I-1626).
	awake := map[string]uint64{}
	m.retryCrashed(gs)
	held := map[string]uint64{} // of the same guests, on a host that wipes
	var vms uint64              // held for every VM, resting ones too
	for _, g := range gs {
		gsm := &hostdv1.GuestSample{GuestId: g.GuestID, State: g.State, Class: g.Class, DiskAllocBytes: g.VolumeBytes, Signals: &hostdv1.GuestSignals{}}
		if size, used, err := m.d.LVM.VolumeStats(ctx, VolumeName(g.GuestID)); err == nil {
			gsm.DiskAllocBytes, gsm.DiskUsedBytes = size, used
		}
		if g.State == StateRunning {
			if !m.restSaved(g) {
				if props, err := m.d.Systemd.Show(ctx, GuestUnit(g.GuestID), "CPUUsageNSec", "MemoryCurrent", "ControlGroup"); err == nil {
					cpu, _ := strconv.ParseUint(props["CPUUsageNSec"], 10, 64)
					mem, _ := strconv.ParseUint(props["MemoryCurrent"], 10, 64)
					gsm.MemRssBytes = mem
					gsm.CpuNsDelta = m.advanceCPU(g.GuestID, cpu)
					if cg := props["ControlGroup"]; cg != "" && m.d.CgroupCPUPressure != nil {
						if total, err := m.d.CgroupCPUPressure(cg); err == nil {
							gsm.HostCpuWaitUsDelta = m.advanceWait(g.GuestID, total)
						}
					}
				}
				if drx, dtx, ok := m.advanceNet(g.GuestID, g.Tap); ok {
					gsm.NetRxBytesDelta, gsm.NetTxBytesDelta = drx, dtx
				}
			}
			if d, ok := egress[g.GuestID]; ok {
				gsm.NetEgressBytesDelta = proto.Uint64(d)
			}
			if m.burst != nil {
				// Burst time the controller counted since the last
				// sample, bounded the way every counter delta is: a
				// minute cannot hold more than the ceiling above the
				// base, plus a late tick's room (DECISIONS I-1126).
				bd := min(m.BurstNSDelta(g.GuestID), maxBurstDelta(g.Class))
				gsm.BurstCpuNsDelta = proto.Uint64(bd)
				gsm.BurstCapMillicores = uint32(m.BurstCapMillicores(g.GuestID))
				if m.d.Metrics != nil && bd > 0 {
					m.d.Metrics.BurstCPUSecondsTotal.WithLabelValues(g.Class).Add(float64(bd) / 1e9)
				}
			}
			if hb := m.d.HeldBytes; hb != nil {
				gsm.MemRssBytes = 0
				if !m.restSaved(g) {
					if b, ok := hb(ctx, g.GuestID); ok {
						gsm.MemRssBytes = b
					}
				}
			}
			gsm.Vm = m.vmSize(g)
			gsm.NamesFailed = m.namesFailed(g.GuestID)
			gsm.WaitsFor = m.waitsFor(ctx, g)
			if since := m.heldSince(g.GuestID); since > 0 {
				// Parked and held until its Mac's user logs in (park.go,
				// DECISIONS I-1672): no guest runs and none is asked; the
				// api reads the mark and says so instead of "not
				// answering".
				gsm.ParkedWaitingSince = since
			} else if m.restingMark(g.GuestID) != nil {
				// A resting guest is paused, not lost (S4 of
				// docs/workstreams/18-idle-pause.md): guestd is paused
				// with it, so there is no Sample to ask for -- and asking
				// would spend this loop's 10 s per resting guest, in
				// series, against a 60 s tick. The marker goes on the
				// sample, the state stays `running`, and the last signals
				// the guest wrote are repeated with guestd_ok true. Four
				// other things read that: the api's unused notice (which
				// counts `not guestd_ok` as use), the dashboard's Start
				// and `repose start` (which would otherwise reboot a
				// resting machine and lose every process), the
				// repose_host_guestd_lost gauge and the CLI's "the
				// environment's agent is not answering".
				gsm.Resting = true
				gsm.RestingTier = m.restTier(g)
				gsm.FreezeHeld = m.freezeHeld(g)
				m.fillResting(g.GuestID, gsm)
				if m.restSaved(g) {
					// Resting as a save: its VM has ended and holds none
					// of the Mac's memory, so the guest's last figure is
					// not repeated; the api then shows no memory in use
					// (review-dash P2 #4, I-1690 amendment).
					gsm.GuestMemUsedBytes = 0
				}
			} else if sess, err := m.session(g.GuestID); err == nil {
				sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
				sr, err := sess.Sample(sctx)
				cancel()
				if err == nil && sr != nil {
					// Guest-written: bounded before it joins the host's batch (I-446).
					gsm.Signals = cleanSignals(sr.Signals, m.d.Now())
					gsm.Signals.GuestdOk = true
					gsm.Procs = cleanProcs(sr.Procs)
					gsm.CpuPressureUsDelta = m.advancePressure(g.GuestID, sr.GetCpuPressureUsTotal())
					gsm.GuestMemUsedBytes = min(sr.GetMemUsedBytes(), maxGuestMem)
					gsm.RootUsedBytes, gsm.RootSizeBytes = boundRootFS(sr.GetRootUsedBytes(), sr.GetRootSizeBytes(), gsm.DiskAllocBytes)
					m.keepGuestFigures(g.GuestID, gsm)
					awake[g.GuestID] = gsm.CpuNsDelta
					m.namesTick(g, sess)
					m.guestAnsweredNow(g.GuestID) // a wake that had given up on it
				} else {
					lost++
				}
			} else {
				lost++
			}
			if m.cfg.WipeFreed && gsm.MemRssBytes > 0 {
				if _, ok := awake[g.GuestID]; ok {
					held[g.GuestID] = gsm.MemRssBytes
				}
				gsm.MemRssBytes = m.heldNow(g, gsm.MemRssBytes, gsm.GuestMemUsedBytes)
				vms += gsm.MemRssBytes
			}
			if m.d.Metrics != nil {
				m.d.Metrics.GuestCPUSecondsTotal.WithLabelValues(g.Class).Add(float64(gsm.CpuNsDelta) / 1e9)
				m.d.Metrics.GuestNetBytesTotal.WithLabelValues("rx").Add(float64(gsm.NetRxBytesDelta))
				m.d.Metrics.GuestNetBytesTotal.WithLabelValues("tx").Add(float64(gsm.NetTxBytesDelta))
			}
		}
		s.Guests = append(s.Guests, gsm)
	}
	unwritten := m.retryConnectors()
	m.tickWorkspaceSync()
	if m.d.Metrics != nil {
		m.d.Metrics.GuestdLost.Set(float64(lost))
		m.d.Metrics.ConnectorsUnwritten.Set(float64(unwritten))
		// While the pool is unavailable its bytes keep their last values:
		// a 0 would read as a full pool on the dashboard (I-644).
		if size, free, err := m.d.LVM.PoolStats(ctx); err == nil {
			m.d.Metrics.PoolFreeBytes.Set(float64(free))
			m.d.Metrics.PoolBytes.Set(float64(size))
		}
		m.d.Metrics.MemFreeBytes.Set(float64(m.FreeMemBytes()))
		m.d.Metrics.MemReservedBytes.Set(float64(m.reservedBytes()))
		// CPU's capacity figure and the load against it, the pair
		// HostCPUSaturated reads (DECISIONS I-738). Cores are physical
		// cores, the denominator the latency measurement is in; load1 is
		// the figure hostSample already read, not a second pass over
		// /proc/loadavg. Both are plain Sets on every tick, so a hostd
		// restart has nothing to reconcile.
		if cores := hostinfo.PhysicalCores(); cores > 0 {
			m.d.Metrics.CPUCores.Set(float64(cores))
		}
		if m.d.Load1 != nil {
			m.d.Metrics.Load1.Set(s.Host.GetLoad1())
		}
	}
	m.ownedReclaim(m.ctx, awake)
	m.vmsHeld.Store(vms)
	m.wipeWorking(m.ctx, held)
	m.sampleBlocked(ctx)
	m.poolWarning()
	return s
}

func (m *Manager) poolWarning() {
	pct, err := m.poolUsedPct()
	if errors.Is(err, lvm.ErrPoolUnavailable) {
		// No pool_high from a pool that is down: PoolUnavailable pages
		// instead, and this line says it is still down (I-644).
		m.setPoolGauge(false)
		if m.d.Now().Sub(m.poolDownLogged) >= 10*time.Minute {
			m.poolDownLogged = m.d.Now()
			m.d.Log.Warn("thin pool unavailable", "event", "pool_unavailable")
		}
	} else {
		m.setPoolGauge(true)
	}
	if err == nil && pct >= m.cfg.PoolWarnPct && m.d.Now().Sub(m.poolWarned) >= 10*time.Minute {
		m.poolWarned = m.d.Now()
		m.d.Log.Warn("thin pool high", "event", "pool_warning", "pct", int(pct))
		m.Warn("pool_high", strconv.Itoa(int(pct))+"% of the thin pool is used")
	}
	spct, ok := m.storeUsedPct()
	if ok && spct >= m.cfg.StoreHighPct && m.d.Now().Sub(m.storeWarned) >= 10*time.Minute {
		m.storeWarned = m.d.Now()
		m.d.Log.Warn("store high", "event", "store_warning", "pct", int(spct))
		m.Warn("store_high", strconv.Itoa(int(spct))+"% of the host store filesystem is used")
	}
}

// storeUsedPct is the host store filesystem's usage; ok is false when it
// cannot be read (no StoreStat in tests).
func (m *Manager) storeUsedPct() (float64, bool) {
	if m.d.StoreStat == nil {
		return 0, false
	}
	total, used, err := m.d.StoreStat()
	if err != nil || total == 0 {
		return 0, false
	}
	if m.d.Metrics != nil {
		m.d.Metrics.StoreBytes.Set(float64(used))
	}
	return float64(used) / float64(total) * 100, true
}

// SnapshotAll enqueues a scheduled Snapshot for every running guest
// without the api (the nightly timer). Returns the guest ids queued.
func (m *Manager) SnapshotAll(reason string) ([]string, error) {
	gs, err := m.d.State.ListGuests()
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, g := range gs {
		if g.State != StateRunning {
			continue
		}
		id := "local-" + reason + "-" + g.GuestID + "-" + strconv.FormatInt(m.d.Now().Unix(), 10)
		m.Dispatch(&hostdv1.Command{CommandId: id, Cmd: &hostdv1.Command_Snapshot{Snapshot: &hostdv1.Snapshot{GuestId: g.GuestID, Reason: reason}}})
		ids = append(ids, g.GuestID)
	}
	return ids, nil
}

// Status is the operator view of a guest.
type Status struct {
	GuestID   string `json:"guest_id"`
	ProjectID string `json:"project_id"`
	Class     string `json:"class"`
	State     string `json:"state"`
	Reason    string `json:"reason,omitempty"`
	IP        string `json:"ip"`
	CID       uint32 `json:"vsock_cid"`
	Unit      string `json:"unit"`
	Virtiofsd string `json:"virtiofsd"`
	// Resting is the idle pause's marker (I-818): the guest's vCPUs are
	// stopped and its memory is resident. Its state stays `running`.
	Resting   bool       `json:"resting"`
	RestingAt *time.Time `json:"resting_at,omitempty"`
	// RestingTier is paused or frozen (DECISIONS I-1818), the operator's
	// word for the rest as the user's.
	RestingTier string `json:"resting_tier,omitempty"`
	// FreezeHeld is why a guest resting paused past the freeze line is
	// not frozen, as its sample says it (I-2022).
	FreezeHeld string `json:"freeze_held,omitempty"`
	// Store is what the guest's virtiofsd shares: "view" (its own
	// closure, I-463) or "whole-store" (started before I-463; restart the
	// guest), empty when it is not running.
	Store    string `json:"store,omitempty"`
	GuestdOK bool   `json:"guestd_ok"`
	Closure  string `json:"system_closure"`
	// InterruptedBootID and InterruptedAt are the guest's mark when a host
	// restart took it down and nothing has cleared it (DECISIONS I-645).
	InterruptedBootID string     `json:"interrupted_boot_id,omitempty"`
	InterruptedAt     *time.Time `json:"interrupted_at,omitempty"`
}

// Guests lists every guest with its live unit states.
func (m *Manager) Guests(ctx context.Context) ([]Status, error) {
	gs, err := m.d.State.ListGuests()
	if err != nil {
		return nil, err
	}
	var out []Status
	for _, g := range gs {
		st := Status{GuestID: g.GuestID, ProjectID: g.ProjectID, Class: g.Class, State: g.State, Reason: g.Reason, IP: g.IP, CID: g.CID, Closure: g.SystemClosure, Unit: "inactive", Virtiofsd: "inactive"}
		if g.Interrupted != nil {
			at := g.Interrupted.At
			st.InterruptedBootID, st.InterruptedAt = g.Interrupted.BootID, &at
		}
		if g.Resting != nil {
			at := g.Resting.Since
			st.Resting, st.RestingAt = true, &at
			st.RestingTier = m.restTier(g)
			st.FreezeHeld = m.freezeHeld(g)
		}
		if a, _ := m.d.Systemd.IsActive(ctx, GuestUnit(g.GuestID)); a {
			st.Unit = "active"
		}
		if a, _ := m.d.Systemd.IsActive(ctx, virtiofs.Unit(g.GuestID)); a {
			st.Virtiofsd = "active"
			if m.d.View != nil {
				st.Store, _ = m.d.View.Serves(ctx, virtiofs.Unit(g.GuestID)) // a column, best effort
			}
		}
		if mon := m.monitorOf(g.GuestID); mon != nil && mon.current() != nil {
			st.GuestdOK = true
		}
		out = append(out, st)
	}
	return out, nil
}

// AnyRunning reports whether a guest's record says it is running (resting
// included), starting or being created, from the state alone; an
// unreadable state is true. A Mac holds itself awake while it is
// (DECISIONS I-1682).
func (m *Manager) AnyRunning() bool {
	gs, err := m.d.State.ListGuests()
	if err != nil {
		return true
	}
	for _, g := range gs {
		switch g.State {
		case StateRunning, StateStarting, StateCreating:
			return true
		}
	}
	return false
}
