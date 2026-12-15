package guest

import (
	"context"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/heracraft/repose/internal/connectors"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/state"
	"github.com/heracraft/repose/internal/hostd/vsockclient"
	"github.com/heracraft/repose/internal/hostd/vsockrpc"
)

// The connector set reaches guestd or is tried again (DECISIONS I-1950).
//
// Until I-1950 a boot wrote the set once and, when guestd refused it or
// did not answer, logged "connectors not written at boot" and went on:
// the machine ran with no connectors, every grant ask on it failed with
// "this project has no connector named X", and nothing wrote the set
// again until some connector change pushed it (ENG-374). Three things
// close that:
//
//   - hostd holds back an entry guestd would refuse (connectors.CheckDelivery,
//     the rule guestd applies), so one bad entry no longer costs the
//     whole set;
//   - a write that fails leaves the guest "unwritten", and the sampler's
//     tick writes the set again, backing off to connRetryMax;
//   - hostd keeps the pending mark in memory only, as it keeps the set;
//     a hostd that restarted holds neither, and the api's push of every
//     running guest's set on each Hello (connectors.OnHello) brings both
//     back. A push that finds the guest paused, to a hostd that had no
//     set for it, waits for the guest to run again instead of waking it,
//     and a push of the set guestd already holds is not sent again.

// connRetryMax bounds the back-off between two writes of an unwritten
// set: a guestd that keeps refusing is asked twice an hour, not every
// minute.
const connRetryMax = 30 * time.Minute

// connRetry is one guest whose set has not reached guestd.
type connRetry struct {
	attempts int
	next     time.Time
	// queued: a retry job is on the guest's worker; the tick does not
	// queue a second.
	queued bool
	code   string
}

// sendable is the set as guestd takes it: each entry guestd's rule would
// refuse is held back and logged by connector id and reason (the detail
// may name the connector, the user's word, and is not logged), as is a
// second entry of one name and anything past MaxConnectors.
func (m *Manager) sendable(g *state.Guest, set []*hostdv1.ConnectorDelivery) []*hostdv1.ConnectorDelivery {
	out := make([]*hostdv1.ConnectorDelivery, 0, len(set))
	seen := map[string]bool{}
	for _, c := range set {
		reason := ""
		if err := connectors.CheckDelivery(c); err != nil {
			reason = err.Reason
		} else if seen[c.GetName()] {
			reason = "name_twice"
		} else if len(out) == connectors.MaxConnectors {
			reason = "too_many"
		}
		if reason != "" {
			m.log(g).Warn("connector held back from the guest", "event", "guest_connectors", "connector_id", c.GetConnectorId(), "reason", reason)
			continue
		}
		seen[c.GetName()] = true
		out = append(out, c)
	}
	return out
}

// writeConnectors sends the guest's cached set over sess and records
// whether it landed. The caller holds the guest's worker. A guest whose
// cache is empty gets an empty set, which removes what it held, unless
// boot is set: a fresh boot's guestd holds nothing to remove.
func (m *Manager) writeConnectors(ctx context.Context, g *state.Guest, sess vsockclient.Session, boot bool) error {
	set := m.cachedConnectors(g.GuestID)
	if boot && len(set) == 0 {
		m.connWritten(g.GuestID)
		return nil
	}
	send := m.sendable(g, set)
	err := sess.WriteConnectors(ctx, send)
	if err != nil {
		if re, remote := vsockclient.IsRemote(err); remote && guestdLegacyProductCap(re) && anyProductsOver(send, connectors.LegacyMaxProducts) {
			// An older I-2097 guestd caps products at 32: retry once with
			// priority-trimmed products so the machine keeps working until
			// its next base update (DECISIONS I-2337).
			trimmed := trimConnectorSet(send, connectors.LegacyMaxProducts)
			if err2 := sess.WriteConnectors(ctx, trimmed); err2 == nil {
				m.log(g).Info("connectors written with legacy product cap", "event", "guest_connectors", "count", len(trimmed), "cap", connectors.LegacyMaxProducts)
				err = nil
			} else {
				err = err2
			}
		}
	}
	if err != nil {
		code := "unanswered"
		re, remote := vsockclient.IsRemote(err)
		if remote {
			code = re.Code
		}
		if remote && guestdLacksConnectors(re) {
			// A guestd that does not take the request (a frozen Nix base)
			// refuses every write the same way: no retry for this boot and
			// no count toward ConnectorsUnwritten. The next boot, on a
			// newer base, writes the set (DECISIONS I-1950).
			m.connWritten(g.GuestID)
			m.log(g).Warn("connectors not written: the guest's guestd does not take them", "event", "guest_connectors", "count", len(send), "code", code)
			return err
		}
		n := m.connUnwritten(g.GuestID, code)
		m.log(g).Warn("connectors not written", "event", "guest_connectors", "count", len(send), "code", code, "attempt", n)
		return err
	}
	if r := m.connWritten(g.GuestID); r != nil {
		m.log(g).Info("connectors written after a retry", "event", "guest_connectors", "count", len(send), "attempts", r.attempts)
	}
	return nil
}

