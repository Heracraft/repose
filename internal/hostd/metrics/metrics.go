// Package metrics is hostd's Prometheus surface: every series named in
// docs/workstreams/03-hostd.md §5.14 and the host family in
// docs/workstreams/10-observability.md, under the repose_host_ prefix.
//
// The registry comes from internal/obs/metrics, which refuses a name outside
// the repose_ namespace and a label outside the low-cardinality list, so a
// series added here cannot break §5 without failing at startup.
package metrics

import (
	"context"
	"net"
	"net/http"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/heracraft/repose/internal/obs"
	obsmetrics "github.com/heracraft/repose/internal/obs/metrics"
)

// M holds the registry and every instrument.
type M struct {
	obs *obsmetrics.Metrics

	Guests                *prometheus.GaugeVec
	CommandsTotal         *prometheus.CounterVec
	CommandDuration       *prometheus.HistogramVec
	BuildQueueDepth       prometheus.Gauge
	BuildsRunning         prometheus.Gauge
	BuildDuration         *prometheus.HistogramVec
	BuildPhaseDuration    *prometheus.HistogramVec
	SnapshotBytesTotal    prometheus.Counter
	SnapshotBytes         prometheus.Gauge
	SnapshotFreezeSeconds prometheus.Histogram
	SnapshotDuration      *prometheus.HistogramVec
	StreamConnected       prometheus.Gauge
	StreamReconnectsTotal prometheus.Counter
	SamplesDroppedTotal   prometheus.Counter
	PoolFreeBytes         prometheus.Gauge
	PoolBytes             prometheus.Gauge
	PoolAvailable         prometheus.Gauge
	StoreBytes            prometheus.Gauge
	MemFreeBytes          prometheus.Gauge
	MemReservedBytes      prometheus.Gauge
	GuestdLost            prometheus.Gauge
	// ConnectorsUnwritten counts running guests whose connector set has
	// not reached guestd: a boot write or a push that failed, retried
	// until it lands (DECISIONS I-1950).
	ConnectorsUnwritten prometheus.Gauge
	// CPUCores and Load1 are for CPU what MemReservedBytes and
	// MemFreeBytes are for memory: the capacity figure and the load
	// against it. Cores are physical cores, not SMT threads, because that
	// is the denominator the latency measurement is in — HostCPUSaturated
	// divides the busy guest vCPUs by them (DECISIONS I-738). Neither
	// reaches Prometheus any other way: hosts.load1 is a Postgres column
	// and Prometheus scrapes exporters.
	CPUCores             prometheus.Gauge
	Load1                prometheus.Gauge
	GuestCPUSecondsTotal *prometheus.CounterVec
	GuestNetBytesTotal   *prometheus.CounterVec
	EventsPending        prometheus.Gauge
	GuestNotifyDropped   *prometheus.CounterVec
	// EgressBlockedTotal and EgressBlockedGuests are the per-guest
	// nftables blocks summed per host (DECISIONS I-238..I-240): packets
	// dropped by reason, and guests over their reason's threshold right
	// now. Which guest is in the egress_blocked log line; guest_id is
	// never a label.
	EgressBlockedTotal  *prometheus.CounterVec
	EgressBlockedGuests *prometheus.GaugeVec
	// GuestsInterrupted is the guests a host restart took down in the last
	// 6 h and not running since (DECISIONS I-645): above 0 for long, the
	// api has not started them (ResumeNotStarted).
	GuestsInterrupted prometheus.Gauge
	// GuestParkSkipped counts the running guests a park left with
	// their memory unsaved, by reason (DECISIONS I-796). Every such guest
	// loses what it was running when the host goes down, so this is the
	// series GuestNotParked alerts on; the guest_park log line at
	// Error names the guest and its class, which is why class is not a
	// label here.
	//
	// GuestUnparkDiscarded is the other half of the same loss: a guest that
	// was parked and whose image the next start could not give back loses
	// exactly what an skipped one loses. GuestImageDiscarded alerts on
	// it.
	//
	// Both are running totals read from park.Tally at each start, not
	// this process's own count: a shutdown park's counter is never
	// scraped (the host is going down behind it) and an unpark's is raised
	// before the metrics listener is up, so a per-process count would
	// publish the same number after every reboot and increase() would see
	// nothing.
	GuestParkSkipped     *prometheus.CounterVec
	GuestUnparkDiscarded *prometheus.CounterVec
	// The idle pause (DECISIONS I-818). GuestsResting is how many guests
	// on this host have their vCPUs stopped with their memory resident;
	// GuestPause counts each PauseGuest by the reason it was asked for
	// and what came of it (`paused`, `refused`, `failed` -- a guest with
	// work in flight is a refusal, not a failure); GuestWakeSeconds is
	// the wake the user waits for, from vm.resume to guestd's answer; and
	// GuestWakeFailed counts a wake that did not get the guest back,
	// which is the only part of this feature a user sees fail.
	GuestsResting    prometheus.Gauge
	GuestPause       *prometheus.CounterVec
	GuestWakeSeconds prometheus.Histogram
	GuestWakeFailed  *prometheus.CounterVec
	// GuestFreeze counts each freeze of a guest resting past the freeze
	// line by what came of it: frozen (its memory saved, encrypted, and
	// its RAM given back), no_room (the thin pool past its cap; it rests
	// paused), too_large (its save would take over a minute) or failed
	// (DECISIONS I-1818).
	GuestFreeze *prometheus.CounterVec
	// Burst cores (DECISIONS I-1126, I-1798). BurstGateOpen is 1 on a
	// host that bursts: I-1798 removed the gate, and the gauge goes with
	// the next release. BurstCapMillicores is the cap the controller last
	// wrote, in thousandths of a core, 0 for none. Neither carries a guest
	// id: which guest is in the burst log line, and guest_id is not an
	// allowed label (OBSERVABILITY.md).
	BurstGateOpen      prometheus.Gauge
	BurstCapMillicores prometheus.Gauge
	// BurstCPUSecondsTotal is the host's burst time, the quantity the
	// plan's allowance is in, summed by class.
	BurstCPUSecondsTotal *prometheus.CounterVec
	// The erofs base image cache (DECISIONS I-1478). BaseImageFetchErrors
	// counts fetches of a bundle file that failed, by reason
	// (BaseImageFetchReasons); BaseImageBytes is what the cache holds on
	// disk and BaseImageVersions how many bundles; BaseImageFetchDuration
	// is one bundle's whole fetch, its three files together, that
	// finished. A start that has to fetch waits for it, so this is part
	// of a start's time on a host that has not seen the base yet.
	BaseImageFetchErrors   *prometheus.CounterVec
	BaseImageBytes         prometheus.Gauge
	BaseImageVersions      prometheus.Gauge
	BaseImageFetchDuration prometheus.Histogram
	// HostInfo is 1 for the one series naming this hostd's runtimes and
	// version, set once at start from the resolved flags (DECISIONS
	// I-1484): nix_mode is off with --nix-mode=off or no nix on PATH,
	// erofs off with an empty --images-dir. Alerts scoped to Nix hosts
	// join on it.
	HostInfo *prometheus.GaugeVec
	// WorkspaceSwapTotal counts per-guest repose-workspace hot-swap attempts
	// by result (DECISIONS I-2096). Uses the allowed label "result".
	WorkspaceSwapTotal *prometheus.CounterVec
}

