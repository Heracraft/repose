package ops

import (
	"context"
	"strings"

	"github.com/heracraft/repose/internal/api/store"
)

// Codes the recovery paths react to (grpc-hostd.md error codes).
const (
	codeGuestUnresponsive = "guest_unresponsive"
	codeNotFound          = "not_found"
	// codeStorePathHidden is guestd's refusal, through hostd, of a
	// switch to a system a nix garbage collection inside the machine hid
	// (DECISIONS I-589).
	codeStorePathHidden = "store_path_hidden"
	// codeVolumeUnavailable is hostd's refusal while the host's thin pool
	// cannot serve the machine's volume (DECISIONS I-644).
	codeVolumeUnavailable = "volume_unavailable"
)

// PlanRestart is a start that reboots the guest instead of trusting what
// runs (I-157): stop the unit without a snapshot (guestd may be dead, so
// nothing can freeze), move the stopped guest onto the newest built
// revision when there is one (hostd adopts the closure of a stopped guest
// without asking guestd), then boot it. It is what `repose start` enqueues
// for a project in `error` or one whose guestd stopped answering.
func PlanRestart(pendingRevision bool) []string {
	// The stop is the first phase and it reaches the guest, so a machine
	// that rests is woken before it (I-818). A restart is not how a
	// resting machine is woken -- guestdDead is false for one, so no
	// start plans one -- but a restart asked for any other reason must
	// not meet a paused guest either.
	if pendingRevision {
		return []string{PhaseWake, PhaseStopGuest, PhaseApplyConfig, PhaseStartGuest}
	}
	return []string{PhaseWake, PhaseStopGuest, PhaseStartGuest}
}

// PlanRestartFor is PlanRestart for the project's runtime: an erofs
// project applies a pending menu inside the running guest after
// start_guest (DECISIONS I-2085), whereas a Nix project swaps its closure
// on the stopped guest before start_guest.
func PlanRestartFor(p *store.Project, pendingRevision bool) []string {
	if isErofs(p) {
		if pendingRevision {
			return []string{PhaseWake, PhaseStopGuest, PhaseStartGuest, PhaseApplyConfig}
		}
		return []string{PhaseWake, PhaseStopGuest, PhaseStartGuest}
	}
	return PlanRestart(pendingRevision)
}

// RestartParams are the params a PlanRestart op carries.
func RestartParams() map[string]any { return map[string]any{"snapshot": false, "restart": true} }

func isRestart(op *store.Op) bool {
	v, _ := op.Params["restart"].(bool)
	return v
}

