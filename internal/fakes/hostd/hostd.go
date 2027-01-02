// Package hostd is the in-process fake host the api's tests use: it
// implements the client side of docs/interfaces/grpc-hostd.md, "creates"
// guests as structs, emits Samples on a ticker, completes Build after a
// configurable delay with a fake closure path, and can be told to fail
// any command with any error code.
package hostd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// Guest is a fake guest.
type Guest struct {
	GuestID   string
	ProjectID string
	Class     string
	State     string
	IP        string
	CID       uint32
	Closure   string
	Secrets   map[string][]byte
	// ClonedFrom is the guest a Restore's clone copied (I-701), "" for a
	// restore from the store.
	ClonedFrom string
	// GuestdDead models a guest whose unit runs but whose guestd does not
	// answer (I-143's strand): every command that needs guestd on a
	// running guest fails with guest_unresponsive, as the real hostd does,
	// until the guest is booted again.
	GuestdDead bool
	// DesktopAgent adds an agent outside any terminal to the running
	// guest's samples, as guestd reports Claude Desktop's session
	// (DECISIONS I-1676): an id, no window, no terminal, working.
	DesktopAgent bool
	// ProjectJSON is the project_json the last CreateGuest, StartGuest or
	// Restore delivered (I-26), passed through as hostd does to guestd's
	// SetupProject; its `multiplexer` key names the session unit (I-503).
	ProjectJSON []byte
	// LastGood is the closure the guest last reached Ready on, which a
	// boot of a bad closure falls back to (DECISIONS I-590).
	LastGood string
	// InterruptedBoot and InterruptedAt are hostd's mark on a guest a
	// host restart took down (DECISIONS I-645), cleared as hostd clears
	// it: running again, a stop, a destroy or a restore.
	InterruptedBoot string
	InterruptedAt   time.Time
	// Resting, RestingAt and RestingTier are hostd's pause/freeze markers
	// (DECISIONS I-818, I-1818, I-2098): the guest's state stays "running".
	// Hello reports RestingAt and RestingTier, the sample carries both,
	// and WakeGuest clears them.
	Resting     bool
	RestingAt   time.Time
	RestingTier string
	// BurstDenied is the api's withdrawal of this guest's burst, which
	// hostd keeps and reports in Hello (DECISIONS I-1128).
	BurstDenied bool
	// BaseVersion and BaseImage are the erofs base the guest boots, and
	// Menu the menu it last applied (DECISIONS I-1458); empty and nil
	// for a Nix guest.
	BaseVersion string
	BaseImage   *hostdv1.BaseImage
	Menu        *hostdv1.MenuSpec
	// Connectors is the whole connector set the last create, start,
	// restore or UpdateConnectors delivered (DECISIONS I-1860), kept in
	// memory as hostd keeps it.
	Connectors []*hostdv1.ConnectorDelivery
}

// Options tune the fake.
type Options struct {
	HostID string
	// GuestCIDR is the range Register gave this host. Guests get its
	// third address onwards, as hostd's ipForIndex gives them, and the
	// api refuses an address outside it (ENG-284). Empty is
	// 10.64.4.0/22, the range of the second host registered.
	GuestCIDR      string
	SampleInterval time.Duration
	Heartbeat      time.Duration
	BuildDelay     time.Duration
	// BootDelay is how long a CreateGuest or StartGuest spends in
	// "starting" before the guest runs, as a real boot does.
	BootDelay   time.Duration
	FakeClosure string
	// Fail maps a command kind ("CreateGuest", "Build", ...) to the error
	// code every command of that kind returns.
	Fail map[string]string
	// KernelChanged is what Build reports.
	KernelChanged bool
	// NoClone leaves local_clone out of Hello's features, as a hostd
	// before I-701 does.
	NoClone bool
	// NoPause leaves pause out of Hello's features, as a hostd before
	// I-818 does: the api then sends it no PauseGuest and no WakeGuest,
	// and this fake answers either invalid_argument, as that hostd would.
	NoPause bool
	// NoFreeze leaves freeze out of Hello's features, as a host with no
	// rest-save encryption key (e.g. own x86 host) does (DECISIONS I-2581).
	NoFreeze bool
	// Burst puts `burst` in Hello's features and makes this fake take
	// SetBurst, as a host with `repose.host.burst.enable` does
	// (DECISIONS I-1126). Off by default, which is every host: without
	// it the fake answers SetBurst invalid_argument, as a hostd that
	// does not burst does.
	Burst bool
	// Erofs puts `erofs` in Hello's features and makes this fake take a
	// BaseImage, as a host that runs erofs guests does (DECISIONS
	// I-1458). NoNix leaves `nix` out, as an erofs-only appliance does,
	// and refuses Build and a closure.
	Erofs bool
	NoNix bool
	// Arch is Hello.arch (x86_64, aarch64), which placement matches an
	// erofs base's images against (I-1448, I-1464); "" sends none.
	Arch string
	// Restart puts `restart` in Hello's features and makes this fake take
	// RestartHost, as hostd on a Mac without the appliance does
	// (DECISIONS I-1690). Off by default, which is every Linux host: the
	// fake then answers RestartHost invalid_argument, as hostd does there.
	// NotParked are the guest ids its restart cannot park: the answer
	// names them, and without force it does not restart.
	Restart bool
	// NoConnectors leaves `connectors` and `connector_forward` out of
	// Hello's features, as a hostd before I-1860 does, and answers
	// UpdateConnectors invalid_argument as it would. NoForward leaves out
	// only `connector_forward`, as hostd on a Mac does (I-1844).
	NoConnectors bool
	NoForward    bool
	NotParked    []string
	// NotParkedReason is the park's reason for each of NotParked;
	// "" is "started with nobody logged in".
	NotParkedReason string
	// OwnFreezeState, when non-empty, makes this fake act as an owned x86
	// server with host_freeze (on, off, no_tpm, no_tools, no_key; I-2722).
	OwnFreezeState string
	OwnFreezeTPM   bool
	// OwnVoiceState, when non-empty, makes this fake act as an owned GPU
	// host with host_voice (off, installing, on, no_room, error; I-2819).
	OwnVoiceState  string
	OwnVoiceChoice string
	OwnVoiceModel  string
	OwnVoiceReady  bool
	// VoiceTranscribe optionally overrides the fake's VoiceTranscribe answer.
	VoiceTranscribe func(wav []byte, model, lang string) (transcript string, durationMS int64, errCode, errMsg string)
}

// Fake is one fake host.
type Fake struct {
	opts Options

	mu       sync.Mutex
	guests   map[string]*Guest
	results  map[string]*hostdv1.Result
	failMsg  map[string]string
	baseWait time.Duration // SetBaseDownload
	baseFail string
	refuse   string
	draining bool
	nextIP   int
	send     func(*hostdv1.HostMessage) error
	commands []*hostdv1.Command
	// asks are the questions the fake's guests "know" (DECISIONS I-244):
	// question_id -> the AnswerQuestion that closed it, nil while open.
	asks map[string]*hostdv1.AnswerQuestion
	// holds are the last AnswerQuestion with status extended each known
	// question took (DECISIONS I-1242); a hold closes nothing.
	holds map[string]*hostdv1.AnswerQuestion
	// bad are closures that never reach Ready, with what their boot
	// prints (I-590, I-592).
	bad map[string]string
	// poolDown is the host's thin pool unavailable (DECISIONS I-644):
	// Hello and Heartbeat carry the flag and zero pool bytes, as hostd does.
	poolDown bool
	// poolFree is what the host says is free of its 1 TiB pool; 0 is all
	// of it (SetPoolFree).
	poolFree uint64
	// wakeWaits makes a wake of a resting guest answer waits_for (a Mac
	// whose locked session cannot read its save, DECISIONS I-1712).
	wakeWaits string
	// vmSize is what a create or start reports its VM got (DECISIONS
	// I-1680), as a Mac's hostd does; nil, every other host, reports none.
	vmSize *hostdv1.VmSize
	// freeMem is the free_mem_bytes this host reports, 200 GiB unless a
	// test sets it (SetFreeMem): on a host the user owns it is what
	// placement and the refusal read (DECISIONS I-1630).
	freeMem uint64
	// bootID and bootAt are the host's boot, which Hello carries (I-645).
	bootID string
	bootAt time.Time
	// says are the SayToAgent commands the guests took, and the rest
	// what the fake answers with (DECISIONS I-1144).
	says         []*hostdv1.SayToAgent
	startAgents  []*hostdv1.StartAgent
	agentFail    string
	agentFailMsg string
	sayState     string
	sayWindow    string
	sayReplaced  bool
	sayFailCode  string
	sayFailMsg   string
	// menuFailCode and menuFailMsg fail every menu (SetMenuFail).
	menuFailCode string
	menuFailMsg  string
	// stopSnapErr is the snapshot_error every stop that snapshots
	// answers instead of a blob (SetStopSnapshotError, DECISIONS I-1636).
	stopSnapErr  string
	stopPowerCut bool // SetStopPowerCut
	// snapUnchanged / snapFormat / snapUploaded / snapPacks let tests exercise
	// incremental snapshot reporting (DECISIONS I-3046).
	snapUnchanged bool
	snapFormat    string
	snapUploaded  uint64
	snapPacks     []*hostdv1.SnapshotPackInfo
	// freezeRefuse is the why_not FreezeGuest answers (SetFreezeRefuse, I-2581).
	freezeRefuse string
	// freezeDelay simulates slow encrypted disk snapshots in FreezeGuest without
	// holding f.mu so concurrent commands on other guests run in parallel (I-2587).
	freezeDelay time.Duration
	// wakeHostBusy makes WakeGuest of a frozen guest fail with
	// insufficient_capacity while keeping the guest frozen (I-2582).
	wakeHostBusy bool
	// ownFreezeState/Choice/TPM simulate an owned x86 server's OwnFreeze (I-2722).
	ownFreezeState  string
	ownFreezeChoice string
	ownFreezeTPM    bool
	// ownVoice* simulate an owned GPU host's pinned Hex sidecar (I-2819).
	ownVoiceState  string
	ownVoiceChoice string
	ownVoiceModel  string
	ownVoiceReady  bool
	memoryShort    bool
}