// SetHostInfo publishes repose_host_info for this hostd.
func (m *M) SetHostInfo(nixOn, erofsOn bool, version string) {
	onOff := func(b bool) string {
		if b {
			return "on"
		}
		return "off"
	}
	m.HostInfo.Reset()
	m.HostInfo.WithLabelValues(onOff(nixOn), onOff(erofsOn), version).Set(1)
}

// BaseImageFetchReasons is the `reason` enum of
// repose_host_base_image_fetch_errors_total: checksum (the file is not
// the one the api named; it is removed), status (the server refused or
// had no such file), stall (no bytes for the stall window), network (the
// connection failed or broke), disk (the cache could not be written).
var BaseImageFetchReasons = []string{"checksum", "status", "stall", "network", "disk"}

// BlockedReasons is the `reason` enum of repose_host_egress_blocked_total
// and repose_host_egress_blocked_guests.
var BlockedReasons = []string{"smtp", "stratum", "flows"}

// NotifyDropReasons is the `reason` enum of repose_host_guest_notify_dropped_total.
var NotifyDropReasons = []string{"rate_limited", "invalid", "queue_full"}

// ParkSkippedReasons is the `reason` enum of
// repose_host_guest_park_skipped_total: no_room (the thin pool has no
// room for the image), estimate (the snapshot would have outlasted the
// deadline), deadline (the deadline passed before the snapshot started),
// failed (the park failed after it started; the guest keeps running),
// no_key (the image key was not available), busy (another park or unpark
// held the lock past the deadline), locked (a Mac whose screen is locked,
// where a save fails and can end the VM, I-1682), no_login (a Mac nobody
// is logged in to, where a save ends the VM, I-2000).
var ParkSkippedReasons = []string{"no_room", "estimate", "deadline", "failed", "no_key", "busy", "locked", "no_login"}