// recoverFrom decides whether a failed phase has a path that still ends
// the op as the user asked (I-156, I-157, I-158). It rewrites the op's remaining
// phases (or skips the failed one) and returns true; the next tick sends
// the new phase. It returns false when the failure is the op's result.
//
// Each recovery happens at most once per op ("recovered" in params), so a
// guest that fails the same way after the fallback ends the op in error
// instead of looping.
func (e *Engine) recoverFrom(ctx context.Context, op *store.Op, code string) bool {
	ph := currentPhase(op)
	all := phases(op)
	recovered, _ := op.Params["recovered"].(string)
	var next []string
	skip := false
	switch {
	// A destroy whose guest is no longer on its host has nothing left to
	// stop, snapshot or delete there: the host's answer is the end state
	// the user asked for.
	case op.Kind == KindDestroy && code == codeNotFound &&
		(ph == PhaseStopGuest || ph == PhaseSnapshot || ph == PhaseDestroyGuest):
		next = []string{}

	// The final snapshot of a destroy could not be taken even after the
	// guest was stopped: skip it, say so, and keep the older snapshots
	// (their 30-day expiry is set by markDestroyed).
	case op.Kind == KindDestroy && code == codeGuestUnresponsive && ph == PhaseSnapshot && recovered != "":
		e.notifyPlatform(ctx, *op.ProjectID, "snapshot_failed",
			"the final snapshot before destroy was skipped because the machine could not be read; the newest earlier snapshot is kept for 30 days")
		skip = true

	// A paused guest answers no vsock call, and hostd reports that as
	// guest_unresponsive. On a machine the api believes resting, the
	// answer is a wake and the same phase again -- never a reboot, which
	// is a stop and a start and would lose every process the pause was
	// taken to keep (DECISIONS I-818). This arm sits above the start's
	// reboot arm below, which is the one the failure would otherwise
	// reach.
	case recovered == "" && code == codeGuestUnresponsive && ph != PhaseWake && e.restingNow(ctx, op):
		next = append([]string{PhaseWake}, all[op.Step:]...)

	case recovered != "" || code != codeGuestUnresponsive:
		return false

	// guestd is dead: nothing can freeze the filesystem, so a running
	// guest is stopped first (hostd falls back to the hypervisor and then
	// to killing the unit) and the snapshot is taken of the stopped
	// volume, which is crash-consistent at worst.
	case op.Kind == KindDestroy && (ph == PhaseSnapshot || ph == PhaseStopGuest):
		next = []string{PhaseStopGuest, PhaseSnapshot, PhaseDestroyGuest}
		op.Params["snapshot"] = false
		op.Params["reason"] = "stop"
	case op.Kind == KindStop && ph == PhaseStopGuest:
		snap := true
		if v, ok := op.Params["snapshot"].(bool); ok {
			snap = v
		}
		if !snap {
			return false // the stop itself needs no guestd; nothing to fall back to
		}
		next = []string{PhaseStopGuest, PhaseSnapshot}
		op.Params["snapshot"] = false
		op.Params["reason"] = "stop"
	// A start whose switch lost guestd (I-143's strand): reboot the guest
	// onto the revision the switch was applying.
	case op.Kind == KindStart && ph == PhaseApplyConfig:
		next = PlanRestart(true)
		for k, v := range RestartParams() {
			op.Params[k] = v
		}
	default:
		return false
	}
	op.Params["recovered"] = ph + ":" + code
	var ph2 []any
	for _, p := range all[:op.Step] {
		ph2 = append(ph2, p)
	}
	if skip {
		for _, p := range all[op.Step:] {
			ph2 = append(ph2, p)
		}
		op.Step++
	} else {
		for _, p := range next {
			ph2 = append(ph2, p)
		}
	}
	if ph2 == nil {
		ph2 = []any{}
	}
	op.Params["phases"] = ph2
	if op.CommandID != nil {
		e.logs.Unbind(op.CommandID.String())
	}
	op.CommandID, op.CommandResult, op.SentAt = nil, nil, nil
	if _, err := e.pool.Exec(ctx, "update ops set params = $2, step = $3, command_id = null, command_result = null, sent_at = null where id = $1", op.ID, op.Params, op.Step); err != nil {
		e.log.Error("op recovery record", "event", "op_fail", "op_id", op.ID.String(), "err", err.Error())
		return false
	}
	action := "replanned"
	if skip {
		action = "skipped"
	}
	e.log.Warn("op phase failed; recovering", "event", "op_recover", "op_id", op.ID.String(), "kind", op.Kind,
		"phase", ph, "code", code, "action", action, "phases", strings.Join(phases(op)[op.Step:], ","))
	e.Kick()
	return true
}

