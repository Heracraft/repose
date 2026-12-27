package cli

import (
	"fmt"
	"time"
)

// The idle rest (DECISIONS I-818, I-826, I-1818). The api rests a
// running machine nobody has touched for fifteen minutes, in two tiers:
// paused, its vCPUs stopped and its memory held, so the first keystroke
// wakes it in under a second; and frozen, once it has rested past its
// host's freeze line, its memory saved to disk, encrypted, and its RAM
// given back, so the first keystroke thaws it, which takes longer. The
// state stays `running` and `started_at` does not move, so the uptime is
// still true; the tier word is the whole surface (I-484, I-485), in the
// `ls` STATE cell and the `status` header, and "Thawing" names the
// connect that waits for a frozen machine.
//
// The field is `resting` on the wire with its `tier`; until I-1818 every
// rest read "frozen" (I-683), and an api that sends no tier is read as
// paused, the tier that holds memory.

// The words a user reads for a rest's tiers and a frozen machine's wake:
// the one place each is spelled (I-1818, "Names are fixed").
const (
	pausedWord   = "paused"
	frozenWord   = "frozen"
	freezingWord = "freezing"
	thawingWord  = "Thawing"
)

// resting reports whether the api says the machine rests, in either
// tier: the one predicate the CLI reads the field through, as the
// dashboard reads restingSince (apps/web/src/lib/frozen.ts). False for an
// api that does not say, and for a machine that is not running.
func resting(p *Project) bool {
	return p != nil && p.State == "running" && p.Resting != nil
}

// frozenTier reports whether a resting machine is frozen: its memory is
// on disk and its wake is a thaw (DECISIONS I-1818).
func frozenTier(p *Project) bool {
	return resting(p) && p.Resting.Tier == frozenWord
}

// restWord is the word for a resting machine's tier, "" for one that
// does not rest.
func restWord(p *Project) string {
	switch {
	case frozenTier(p):
		return frozenWord
	case resting(p):
		return pausedWord
	}
	return ""
}

// stateWithFrozen is the STATE cell of `repose ls` and the state the
// `status` header names: the project's state, `running paused` or
// `running frozen` while it rests. The tier is never a state of its own
// (the ten states are fixed), so `--wait` and `--json` are untouched.
func stateWithFrozen(p *Project) string {
	if p != nil && p.State == "running" && p.Freezing && !frozenTier(p) {
		return p.State + " " + freezingWord
	}
	if w := restWord(p); w != "" {
		return p.State + " " + w
	}
	if parked(p) {
		return p.State + " " + parkedWord
	}
	if notAnswering(p) {
		return p.State + " " + notAnsweringWord
	}
	return p.State
}

// parkedWord is what a user reads for a machine parked on a Mac that
// waits for the Mac's user to log in (DECISIONS I-1672).
const parkedWord = "parked"

// parked reports whether the api says the machine is parked and waiting:
// its memory is kept, and it runs again at the login. Never also not
// answering or frozen.
func parked(p *Project) bool {
	return p != nil && p.State == "running" && p.Parked != nil
}

// parkedLine is the line under `ls` and `status` for such a machine.
func parkedLine(p *Project) string {
	if !parked(p) {
		return ""
	}
	where := "its Mac"
	if p.HostName != "" {
		where = p.HostName
	}
	if p.Parked.WaitsFor == "restart" {
		// Parked by a restart through repose, while the Mac reboots
		// (I-1690 amendment).
		return fmt.Sprintf("parked; %s is restarting, and its memory is kept.", where)
	}
	// Kept until the park's age limit, then deleted, and the machine
	// starts fresh at its next start (I-1666; ENG-420: no screen said
	// when).
	until := parkedKeptUntil(p.Parked.Since, time.Now())
	if p.Parked.WaitsFor == "unlock" {
		// Logged in with the screen locked (I-1682): a login is not what
		// it waits for.
		return fmt.Sprintf("parked; it waits for you to unlock %s, and its memory is kept until %s.", where, until)
	}
	return fmt.Sprintf("parked; it waits for you to log in to %s, and its memory is kept until %s.", where, until)
}

// parkedKeptFor is how long a Mac keeps a parked machine's memory for a
// login that does not come: hostd's park MaxAge (ReasonHeldTooLong,
// DECISIONS I-653, I-1666).
const parkedKeptFor = 6 * time.Hour