// UnparkDiscardedReasons is the `reason` enum of
// repose_host_guest_unpark_discarded_total: incomplete (the image was never
// finished, so hostd was killed mid-snapshot), too_old (older than the
// restore window), changed (the guest's closure, class, volume or the
// hypervisor moved under the image), no_key (the image key was not
// available), failed (the restore itself failed) and window (the unpark ran
// out of time before this image was read). A guest that stopped, moved
// host or came back running on its own is not counted: it lost nothing.
var UnparkDiscardedReasons = []string{"incomplete", "too_old", "changed", "no_key", "failed", "window"}

// PauseReasons is the `reason` enum of repose_host_guest_pause_total:
// `idle` (the api's rule) and `keep_awake` (the user turned the switch
// on), `connect` (a session through the gateway), `op` (an op's wake
// phase), `answer` (an answer being carried to a waiting agent),
// `operator` (`hostd pause|wake`), `timer` (the armed wake for a user
// timer due inside the guest), `command` (hostd woke the guest itself
// before work that needs guestd) and `other` (anything else a caller
// asked for, so one reason string cannot grow the series without bound).
// The first five are internal/api/resting's words, and `connect`, `op`
// and `answer` are most of the wakes there are: without them the label
// would read `other` for nearly every wake.
// docs/workstreams/10-observability.md §5 carries the same list.
var PauseReasons = []string{"idle", "keep_awake", "connect", "op", "answer", "operator", "timer", "command", "abuse_cpu", "other"}

// PauseResults is the `result` enum of repose_host_guest_pause_total:
// `paused`, `refused` (a why_not the api reads, not a failure) and
// `failed`. DECISIONS I-818 names the label `outcome`; `outcome` is not in
// internal/obs/metrics's allowed label list and `result` is, so the
// counter carries the allowed name.
var PauseResults = []string{"paused", "refused", "failed"}

// WakeFailReasons is the `reason` enum of
// repose_host_guest_wake_failed_total: `resume` (vm.resume never left the
// VM Running), `guestd` (the guest did not answer after the resume),
// `state` (the guest is no longer one that can be woken).
var WakeFailReasons = []string{"resume", "guestd", "state", "save_lost", "thaw"}

// FreezeResults are the result label values of guest_freeze_total
// (DECISIONS I-1818).
var FreezeResults = []string{"frozen", "no_room", "too_large", "failed"}

// WorkspaceSwapResults are the result label values of
// repose_host_workspace_swap_total (DECISIONS I-2096).
var WorkspaceSwapResults = []string{"swapped", "already_current", "deferred_busy", "rolled_back", "selftest_failed", "error", "circuit_open"}

// New registers every instrument on a fresh registry.
func New() *M { return NewVersion("dev") }

