// Package hostdns answers the machines' name lookups on a host its user
// owns with the host's own resolver (DECISIONS I-2680). A machine used to
// ask 1.1.1.1 and 8.8.8.8, and on a network that stops DNS to anyone but
// its own resolver (an office, a school, a home filter, some VPNs) it
// looked up nothing while the host beside it worked.
//
// A question is checked and then passed on as it came, so record types,
// long answers and the host's split DNS stay the resolver's business.
// Nothing here keeps, counts by or logs a name.
package hostdns

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// Port is where the machines ask, on their gateway address.
const Port = 53

// ProbeName is what a machine asks, in class CHAOS and type TXT, to learn
// that hostd is there and not some other DNS server (guest/names.py and
// names-watch.sh); the answer is ProbeAnswer. No resolver of the host's
// sees it.
const (
	ProbeName   = "hostd.repose."
	ProbeAnswer = "repose"
)

const (
	// maxUDP is the largest datagram read from either side.
	maxUDP = 65535
	// serverWait is how long one server has to answer before the next is
	// asked, and queryWait the whole question's time. A machine's own
	// resolver asks again after about 5 s.
	serverWait = 2 * time.Second
	queryWait  = 6 * time.Second
	// guestRate and guestBurst are one machine's questions a second, the
	// figures its new flows have (I-240). guestInflight bounds what it has
	// waiting at once and allInflight every machine's together, so a
	// flood spends its own share and the host's resolver sees a bounded
	// load.
	guestRate     = 200
	guestBurst    = 1000
	guestInflight = 64
	allInflight   = 512
	guestSystem   = 8
	allSystem     = 32
	// tcpIdle ends a TCP connection that asks nothing; tcpConns bounds one
	// machine's.
	tcpIdle  = 10 * time.Second
	tcpConns = 16
	// guestKeep forgets a machine that asked nothing for this long.
	guestKeep = 10 * time.Minute
)

// Source is the host's resolver configuration as it is now.
type Source interface {
	// Servers are the servers the host asks for name, in order. name is
	// lower case with no trailing dot.
	Servers(name string) []netip.AddrPort
}

// Proxy answers questions for the machines of one host.
type Proxy struct {
	// Src is the host's configuration, read for each question.
	Src Source
	// System, when set, asks the operating system itself for the addresses
	// of name when no server answered (a Mac, whose DNS may go through a
	// profile or an app that a plain query does not pass). ok is false
	// when it could not find out.
	System func(ctx context.Context, name string, v6 bool) (addrs []netip.Addr, ok bool)

	now func() time.Time

	mu     sync.Mutex
	guests map[netip.Addr]*guestState
	total  int
	system int
	swept  time.Time
	good   netip.AddrPort // the server that answered last
}

type guestState struct {
	tokens   float64
	at       time.Time
	inflight int
	conns    int
	system   int
	failing  bool
	probed   time.Time
}

// New makes a proxy over src.
func New(src Source) *Proxy {
	return &Proxy{Src: src, now: time.Now, guests: map[netip.Addr]*guestState{}}
}

func (p *Proxy) guest(a netip.Addr, now time.Time) *guestState {
	if now.Sub(p.swept) > guestKeep {
		p.swept = now
		for k, g := range p.guests {
			if g.inflight == 0 && g.conns == 0 && g.system == 0 && now.Sub(g.at) > guestKeep {
				delete(p.guests, k)
			}
		}
	}
	g := p.guests[a]
	if g == nil {
		g = &guestState{tokens: guestBurst, at: now}
		p.guests[a] = g
	}
	return g
}

// admit takes a's place for one question, or says it has none.
func (p *Proxy) admit(a netip.Addr) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	g := p.guest(a, now)
	g.tokens = min(guestBurst, g.tokens+now.Sub(g.at).Seconds()*guestRate)
	g.at = now
	if g.tokens < 1 || g.inflight >= guestInflight || p.total >= allInflight {
		return false
	}
	g.tokens--
	g.inflight++
	p.total++
	return true
}

func (p *Proxy) release(a netip.Addr) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.guests[a].inflight-- // admitted, so it is there: the sweep keeps one in flight
	p.total--
}

// Failing reports whether a's last question reached no resolver.
func (p *Proxy) Failing(a netip.Addr) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	g := p.guests[a]
	return g != nil && g.failing
}