// parkedKeptUntil is when a machine parked at since loses its memory,
// as a clock time, with the day when it is not today.
func parkedKeptUntil(since, now time.Time) string {
	at := since.Add(parkedKeptFor).Local()
	if at.Format("2006-01-02") == now.Local().Format("2006-01-02") {
		return at.Format("15:04")
	}
	return at.Format("Jan 2 15:04")
}

// parkedWaitErr is the answer of a command that needs the machine to
// answer (exec, ssh, attach) while it is parked waiting for a login or an
// unlock: at once, with the parked line, rather than after the ssh wait
// (ENG-420: `exec` waited 15 s and said "did not answer"). A machine
// parked for a restart through repose is back within a minute, so the
// usual wait stays; nil for any machine not parked.
func parkedWaitErr(p *Project) error {
	if !parked(p) || p.Parked.WaitsFor == "restart" {
		return nil
	}
	return exitf(ExitGuestNotRunning, "%s is %s", p.Slug, parkedLine(p))
}

// restingLockedLine is the line for a machine resting as a save on a Mac
// that cannot read it now (DECISIONS I-1682): the screen is locked, or
// nobody is logged in; "" for any other machine. A wake that comes
// meanwhile is refused, and the machine wakes at the unlock.
func restingLockedLine(p *Project) string {
	if !resting(p) {
		return ""
	}
	where := "its Mac"
	if p.HostName != "" {
		where = p.HostName
	}
	switch p.Resting.WaitsFor {
	case "unlock":
		return fmt.Sprintf("frozen; it wakes once you unlock %s, and its memory is kept.", where)
	case "login":
		return fmt.Sprintf("frozen; it wakes once you log in to %s, and its memory is kept.", where)
	}
	return ""
}

// notFrozenLine is `repose status`'s line for a machine paused past the
// freeze line that repose keeps paused, and why (ENG-402, DECISIONS
// I-2022): a paused machine holds its memory, against the plan's on a
// hosted plan, so the user reads why it has not given it back. "" for
// any other machine and from an older api.
func notFrozenLine(p *Project) string {
	if !resting(p) || frozenTier(p) {
		return ""
	}
	host := p.HostName
	if host == "" {
		host = "its host"
	}
	switch p.Resting.NotFrozen {
	case "webhook":
		return "paused, not frozen: it has a webhook URL, so repose keeps it paused."
	case "no_key":
		return "paused, not frozen: its host can't encrypt a saved memory, so repose keeps it paused."
	case "no_tpm":
		return "paused, not frozen: " + host + " has no TPM chip, so you decide whether to freeze there: `repose host set " + host + " --freeze on`."
	case "no_tools":
		return "paused, not frozen: " + host + " lacks a package. Run repose's installer on it again."
	case "off":
		return "paused, not frozen: you turned freezing off on " + host + "."
	case "too_large":
		return "paused, not frozen: its memory takes over a minute to save on this host."
	case "no_room":
		return "paused, not frozen: its host's disk has no room to save its memory."
	case "failed":
		return "paused, not frozen: saving its memory failed. repose tries again every 10 minutes."
	}
	return ""
}

// notAnsweringWord is what a user reads for a running machine whose
// guestd has not answered for about three minutes (DECISIONS I-1652).
// Like a rest's tier it follows the state and is never one of its own.
const notAnsweringWord = "not answering"

// notAnswering reports whether the api says the machine has stopped
// answering. A resting machine never is: its guestd is stopped on purpose.
func notAnswering(p *Project) bool {
	return p != nil && p.State == "running" && p.NotAnswering != nil && !resting(p) && !parked(p)
}

// notAnsweringLine is the line under `ls` and `status` for such a
// machine: how long, and the one command that brings it back, with what
// it costs; "" for any other.
func notAnsweringLine(p *Project, now time.Time) string {
	if !notAnswering(p) {
		return ""
	}
	return fmt.Sprintf("not answering for %s. `repose start %s` restarts it; what was in its memory is lost.", silentFor(now.Sub(p.NotAnswering.Since)), p.Slug)
}

// silentFor is a silence in the shortest true unit, as the api's event
// says it (internal/api/answering.Duration): "4m", "2h", "3d".
func silentFor(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", max(int(d/time.Minute), 1))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	default:
		return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
	}
}