// NewVersion is New with the binary's version for repose_build_info.
func NewVersion(version string) *M {
	om := obsmetrics.NewVersion(obs.ComponentHostd, version)
	f := promauto{om}
	m := &M{
		obs:             om,
		Guests:          f.gaugeVec("guests", "Guests on this host by state and class.", "state", "class"),
		CommandsTotal:   f.counterVec("commands_total", "Commands handled by kind and result.", "kind", "result"),
		CommandDuration: f.histVec("command_duration_seconds", "Command execution time by kind.", []float64{.1, .5, 1, 2, 5, 10, 30, 60, 120, 300, 600, 1800}, "kind"),
		BuildQueueDepth: f.gauge("build_queue_depth", "Builds waiting for a worker."),
		BuildsRunning:   f.gauge("builds_running", "Builds executing now."),
		BuildDuration:   f.histVec("build_duration_seconds", "Build wall time by result.", []float64{5, 15, 30, 60, 120, 300, 600, 1200, 1800}, "result"),
		// Eval and build have different caps (60 s and 30 minutes) and fail
		// for different reasons, so the Builds dashboard shows them apart.
		BuildPhaseDuration:    f.histVec("build_phase_duration_seconds", "Wall time of one build phase.", []float64{.5, 1, 2, 5, 10, 20, 30, 60, 120, 300, 600, 1200, 1800}, "phase"),
		SnapshotBytesTotal:    f.counter("snapshot_bytes_total", "Bytes uploaded to the snapshot store."),
		SnapshotBytes:         f.gauge("snapshot_bytes", "Bytes of the most recent snapshot upload."),
		SnapshotFreezeSeconds: f.hist("snapshot_freeze_seconds", "Freeze window per snapshot.", []float64{.05, .1, .25, .5, 1, 2, 5, 10}),
		SnapshotDuration:      f.histVec("snapshot_duration_seconds", "Snapshot wall time by reason and result.", []float64{1, 5, 15, 30, 60, 120, 300, 600, 1800}, "reason", "result"),
		StreamConnected:       f.gauge("stream_connected", "1 while the Session stream to the api is up."),
		StreamReconnectsTotal: f.counter("stream_reconnects_total", "Session stream reconnects."),
		SamplesDroppedTotal:   f.counter("samples_dropped_total", "Samples dropped from the outage buffer."),
		PoolFreeBytes:         f.gauge("pool_free_bytes", "Thin pool free bytes."),
		PoolBytes:             f.gauge("pool_bytes", "Thin pool size."),
		PoolAvailable:         f.gauge("pool_available", "1 while the thin pool can serve guest volumes; 0 when it is inactive, missing or failed (DECISIONS I-644)."),
		StoreBytes:            f.gauge("store_bytes", "Bytes used by the host store filesystem."),
		MemFreeBytes:          f.gauge("mem_free_bytes", "Host free memory after the reserve."),
		MemReservedBytes:      f.gauge("mem_reserved_bytes", "Memory reserved by running guests."),
		CPUCores:              f.gauge("cpu_cores", "Physical cores on this host (not SMT threads)."),
		Load1:                 f.gauge("load1", "Host one-minute load average."),
		GuestdLost:            f.gauge("guestd_lost", "Count of guests with guestd_ok=false."),
		ConnectorsUnwritten:   f.gauge("guest_connectors_unwritten", "Running guests whose connector set has not reached guestd; hostd retries each (I-1950)."),
		GuestsInterrupted:     f.gauge("guests_interrupted", "Guests a host restart took down in the last 6 h that have not run since (I-645)."),
		GuestParkSkipped:      f.counterVec("guest_park_skipped_total", "Running guests a park left skipped, so their memory is lost when the host goes down, by reason: no_room, estimate, deadline, failed, no_key, busy, locked (I-796, I-1682).", "reason"),
		GuestUnparkDiscarded:  f.counterVec("guest_unpark_discarded_total", "Parked guests whose memory image an unpark discarded, so they started cold and lost what they were running, by reason: incomplete, too_old, changed, no_key, failed, window (I-796).", "reason"),
		GuestCPUSecondsTotal:  f.counterVec("guest_cpu_seconds_total", "Guest CPU time summed by class.", "class"),
		GuestNetBytesTotal:    f.counterVec("guest_net_bytes_total", "Guest network bytes by direction.", "direction"),
		EventsPending:         f.gauge("events_pending", "Events awaiting an api ack."),
		GuestNotifyDropped:    f.counterVec("guest_notify_dropped_total", "Guest notifications hostd did not forward, by reason: rate_limited (over the per-guest rate), invalid (a kind, id or state a guest may not send), queue_full (the guest events awaiting an ack are at their cap).", "reason"),
		EgressBlockedTotal:    f.counterVec("egress_blocked_total", "Outbound packets guests sent into a block, by reason: smtp (tcp 25), stratum (mining-pool ports), flows (new flows over the per-guest rate).", "reason"),
		EgressBlockedGuests:   f.gaugeVec("egress_blocked_guests", "Guests whose blocked packets in the last 10 minutes passed the reason's threshold.", "reason"),
		GuestsResting:         f.gauge("guests_resting", "Guests paused by the idle pause: their vCPUs stopped, their memory resident, their state still running (I-818)."),
		GuestPause:            f.counterVec("guest_pause_total", "PauseGuest commands by the reason asked for and the result: paused, refused (a why_not, not a failure), failed (I-818).", "reason", "result"),
		GuestWakeSeconds:      f.hist("guest_wake_seconds", "Wake of a resting guest, from vm.resume to guestd's answer (I-818).", []float64{.05, .1, .25, .5, 1, 2, 5, 10, 30}),
		GuestWakeFailed:       f.counterVec("guest_wake_failed_total", "Wakes that did not bring a resting guest back, by reason: resume, guestd, state (I-818).", "reason"),
		GuestFreeze:           f.counterVec("guest_freeze_total", "Freezes of guests resting past the freeze line, by result: frozen, no_room (the pool past its cap), too_large (its save would take over a minute to write), failed (I-1818).", "result"),
		BurstGateOpen:         f.gauge("burst_gate_open", "1 on a host that bursts; I-1798 removed the gate, and this goes with the next release (I-1126)."),
		BurstCapMillicores:    f.gauge("burst_cap_millicores", "The CPU cap the burst controller last wrote, in thousandths of a core; 0 for none (I-1126, I-1798)."),
		BurstCPUSecondsTotal:  f.counterVec("burst_cpu_seconds_total", "Guest CPU time above the base cores the class sells, summed by class (I-1126).", "class"),
		BaseImageFetchErrors:  f.counterVec("base_image_fetch_errors_total", "Base image file fetches that failed, by reason: checksum, status, stall, network, disk (I-1478).", "reason"),
		BaseImageBytes:        f.gauge("base_image_bytes", "Bytes the erofs base image cache holds on disk (I-1478)."),
		BaseImageVersions:     f.gauge("base_image_versions", "Erofs base bundles in the image cache (I-1478)."),
		BaseImageFetchDuration: f.hist("base_image_fetch_duration_seconds", "Wall time of one base bundle fetch that finished, its three files together (I-1478).",
			[]float64{1, 5, 10, 30, 60, 120, 300, 600, 1200, 1800}),
		HostInfo:           f.gaugeVec("info", "1 for this hostd's guest runtimes and version: nix_mode and erofs are on or off (I-1484).", "nix_mode", "erofs", "version"),
		WorkspaceSwapTotal: f.counterVec("workspace_swap_total", "Per-guest repose-workspace hot-swap outcomes (I-2096).", "result"),
	}
	for _, r := range BaseImageFetchReasons {
		m.BaseImageFetchErrors.WithLabelValues(r)
	}
	// Every reason exists from startup, so the alert reads 0 rather than
	// nothing on a host where no guest was ever blocked.
	for _, r := range NotifyDropReasons {
		m.GuestNotifyDropped.WithLabelValues(r)
	}
	// The same from startup for the park: GuestNotParked reads an
	// increase, which needs a point before the rise, and a host that
	// parked nothing yet has none.
	for _, r := range ParkSkippedReasons {
		m.GuestParkSkipped.WithLabelValues(r)
	}
	for _, r := range UnparkDiscardedReasons {
		m.GuestUnparkDiscarded.WithLabelValues(r)
	}
	for _, r := range BlockedReasons {
		m.EgressBlockedTotal.WithLabelValues(r)
		m.EgressBlockedGuests.WithLabelValues(r).Set(0)
	}
	// The same from startup for the pause: a host where nothing has
	// rested yet reads 0 rather than nothing, so an alert on a rise in
	// failed wakes has a point before the rise (I-818).
	for _, r := range PauseReasons {
		for _, res := range PauseResults {
			m.GuestPause.WithLabelValues(r, res)
		}
	}
	for _, r := range WakeFailReasons {
		m.GuestWakeFailed.WithLabelValues(r)
	}
	for _, r := range FreezeResults {
		m.GuestFreeze.WithLabelValues(r)
	}
	for _, r := range WorkspaceSwapResults {
		m.WorkspaceSwapTotal.WithLabelValues(r)
	}
	// The kernel's latched verdict is read at scrape time, not Set by any
	// loop, so it is a Collector and not a field of M (I-1010).
	om.MustRegister(newKernelCollector())
	return m
}