// Probed is when machine a last asked whether hostd is there: each minute,
// while it asks the host for names.
func (p *Proxy) Probed(a netip.Addr) time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	if g := p.guests[a]; g != nil {
		return g.probed
	}
	return time.Time{}
}

func (p *Proxy) setFailing(a netip.Addr, v bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if g := p.guests[a]; g != nil {
		g.failing = v
	}
}

// question is what the proxy reads of a message.
type question struct {
	id     uint16
	q      dnsmessage.Question
	header dnsmessage.Header
}

func (q question) probe() bool {
	return q.q.Class == dnsmessage.ClassCHAOS && q.q.Type == dnsmessage.TypeTXT && q.q.Name.String() == ProbeName
}

// errNotAQuestion is a message nothing answers: a reply, or not DNS.
var errNotAQuestion = errors.New("hostdns: not a question")

// parse checks a machine's message whole, so the host's resolver is only
// handed a well-formed one, and returns its question and the code to
// refuse it with, or RCodeSuccess.
func parse(msg []byte) (question, dnsmessage.RCode, error) {
	var ps dnsmessage.Parser
	h, err := ps.Start(msg)
	if err != nil || h.Response {
		return question{}, 0, errNotAQuestion
	}
	qs, err := ps.AllQuestions()
	if err != nil {
		return question{}, 0, errNotAQuestion
	}
	out := question{id: h.ID, header: h}
	if h.OpCode != 0 {
		// An update or a notify: the machine must not change the
		// customer's zones in the host's name.
		return out, dnsmessage.RCodeNotImplemented, nil
	}
	if len(qs) != 1 {
		return out, dnsmessage.RCodeFormatError, nil
	}
	out.q = qs[0]
	for _, skip := range []func() error{ps.SkipAllAnswers, ps.SkipAllAuthorities, ps.SkipAllAdditionals} {
		if err := skip(); err != nil {
			return question{}, 0, errNotAQuestion
		}
	}
	const ixfr, axfr = 251, 252 // a whole zone
	if out.probe() {
		return out, dnsmessage.RCodeSuccess, nil
	}
	if qs[0].Class != dnsmessage.ClassINET || qs[0].Type == ixfr || qs[0].Type == axfr {
		return out, dnsmessage.RCodeRefused, nil
	}
	return out, dnsmessage.RCodeSuccess, nil
}