// SetMemoryShort toggles Heartbeat.memory_short in tests.
func (f *Fake) SetMemoryShort(short bool) {
	f.mu.Lock()
	f.memoryShort = short
	f.mu.Unlock()
}

// SetVoiceState updates the fake's reported voice state in tests.
func (f *Fake) SetVoiceState(state, choice string, ready bool) {
	f.mu.Lock()
	f.ownVoiceState = state
	f.ownVoiceChoice = choice
	f.ownVoiceReady = ready
	f.mu.Unlock()
}

// SetFreezeRefuse makes later FreezeGuest commands refuse with why_not.
func (f *Fake) SetFreezeRefuse(why string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.freezeRefuse = why
}

// SetFreezeDelay makes FreezeGuest wait d before completing (simulating a
// multi-second disk snapshot without blocking other guests' commands).
func (f *Fake) SetFreezeDelay(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.freezeDelay = d
}

// SetWakeHostBusy makes WakeGuest of a frozen guest fail with
// insufficient_capacity while leaving it frozen.
func (f *Fake) SetWakeHostBusy(busy bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.wakeHostBusy = busy
}

// SetStopSnapshotError makes every stop that would snapshot stop the
// guest without one and answer ok with snapshot_error, as hostd does when
// its snapshot store cannot write (DECISIONS I-1636); empty restores the
// snapshot.
func (f *Fake) SetStopSnapshotError(msg string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopSnapErr = msg
}

// SetStopPowerCut makes every stop end as hostd's does for a guest that
// shut down neither for guestd nor for its power button (I-2717).
func (f *Fake) SetStopPowerCut(cut bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopPowerCut = cut
}

// SetSnapshotUnchanged makes Command_Snapshot return Unchanged=true (DECISIONS I-3046).
func (f *Fake) SetSnapshotUnchanged(unchanged bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.snapUnchanged = unchanged
}

// SetSnapshotIncremental sets format, uploaded_bytes, and packs reported on
// SnapshotResult, StopResult, and SnapshotDone (DECISIONS I-3046).
func (f *Fake) SetSnapshotIncremental(format string, uploadedBytes uint64, packs []*hostdv1.SnapshotPackInfo) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.snapFormat = format
	f.snapUploaded = uploadedBytes
	f.snapPacks = packs
}

// Reboot models a host restart under hostd (DECISIONS I-645): the boot id
// changes, and every guest that was running or starting is stopped and
// marked with the new boot, as hostd's first Reconcile in it does. The
// next Hello (ReconnectHost) carries the marks. It returns the guests
// marked.
func (f *Fake) Reboot(bootID string, bootAt time.Time) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bootID, f.bootAt = bootID, bootAt
	var marked []string
	for _, g := range f.guests {
		if g.State == "running" || g.State == "starting" {
			g.State = "stopped"
			g.InterruptedBoot, g.InterruptedAt = bootID, time.Now()
			marked = append(marked, g.GuestID)
		}
	}
	return marked
}

// SetInterrupted sets or clears one guest's mark without a reboot.
func (f *Fake) SetInterrupted(guestID, bootID string, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if g, ok := f.guests[guestID]; ok {
		g.InterruptedBoot, g.InterruptedAt = bootID, at
	}
}

// BadBootMessage is the fake's classification of a bad closure's boot,
// hostd's sentence for a stage 2 that is not in the store.
const BadBootMessage = "the system it boots is missing from the machine's store (stage 1 found no stage 2 init)"

// SetBadClosure makes every boot of closure fail as hostd reports one
// that never reached Ready, printing console; "" makes it good again.
func (f *Fake) SetBadClosure(closure, console string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.bad == nil {
		f.bad = map[string]string{}
	}
	if console == "" {
		delete(f.bad, closure)
		return
	}
	f.bad[closure] = console
}

// New returns a fake with defaults.
// guestIP is the address of the guest numbered f.nextIP (from 1): the
// range's base plus 1 plus it, so the first is the third address.
func (f *Fake) guestIP() string {
	cidr := f.opts.GuestCIDR
	if cidr == "" {
		cidr = "10.64.4.0/22"
	}
	pfx, err := netip.ParsePrefix(cidr)
	if err != nil {
		return ""
	}
	a := pfx.Masked().Addr().As4()
	n := uint32(a[0])<<24 | uint32(a[1])<<16 | uint32(a[2])<<8 | uint32(a[3])
	n += 1 + uint32(f.nextIP)
	return netip.AddrFrom4([4]byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)}).String()
}

func New(opts Options) *Fake {
	if opts.HostID == "" {
		opts.HostID = "fake-host"
	}
	if opts.SampleInterval == 0 {
		opts.SampleInterval = 60 * time.Second
	}
	if opts.Heartbeat == 0 {
		opts.Heartbeat = 15 * time.Second
	}
	if opts.FakeClosure == "" {
		opts.FakeClosure = "/nix/store/00000000000000000000000000000000-nixos-system-fake"
	}
	if opts.Fail == nil {
		opts.Fail = map[string]string{}
	}
	return &Fake{
		opts: opts, guests: map[string]*Guest{}, results: map[string]*hostdv1.Result{},
		asks: map[string]*hostdv1.AnswerQuestion{}, holds: map[string]*hostdv1.AnswerQuestion{},
		ownFreezeState: opts.OwnFreezeState, ownFreezeTPM: opts.OwnFreezeTPM,
		ownVoiceState: opts.OwnVoiceState, ownVoiceChoice: opts.OwnVoiceChoice,
		ownVoiceModel: func() string {
			if opts.OwnVoiceModel != "" {
				return opts.OwnVoiceModel
			}
			return "parakeet_unified_en"
		}(),
		ownVoiceReady: opts.OwnVoiceReady,
	}
}

// Ask emits an AgentQuestion as a guest's repose-ask would, and makes the
// fake's guest know the question so AnswerQuestion succeeds.
func (f *Fake) Ask(q *hostdv1.AgentQuestion) {
	f.mu.Lock()
	if _, ok := f.asks[q.QuestionId]; !ok {
		f.asks[q.QuestionId] = nil
	}
	f.mu.Unlock()
	f.event(&hostdv1.Event{Ev: &hostdv1.Event_AgentQuestion{AgentQuestion: q}})
}

// Message emits an agent_message AgentEvent as repose-notify would.
func (f *Fake) Message(guestID, agent, text string) {
	f.event(&hostdv1.Event{Ev: &hostdv1.Event_AgentEvent{AgentEvent: &hostdv1.AgentEvent{GuestId: guestID, Agent: agent, Kind: "agent_message", Summary: text, TmuxWindow: agent}}})
}

// AgentEvent relays an AgentEvent as guestd would, a `repose-notify
// --link` (I-931) included.
func (f *Fake) AgentEvent(ev *hostdv1.AgentEvent) {
	f.event(&hostdv1.Event{Ev: &hostdv1.Event_AgentEvent{AgentEvent: ev}})
}

// Answer is what closed a question, nil while it is open or unknown.
func (f *Fake) Answer(questionID string) *hostdv1.AnswerQuestion {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asks[questionID]
}

// Held is the last hold (AnswerQuestion status extended, I-1242) a known
// question took, nil when none has.
func (f *Fake) Held(questionID string) *hostdv1.AnswerQuestion {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.holds[questionID]
}

// ForgetQuestion makes the fake's guest forget a question, as a guest
// reboot does: the next AnswerQuestion for it is not_found.
func (f *Fake) ForgetQuestion(questionID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.asks, questionID)
}

// Guests returns the fake's guests.
func (f *Fake) Guests() []*Guest {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*Guest
	for _, g := range f.guests {
		cp := *g
		// The struct copy shared the Secrets map with the live guest, which
		// UpdateSecrets writes under f.mu while a test reads the copy
		// without it (race detector, CI 2026-09-20).
		cp.Secrets = make(map[string][]byte, len(g.Secrets))
		for k, v := range g.Secrets {
			cp.Secrets[k] = v
		}
		out = append(out, &cp)
	}
	return out
}

// Commands returns every command received.
func (f *Fake) Commands() []*hostdv1.Command {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*hostdv1.Command(nil), f.commands...)
}

// SetKernelChanged changes what Build reports at runtime.
func (f *Fake) SetKernelChanged(v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opts.KernelChanged = v
}

// sum is the digest the fake reports for a blob it "uploaded": the
// SHA-256 of its path, which is all a fake blob holds.
func (f *Fake) sum(blob string) string {
	h := sha256.Sum256([]byte(blob))
	return hex.EncodeToString(h[:])
}

// SetFail changes the failure map at runtime.
func (f *Fake) SetFail(kind, code string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if code == "" {
		delete(f.opts.Fail, kind)
	} else {
		f.opts.Fail[kind] = code
	}
}