// humanError turns a host's error into the sentence a user reads in
// op.error.message and projects.last_error (I-159). The code is kept; the
// host's own wording, which names internal ids, moves to detail.
func humanError(kind, phase, code, msg string, hostGone bool) (string, bool) {
	switch code {
	case codeBootFailed:
		// hostd's message is a fixed sentence from the console, never
		// its text (I-592).
		reason := strings.TrimSuffix(firstLineOf(msg), ".")
		if phase == PhaseApplyConfig {
			return "the new system did not boot: " + reason + ". `repose logs --kind console` shows why", true
		}
		return "the machine did not boot: " + reason + ". `repose logs --kind console` shows why", true
	case codeGuestUnresponsive:
		if phase == PhaseCreateGuest || phase == PhaseStartGuest || phase == PhaseRestore {
			// guestd answered, and then one of the two phases that
			// follow ran out of time (I-705). Which one is the useful
			// fact: they have separate deadlines, in separate
			// processes, and a user reporting one gives the next
			// session something to act on. One sentence for both is
			// how nine failed starts on a Mac appliance produced no
			// evidence at all (ENG-80, DECISIONS I-1408). Still no
			// number: the host's limit is its own and is in the detail
			// an operator reads, not in the sentence.
			if strings.Contains(msg, "deadline exceeded") {
				switch {
				case strings.Contains(msg, "RegisterPaths: "):
					return "the machine started but did not finish loading in time. `repose start` tries again", true
				case strings.Contains(msg, "SetupProject: "):
					return "the machine started but did not finish setting up your project in time. `repose start` tries again", true
				case strings.Contains(msg, "WriteSecrets: "), strings.Contains(msg, "SetPrincipals: "):
					return "the machine started but cannot be logged in to yet. `repose start` tries again", true
				}
			}
			// Not "booted": a guest that stopped before its system
			// started never answers either (I-592). How long it had is
			// the host's to set (hostd --ready-timeout, five minutes on
			// a Mac appliance against sixty seconds on Azure), so the
			// sentence names no figure; it named a minute until I-1408,
			// which was false on every Mac start it was shown for.
			return "the machine did not answer while it was starting. `repose start` tries again", true
		}
		if phase == PhaseApplyConfig && strings.Contains(msg, "while it applied the menu") {
			// hostd's silence guard on an ApplyMenu (DECISIONS I-1558):
			// guestd's keepalive stopped, which a slow install never
			// does.
			return "the machine stopped answering while it installed your tools. `repose start` restarts it", true
		}
		switch kind {
		case KindResize:
			return "the disk grew, but the machine stopped answering before it could use the space. `repose start`, then resize again", true
		case KindSnapshot:
			return "the machine stopped answering, so no snapshot was taken. `repose start` restarts it", true
		}
		return "the machine stopped answering. `repose start` restarts it", true
	case codeNotFound:
		if phase == PhaseApplyConfig {
			// guestd's store does not show the new system (I-593); the
			// machine runs what it ran.
			return "the new system did not reach the machine, so it keeps the one it has", true
		}
	case codeStorePathHidden:
		if phase == PhaseApplyConfig {
			// The revision stays built: the next start boots the system
			// the machine has, whose stage 1 removes the whiteouts
			// (I-587), then switches to it.
			return "the machine cleaned up part of the new system, so it keeps the one it has. `repose stop` then `repose start` applies the new one", true
		}
	case "host_unreachable":
		if hostGone {
			// The host is `lost` or `retired`: nobody expects it back, so
			// "once the host is back" is advice that can never be
			// followed, and it sounds like patience will fix it. A
			// destroy is what works -- I-924 drains it to no phases on a
			// host that is gone -- and for anything else the destroy is
			// all that is left, because the machine's disk was on that
			// host and nowhere else (ENG-119, DECISIONS I-1418).
			if kind == KindDestroy {
				return "its host was removed, so there is nothing left to take down. `repose rm` finishes it", true
			}
			return "its host was removed, and its disk with it. `repose rm` removes it from your list", true
		}
		return "its host stopped answering. Try again when the host is back", true
	case "timeout":
		// The engine's own phase timeout (checkTimeout): the host took
		// the command and never answered it. Its message is written for
		// a log -- "start_guest did not complete in 10m0s" -- and until
		// I-1408 reached the user as it was, naming an internal phase
		// and a Go duration.
		return "its host did not answer in time. Try again", true
	case codeVolumeUnavailable:
		// The disk is intact; the host's pool is down (I-644). A start
		// leaves the project stopped, so the same command works later.
		return "the server's disks are not available right now; your machine's disk is safe. `repose start` works once they are back", true
	case "insufficient_capacity":
		// One code, five producers in hostd, and what the reader should
		// do differs by producer, so the sentence does (I-771, which
		// closes the choice I-756 left open and amends I-724). hostd's
		// message is the only thing that tells them apart and this arm
		// used to drop it, which is how every client ended up giving one
		// piece of advice for five causes.
		switch {
		case strings.Contains(msg, "not enough free memory"):
			// Memory is never oversubscribed and a running machine
			// holds its own until it stops (I-724); the three minutes
			// after a stop or rm are the api's own wait (I-408), so a
			// refusal that reaches here has nothing left to wait for.
			return "its host is full. Stop a machine there", true
		case strings.Contains(msg, "machines running on this host hold"):
			// A Mac host sizes each machine to the memory its running
			// machines leave, down to a floor, and refuses below it
			// (I-1666): macOS's own free figure says nothing here.
			return "its host is full. Stop a machine there", true
		case strings.Contains(msg, "not enough free CPU"):
			// A host the user owns that runs under a hypervisor (the
			// Mac appliance) boots no more guest vCPUs than it has
			// (I-1640); a stopped machine gives its back.
			return "its host is running as many machines as it can. Stop a machine there", true
		case strings.Contains(msg, "thin pool"):
			// I-586: no start past 95 percent, and nothing stops a
			// running guest for the pool, so neither waiting nor
			// stopping is the answer here. poolRoom refuses a resize
			// through the same check (stop.go calls create.go's
			// poolRoom), and "no machine starts" is not what a refused
			// resize did, so the sentence follows the operation.
			if kind == KindResize {
				return "its host is out of disk space, so the disk cannot grow", true
			}
			if kind == KindDestroy || kind == KindSnapshot {
				// A snapshot LVM refused on a full pool (I-1994). On a
				// host of the account's own a destroy goes on without
				// it (skipFullPoolSnapshot), so this is a host repose
				// runs, or a snapshot asked for by hand.
				return "its host is out of disk space, so no snapshot could be taken. Try again later", true
			}
			return "its host is out of disk space, so nothing new starts there", true
		case strings.Contains(msg, "build queue full"):
			// The one cause where waiting is what works.
			return "its host is busy building other machines. This one starts when one of them finishes", true
		case strings.Contains(msg, "host store full"):
			return "its host has no disk space left to build", true
		case strings.Contains(msg, "host draining"):
			// phases.go sets draining and the scheduler places nothing
			// on such a host; how long the drain takes is the
			// operator's, so this promises no time.
			return "its host is being emptied, so nothing starts on it", true
		}
		// create.go and snapshot.go also wrap an LVM or filesystem
		// error in this code, whose text is the host's own (shown to
		// operators under -v, never here).
		return "its host has no room right now. Stop a machine there", true
	}
	return msg, false
}