// Handler serves the registry.
func (m *M) Handler() http.Handler { return m.obs.Handler() }

// Registry is the registry to gather from, for tests and for hostdev.
func (m *M) Registry() *prometheus.Registry { return m.obs.Registry() }

// Serve runs the /metrics endpoint until ctx is done. The address must name
// an interface: docs/ops/OBSERVABILITY.md requires the WireGuard address.
func (m *M) Serve(ctx context.Context, addr string) error { return m.obs.Serve(ctx, addr) }

// ServeListener serves on a listener the caller opened (the Mac's mesh
// address, DECISIONS I-1670).
func (m *M) ServeListener(ctx context.Context, ln net.Listener) error {
	return m.obs.ServeListener(ctx, ln)
}

type promauto struct{ reg *obsmetrics.Metrics }

// Every series is repose_host_<name>; obsmetrics.Namespace is the one
// definition of the prefix, and the registry checks it again at registration.
const sub = "host"

func (p promauto) gauge(name, help string) prometheus.Gauge {
	g := prometheus.NewGauge(prometheus.GaugeOpts{Namespace: obsmetrics.Namespace, Subsystem: sub, Name: name, Help: help})
	p.reg.MustRegister(g)
	return g
}

func (p promauto) gaugeVec(name, help string, labels ...string) *prometheus.GaugeVec {
	g := prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: obsmetrics.Namespace, Subsystem: sub, Name: name, Help: help}, labels)
	p.reg.MustRegister(g)
	return g
}

func (p promauto) counter(name, help string) prometheus.Counter {
	c := prometheus.NewCounter(prometheus.CounterOpts{Namespace: obsmetrics.Namespace, Subsystem: sub, Name: name, Help: help})
	p.reg.MustRegister(c)
	return c
}

func (p promauto) counterVec(name, help string, labels ...string) *prometheus.CounterVec {
	c := prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: obsmetrics.Namespace, Subsystem: sub, Name: name, Help: help}, labels)
	p.reg.MustRegister(c)
	return c
}

func (p promauto) hist(name, help string, buckets []float64) prometheus.Histogram {
	h := prometheus.NewHistogram(prometheus.HistogramOpts{Namespace: obsmetrics.Namespace, Subsystem: sub, Name: name, Help: help, Buckets: buckets})
	p.reg.MustRegister(h)
	return h
}

func (p promauto) histVec(name, help string, buckets []float64, labels ...string) *prometheus.HistogramVec {
	h := prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: obsmetrics.Namespace, Subsystem: sub, Name: name, Help: help, Buckets: buckets}, labels)
	p.reg.MustRegister(h)
	return h
}