// guestdLacksConnectors reports a refusal that means the guest's guestd
// does not take WriteConnectors at all: `unimplemented`, or the
// `invalid_argument` every guestd answers a request it does not know
// with ("guestd protocol version N does not know this request",
// internal/guestd/dispatch.go since 2026-09-19).
func guestdLacksConnectors(re *vsockrpc.RemoteError) bool {
	return re.Code == "unimplemented" || (re.Code == CodeInvalidArgument && strings.Contains(re.Message, "does not know this request"))
}

// guestdLegacyProductCap reports whether an older I-2097 guestd refused the
// batch solely because an entry carried more than 32 products (DECISIONS I-2337).
func guestdLegacyProductCap(re *vsockrpc.RemoteError) bool {
	return re.Code == CodeInvalidArgument && strings.Contains(re.Message, "more than 32 products")
}

func anyProductsOver(set []*hostdv1.ConnectorDelivery, limit int) bool {
	for _, c := range set {
		if len(c.GetProducts()) > limit {
			return true
		}
	}
	return false
}

func trimConnectorSet(set []*hostdv1.ConnectorDelivery, limit int) []*hostdv1.ConnectorDelivery {
	out := make([]*hostdv1.ConnectorDelivery, len(set))
	for i, c := range set {
		if len(c.GetProducts()) > limit {
			cp := proto.Clone(c).(*hostdv1.ConnectorDelivery)
			connectors.TrimDeliveryProducts(cp, limit)
			out[i] = cp
		} else {
			out[i] = c
		}
	}
	return out
}

// connUnwritten records a write that failed and when to try again:
// Config.ConnectorRetry after the first failure, doubling to
// connRetryMax. It returns the attempts so far.
func (m *Manager) connUnwritten(id, code string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.connPending == nil {
		m.connPending = map[string]*connRetry{}
	}
	r := m.connPending[id]
	if r == nil {
		r = &connRetry{}
		m.connPending[id] = r
	}
	r.attempts++
	r.code = code
	wait := m.cfg.ConnectorRetry
	for i := 1; i < r.attempts && wait < connRetryMax; i++ {
		wait *= 2
	}
	r.next = m.d.Now().Add(min(wait, connRetryMax))
	return r.attempts
}

// connDeferred marks a set for the first tick after the guest runs
// again: not a failure, so no back-off.
func (m *Manager) connDeferred(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.connPending == nil {
		m.connPending = map[string]*connRetry{}
	}
	if m.connPending[id] == nil {
		m.connPending[id] = &connRetry{code: "resting", next: m.d.Now()}
	}
}

// connWritten clears the guest's unwritten mark and returns it, nil when
// there was none.
func (m *Manager) connWritten(id string) *connRetry {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.connPending[id]
	delete(m.connPending, id)
	return r
}

// retryConnectors runs on the sampler's tick: each running guest whose
// set is due gets a write on its own worker, serialised with the api's
// commands for it. It returns how many awake guests are unwritten: a
// paused or parked one waits for its guestd, which is not a fault.
func (m *Manager) retryConnectors() int {
	now := m.d.Now()
	m.mu.Lock()
	ids := make([]string, 0, len(m.connPending))
	for id := range m.connPending {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	asleep := map[string]bool{}
	for _, id := range ids {
		asleep[id] = m.restingMark(id) != nil || m.heldSince(id) > 0
	}
	n := 0
	var due []string
	m.mu.Lock()
	for id, r := range m.connPending {
		if asleep[id] {
			continue
		}
		n++
		if !r.queued && !now.Before(r.next) {
			r.queued = true
			due = append(due, id)
		}
	}
	m.mu.Unlock()
	for _, id := range due {
		m.enqueue(id, job{internal: func(ctx context.Context) { m.retryConnectorsFor(ctx, id) }})
	}
	return n
}

func (m *Manager) retryConnectorsFor(ctx context.Context, id string) {
	defer func() {
		m.mu.Lock()
		if r := m.connPending[id]; r != nil {
			r.queued = false
		}
		m.mu.Unlock()
	}()
	g, err := m.d.State.GetGuest(id)
	if err != nil || g.State != StateRunning {
		// Stopped or gone: the next boot writes the set it is started with.
		m.connWritten(id)
		return
	}
	if m.restingMark(id) != nil || m.heldSince(id) > 0 {
		// Paused or parked: guestd is not there to answer, and a retry is
		// no reason to wake a machine. The first tick after it runs again
		// writes the set.
		return
	}
	sess, serr := m.session(id)
	if serr != nil {
		n := m.connUnwritten(id, CodeGuestUnresponsive)
		m.log(g).Warn("connectors not written", "event", "guest_connectors", "code", CodeGuestUnresponsive, "attempt", n)
		return
	}
	_ = m.writeConnectors(ctx, g, sess, false) // logged and marked inside
}

// connUnchanged reports whether set is the one guestd already holds:
// the same set this hostd last wrote, with nothing pending.
func (m *Manager) connUnchanged(id string, set []*hostdv1.ConnectorDelivery) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.connKnown[id] || m.connPending[id] != nil {
		return false
	}
	held := m.connectors[id]
	if len(held) != len(set) {
		return false
	}
	for i := range set {
		if !proto.Equal(held[i], set[i]) {
			return false
		}
	}
	return true
}

// connKnownFor reports whether this hostd holds the api's word on the
// guest's set: a create, start, restore or UpdateConnectors since it
// started.
func (m *Manager) connKnownFor(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.connKnown[id]
}
