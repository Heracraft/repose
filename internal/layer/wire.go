package layer

import "slices"

// The updater's port (guest-layer.md, "The port"): one JSON line from the
// host, the pack after it for apply, one JSON line back. guestd has no
// part in it, so a host can still send a machine back whose guestd hangs.
const (
	Port = 5010

	// MaxAnswerBytes bounds what a host reads back: a guest is hostile.
	MaxAnswerBytes = 1 << 20

	OpStatus        = "status"
	OpHave          = "have"
	OpApply         = "apply"
	OpConfirm       = "confirm"
	OpDoubt         = "doubt"
	OpBack          = "back"
	OpRestartGuestd = "restart_guestd"

	// Per-agent pack ops (DECISIONS I-2777). Independent of the core layer so
	// agent CLI updates ship live without a core-layer soak or VM restart.
	OpAgentStatus = "agent_status"
	OpAgentApply  = "agent_apply"
	OpAgentBack   = "agent_back"
)

// Request is the host's line.
type Request struct {
	Op string `json:"op"`
	// Agent names one canonical agent CLI for OpAgentApply/OpAgentBack.
	Agent string `json:"agent,omitempty"`
	// Attempt names one try of one release. The host makes it up and the
	// result carries it, so an old result is never read as a new one.
	Attempt string `json:"attempt,omitempty"`
	Version string `json:"version,omitempty"`
	Size    int64  `json:"size,omitempty"`
	SHA     string `json:"sha,omitempty"`
	Nonce   string `json:"nonce,omitempty"`
	Reason  string `json:"reason,omitempty"`
	// WindowS is how long the machine waits for the host's word.
	WindowS int `json:"window_s,omitempty"`
	// ForceAfterS lets a security release end a turn after this long.
	// 0: a release never ends a turn.
	ForceAfterS int `json:"force_after_s,omitempty"`
}

// Phases of a machine.
const (
	PhaseSettled = ""       // Good runs
	PhaseTrying  = "trying" // To runs and waits for the host's word
	PhaseDaemon  = "daemon" // To runs, but for a Workspace daemon that is busy
	PhaseBack    = "back"   // going back, or settling on the step it went to
)

// Results.
const (
	ResultGood    = "good"
	ResultBack    = "went_back"
	ResultRefused = "refused"
)

// Reasons. A host acts on these words and logs no other text of a guest.
const (
	ReasonUnconfirmed  = "unconfirmed" // the host looked and was not content
	ReasonHostAbsent   = "host_absent" // the host was not there to look
	ReasonCrashed      = "crashed"     // a unit of the release died
	ReasonOutOfMemory  = "oom"         // the kernel killed one
	ReasonInterrupted  = "interrupted" // the updater or the machine was killed
	ReasonSwitchFailed = "switch_failed"
	ReasonPulled       = "pulled"
	ReasonSilent       = "guestd_silent"
	ReasonAtStart      = "at_start" // good while it ran, not after a start
	ReasonSignature    = "bad_signature"
	ReasonPack         = "bad_pack"
	ReasonArch         = "wrong_arch"
	ReasonTooOld       = "updater_too_old"
	ReasonNoSpace      = "no_space"
	ReasonMissingBlobs = "missing_blobs"
	ReasonSelfcheck    = "selfcheck"
	ReasonBusy         = "busy"
	ReasonInternal     = "internal"
	// ReasonPortSilent is a host's own word, never a machine's: the machine
	// says that nobody called, and this host did, all along.
	ReasonPortSilent = "port_silent"
	// ReasonNoUpdater is a host's own word too: the updater cannot be brought
	// to the machine, so no release reaches it.
	ReasonNoUpdater = "no_updater"
)

var reasons = map[string]bool{
	ReasonUnconfirmed: true, ReasonHostAbsent: true, ReasonCrashed: true, ReasonOutOfMemory: true,
	ReasonInterrupted: true, ReasonSwitchFailed: true, ReasonPulled: true, ReasonSilent: true,
	ReasonAtStart: true, ReasonSignature: true, ReasonPack: true, ReasonArch: true, ReasonTooOld: true,
	ReasonNoSpace: true, ReasonMissingBlobs: true, ReasonSelfcheck: true, ReasonBusy: true,
	ReasonInternal: true, ReasonPortSilent: true, ReasonNoUpdater: true,
}

// Reason maps a guest's word to one of ours, "other" for anything else.
func Reason(s string) string {
	if s == "" || reasons[s] {
		return s
	}
	return "other"
}

// ReleaseAtFault reports whether a way back for this reason says something
// about the release. A host marks a version bad only for these, and for
// unconfirmed only when it watched the whole window itself.
func ReleaseAtFault(reason string) bool { return slices.Contains(FaultReasons(), reason) }

// FaultReasons lists them.
func FaultReasons() []string {
	return []string{ReasonUnconfirmed, ReasonCrashed, ReasonAtStart, ReasonSwitchFailed, ReasonSelfcheck, ReasonSilent, ReasonPortSilent}
}

// Outcome is how one attempt ended.
type Outcome struct {
	Attempt string `json:"attempt,omitempty"`
	Version string `json:"version"`
	Result  string `json:"result"`
	Reason  string `json:"reason,omitempty"`
}

// Proving is a wait for the host's word.
type Proving struct {
	Phase string `json:"phase"` // release, daemon, back, start
	Nonce string `json:"nonce"`
}

// AgentStatus reports one agent CLI's live-update state on the machine
// (DECISIONS I-2777).
type AgentStatus struct {
	// Version is the active version: an override version or "base-<v>".
	Version string `json:"version"`
	// BaseVersion is the version baked into the booted base image, if known.
	BaseVersion string `json:"base_version,omitempty"`
	// Override is true when an agent pack is active rather than the base image.
	Override bool     `json:"override,omitempty"`
	Last     *Outcome `json:"last,omitempty"`
}

// Answer is the updater's line.
type Answer struct {
	OK      bool   `json:"ok"`
	Err     string `json:"err,omitempty"` // a Reason word
	Updater string `json:"updater"`
	Current string `json:"current"` // the version whose files are in place
	Good    string `json:"good"`
	Phase   string `json:"phase,omitempty"`
	To      string `json:"to,omitempty"`
	Attempt string `json:"attempt,omitempty"`
	// Queued is an attempt that arrived and that the judge has not begun.
	Queued  string                 `json:"queued,omitempty"`
	Proving *Proving               `json:"proving,omitempty"`
	Last    *Outcome               `json:"last,omitempty"`
	BootID  string                 `json:"boot_id"`
	Blobs   []string               `json:"blobs,omitempty"`
	Agents  map[string]AgentStatus `json:"agents,omitempty"`
}

// BasePrefix starts the version name of the machine as it was before its
// first layer: "base-" and the base image's version.
const BasePrefix = "base-"