// SetFailMessage sets the message a failing command of kind returns, as
// hostd's build_failed carries the builder's log tail; empty restores the
// default.
func (f *Fake) SetFailMessage(kind, msg string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failMsg == nil {
		f.failMsg = map[string]string{}
	}
	f.failMsg[kind] = msg
}

// SetBaseDownload makes each create and start with a base image wait d for it,
// saying how much is there as hostd does, and fail with code when it is set:
// before anything of a new guest exists, as on a host (DECISIONS I-2677).
func (f *Fake) SetBaseDownload(d time.Duration, code string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.baseWait, f.baseFail = d, code
}

func (f *Fake) waitBase(id string) *hostdv1.Result {
	f.mu.Lock()
	d, code, send := f.baseWait, f.baseFail, f.send
	f.mu.Unlock()
	if d <= 0 || send == nil {
		return nil
	}
	line := func(seq int, l string) {
		_ = send(&hostdv1.HostMessage{Msg: &hostdv1.HostMessage_Log{Log: &hostdv1.BuildLog{CommandId: id, Seq: uint64(seq), Line: l}}}) // dead stream ends Recv
	}
	const steps = 25
	for i := range steps {
		if code != "" && i == steps/2 {
			line(steps+1, "downloading the base 100%")
			return errResult(id, code, "the base did not arrive")
		}
		line(i+1, fmt.Sprintf("downloading the base %d%%", i*100/steps))
		time.Sleep(d / steps)
	}
	line(steps+1, "downloading the base 100%")
	return nil
}

// fakeTmuxAgentID is the tmux claude's process key in the fake's samples,
// and FakeDesktopAgentID the windowless one's (DECISIONS I-1676).
const (
	fakeTmuxAgentID    = "a5f0c2e19b7d4a630"
	FakeDesktopAgentID = "a3e81b07c4d29f560"
)

// SetDesktopAgent adds or removes the windowless agent of a guest's
// samples (Guest.DesktopAgent).
func (f *Fake) SetDesktopAgent(guestID string, on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if g, ok := f.guests[guestID]; ok {
		g.DesktopAgent = on
	}
}

// SetGuestdDead marks a guest's guestd dead or alive.
func (f *Fake) SetGuestdDead(guestID string, dead bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if g, ok := f.guests[guestID]; ok {
		g.GuestdDead = dead
	}
}

// SetResting pauses or resumes a guest the way hostd's own pause and wake
// do, without a command (DECISIONS I-818): a test can start from a
// machine that already rests. It raises the event hostd raises.
func (f *Fake) SetResting(guestID string, resting bool) {
	tier := ""
	if resting {
		tier = "paused"
	}
	f.SetRestingTier(guestID, resting, tier)
}

// SetRestingTier sets a guest's resting state and tier ("paused" or "frozen")
// and emits GuestResting (DECISIONS I-2098).
func (f *Fake) SetRestingTier(guestID string, resting bool, tier string) {
	f.mu.Lock()
	g, ok := f.guests[guestID]
	if !ok {
		f.mu.Unlock()
		return
	}
	g.Resting = resting
	g.RestingTier = ""
	if !resting {
		g.RestingAt = time.Time{}
	} else {
		if g.RestingAt.IsZero() {
			g.RestingAt = time.Now()
		}
		g.RestingTier = tier
	}
	at := g.RestingAt.Unix()
	f.mu.Unlock()
	if !resting {
		at = 0
	}
	f.event(&hostdv1.Event{Ev: &hostdv1.Event_GuestResting{GuestResting: &hostdv1.GuestResting{GuestId: guestID, Resting: resting, At: at, Reason: "idle", RestingTier: tier}}})
}

// guestdGone reports whether a command needing guestd on g must fail the
// way hostd's session() does.
func (f *Fake) guestdGone(g *Guest) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return g.GuestdDead && g.State == "running"
}

func (f *Fake) stateOf(g *Guest) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return g.State
}

// bootFailed is hostd's answer for a boot that never reached Ready with
// nothing to fall back to (I-592).
func bootFailed(id, console string) *hostdv1.Result {
	return &hostdv1.Result{CommandId: id, Ok: false, Error: &hostdv1.Error{Code: "boot_failed", Message: BadBootMessage, ConsoleTail: console}}
}

func unresponsive(id string, g *Guest) *hostdv1.Result {
	return errResult(id, "guest_unresponsive", "guestd unreachable for guest "+g.GuestID)
}

// SetPoolFree sets what the fake host's heartbeats say is free of its
// 1 TiB pool (DECISIONS I-1992); 0 is all of it.
func (f *Fake) SetPoolFree(b uint64) {
	f.mu.Lock()
	f.poolFree = b
	f.mu.Unlock()
}

// poolFreeLocked is the pool's free bytes as the host reports them.
func (f *Fake) poolFreeLocked() uint64 {
	if f.poolFree > 0 {
		return f.poolFree
	}
	return 1 << 40
}

// SetPoolUnavailable sets the fake host's thin pool down or back.
func (f *Fake) SetPoolUnavailable(down bool) {
	f.mu.Lock()
	f.poolDown = down
	f.mu.Unlock()
}

// SetWakeWaits makes every wake of a resting guest answer that it waits
// for waits ("unlock" or "login") and wake nothing, as hostd on a locked
// Mac does (DECISIONS I-1712); "" wakes as before.
func (f *Fake) SetWakeWaits(waits string) {
	f.mu.Lock()
	f.wakeWaits = waits
	f.mu.Unlock()
}

// SetVMSize makes every create and start from now on report vm as the
// size its VM got, as hostd on a Mac does when it sizes a start to what
// the running machines leave (DECISIONS I-1680); nil reports none, as
// every other host.
func (f *Fake) SetVMSize(vm *hostdv1.VmSize) {
	f.mu.Lock()
	f.vmSize = vm
	f.mu.Unlock()
}

// SetFreeMem sets the free_mem_bytes the fake host reports from its next
// heartbeat on; 0 is the default, 200 GiB.
func (f *Fake) SetFreeMem(b uint64) {
	f.mu.Lock()
	f.freeMem = b
	f.mu.Unlock()
}

// vmSizeNow is the VmSize a result carries now.
func (f *Fake) vmSizeNow() *hostdv1.VmSize {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.vmSize
}

// freeMemLocked is the free_mem_bytes to report; f.mu is held.
func (f *Fake) freeMemLocked() uint64 {
	if f.freeMem == 0 {
		return 200 << 30
	}
	return f.freeMem
}

// Hello is the reconciliation message.
func (f *Fake) Hello() *hostdv1.Hello {
	f.mu.Lock()
	defer f.mu.Unlock()
	h := &hostdv1.Hello{HostId: f.opts.HostID, FreeMemBytes: f.freeMemLocked(), PoolFreeBytes: f.poolFreeLocked(), PoolBytes: 1 << 40, HostBootId: f.bootID, Arch: f.opts.Arch}
	if !f.opts.NoClone {
		h.Features = append(h.Features, "local_clone")
	}
	if !f.opts.NoPause {
		h.Features = append(h.Features, "pause")
		if !f.opts.NoFreeze {
			h.Features = append(h.Features, "freeze")
		}
	}
	if f.opts.Burst {
		h.Features = append(h.Features, "burst")
	}
	if !f.opts.NoNix {
		h.Features = append(h.Features, "nix")
	}
	if f.opts.Erofs {
		h.Features = append(h.Features, "erofs")
	}
	if f.opts.Restart {
		h.Features = append(h.Features, "restart")
	}
	if !f.opts.NoConnectors {
		h.Features = append(h.Features, "connectors")
		if !f.opts.NoForward {
			h.Features = append(h.Features, "connector_forward")
		}
	}
	if f.ownFreezeState != "" {
		h.Features = append(h.Features, "host_freeze")
		h.FreezeState = f.ownFreezeState
		h.FreezeChoice = f.ownFreezeChoice
		h.FreezeTpm = f.ownFreezeTPM
	}
	if f.ownVoiceState != "" {
		h.Features = append(h.Features, "host_voice")
		h.VoiceState = f.ownVoiceState
		h.VoiceChoice = f.ownVoiceChoice
		h.VoiceModel = f.ownVoiceModel
		h.VoiceReady = f.ownVoiceReady
	}
	if f.poolDown {
		h.PoolFreeBytes, h.PoolBytes, h.PoolUnavailable = 0, 0, true
	}
	if !f.bootAt.IsZero() {
		h.HostBootAt = f.bootAt.Unix()
	}
	for _, g := range f.guests {
		gs := &hostdv1.GuestStatus{GuestId: g.GuestID, State: g.State, Ip: g.IP, VsockCid: g.CID, SystemClosure: g.Closure, BaseVersion: g.BaseVersion}
		if g.Resting {
			// Reconciled from bbolt and the hypervisor's vm.info, so the
			// marker and tier survive a hostd or api restart (I-818, I-2098).
			gs.RestingAt = g.RestingAt.Unix()
			gs.RestingTier = g.RestingTier
		}
		if g.BurstDenied {
			gs.BurstDenied = true
		}
		if g.InterruptedBoot != "" {
			gs.InterruptedBootId, gs.InterruptedAt = g.InterruptedBoot, g.InterruptedAt.Unix()
		}
		h.Guests = append(h.Guests, gs)
	}
	return h
}

