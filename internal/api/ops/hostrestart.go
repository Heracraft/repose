package ops

import (
	"context"
	"fmt"
	"strings"

	"github.com/heracraft/repose/internal/api/store"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// resultRefusal is an ok result from hostd that still ends its op with a
// reason the user reads: onResult returns it, and advance fails the op
// with its code and message instead of calling it an internal error.
type resultRefusal struct{ code, msg string }

func (r *resultRefusal) Error() string { return r.code + ": " + r.msg }

// CodeNotParked is a host restart refused because a machine could not be
// parked (DECISIONS I-1690); the op's result names them.
const CodeNotParked = "not_parked"

// onRestartHost stores RestartHost's answer on the op (DECISIONS I-1690):
// how many machines are parked and, by name, the ones that could not be.
// A restart hostd did not go on with (a machine could not be parked, and
// no force) fails the op with the names; with force, the names stay in
// the result, because those machines start fresh.
func (e *Engine) onRestartHost(ctx context.Context, op *store.Op, r *hostdv1.RestartResult) error {
	if r == nil {
		return fmt.Errorf("restart result without payload")
	}
	names, err := e.slugsOfGuests(ctx, r.NotParked)
	if err != nil {
		return err
	}
	fields := map[string]any{"parked": r.Parked, "not_parked": names, "restarting": r.Restarting, "park_ms": r.ParkMs}
	if len(r.NotParkedReasons) == len(names) && len(names) > 0 {
		fields["not_parked_reasons"] = r.NotParkedReasons
	}
	// The machines whose memory is gone already, whatever the restart
	// does next: their VM stopped during the save (ENG-396, I-2006).
	// Every client reads them apart from the ones a restart would start
	// fresh, because those still hold their memory now.
	lost := lostMachines(names, r.NotParkedReasons)
	if len(lost) > 0 {
		fields["lost"] = lost
	}
	if err := e.setResult(ctx, op, fields); err != nil {
		return err
	}
	if r.Restarting {
		return nil
	}
	if r.Parked == 0 && allReason(r.NotParkedReasons, len(names), ReasonNoLogin) {
		// Nobody is logged in at the Mac, so no save is possible and
		// there is nothing to unlock (I-2000): the way on is a restart
		// that loses the memory, which the dashboard offers as Restart
		// anyway and the CLI as --force.
		return &resultRefusal{code: CodeNotParked, msg: NoLoginRefusal}
	}
	if r.Parked == 0 && allLocked(r.NotParkedReasons, len(names)) {
		// Nothing was saved because the Mac is locked, so the way on is
		// to unlock it, in the CLI's words (I-1682).
		return &resultRefusal{code: CodeNotParked, msg: "This Mac's screen is locked, and a locked Mac cannot save a machine's memory. Nothing restarted; unlock it and restart again."}
	}
	return &resultRefusal{code: CodeNotParked, msg: notParkedSentence(names, r.NotParkedReasons, r.Parked > 0)}
}

// ReasonVMEnded is hostd's park reason for a machine whose VM stopped
// during the save (guest.ReasonParkVMEnded): its memory is lost already.
const ReasonVMEnded = "snapshot failed; the VM ended"

// lostMachines are the names whose reason says the VM ended under the
// save; none when hostd gave no reason for every name.
func lostMachines(names, reasons []string) []string {
	if len(reasons) != len(names) {
		return nil
	}
	var out []string
	for i, r := range reasons {
		if r == ReasonVMEnded {
			out = append(out, names[i])
		}
	}
	return out
}

// parkReasonWords is hostd's park reason in the words a user reads. A
// hostd's reasons are fixed phrases, never tenant text; one this api does
// not know reads as the save failing.
func parkReasonWords(r string) string {
	switch r {
	case ReasonLocked:
		return "this Mac's screen is locked"
	case "started with nobody logged in":
		return "it started while nobody was logged in to this Mac"
	case "nobody is logged in at this Mac":
		// guest.SkipNoLogin of the mac-start-without-login branch.
		return r
	case "an earlier park of this machine did not finish":
		return "an earlier save of it did not finish"
	case "Ubuntu is still downloading to this host":
		return "Ubuntu is still downloading to the host, a few minutes more"
	case "pool has no room for the image":
		return "the disk has no room for its memory"
	case "deadline passed", "snapshot would outlast the deadline":
		return "its save would take too long"
	}
	return "its save failed"
}

// ReasonLocked is hostd's park reason on a Mac whose screen is locked
// (guest.SkipLocked, I-1682); the api does not import hostd.
const ReasonLocked = "this Mac's screen is locked"

// NoLoginRefusal is a host restart's message on a Mac nobody is logged
// in to (I-2000).
const NoLoginRefusal = "You aren't logged in at this Mac's screen, so you can't keep its machines' memory through a restart. Nothing restarted. Restart anyway, and the machines start fresh."

// ReasonNoLogin is hostd's park reason on a Mac nobody is logged in to
// (guest.SkipNoLogin, I-2000). A hostd before it says ReasonLocked there,
// and its refusal stays the locked one.
const ReasonNoLogin = "nobody is logged in at this Mac"

func allLocked(reasons []string, n int) bool { return allReason(reasons, n, ReasonLocked) }

// allReason reports whether every one of n machines has reason want.
func allReason(reasons []string, n int, want string) bool {
	if n == 0 || len(reasons) != n {
		return false
	}
	for _, r := range reasons {
		if r != want {
			return false
		}
	}
	return true
}

// notParkedSentence is the refusal the user reads, in the words of
// `repose host restart` on the Mac. A machine whose VM stopped during the
// save has lost its memory already and is said apart from the ones a
// restart would start fresh, which still hold theirs: "could not be
// parked" for both told a user a crashed machine was paused (ENG-396).
func notParkedSentence(names, reasons []string, anyParked bool) string {
	var lost, fresh []string
	for i, n := range names {
		r := ""
		if len(reasons) == len(names) {
			r = reasons[i]
		}
		if r == ReasonVMEnded {
			lost = append(lost, n)
			continue
		}
		if r != "" {
			n += ": " + parkReasonWords(r)
		}
		fresh = append(fresh, n)
	}
	var b strings.Builder
	if len(lost) > 0 {
		fmt.Fprintf(&b, "You lost what %s held in memory: %s during the save, and %s again fresh. ",
			joinNames(lost), pick(len(lost) == 1, "it stopped", "they stopped"), pick(len(lost) == 1, "it starts", "they start"))
	}
	if len(fresh) > 0 {
		fmt.Fprintf(&b, "A restart would start %s fresh, because repose could not save %s memory (%s). ",
			pick(len(fresh) == 1, "1 machine", fmt.Sprintf("%d machines", len(fresh))), pick(len(fresh) == 1, "its", "their"), strings.Join(fresh, "; "))
	}
	b.WriteString("Nothing restarted")
	if anyParked {
		b.WriteString(", and your saved machines run again")
	}
	b.WriteString(".")
	return b.String()
}

func pick(one bool, a, b string) string {
	if one {
		return a
	}
	return b
}

// joinNames is "a", "a and b", "a, b and c".
func joinNames(n []string) string {
	switch len(n) {
	case 0:
		return ""
	case 1:
		return n[0]
	}
	return strings.Join(n[:len(n)-1], ", ") + " and " + n[len(n)-1]
}

// slugsOfGuests names guests by their projects' slugs, in the order given;
// a guest no project holds keeps its id, so nothing is dropped.
func (e *Engine) slugsOfGuests(ctx context.Context, ids []string) ([]string, error) {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		var slug string
		err := e.pool.QueryRow(ctx, "select slug from projects where guest_id::text = $1 and destroyed_at is null", id).Scan(&slug)
		if err != nil {
			slug = id
		}
		out = append(out, slug)
	}
	return out, nil
}
