package hostdns

import (
	"context"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

type fixed []netip.AddrPort

func (f fixed) Servers(string) []netip.AddrPort { return f }

func ask(t *testing.T, name string, typ dnsmessage.Type, op dnsmessage.OpCode) []byte {
	t.Helper()
	m := dnsmessage.Message{Header: dnsmessage.Header{ID: 77, RecursionDesired: true, OpCode: op},
		Questions: []dnsmessage.Question{{Name: dnsmessage.MustNewName(name), Type: typ, Class: dnsmessage.ClassINET}}}
	b, err := m.Pack()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func unpack(t *testing.T, b []byte) dnsmessage.Message {
	t.Helper()
	var m dnsmessage.Message
	if err := m.Unpack(b); err != nil {
		t.Fatalf("reply does not parse: %v", err)
	}
	return m
}

// server answers every question with 192.0.2.7 after delay, first with a
// datagram under another id, as a forger would.
func server(t *testing.T, delay time.Duration) netip.AddrPort {
	t.Helper()
	c, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	go func() {
		buf := make([]byte, 4096)
		for {
			n, from, err := c.ReadFrom(buf)
			if err != nil {
				return
			}
			var m dnsmessage.Message
			if m.Unpack(buf[:n]) != nil {
				continue
			}
			q := m.Questions[0]
			m.Response = true
			answer := func(id uint16, last byte) {
				m.ID = id
				m.Answers = []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Name: q.Name, Class: q.Class, TTL: 1}, Body: &dnsmessage.AResource{A: [4]byte{192, 0, 2, last}}}}
				b, _ := m.Pack()
				_, _ = c.WriteTo(b, from)
			}
			id := m.ID
			time.Sleep(delay)
			answer(id+1, 66)
			answer(id, 7)
		}
	}()
	return c.LocalAddr().(*net.UDPAddr).AddrPort()
}

var guestA, guestB = netip.MustParseAddr("10.64.4.2"), netip.MustParseAddr("10.64.4.3")

func TestAnswersFromTheHostsServer(t *testing.T) {
	dead := netip.MustParseAddrPort("127.0.0.1:1") // refuses at once
	p := New(fixed{dead, server(t, 0)})
	m := unpack(t, p.answer(context.Background(), guestA, ask(t, "Host.Example.", dnsmessage.TypeA, 0), false))
	if m.ID != 77 || len(m.Answers) != 1 || m.Answers[0].Body.(*dnsmessage.AResource).A[3] != 7 {
		t.Fatalf("reply %+v", m)
	}
	if p.Failing(guestA) {
		t.Fatal("failing after an answer")
	}
	if got := p.order(p.Src.Servers("")); got[0] == dead {
		t.Fatal("a dead server is still asked first")
	}
}

// refusing answers every question with code.
func refusing(t *testing.T, code dnsmessage.RCode) netip.AddrPort {
	t.Helper()
	c, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	go func() {
		buf := make([]byte, 4096)
		for {
			n, from, err := c.ReadFrom(buf)
			if err != nil {
				return
			}
			buf[2] |= 0x80
			buf[3] = byte(code)
			_, _ = c.WriteTo(buf[:n], from)
		}
	}()
	return c.LocalAddr().(*net.UDPAddr).AddrPort()
}

// A first server that refuses is passed over, as the host's libc does; a
// name that does not exist is an answer, and nobody else is asked.
func TestAServerThatRefusesIsPassedOver(t *testing.T) {
	good := server(t, 0)
	for code, want := range map[dnsmessage.RCode]dnsmessage.RCode{
		dnsmessage.RCodeRefused: dnsmessage.RCodeSuccess, dnsmessage.RCodeServerFailure: dnsmessage.RCodeSuccess,
		dnsmessage.RCodeNameError: dnsmessage.RCodeNameError,
	} {
		p := New(fixed{refusing(t, code), good})
		if m := unpack(t, p.answer(context.Background(), guestA, ask(t, "a.example.", dnsmessage.TypeA, 0), false)); m.RCode != want || m.ID != 77 {
			t.Errorf("after %v: %v", code, m.RCode)
		}
	}
	p := New(fixed{refusing(t, dnsmessage.RCodeRefused)})
	p.admit(guestA)
	if m := unpack(t, p.answer(context.Background(), guestA, ask(t, "a.example.", dnsmessage.TypeA, 0), false)); m.RCode != dnsmessage.RCodeRefused || p.Failing(guestA) {
		t.Errorf("with no other server: %v", m.RCode)
	}
}

// The question a machine's watch asks, byte for byte as names-watch.sh
// sends it, is answered by hostd itself and remembered.
func TestTheProbeIsAnsweredHere(t *testing.T) {
	p := New(fixed{refusing(t, dnsmessage.RCodeRefused)})
	r := p.answer(context.Background(), guestA, []byte("\x72\x70\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00\x05hostd\x06repose\x00\x00\x10\x00\x03"), false)
	if len(r) < 7 || string(r[len(r)-len(ProbeAnswer):]) != ProbeAnswer {
		t.Fatalf("answer %q", r)
	}
	if p.Probed(guestA).IsZero() || !p.Probed(guestB).IsZero() {
		t.Fatal("the machine that asked is remembered, and no other")
	}
}