// Run holds a Session on conn until ctx ends or the stream fails.
func (f *Fake) Run(ctx context.Context, conn grpc.ClientConnInterface) error {
	sess, err := hostdv1.NewHostServiceClient(conn).Session(ctx)
	if err != nil {
		return err
	}
	var sendMu sync.Mutex
	send := func(m *hostdv1.HostMessage) error {
		sendMu.Lock()
		defer sendMu.Unlock()
		return sess.Send(m)
	}
	f.mu.Lock()
	f.send = send
	f.mu.Unlock()
	if err := send(&hostdv1.HostMessage{Msg: &hostdv1.HostMessage_Hello{Hello: f.Hello()}}); err != nil {
		return err
	}
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		hb := time.NewTicker(f.opts.Heartbeat)
		sm := time.NewTicker(f.opts.SampleInterval)
		defer hb.Stop()
		defer sm.Stop()
		for {
			select {
			case <-sctx.Done():
				return
			case <-hb.C:
				_ = send(&hostdv1.HostMessage{Msg: &hostdv1.HostMessage_Heartbeat{Heartbeat: f.heartbeat()}}) // a dead stream ends Recv
			case <-sm.C:
				_ = send(&hostdv1.HostMessage{Msg: &hostdv1.HostMessage_Samples{Samples: f.Samples()}}) // same
			}
		}
	}()
	for {
		msg, err := sess.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if c, ok := msg.Msg.(*hostdv1.ApiMessage_Command); ok {
			go func(cmd *hostdv1.Command) {
				res := f.Execute(cmd)
				// Mirror real hostd stream: send a fresh Heartbeat right ahead
				// of every Result so freeze_state/memory updates land immediately.
				_ = send(&hostdv1.HostMessage{Msg: &hostdv1.HostMessage_Heartbeat{Heartbeat: f.heartbeat()}})
				_ = send(&hostdv1.HostMessage{Msg: &hostdv1.HostMessage_Result{Result: res}}) // same
			}(c.Command)
		}
	}
}

func (f *Fake) heartbeat() *hostdv1.Heartbeat {
	f.mu.Lock()
	defer f.mu.Unlock()
	running := uint32(0)
	for _, g := range f.guests {
		if g.State == "running" {
			running++
		}
	}
	hb := &hostdv1.Heartbeat{
		FreeMemBytes:  f.freeMemLocked(),
		PoolFreeBytes: f.poolFreeLocked(),
		PoolBytes:     1 << 40,
		Load1:         0.1,
		RunningGuests: running,
		Draining:      f.draining,
		FreezeState:   f.ownFreezeState,
		FreezeChoice:  f.ownFreezeChoice,
		FreezeTpm:     f.ownFreezeTPM,
		VoiceState:    f.ownVoiceState,
		VoiceChoice:   f.ownVoiceChoice,
		VoiceModel:    f.ownVoiceModel,
		VoiceReady:    f.ownVoiceReady,
		MemoryShort:   f.memoryShort,
	}
	if f.poolDown {
		hb.PoolFreeBytes, hb.PoolBytes, hb.PoolUnavailable = 0, 0, true
	}
	return hb
}

// Samples builds one Samples message with a busy fake guest.
func (f *Fake) Samples() *hostdv1.Samples {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := &hostdv1.Samples{Ts: time.Now().Unix(), Host: &hostdv1.HostSample{MemFree: 200 << 30, PoolFree: 1 << 40, Load1: 0.1}}
	for _, g := range f.guests {
		gs := &hostdv1.GuestSample{GuestId: g.GuestID, State: g.State, Class: g.Class, DiskAllocBytes: 40 << 30, DiskUsedBytes: 5 << 30, Signals: &hostdv1.GuestSignals{}}
		if g.Resting {
			// A resting guest's sample: the state stays running, which is
			// what bills the minute; `resting` is the marker; guestd_ok
			// stays true, because guestd is paused with its guest and not
			// lost; and the host's own counters read about zero
			// (DECISIONS I-818).
			gs.Resting = true
			gs.RootUsedBytes, gs.RootSizeBytes = 4<<30, 39<<30
			gs.Signals = &hostdv1.GuestSignals{GuestdOk: true, Agents: []*hostdv1.AgentProc{{Agent: "claude", TmuxWindow: "claude", State: "idle", AgentId: fakeTmuxAgentID, Terminal: "tmux:claude"}}}
			s.Guests = append(s.Guests, gs)
			continue
		}
		if g.State == "running" {
			gs.CpuNsDelta, gs.MemRssBytes, gs.NetTxBytesDelta, gs.NetRxBytesDelta = 30e9, 2<<30, 1<<20, 4<<20
			gs.RootUsedBytes, gs.RootSizeBytes = 4<<30, 39<<30
			gs.Signals = &hostdv1.GuestSignals{SshSessions: 1, TmuxClients: 1, GuestdOk: !g.GuestdDead, Agents: []*hostdv1.AgentProc{{Agent: "claude", TmuxWindow: "claude", State: "working", AgentId: fakeTmuxAgentID, Terminal: "tmux:claude"}}}
			if g.DesktopAgent {
				// Started an hour before the sample, its inbox held (I-1784).
				gs.Signals.Agents = append(gs.Signals.Agents, &hostdv1.AgentProc{Agent: "claude", State: "working", AgentId: FakeDesktopAgentID, StartedUnix: uint64(time.Now().Add(-time.Hour).Unix()), Inbox: true})
			}
			gs.Procs = []*hostdv1.ProcSample{{Comm: "claude", CpuNsDelta: 25e9, RssBytes: 1 << 30}, {Comm: "node", CpuNsDelta: 5e9, RssBytes: 300 << 20}}
		}
		s.Guests = append(s.Guests, gs)
	}
	return s
}

func (f *Fake) event(ev *hostdv1.Event) {
	f.mu.Lock()
	send := f.send
	f.mu.Unlock()
	if send == nil {
		return
	}
	ev.EventId = uuid.Must(uuid.NewV7()).String()
	ev.Ts = time.Now().Unix()
	_ = send(&hostdv1.HostMessage{Msg: &hostdv1.HostMessage_Event{Event: ev}}) // a dead stream ends Recv
}

func (f *Fake) setState(g *Guest, st, reason string) {
	// Under f.mu: the heartbeat goroutine reads every guest's State under
	// the same lock, and callers of setState hold no lock (CI race,
	// 2026-09-20).
	f.mu.Lock()
	g.State = st
	switch st {
	case "running", "stopping", "destroying", "restoring":
		g.InterruptedBoot, g.InterruptedAt = "", time.Time{}
	}
	f.mu.Unlock()
	f.event(&hostdv1.Event{Ev: &hostdv1.Event_GuestStateChanged{GuestStateChanged: &hostdv1.GuestStateChanged{GuestId: g.GuestID, State: st, Reason: reason}}})
}

func errResult(id, code, msg string) *hostdv1.Result {
	return &hostdv1.Result{CommandId: id, Ok: false, Error: &hostdv1.Error{Code: code, Message: msg}}
}

func kind(cmd *hostdv1.Command) string {
	switch cmd.Cmd.(type) {
	case *hostdv1.Command_CreateGuest:
		return "CreateGuest"
	case *hostdv1.Command_StartGuest:
		return "StartGuest"
	case *hostdv1.Command_StopGuest:
		return "StopGuest"
	case *hostdv1.Command_DestroyGuest:
		return "DestroyGuest"
	case *hostdv1.Command_ResizeVolume:
		return "ResizeVolume"
	case *hostdv1.Command_Build:
		return "Build"
	case *hostdv1.Command_ApplyConfig:
		return "ApplyConfig"
	case *hostdv1.Command_Snapshot:
		return "Snapshot"
	case *hostdv1.Command_Restore:
		return "Restore"
	case *hostdv1.Command_UpdateSecrets:
		return "UpdateSecrets"
	case *hostdv1.Command_UpdateConnectors:
		return "UpdateConnectors"
	case *hostdv1.Command_SetPrincipals:
		return "SetPrincipals"
	case *hostdv1.Command_Exec:
		return "Exec"
	case *hostdv1.Command_Drain:
		return "Drain"
	case *hostdv1.Command_AnswerQuestion:
		return "AnswerQuestion"
	case *hostdv1.Command_SayToAgent:
		return "SayToAgent"
	case *hostdv1.Command_StartAgent:
		return "StartAgent"
	case *hostdv1.Command_PauseGuest:
		return "PauseGuest"
	case *hostdv1.Command_WakeGuest:
		return "WakeGuest"
	case *hostdv1.Command_FreezeGuest:
		return "FreezeGuest"
	case *hostdv1.Command_SetBurst:
		return "SetBurst"
	case *hostdv1.Command_DeleteSnapshot:
		return "DeleteSnapshot"
	case *hostdv1.Command_RestartHost:
		return "RestartHost"
	case *hostdv1.Command_SetHostFreeze:
		return "SetHostFreeze"
	case *hostdv1.Command_SetHostVoice:
		return "SetHostVoice"
	case *hostdv1.Command_VoiceWarm:
		return "VoiceWarm"
	case *hostdv1.Command_VoiceTranscribe:
		return "VoiceTranscribe"
	}
	return ""
}

// SetNotParked sets the guest ids the next RestartHost cannot park
// (Options.NotParked).
func (f *Fake) SetNotParked(ids []string, reason string) {
	f.mu.Lock()
	f.opts.NotParked, f.opts.NotParkedReason = ids, reason
	f.mu.Unlock()
}