// reply builds an answer of the proxy's own, nil when it cannot.
func reply(q question, code dnsmessage.RCode, addrs []netip.Addr) []byte {
	return build(q, code, func(b *dnsmessage.Builder) error {
		h := dnsmessage.ResourceHeader{Name: q.q.Name, Class: dnsmessage.ClassINET, TTL: 30}
		for _, a := range addrs {
			var err error
			if a.Is4() {
				err = b.AResource(h, dnsmessage.AResource{A: a.As4()})
			} else {
				err = b.AAAAResource(h, dnsmessage.AAAAResource{AAAA: a.As16()})
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
}

func build(q question, code dnsmessage.RCode, answers func(*dnsmessage.Builder) error) []byte {
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: q.id, Response: true, OpCode: q.header.OpCode,
		RecursionDesired: q.header.RecursionDesired, RecursionAvailable: true, RCode: code})
	b.EnableCompression()
	if q.q.Name.Length > 0 {
		if b.StartQuestions() != nil || b.Question(q.q) != nil {
			return nil
		}
	}
	if b.StartAnswers() != nil || answers(&b) != nil {
		return nil
	}
	m, err := b.Finish()
	if err != nil {
		return nil
	}
	return m
}

// answer is the reply to one message from machine a, or nil for none.
func (p *Proxy) answer(ctx context.Context, a netip.Addr, msg []byte, tcp bool) []byte {
	q, code, err := parse(msg)
	if err != nil {
		return nil
	}
	if code != dnsmessage.RCodeSuccess {
		return reply(q, code, nil)
	}
	if q.probe() {
		p.mu.Lock()
		p.guest(a, p.now()).probed = p.now()
		p.mu.Unlock()
		return build(q, dnsmessage.RCodeSuccess, func(b *dnsmessage.Builder) error {
			return b.TXTResource(dnsmessage.ResourceHeader{Name: q.q.Name, Class: q.q.Class}, dnsmessage.TXTResource{TXT: []string{ProbeAnswer}})
		})
	}
	ctx, cancel := context.WithTimeout(ctx, queryWait)
	defer cancel()
	name := strings.ToLower(strings.TrimSuffix(q.q.Name.String(), "."))
	var refused []byte
	for _, s := range p.order(p.Src.Servers(name)) {
		r, err := exchange(ctx, s, msg, q, tcp)
		if err != nil {
			continue
		}
		// A server that will not or cannot answer is passed over, as the
		// host's own libc does (res_send: SERVFAIL, NOTIMP, REFUSED).
		switch dnsmessage.RCode(r[3] & 0xF) {
		case dnsmessage.RCodeServerFailure, dnsmessage.RCodeNotImplemented, dnsmessage.RCodeRefused:
			if refused == nil {
				refused = r
			}
			continue
		}
		p.mu.Lock()
		p.good = s
		p.mu.Unlock()
		p.setFailing(a, false)
		return r
	}
	if refused != nil {
		// The host's resolvers have spoken: a name they refuse is refused
		// here as fast as on the host, and nothing is wrong with them.
		p.setFailing(a, false)
		return refused
	}
	if p.System != nil && (q.q.Type == dnsmessage.TypeA || q.q.Type == dnsmessage.TypeAAAA) {
		if addrs, ok := p.askSystem(a, name, q.q.Type == dnsmessage.TypeAAAA); ok {
			p.setFailing(a, false)
			return reply(q, dnsmessage.RCodeSuccess, addrs)
		}
	}
	p.setFailing(a, true)
	return reply(q, dnsmessage.RCodeServerFailure, nil)
}

// askSystem asks the operating system for name's addresses and waits
// serverWait. The system's call may take far longer and cannot be ended,
// so its place is given back only when it returns: one machine holds
// guestSystem of them and all together allSystem, well under what Go lets
// run at once, which hostd's own lookups share.
func (p *Proxy) askSystem(a netip.Addr, name string, v6 bool) ([]netip.Addr, bool) {
	p.mu.Lock()
	g := p.guest(a, p.now())
	if g.system >= guestSystem || p.system >= allSystem {
		p.mu.Unlock()
		return nil, false
	}
	g.system++
	p.system++
	p.mu.Unlock()
	type answer struct {
		addrs []netip.Addr
		ok    bool
	}
	got := make(chan answer, 1)
	go func() {
		addrs, ok := p.System(context.Background(), name, v6)
		p.mu.Lock()
		g.system--
		p.system--
		p.mu.Unlock()
		got <- answer{addrs, ok}
	}()
	t := time.NewTimer(serverWait)
	defer t.Stop()
	select {
	case r := <-got:
		return r.addrs, r.ok
	case <-t.C:
		return nil, false
	}
}

// order puts the server that answered last first, so a dead one in front
// of it costs one question its wait and not every question.
func (p *Proxy) order(ss []netip.AddrPort) []netip.AddrPort {
	p.mu.Lock()
	good := p.good
	p.mu.Unlock()
	for i, s := range ss {
		if s == good && i > 0 {
			out := append([]netip.AddrPort{s}, ss[:i]...)
			return append(out, ss[i+1:]...)
		}
	}
	return ss
}

// exchange asks one server and returns its reply under the machine's own
// id. The question goes out under a fresh id from a fresh port, so a
// machine's choice of id helps nobody forge the answer.
func exchange(ctx context.Context, server netip.AddrPort, msg []byte, q question, tcp bool) ([]byte, error) {
	network := "udp"
	if tcp {
		network = "tcp"
	}
	ctx, cancel := context.WithTimeout(ctx, serverWait)
	defer cancel()
	var d net.Dialer
	c, err := d.DialContext(ctx, network, server.String())
	if err != nil {
		return nil, err
	}
	defer func() { _ = c.Close() }() // one question a socket
	if dl, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(dl) // a socket takes one
	}
	var id [2]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, err
	}
	out := append([]byte(nil), msg...)
	copy(out, id[:])
	if tcp {
		if err := writeTCP(c, out); err != nil {
			return nil, err
		}
	} else if _, err := c.Write(out); err != nil {
		return nil, err
	}
	buf := make([]byte, maxUDP)
	for {
		var r []byte
		if tcp {
			if r, err = readTCP(c); err != nil {
				return nil, err
			}
		} else {
			n, err := c.Read(buf)
			if err != nil {
				return nil, err
			}
			r = buf[:n]
		}
		if len(r) < 2 || r[0] != id[0] || r[1] != id[1] || !answers(r, q) {
			if tcp {
				return nil, errors.New("hostdns: a reply to another question")
			}
			continue // a stray or forged datagram; the real one may follow
		}
		binary.BigEndian.PutUint16(r, q.id)
		return r, nil
	}
}