func TestNoServerSaysSo(t *testing.T) {
	p := New(fixed{netip.MustParseAddrPort("127.0.0.1:1")})
	p.admit(guestA)
	if m := unpack(t, p.answer(context.Background(), guestA, ask(t, "a.example.", dnsmessage.TypeA, 0), false)); m.RCode != dnsmessage.RCodeServerFailure {
		t.Fatalf("rcode %v", m.RCode)
	}
	if !p.Failing(guestA) || p.Failing(guestB) {
		t.Fatal("the machine that asked is failing, and no other")
	}
}

// What must never reach the customer's resolver in the host's name.
func TestRefusedByItself(t *testing.T) {
	p := New(fixed{server(t, 0)})
	for _, c := range []struct {
		msg  []byte
		want dnsmessage.RCode
	}{
		{ask(t, "corp.example.", dnsmessage.TypeSOA, 5), dnsmessage.RCodeNotImplemented}, // a dynamic update
		{ask(t, "corp.example.", dnsmessage.Type(252), 0), dnsmessage.RCodeRefused},      // a zone transfer
		{make([]byte, 12), dnsmessage.RCodeFormatError},                                  // no question
	} {
		if m := unpack(t, p.answer(context.Background(), guestA, c.msg, true)); m.RCode != c.want {
			t.Errorf("rcode %v, want %v", m.RCode, c.want)
		}
	}
	good := ask(t, "a.example.", dnsmessage.TypeA, 0)
	for _, b := range [][]byte{nil, good[:14], append([]byte{0, 1, 0x80}, good[3:]...)} {
		if r := p.answer(context.Background(), guestA, b, false); r != nil {
			t.Errorf("answered %x", b)
		}
	}
}

func TestAFloodSpendsItsOwnShare(t *testing.T) {
	p := New(fixed{server(t, 0)})
	now := time.Now()
	p.now = func() time.Time { return now }
	n := 0
	for range 5000 {
		if p.admit(guestA) {
			n++
		}
	}
	if n != guestInflight {
		t.Fatalf("one machine has %d questions waiting", n)
	}
	if !p.admit(guestB) {
		t.Fatal("another machine is refused")
	}
	for range n {
		p.release(guestA)
	}
	p.release(guestB)
	now = now.Add(2 * guestKeep)
	p.admit(guestB)
	if len(p.guests) != 1 {
		t.Fatalf("%d machines kept after they fell silent", len(p.guests))
	}
}

// `scutil --dns` on a Mac with a VPN that claims one domain (its layout,
// with addresses of the documentation ranges).
//
// The IPv6 server is link-local, with its interface: net.Dial needs both.
const scutilVPN = `DNS configuration

resolver #1
  search domain[0] : home.example
  nameserver[0] : 192.0.2.1
  nameserver[1] : fe80::1%en0
  if_index : 14 (en0)
  flags    : Request A records
  reach    : 0x00020002 (Reachable,Directly Reachable Address)

resolver #2
  domain   : corp.example
  nameserver[0] : 198.51.100.53
  port     : 5353
  flags    : Supplemental, Request A records
  order    : 101400

resolver #3
  domain   : local
  options  : mdns
  timeout  : 5
  order    : 300000

DNS configuration (for scoped queries)

resolver #1
  nameserver[0] : 203.0.113.1
  if_index : 14 (en0)
`

func TestMacSplitDNS(t *testing.T) {
	m := &MacConfig{Read: func() ([]byte, error) { return []byte(scutilVPN), nil }}
	for name, want := range map[string]string{
		"github.com": "192.0.2.1:53", "git.corp.example": "198.51.100.53:5353", "corp.example": "198.51.100.53:5353",
		"notcorp.example": "192.0.2.1:53", "printer.local": "192.0.2.1:53",
	} {
		if s := m.Servers(name); len(s) == 0 || s[0].String() != want {
			t.Errorf("%s asks %v, want %s", name, s, want)
		}
	}
	if s := m.Servers("github.com"); len(s) != 2 || s[1].String() != "[fe80::1%en0]:53" {
		t.Errorf("the default resolver's servers: %v", s)
	}
}

// A system that does not answer holds a bounded number of its calls, and
// one machine cannot take them all (a Mac, review of PR 202).
func TestASlowSystemHoldsFewCalls(t *testing.T) {
	p := New(fixed{})
	release := make(chan struct{})
	defer close(release)
	var calls atomic.Int32
	p.System = func(context.Context, string, bool) ([]netip.Addr, bool) { calls.Add(1); <-release; return nil, false }
	for range 100 {
		go p.askSystem(guestA, "a.example", false)
	}
	time.Sleep(100 * time.Millisecond)
	if n := calls.Load(); n != guestSystem {
		t.Fatalf("one machine holds %d calls", n)
	}
	go p.askSystem(guestB, "b.example", false)
	time.Sleep(50 * time.Millisecond)
	if n := calls.Load(); n != guestSystem+1 {
		t.Fatalf("another machine is refused: %d calls", n)
	}
}