// Execute runs a command synchronously, with the documented idempotency.
func (f *Fake) Execute(cmd *hostdv1.Command) *hostdv1.Result {
	f.mu.Lock()
	f.commands = append(f.commands, cmd)
	if r, ok := f.results[cmd.CommandId]; ok {
		f.mu.Unlock()
		return r
	}
	if code, ok := f.opts.Fail[kind(cmd)]; ok {
		msg := "fake host was told to fail " + kind(cmd)
		if m := f.failMsg[kind(cmd)]; m != "" {
			msg = m
		}
		r := errResult(cmd.CommandId, code, msg)
		f.results[cmd.CommandId] = r
		f.mu.Unlock()
		return r
	}
	f.mu.Unlock()
	res := f.execute(cmd)
	f.mu.Lock()
	f.results[cmd.CommandId] = res
	f.mu.Unlock()
	return res
}

func (f *Fake) execute(cmd *hostdv1.Command) *hostdv1.Result {
	id := cmd.CommandId
	ok := func(payload func(*hostdv1.Result)) *hostdv1.Result {
		r := &hostdv1.Result{CommandId: id, Ok: true}
		if payload != nil {
			payload(r)
		}
		return r
	}
	get := func(gid string) (*Guest, *hostdv1.Result) {
		g, found := f.guests[gid]
		if !found {
			return nil, errResult(id, "not_found", "guest "+gid+" not on this host")
		}
		return g, nil
	}
	if r := f.refuseShape(id, cmd); r != nil {
		return r
	}
	switch c := cmd.Cmd.(type) {
	case *hostdv1.Command_CreateGuest:
		f.mu.Lock()
		if f.draining {
			f.mu.Unlock()
			return errResult(id, "insufficient_capacity", "host draining")
		}
		// A create goes on with what an earlier one left, as hostd's does.
		if was, exists := f.guests[c.CreateGuest.GuestId]; exists && was.State != "error" && was.State != "creating" {
			f.mu.Unlock()
			return errResult(id, "already_exists", "guest exists")
		}
		if c.CreateGuest.GetBaseImage() != nil {
			f.mu.Unlock()
			if r := f.waitBase(id); r != nil {
				return r
			}
			f.mu.Lock()
		}
		f.nextIP++
		g := &Guest{GuestID: c.CreateGuest.GuestId, ProjectID: c.CreateGuest.ProjectId, Class: c.CreateGuest.Class, State: "creating",
			IP: f.guestIP(), CID: uint32(1000 + f.nextIP), Closure: c.CreateGuest.SystemClosure, Secrets: map[string][]byte{},
			ProjectJSON: c.CreateGuest.ProjectJson}
		var menuErr *hostdv1.Error
		if bi := c.CreateGuest.GetBaseImage(); bi != nil {
			g.BaseImage, g.BaseVersion, g.Menu = bi, bi.Version, c.CreateGuest.GetMenu()
			menuErr = f.menuError(g.Menu)
		}
		for _, s := range c.CreateGuest.Secrets {
			g.Secrets[s.Name] = s.Value
		}
		g.Connectors = c.CreateGuest.Connectors
		f.guests[g.GuestID] = g
		console, bad := f.bad[g.Closure]
		f.mu.Unlock()
		f.setState(g, "creating", "")
		f.setState(g, "starting", "")
		time.Sleep(f.opts.BootDelay)
		if bad {
			f.setState(g, "error", BadBootMessage)
			return bootFailed(id, console)
		}
		f.mu.Lock()
		g.LastGood = g.Closure
		f.mu.Unlock()
		f.setState(g, "running", "")
		return ok(func(r *hostdv1.Result) {
			r.Payload = &hostdv1.Result_Create{Create: &hostdv1.CreateResult{GuestIp: g.IP, VsockCid: g.CID, Boot: fakeBoot(true), MenuError: menuErr, Vm: f.vmSizeNow()}}
		})
	case *hostdv1.Command_StartGuest:
		f.mu.Lock()
		g, e := get(c.StartGuest.GuestId)
		f.mu.Unlock()
		if e != nil {
			return e
		}
		if g.State != "running" {
			if c.StartGuest.GetBaseImage() != nil {
				if r := f.waitBase(id); r != nil {
					return r
				}
			}
			f.mu.Lock()
			g.GuestdDead = false // a boot brings a fresh guestd
			if len(c.StartGuest.ProjectJson) > 0 {
				g.ProjectJSON = c.StartGuest.ProjectJson // hostd keeps the last one in memory
			}
			if c.StartGuest.Class != "" {
				g.Class = c.StartGuest.Class // I-260, as hostd
			}
			if bi := c.StartGuest.GetBaseImage(); bi != nil {
				g.BaseImage, g.BaseVersion = bi, bi.Version // a new base boots and is recorded (I-1458)
			}
			if m := c.StartGuest.GetMenu(); m != nil && g.BaseVersion != "" {
				g.Menu = m
			}
			// A start delivers the current set, as CreateGuest does.
			g.Secrets = make(map[string][]byte, len(c.StartGuest.Secrets))
			for _, s := range c.StartGuest.Secrets {
				g.Secrets[s.Name] = s.Value
			}
			g.Connectors = c.StartGuest.Connectors
			console, bad := f.bad[g.Closure]
			f.mu.Unlock()
			f.setState(g, "starting", "")
			time.Sleep(f.opts.BootDelay)
			if bad {
				// As hostd: fall back to the last good closure once, or
				// fail with the boot's reason when there is none.
				f.mu.Lock()
				failed, good := g.Closure, g.LastGood
				_, goodBad := f.bad[good]
				if good == "" || good == failed || goodBad {
					f.mu.Unlock()
					f.setState(g, "error", BadBootMessage)
					return bootFailed(id, console)
				}
				g.Closure = good
				f.mu.Unlock()
				f.setState(g, "running", "")
				return ok(func(r *hostdv1.Result) {
					r.Payload = &hostdv1.Result_Start{Start: &hostdv1.StartResult{BootedClosure: good, FailedClosure: failed,
						BootError: &hostdv1.Error{Code: "boot_failed", Message: BadBootMessage, ConsoleTail: console}, Boot: fakeBoot(false),
						GuestIp: g.IP, VsockCid: g.CID}}
				})
			}
			f.mu.Lock()
			g.LastGood = g.Closure
			f.mu.Unlock()
			f.setState(g, "running", "")
		}
		f.mu.Lock()
		booted, base := g.Closure, g.BaseVersion
		var menuErr *hostdv1.Error
		if base != "" {
			menuErr = f.menuError(c.StartGuest.GetMenu())
		}
		f.mu.Unlock()
		return ok(func(r *hostdv1.Result) {
			// As hostd since I-720: every start reports the guest's address.
			r.Payload = &hostdv1.Result_Start{Start: &hostdv1.StartResult{BootedClosure: booted, Boot: fakeBoot(false), GuestIp: g.IP, VsockCid: g.CID,
				BootedBaseVersion: base, MenuError: menuErr, Vm: f.vmSizeNow()}}
		})
	case *hostdv1.Command_StopGuest:
		f.mu.Lock()
		g, e := get(c.StopGuest.GuestId)
		f.mu.Unlock()
		if e != nil {
			return e
		}
		var blob, snapErr string
		if c.StopGuest.SnapshotFirst && f.guestdGone(g) {
			return unresponsive(id, g)
		}
		f.mu.Lock()
		failSnap, cut := f.stopSnapErr, f.stopPowerCut
		snapFormat, snapUploaded, snapPacks := f.snapFormat, f.snapUploaded, f.snapPacks
		f.mu.Unlock()
		if c.StopGuest.SnapshotFirst && f.stateOf(g) == "running" && failSnap != "" {
			snapErr = failSnap
		} else if c.StopGuest.SnapshotFirst && f.stateOf(g) == "running" {
			blob = fmt.Sprintf("%s/%s/%d.img.zst", "user", g.ProjectID, time.Now().UnixNano())
			f.event(&hostdv1.Event{Ev: &hostdv1.Event_SnapshotDone{SnapshotDone: &hostdv1.SnapshotDone{GuestId: g.GuestID, BlobPath: blob, Bytes: 1 << 30, Sha256: f.sum(blob), BaseVersion: g.BaseVersion, Format: snapFormat, UploadedBytes: snapUploaded, Packs: snapPacks}}})
		}
		f.setState(g, "stopping", "")
		f.setState(g, "stopped", "")
		return ok(func(r *hostdv1.Result) {
			if snapErr != "" {
				r.Payload = &hostdv1.Result_Stop{Stop: &hostdv1.StopResult{SnapshotError: snapErr, PowerCut: cut}}
				return
			}
			r.Payload = &hostdv1.Result_Stop{Stop: &hostdv1.StopResult{BlobPath: blob, Bytes: 1 << 30, Sha256: f.sum(blob), BaseVersion: g.BaseVersion, PowerCut: cut, Format: snapFormat, UploadedBytes: snapUploaded, Packs: snapPacks}}
		})
	case *hostdv1.Command_DestroyGuest:
		f.mu.Lock()
		g, e := get(c.DestroyGuest.GuestId)
		if e != nil {
			f.mu.Unlock()
			return e
		}
		delete(f.guests, g.GuestID)
		f.mu.Unlock()
		f.setState(g, "destroying", "")
		f.setState(g, "destroyed", "")
		return ok(nil)
	case *hostdv1.Command_ResizeVolume:
		f.mu.Lock()
		g, e := get(c.ResizeVolume.GuestId)
		f.mu.Unlock()
		if e != nil {
			return e
		}
		if f.guestdGone(g) {
			return unresponsive(id, g) // hostd extended the volume; GrowFs needs guestd
		}
		return ok(nil)
	case *hostdv1.Command_Build:
		f.mu.Lock()
		send := f.send
		f.mu.Unlock()
		closure := f.opts.FakeClosure
		if c.Build.RevisionId != "" {
			closure = f.opts.FakeClosure + "-" + c.Build.RevisionId
		}
		// nixbuild's own lines (internal/hostd/nixbuild) with Nix's lists
		// between them: the CLI reads them to show the build's steps
		// (I-320, I-708). BuildDelay is spent across the build, none of it
		// after "built", which is when the real build answers.
		lines := []string{
			"evaluating configuration",
			"building nixos-system-repose-guest",
			"these 2 derivations will be built:",
			"  /nix/store/aaaa-home-manager-files.drv",
			"  /nix/store/bbbb-nixos-system-repose-guest.drv",
			"these 2 paths will be fetched (1.5 MiB download, 5.9 MiB unpacked):",
			"copying path '/nix/store/cccc-cloudflared' from 'https://cache.nixos.org'...",
			"copying path '/nix/store/dddd-ripgrep' from 'https://cache.nixos.org'...",
			"building '/nix/store/aaaa-home-manager-files.drv'...",
			"building '/nix/store/bbbb-nixos-system-repose-guest.drv'...",
			"built " + closure,
		}
		for i, line := range lines {
			if i > 0 && f.opts.BuildDelay > 0 {
				time.Sleep(f.opts.BuildDelay / time.Duration(len(lines)-1))
			}
			if send != nil {
				_ = send(&hostdv1.HostMessage{Msg: &hostdv1.HostMessage_Log{Log: &hostdv1.BuildLog{CommandId: id, Seq: uint64(i + 1), Line: line}}}) // dead stream ends Recv
			}
		}
		// A personal layer carrying "fake-eval-error" fails the way a
		// broken machine.nix does on a real host (DECISIONS I-490).
		if strings.Contains(string(c.Build.Personal), "fake-eval-error") {
			return &hostdv1.Result{CommandId: id, Ok: false, Error: &hostdv1.Error{Code: "eval_failed", Message: "attribute 'fake-eval-error' missing at machine.nix:1:3\n\nerror: attribute 'fake-eval-error' missing", PersonalLine: 1}}
		}
		return ok(func(r *hostdv1.Result) {
			r.Payload = &hostdv1.Result_Build{Build: &hostdv1.BuildResult{SystemClosure: closure, ClosureBytes: 3 << 30, KernelChanged: f.opts.KernelChanged}}
		})
	case *hostdv1.Command_ApplyConfig:
		// A kernel-changing closure applies nothing unless force_reboot
		// (DECISIONS I-5); the fake reports kernel changes per KernelChanged.
		f.mu.Lock()
		g, e := get(c.ApplyConfig.GuestId)
		if e == nil && g.GuestdDead && g.State == "running" {
			f.mu.Unlock()
			return unresponsive(id, g)
		}
		if e == nil && (g.BaseVersion != "") != (c.ApplyConfig.GetMenu() != nil) {
			// An erofs guest takes a menu and a Nix guest a closure
			// (I-1458); the other is refused, as hostd refuses it.
			f.mu.Unlock()
			return errResult(id, "invalid_argument", "apply_config: this guest's runtime takes the other field")
		}
		if e == nil && c.ApplyConfig.GetMenu() != nil {
			code, msg := f.menuFailCode, f.menuFailMsg
			if code == "" {
				g.Menu = c.ApplyConfig.GetMenu()
			}
			send := f.send
			f.mu.Unlock()
			// guestd's progress lines, which real hostd forwards as
			// BuildLog under the command's id while the menu applies
			// (DECISIONS I-1460, I-1536).
			if send != nil {
				for i, line := range menuLines(c.ApplyConfig.GetMenu(), code, msg) {
					_ = send(&hostdv1.HostMessage{Msg: &hostdv1.HostMessage_Log{Log: &hostdv1.BuildLog{CommandId: id, Seq: uint64(i + 1), Line: line}}}) // a dead stream ends Recv
				}
			}
			if code != "" {
				return errResult(id, code, msg)
			}
			return ok(func(r *hostdv1.Result) { r.Payload = &hostdv1.Result_Apply{Apply: &hostdv1.ApplyResult{}} })
		}
		needsReboot := e == nil && f.opts.KernelChanged && g.Closure != c.ApplyConfig.SystemClosure && !c.ApplyConfig.ForceReboot
		if console, bad := f.bad[c.ApplyConfig.SystemClosure]; e == nil && bad && g.State == "running" && c.ApplyConfig.ForceReboot {
			// The forced reboot fell back to the closure it ran (I-590).
			f.mu.Unlock()
			return &hostdv1.Result{CommandId: id, Ok: false, Error: &hostdv1.Error{Code: "boot_failed", Message: BadBootMessage + "; the machine runs its previous system", ConsoleTail: console}}
		}
		if e == nil && !needsReboot {
			g.Closure = c.ApplyConfig.SystemClosure
			if g.State == "running" {
				g.LastGood = g.Closure
			}
		}
		f.mu.Unlock()
		if e != nil {
			return e
		}
		return ok(func(r *hostdv1.Result) {
			r.Payload = &hostdv1.Result_Apply{Apply: &hostdv1.ApplyResult{Rebooted: c.ApplyConfig.ForceReboot, RebootRequired: needsReboot}}
		})
	case *hostdv1.Command_Snapshot:
		f.mu.Lock()
		g, e := get(c.Snapshot.GuestId)
		snapUnchanged, snapFormat, snapUploaded, snapPacks := f.snapUnchanged, f.snapFormat, f.snapUploaded, f.snapPacks
		f.mu.Unlock()
		if e != nil {
			return e
		}
		if f.guestdGone(g) {
			return unresponsive(id, g) // no Freeze without guestd
		}
		if snapUnchanged {
			return ok(func(r *hostdv1.Result) {
				r.Payload = &hostdv1.Result_Snapshot{Snapshot: &hostdv1.SnapshotResult{Unchanged: true}}
			})
		}
		blob := fmt.Sprintf("%s/%s/%d.img.zst", "user", g.ProjectID, time.Now().UnixNano())
		f.event(&hostdv1.Event{Ev: &hostdv1.Event_SnapshotDone{SnapshotDone: &hostdv1.SnapshotDone{GuestId: g.GuestID, BlobPath: blob, Bytes: 1 << 30, Sha256: f.sum(blob), BaseVersion: g.BaseVersion, Format: snapFormat, UploadedBytes: snapUploaded, Packs: snapPacks}}})
		return ok(func(r *hostdv1.Result) {
			r.Payload = &hostdv1.Result_Snapshot{Snapshot: &hostdv1.SnapshotResult{BlobPath: blob, Bytes: 1 << 30, Sha256: f.sum(blob), BaseVersion: g.BaseVersion, Format: snapFormat, UploadedBytes: snapUploaded, Packs: snapPacks}}
		})
	case *hostdv1.Command_Restore:
		// A digest is checked against the one this fake reported for the
		// blob, as hostd checks it against the stored bytes (I-462).
		if want := c.Restore.Sha256; want != "" && want != f.sum(c.Restore.BlobPath) {
			return errResult(id, "internal", "snapshot checksum mismatch")
		}
		f.mu.Lock()
		if f.draining {
			f.mu.Unlock()
			return errResult(id, "insufficient_capacity", "host draining")
		}
		from := ""
		if cl := c.Restore.Clone; cl != nil {
			// A clone copies a guest of this host (I-701); a hostd older
			// than it refuses the Restore for its empty blob_path.
			if f.opts.NoClone {
				f.mu.Unlock()
				return errResult(id, "invalid_argument", "guest_id, project_id and blob_path required")
			}
			if _, ok := f.guests[cl.SourceGuestId]; !ok {
				f.mu.Unlock()
				return errResult(id, "not_found", "the guest a clone copies is not on this host")
			}
			from = cl.SourceGuestId
		}
		f.nextIP++
		g := &Guest{GuestID: c.Restore.GuestId, ProjectID: c.Restore.ProjectId, Class: c.Restore.Class, State: "restoring", IP: f.guestIP(), CID: uint32(1000 + f.nextIP), Closure: c.Restore.SystemClosure, ProjectJSON: c.Restore.ProjectJson, ClonedFrom: from, Connectors: c.Restore.Connectors}
		if bi := c.Restore.GetBaseImage(); bi != nil {
			g.BaseImage, g.BaseVersion = bi, bi.Version
		}
		f.guests[g.GuestID] = g
		f.mu.Unlock()
		f.setState(g, "restoring", "")
		f.setState(g, "stopped", "")
		return ok(func(r *hostdv1.Result) {
			r.Payload = &hostdv1.Result_Create{Create: &hostdv1.CreateResult{GuestIp: g.IP, VsockCid: g.CID}}
		})
	case *hostdv1.Command_UpdateSecrets:
		f.mu.Lock()
		g, e := get(c.UpdateSecrets.GuestId)
		if e == nil {
			// The whole set, as hostd caches and guestd writes it: a
			// name left out is removed.
			g.Secrets = make(map[string][]byte, len(c.UpdateSecrets.Secrets))
			for _, s := range c.UpdateSecrets.Secrets {
				g.Secrets[s.Name] = s.Value
			}
		}
		f.mu.Unlock()
		if e != nil {
			return e
		}
		return ok(nil)
	case *hostdv1.Command_UpdateConnectors:
		if f.opts.NoConnectors {
			return errResult(id, "invalid_argument", "unknown command")
		}
		f.mu.Lock()
		g, e := get(c.UpdateConnectors.GuestId)
		if e == nil {
			// The whole set: a connector left out is removed.
			g.Connectors = c.UpdateConnectors.Connectors
		}
		f.mu.Unlock()
		if e != nil {
			return e
		}
		return ok(nil)
	case *hostdv1.Command_SetPrincipals:
		f.mu.Lock()
		_, e := get(c.SetPrincipals.GuestId)
		f.mu.Unlock()
		if e != nil {
			return e
		}
		return ok(nil)
	case *hostdv1.Command_Exec:
		if c.Exec.AuditId == "" {
			return errResult(id, "invalid_argument", "audit_id required")
		}
		f.mu.Lock()
		_, e := get(c.Exec.GuestId)
		f.mu.Unlock()
		if e != nil {
			return e
		}
		return ok(func(r *hostdv1.Result) {
			r.Payload = &hostdv1.Result_Exec{Exec: &hostdv1.ExecResult{Stdout: []byte("fake\n")}}
		})
	case *hostdv1.Command_PauseGuest:
		// hostd's pause: a refusal is `ok` with paused=false and a
		// lower_snake why_not, because a guest with work in flight is a
		// refusal, not a failure (DECISIONS I-818).
		if f.opts.NoPause {
			return errResult(id, "invalid_argument", "unknown command")
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		g, e := get(c.PauseGuest.GuestId)
		if e != nil {
			return e
		}
		why := ""
		switch {
		case f.refuse != "":
			why = f.refuse
		case g.State != "running":
			why = "not_running"
		case g.Resting:
			why = "already_resting"
		}
		if why != "" {
			return ok(func(r *hostdv1.Result) {
				r.Payload = &hostdv1.Result_Pause{Pause: &hostdv1.PauseResult{Paused: false, WhyNot: why}}
			})
		}
		g.Resting, g.RestingAt, g.RestingTier = true, time.Now(), "paused"
		at := g.RestingAt.Unix()
		gid := g.GuestID
		go f.event(&hostdv1.Event{Ev: &hostdv1.Event_GuestResting{GuestResting: &hostdv1.GuestResting{GuestId: gid, Resting: true, At: at, Reason: c.PauseGuest.Reason, RestingTier: "paused"}}})
		return ok(func(r *hostdv1.Result) {
			r.Payload = &hostdv1.Result_Pause{Pause: &hostdv1.PauseResult{Paused: true, At: at}}
		})
	case *hostdv1.Command_WakeGuest:
		// Idempotent: a guest already running is answered ok with
		// was_resting false, so the api may ask for a wake it does not
		// know it needs (I-818).
		if f.opts.NoPause {
			return errResult(id, "invalid_argument", "unknown command")
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		g, e := get(c.WakeGuest.GuestId)
		if e != nil {
			return e
		}
		if !g.Resting {
			return ok(func(r *hostdv1.Result) {
				r.Payload = &hostdv1.Result_Wake{Wake: &hostdv1.WakeResult{WasResting: false}}
			})
		}
		if f.wakeHostBusy && g.RestingTier == "frozen" {
			return errResult(id, "insufficient_capacity", "not enough free memory on host to thaw guest; try again shortly")
		}
		if f.wakeWaits != "" {
			// Resting as a save its locked Mac cannot read (I-1712):
			// nothing wakes, and the answer says what it waits for.
			w := f.wakeWaits
			return ok(func(r *hostdv1.Result) {
				r.Payload = &hostdv1.Result_Wake{Wake: &hostdv1.WakeResult{WasResting: true, WaitsFor: w}}
			})
		}
		g.Resting, g.RestingAt, g.RestingTier = false, time.Time{}, ""
		gid := g.GuestID
		go f.event(&hostdv1.Event{Ev: &hostdv1.Event_GuestResting{GuestResting: &hostdv1.GuestResting{GuestId: gid, Resting: false, Reason: c.WakeGuest.Reason}}})
		return ok(func(r *hostdv1.Result) {
			r.Payload = &hostdv1.Result_Wake{Wake: &hostdv1.WakeResult{WasResting: true, WakeMs: 40}}
		})
	case *hostdv1.Command_FreezeGuest:
		if f.opts.NoPause || (f.opts.NoFreeze && f.opts.OwnFreezeState == "") {
			return errResult(id, "invalid_argument", "unknown command")
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		g, e := get(c.FreezeGuest.GuestId)
		if e != nil {
			return e
		}
		if g.State != "running" {
			return ok(func(r *hostdv1.Result) {
				r.Payload = &hostdv1.Result_Freeze{Freeze: &hostdv1.FreezeResult{Frozen: false, WhyNot: "not_running"}}
			})
		}
		if g.Resting && g.RestingTier == "frozen" {
			return ok(func(r *hostdv1.Result) {
				r.Payload = &hostdv1.Result_Freeze{Freeze: &hostdv1.FreezeResult{Frozen: true, AlreadyFrozen: true, At: g.RestingAt.Unix()}}
			})
		}
		if f.ownFreezeState != "" && f.ownFreezeState != "on" {
			why := f.ownFreezeState
			return ok(func(r *hostdv1.Result) {
				r.Payload = &hostdv1.Result_Freeze{Freeze: &hostdv1.FreezeResult{Frozen: false, WhyNot: why}}
			})
		}
		if f.freezeRefuse != "" {
			why := f.freezeRefuse
			return ok(func(r *hostdv1.Result) {
				r.Payload = &hostdv1.Result_Freeze{Freeze: &hostdv1.FreezeResult{Frozen: false, WhyNot: why}}
			})
		}
		if d := f.freezeDelay; d > 0 {
			f.mu.Unlock()
			time.Sleep(d)
			f.mu.Lock()
			g, e = get(c.FreezeGuest.GuestId)
			if e != nil {
				return e
			}
			if g.State != "running" {
				return ok(func(r *hostdv1.Result) {
					r.Payload = &hostdv1.Result_Freeze{Freeze: &hostdv1.FreezeResult{Frozen: false, WhyNot: "not_running"}}
				})
			}
		}
		if !g.Resting {
			g.Resting, g.RestingAt = true, time.Now()
		}
		g.RestingTier = "frozen"
		at := time.Now().Unix()
		gid := g.GuestID
		reason := c.FreezeGuest.Reason
		if reason == "" {
			reason = "freeze"
		}
		go f.event(&hostdv1.Event{Ev: &hostdv1.Event_GuestResting{GuestResting: &hostdv1.GuestResting{GuestId: gid, Resting: true, At: g.RestingAt.Unix(), Reason: reason, RestingTier: "frozen"}}})
		return ok(func(r *hostdv1.Result) {
			r.Payload = &hostdv1.Result_Freeze{Freeze: &hostdv1.FreezeResult{Frozen: true, At: at}}
		})
	case *hostdv1.Command_SetBurst:
		// A state the api owns, not an event: the same value twice
		// changes nothing (DECISIONS I-1128). A host that does not
		// burst refuses it, as a hostd before I-1126 would.
		if !f.opts.Burst {
			return errResult(id, "invalid_argument", "this host does not burst")
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		g, e := get(c.SetBurst.GuestId)
		if e != nil {
			return e
		}
		g.BurstDenied = !c.SetBurst.Allowed
		return ok(nil)
	case *hostdv1.Command_Drain:
		f.mu.Lock()
		f.draining = true
		f.mu.Unlock()
		return ok(nil)
	case *hostdv1.Command_SetHostFreeze:
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.ownFreezeState == "" {
			return errResult(id, "invalid_argument", "this host takes no freeze setting")
		}
		choice := c.SetHostFreeze.GetFreeze()
		if choice != "on" && choice != "off" {
			return errResult(id, "invalid_argument", "freeze is on or off")
		}
		f.ownFreezeChoice = choice
		if choice == "off" {
			f.ownFreezeState = "off"
		} else if f.ownFreezeState == "off" || f.ownFreezeState == "no_tpm" {
			f.ownFreezeState = "on"
		}
		return ok(nil)
	case *hostdv1.Command_SetHostVoice:
		f.mu.Lock()
		if f.ownVoiceState == "" {
			f.mu.Unlock()
			return errResult(id, "invalid_argument", "this host takes no voice setting")
		}
		choice := c.SetHostVoice.GetVoice()
		if choice != "on" && choice != "off" {
			f.mu.Unlock()
			return errResult(id, "invalid_argument", "voice is on or off")
		}
		f.ownVoiceChoice = choice
		if choice == "off" {
			f.ownVoiceState = "off"
			f.ownVoiceReady = false
		} else {
			f.ownVoiceState = "on"
			f.ownVoiceReady = true
		}
		send := f.send
		f.mu.Unlock()
		if send != nil {
			_ = send(&hostdv1.HostMessage{Msg: &hostdv1.HostMessage_Heartbeat{Heartbeat: f.heartbeat()}})
		}
		return ok(nil)
	case *hostdv1.Command_VoiceWarm:
		f.mu.Lock()
		st, ch, model, short, wasReady := f.ownVoiceState, f.ownVoiceChoice, f.ownVoiceModel, f.memoryShort, f.ownVoiceReady
		send := f.send
		f.mu.Unlock()
		if st == "" {
			return errResult(id, "invalid_argument", "this host does not serve voice transcription")
		}
		if ch == "off" {
			return errResult(id, "voice_unavailable", "voice is not enabled on this host")
		}
		if m := c.VoiceWarm.GetModel(); m != "" {
			model = m
		}
		// Unset choice: background preload completes and notifies via Heartbeat (I-2822).
		if ch == "" && st != "on" {
			if wasReady {
				return ok(func(r *hostdv1.Result) {
					r.Payload = &hostdv1.Result_VoiceWarm{VoiceWarm: &hostdv1.VoiceWarmResult{Ready: true, Model: model, WarmMs: 0}}
				})
			}
			if short {
				return ok(func(r *hostdv1.Result) {
					r.Payload = &hostdv1.Result_VoiceWarm{VoiceWarm: &hostdv1.VoiceWarmResult{Ready: false, Model: model}}
				})
			}
			f.mu.Lock()
			f.ownVoiceReady = true
			f.mu.Unlock()
			if send != nil {
				_ = send(&hostdv1.HostMessage{Msg: &hostdv1.HostMessage_Heartbeat{Heartbeat: f.heartbeat()}})
			}
			return ok(func(r *hostdv1.Result) {
				r.Payload = &hostdv1.Result_VoiceWarm{VoiceWarm: &hostdv1.VoiceWarmResult{Ready: false, Model: model}}
			})
		}
		if st != "on" {
			return errResult(id, "voice_unavailable", "voice is not enabled on this host")
		}
		if short {
			return errResult(id, "memory_short", "host is short of memory")
		}
		f.mu.Lock()
		f.ownVoiceReady = true
		f.mu.Unlock()
		return ok(func(r *hostdv1.Result) {
			r.Payload = &hostdv1.Result_VoiceWarm{VoiceWarm: &hostdv1.VoiceWarmResult{Ready: true, Model: model, WarmMs: 12}}
		})
	case *hostdv1.Command_VoiceTranscribe:
		f.mu.Lock()
		st, model, short, fn := f.ownVoiceState, f.ownVoiceModel, f.memoryShort, f.opts.VoiceTranscribe
		f.mu.Unlock()
		if st == "" {
			return errResult(id, "invalid_argument", "this host does not serve voice transcription")
		}
		if st != "on" {
			return errResult(id, "voice_unavailable", "voice is not enabled on this host")
		}
		if short {
			return errResult(id, "memory_short", "host is short of memory")
		}
		if m := c.VoiceTranscribe.GetModel(); m != "" {
			model = m
		}
		if fn != nil {
			txt, dur, code, msg := fn(c.VoiceTranscribe.GetAudioWav(), model, c.VoiceTranscribe.GetLanguage())
			if code != "" {
				return errResult(id, code, msg)
			}
			return ok(func(r *hostdv1.Result) {
				r.Payload = &hostdv1.Result_VoiceTranscribe{VoiceTranscribe: &hostdv1.VoiceTranscribeResult{
					Transcript: txt, DurationMs: dur, InferenceMs: 42, Model: model,
				}}
			})
		}
		return ok(func(r *hostdv1.Result) {
			r.Payload = &hostdv1.Result_VoiceTranscribe{VoiceTranscribe: &hostdv1.VoiceTranscribeResult{
				Transcript: "hello from " + f.opts.HostID, DurationMs: 1200, InferenceMs: 42, Model: model,
			}}
		})
	case *hostdv1.Command_RestartHost:
		// hostd's RestartHost (DECISIONS I-1690): refused on a host that
		// does not restart; else every running guest parked but those
		// in NotParked, which stop the restart unless forced.
		if !f.opts.Restart {
			return errResult(id, "invalid_argument", "this host does not restart through repose")
		}
		f.mu.Lock()
		running := 0
		for _, g := range f.guests {
			if g.State == "running" {
				running++
			}
		}
		not := append([]string{}, f.opts.NotParked...)
		f.mu.Unlock()
		why := make([]string, len(not))
		for i := range why {
			why[i] = "started with nobody logged in"
			if f.opts.NotParkedReason != "" {
				why[i] = f.opts.NotParkedReason
			}
		}
		r := &hostdv1.RestartResult{Parked: uint32(max(running-len(not), 0)), NotParked: not, NotParkedReasons: why, Restarting: len(not) == 0 || c.RestartHost.Force, ParkMs: 900}
		return ok(func(res *hostdv1.Result) { res.Payload = &hostdv1.Result_Restart{Restart: r} })
	case *hostdv1.Command_DeleteSnapshot:
		// The fake keeps no files; a delete is always ok, as hostd's is
		// for a snapshot already gone (DECISIONS I-1636).
		return ok(nil)
	case *hostdv1.Command_AnswerQuestion:
		a := c.AnswerQuestion
		f.mu.Lock()
		g, e := get(a.GuestId)
		if e == nil && g.State != "running" {
			e = errResult(id, "not_found", "guest is "+g.State)
		}
		if e == nil {
			if _, known := f.asks[a.QuestionId]; !known {
				e = errResult(id, "not_found", "no question "+a.QuestionId+" in this guest")
			} else if a.Status == "extended" {
				// A hold moves the deadline and closes nothing (I-1242).
				if a.ExpiresUnix <= 0 {
					e = errResult(id, "invalid_argument", "status extended needs expires_unix")
				} else if f.asks[a.QuestionId] == nil {
					f.holds[a.QuestionId] = a
				}
			} else if f.asks[a.QuestionId] == nil {
				f.asks[a.QuestionId] = a
			}
		}
		f.mu.Unlock()
		if e != nil {
			return e
		}
		return ok(nil)
	case *hostdv1.Command_SayToAgent:
		// The fake guest runs one agent window, `claude`, idle at its
		// prompt, so a message is delivered (DECISIONS I-1144). Says
		// records what arrived; SetSayAnswer, SetSayReplaced and
		// SetSayFailure steer what comes back.
		m := c.SayToAgent
		f.mu.Lock()
		g, e := get(m.GuestId)
		if e == nil && g.State != "running" {
			e = errResult(id, "not_found", "guest is "+g.State)
		}
		state, window, replaced := f.sayState, f.sayWindow, f.sayReplaced
		failCode, failMsg := f.sayFailCode, f.sayFailMsg
		if e == nil {
			f.says = append(f.says, m)
		}
		f.mu.Unlock()
		if e != nil {
			return e
		}
		if failCode != "" {
			return errResult(id, failCode, failMsg)
		}
		if state == "" {
			state = "delivered"
		}
		if window == "" {
			window = m.Window
			if window == "" {
				window = "claude"
			}
		}
		return ok(func(r *hostdv1.Result) {
			r.Payload = &hostdv1.Result_Say{Say: &hostdv1.SayResult{State: state, Window: window, Replaced: replaced}}
		})
	case *hostdv1.Command_StartAgent:
		// The fake guest's session has one window, `claude` (as for a
		// say), so a claude is answered existed and any other agent is
		// opened, once (DECISIONS I-1702). SetStartAgentFailure steers a
		// refusal, e.g. no_terminal for a herdr machine.
		m := c.StartAgent
		f.mu.Lock()
		g, e := get(m.GuestId)
		if e == nil && g.State != "running" {
			e = errResult(id, "invalid_argument", "guest is "+g.State)
		}
		fail, failMsg := f.agentFail, f.agentFailMsg
		existed := m.Agent == "claude"
		if e == nil && fail == "" {
			for _, p := range f.startAgents {
				if p.GuestId == m.GuestId && p.Agent == m.Agent {
					existed = true
				}
			}
			f.startAgents = append(f.startAgents, m)
		}
		f.mu.Unlock()
		if e != nil {
			return e
		}
		if fail != "" {
			return errResult(id, fail, failMsg)
		}
		return ok(func(r *hostdv1.Result) {
			r.Payload = &hostdv1.Result_StartAgent{StartAgent: &hostdv1.StartAgentResult{Window: m.Agent, Existed: existed}}
		})
	}
	return errResult(id, "invalid_argument", "unknown command")
}

// StartAgents is every StartAgent the fake took, in order.
func (f *Fake) StartAgents() []*hostdv1.StartAgent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*hostdv1.StartAgent(nil), f.startAgents...)
}

// SetStartAgentFailure makes every StartAgent fail with code and msg (""
// puts success back); invalid_argument "unknown command" is a hostd from
// before StartAgent.
func (f *Fake) SetStartAgentFailure(code, msg string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.agentFail, f.agentFailMsg = code, msg
}

// Says are the SayToAgent commands the fake's guests took (I-1144).
func (f *Fake) Says() []*hostdv1.SayToAgent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*hostdv1.SayToAgent(nil), f.says...)
}

