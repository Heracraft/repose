package guest

import (
	"context"
	_ "embed"
	"net/netip"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/hostd/state"
	"github.com/heracraft/repose/internal/hostd/vsockclient"
)

// Names on a host its user owns (DECISIONS I-2680). Deps.HostDNS answers
// on the gateway address with the host's own resolver; this file tells
// each machine to ask it, and asks each machine whether it can look up a
// name at all.
//
// A machine is told only once names have been found that way, before the
// switch and after it, and it keeps watch itself (names-watch.sh): when
// hostd stops answering it goes back to what its base image names. So a
// hostd that is rolled back, or stays dead, leaves no machine without
// names, and a machine that boots on another host starts clean, since the
// setting is in its /run.

// HostDNS is the host's side of the lookups (hostdns.Proxy).
type HostDNS interface {
	// Failing reports whether the machine's last question reached no
	// resolver of the host's.
	Failing(guest netip.Addr) bool
	// Probed is when the machine last asked whether hostd is there.
	Probed(guest netip.Addr) time.Time
}

//go:embed names.py
var namesScript string

//go:embed names-watch.sh
var namesWatch string

const (
	// namesTimeout bounds the script: the questions before a switch, the
	// proof after it, the way back and a last look.
	namesTimeout = 25 * time.Second
	// namesBootWait is the most a boot waits for it; the next sample
	// brings what it did not wait for.
	namesBootWait = 3500 * time.Millisecond
	// namesAgain is the least time between two looks at one machine, and
	// namesRefusedAgain between two at one that finds no names through
	// the host (its own resolver wants DNS over TLS, say).
	namesAgain        = 50 * time.Second
	namesRefusedAgain = 10 * time.Minute
	// namesProbeLate is how long after its last probe a machine is told
	// again: its watch asks each minute, and gives up a minute after that.
	namesProbeLate = 90 * time.Second
)

// What names.py says of a machine's resolver. Only these words are logged:
// what a program in the machine prints is the machine's.
const (
	namesHost    = "host"    // it asks the host
	namesOwn     = "own"     // its user set another
	namesAbsent  = "absent"  // hostd does not answer it on the gateway
	namesSilent  = "silent"  // the host's resolver finds neither name
	namesRefused = "refused" // names failed after the switch, which was undone
	namesNotTold = "-"
	namesUnknown = "unknown"
)

func namesWord(s string) string {
	switch s {
	case namesHost, namesOwn, namesAbsent, namesSilent, namesRefused, namesNotTold:
		return s
	}
	return namesUnknown
}

// guestNames is what hostd knows of one machine's lookups, in memory: a
// hostd that restarted asks again.
type guestNames struct {
	// resolver is the last word of names.py.
	resolver string
	// known says fail was read from the machine by this hostd.
	known, fail bool
	busy        bool
	next        time.Time
}

func (m *Manager) namesOf(id string) *guestNames { // under mu
	if m.names == nil {
		m.names = map[string]*guestNames{}
	}
	n := m.names[id]
	if n == nil {
		n = &guestNames{}
		m.names[id] = n
	}
	return n
}

// namesFailed is GuestSample.names_failed: nil while this hostd has not
// asked the machine.
func (m *Manager) namesFailed(id string) *bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := m.names[id]
	if n == nil || !n.known {
		return nil
	}
	v := n.fail
	return &v
}

func (m *Manager) forgetNames(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.names, id)
}

// bootNames points a machine that boots at the host's resolver and looks
// up a name in it, beside the rest of the boot; the returned func waits
// for both, namesBootWait at most.
func (m *Manager) bootNames(ctx context.Context, g *state.Guest, sess vsockclient.Session) (wait func()) {
	if m.d.HostDNS == nil {
		return func() {}
	}
	m.mu.Lock()
	m.namesOf(g.GuestID).busy = true
	m.mu.Unlock()
	done := make(chan struct{})
	t := time.NewTimer(namesBootWait)
	m.bgWG.Add(1)
	go func() {
		defer m.bgWG.Done()
		defer close(done)
		m.checkNames(g, sess, true)
	}()
	return func() {
		defer t.Stop()
		select {
		case <-done:
		case <-t.C:
		case <-ctx.Done():
		}
	}
}

// namesTick runs with each sample of an awake machine: one that does not
// ask the host is told again, and one that could not look up a name, or
// whose questions reach no resolver, is asked again.
func (m *Manager) namesTick(g *state.Guest, sess vsockclient.Session) {
	if m.d.HostDNS == nil {
		return
	}
	a, _ := netip.ParseAddr(g.IP) // a guest that runs has one; the zero Addr never asked
	now := m.d.Now()
	m.mu.Lock()
	n := m.namesOf(g.GuestID)
	tell := n.resolver != namesOwn && (n.resolver != namesHost || now.Sub(m.d.HostDNS.Probed(a)) > namesProbeLate)
	due := !n.busy && !now.Before(n.next) && (tell || !n.known || n.fail || m.d.HostDNS.Failing(a))
	if due {
		n.busy = true
	}
	m.mu.Unlock()
	if !due {
		return
	}
	m.bgWG.Add(1)
	go func() {
		defer m.bgWG.Done()
		m.checkNames(g, sess, tell)
	}()
}

func (m *Manager) checkNames(g *state.Guest, sess vsockclient.Session, tell bool) {
	ctx, cancel := context.WithTimeout(m.ctx, namesTimeout+2*time.Second)
	defer cancel()
	point := ""
	if tell {
		point = "point"
	}
	t0 := m.d.Now()
	r, err := sess.Exec(ctx, []string{"/usr/bin/python3", "-I", "-c", namesScript, m.gateway(), point, namesWatch}, uint32(namesTimeout/time.Second), "")
	var out []string
	if err == nil && r.GetExitCode() == 0 {
		out = strings.Fields(string(r.GetStdout()))
	}
	m.mu.Lock()
	n := m.names[g.GuestID]
	if n == nil { // the machine went down meanwhile
		m.mu.Unlock()
		return
	}
	n.busy, n.next = false, m.d.Now().Add(namesAgain)
	was, wasFail := n.resolver, n.fail
	if len(out) == 2 {
		n.known, n.fail = true, out[1] == "no"
		if tell {
			n.resolver = namesWord(out[0])
		}
		if n.resolver == namesRefused {
			n.next = m.d.Now().Add(namesRefusedAgain)
		}
	}
	resolver, fail := n.resolver, n.fail
	m.mu.Unlock()
	switch {
	case len(out) != 2:
		m.log(g).Warn("machine not asked about its name lookups", "event", "guest_names")
	case resolver != was || fail != wasFail:
		m.log(g).Info("machine's name lookups", "event", "guest_names", "resolver", resolver, "fail", fail, "took_ms", m.d.Now().Sub(t0).Milliseconds())
	}
}