// answers reports whether r is a reply to q.
func answers(r []byte, q question) bool {
	var ps dnsmessage.Parser
	h, err := ps.Start(r)
	if err != nil || !h.Response {
		return false
	}
	got, err := ps.Question()
	if errors.Is(err, dnsmessage.ErrSectionDone) {
		return h.RCode != dnsmessage.RCodeSuccess // some servers leave it out of an error
	}
	return err == nil && got.Type == q.q.Type && got.Class == q.q.Class && strings.EqualFold(got.Name.String(), q.q.Name.String())
}

func readTCP(r io.Reader) ([]byte, error) {
	var l [2]byte
	if _, err := io.ReadFull(r, l[:]); err != nil {
		return nil, err
	}
	b := make([]byte, binary.BigEndian.Uint16(l[:]))
	_, err := io.ReadFull(r, b)
	return b, err
}

func writeTCP(w io.Writer, m []byte) error {
	if len(m) > maxUDP {
		return errors.New("hostdns: message too long")
	}
	b := make([]byte, 2, 2+len(m))
	binary.BigEndian.PutUint16(b, uint16(len(m)))
	_, err := w.Write(append(b, m...))
	return err
}

// ServeUDP answers the datagrams that reach c until it closes.
func (p *Proxy) ServeUDP(ctx context.Context, c net.PacketConn) error {
	buf := make([]byte, maxUDP)
	for {
		n, from, err := c.ReadFrom(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return err
			}
			var ne net.Error
			if errors.As(err, &ne) {
				time.Sleep(10 * time.Millisecond) // a passing socket error
				continue
			}
			return err
		}
		ua, ok := from.(*net.UDPAddr)
		if !ok {
			continue
		}
		a := ua.AddrPort().Addr().Unmap()
		if !p.admit(a) {
			continue // over its share: the machine's resolver asks again
		}
		msg := append([]byte(nil), buf[:n]...)
		go func() {
			defer p.release(a)
			if r := p.answer(ctx, a, msg, false); r != nil {
				_, _ = c.WriteTo(r, from) // a machine that went away hears nothing
			}
		}()
	}
}

// ServeTCP answers the connections l accepts until it closes.
func (p *Proxy) ServeTCP(ctx context.Context, l net.Listener) error {
	for {
		c, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return err
			}
			time.Sleep(50 * time.Millisecond) // out of files, say; the next may work
			continue
		}
		ap, err := netip.ParseAddrPort(c.RemoteAddr().String())
		if err != nil {
			_ = c.Close() // no address to count it under
			continue
		}
		go p.ServeStream(ctx, ap.Addr().Unmap(), c)
	}
}

// ServeStream answers one TCP connection from machine a and closes it.
func (p *Proxy) ServeStream(ctx context.Context, a netip.Addr, c net.Conn) {
	defer func() { _ = c.Close() }() // the last question is answered
	p.mu.Lock()
	g := p.guest(a, p.now())
	if g.conns >= tcpConns {
		p.mu.Unlock()
		return
	}
	g.conns++
	p.mu.Unlock()
	defer func() { p.mu.Lock(); g.conns--; p.mu.Unlock() }()
	for {
		_ = c.SetDeadline(time.Now().Add(tcpIdle)) // both kinds of conn take one
		msg, err := readTCP(c)
		if err != nil || !p.admit(a) {
			return
		}
		r := p.answer(ctx, a, msg, true)
		p.release(a)
		if r == nil || writeTCP(c, r) != nil {
			return
		}
	}
}

// ServePackets answers one machine's datagrams on c, a connected socket
// (the Mac's userspace network makes one for each of its source ports),
// until it is idle.
func (p *Proxy) ServePackets(ctx context.Context, a netip.Addr, c net.Conn) {
	defer func() { _ = c.Close() }() // idle
	buf := make([]byte, maxUDP)
	for {
		_ = c.SetReadDeadline(time.Now().Add(tcpIdle)) // gonet takes one
		n, err := c.Read(buf)
		if err != nil {
			return
		}
		if !p.admit(a) {
			continue
		}
		r := p.answer(ctx, a, buf[:n], false)
		p.release(a)
		if r != nil {
			_, _ = c.Write(r) // see ServeUDP
		}
	}
}