// SnapshotSkippedDiskFull is the op result's snapshot_skipped value of a
// destroy that went on without its final snapshot because its host's
// disk pool was full (api.md, DECISIONS I-1994).
const SnapshotSkippedDiskFull = "disk_full"

// LVMRefusedPrefix starts hostd's message for a snapshot LVM refused
// because the thin pool was past its threshold (snapshotLVErr,
// grpc-hostd.md).
const LVMRefusedPrefix = "thin pool full: "

// skipFullPoolSnapshot lets a destroy on a host of the account's own go
// on without its final snapshot when LVM itself refused it for the pool's
// space (hostd's insufficient_capacity, LVMRefusedPrefix). On such
// a host the snapshot would be written into that same pool, and a
// destroy is what frees it: refusing it left the customer with a full
// pool and no way out but LVM by hand (ENG-395). The older snapshots stay
// for their 30 days; the user is told on their channels, and the op's
// result says so for the CLI's last line. A host repose runs keeps the
// refusal: its snapshots go to the blob store, and its pool is the
// operator's (I-586). hostd's own refusal of a running machine's snapshot
// at 95 percent (`thin pool N% full; ...`) is not a skip: a destroy
// snapshots a stopped machine, which hostd takes at any percent, so the
// work since the last snapshot is lost only when LVM cannot make the
// snapshot at all (the review's second pass, P1-3).
func (e *Engine) skipFullPoolSnapshot(ctx context.Context, op *store.Op, code, msg string) bool {
	if op.Kind != KindDestroy || currentPhase(op) != PhaseSnapshot || code != "insufficient_capacity" ||
		!strings.HasPrefix(msg, LVMRefusedPrefix) || op.ProjectID == nil {
		return false
	}
	var owned bool
	if err := e.pool.QueryRow(ctx, `select coalesce(h.owner_account_id is not null, false)
		  from projects p left join hosts h on h.id = p.host_id where p.id = $1`, *op.ProjectID).Scan(&owned); err != nil || !owned {
		return false
	}
	if err := e.setResult(ctx, op, map[string]any{"snapshot_skipped": SnapshotSkippedDiskFull}); err != nil {
		return false
	}
	if op.CommandID != nil {
		e.logs.Unbind(op.CommandID.String())
	}
	op.Step++
	op.CommandID, op.CommandResult, op.SentAt = nil, nil, nil
	if _, err := e.pool.Exec(ctx, "update ops set step = $2, command_id = null, command_result = null, sent_at = null where id = $1", op.ID, op.Step); err != nil {
		e.log.Error("op skip record", "event", "op_fail", "op_id", op.ID.String(), "err", err.Error())
		return false
	}
	e.notifyPlatform(ctx, *op.ProjectID, "snapshot_failed", FullPoolSnapshotSkipped)
	e.log.Warn("destroy's final snapshot skipped: the host's disk pool is full", "event", "op_recover", "op_id", op.ID.String(), "kind", op.Kind,
		"phase", PhaseSnapshot, "code", code, "action", "skipped")
	e.Kick()
	return true
}

// FullPoolSnapshotSkipped is the notice of a destroy that went on without
// its final snapshot (I-1994).
const FullPoolSnapshotSkipped = "the final snapshot before destroy was skipped because your host's disk is full; earlier snapshots are kept for 30 days"