// SetSayAnswer steers what the fake answers a SayToAgent with: the state
// (delivered or waiting) and the window it names. Empty is the default,
// delivered in the command's window or `claude`.
func (f *Fake) SetSayAnswer(state, window string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sayState, f.sayWindow = state, window
}

// SetSayReplaced makes the fake report that the message replaced one
// that was still waiting in that window.
func (f *Fake) SetSayReplaced(v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sayReplaced = v
}

// SetSayFailure makes the fake refuse a SayToAgent with that code and
// message, the way guestd refuses one it has no agent for. An empty
// code clears it.
func (f *Fake) SetSayFailure(code, message string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sayFailCode, f.sayFailMsg = code, message
}

// fakeBoot is the BootTimings a real hostd reports with a create or start
// (DECISIONS I-707); only a create has a volume step.
func fakeBoot(create bool) *hostdv1.BootTimings {
	b := &hostdv1.BootTimings{PrepareMs: 300, ReadyMs: 8000, PathsMs: 2000, SetupMs: 5000, TotalMs: 15300}
	if create {
		b.VolumeMs, b.TotalMs = 200, 15500
	}
	return b
}

// RefusePause makes every later PauseGuest answer the way hostd answers
// a pause it must not take: `ok` with paused=false and this lower_snake
// why_not (`timer_due`, `command_in_flight`, `host_stopping`), which is
// a refusal and not a failure (DECISIONS I-818). "" turns it off.
func (f *Fake) RefusePause(why string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refuse = why
}
