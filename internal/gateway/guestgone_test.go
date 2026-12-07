package gateway

import (
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// silentProxy forwards TCP to target until silence is set, then drops
// every byte both ways and keeps the connections open: a guest whose VM
// stopped under a session sends no reset and no answer.
type silentProxy struct {
	addr    string
	silence atomic.Bool
}

func newSilentProxy(t *testing.T, target string) *silentProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	p := &silentProxy{addr: ln.Addr().String()}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			g, err := net.Dial("tcp", target)
			if err != nil {
				_ = c.Close()
				continue
			}
			t.Cleanup(func() { _ = c.Close(); _ = g.Close() })
			go func() { _, _ = io.Copy(dropWriter{g, &p.silence}, c) }()
			go func() { _, _ = io.Copy(dropWriter{c, &p.silence}, g) }()
		}
	}()
	return p
}

type dropWriter struct {
	w       io.Writer
	silence *atomic.Bool
}

func (d dropWriter) Write(b []byte) (int, error) {
	if d.silence.Load() {
		return len(b), nil
	}
	return d.w.Write(b)
}

// holdProxy forwards TCP to target, and while held it forwards nothing
// and loses nothing: a guest thrashing in swap or held by its cpu.max
// answers late, and every byte arrives once it runs again.
type holdProxy struct {
	addr string
	mu   sync.RWMutex
}

func newHoldProxy(t *testing.T, target string) *holdProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	p := &holdProxy{addr: ln.Addr().String()}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			g, err := net.Dial("tcp", target)
			if err != nil {
				_ = c.Close()
				continue
			}
			t.Cleanup(func() { _ = c.Close(); _ = g.Close() })
			go func() { _, _ = io.Copy(holdWriter{g, p}, c) }()
			go func() { _, _ = io.Copy(holdWriter{c, p}, g) }()
		}
	}()
	return p
}

type holdWriter struct {
	w io.Writer
	p *holdProxy
}

func (h holdWriter) Write(b []byte) (int, error) {
	h.p.mu.RLock()
	defer h.p.mu.RUnlock()
	return h.w.Write(b)
}

// execCat opens a session running `cat` on the guest through the gateway.
func execCat(t *testing.T, h *harness) ssh.Channel {
	t.Helper()
	_, key := genKey(t)
	c, _, err := h.dial(h.login, h.userCert(t, key, []string{h.project.ID}, time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	ch, reqs, err := c.OpenChannel("session", nil)
	if err != nil {
		t.Fatal(err)
	}
	go ssh.DiscardRequests(reqs)
	if ok, err := ch.SendRequest("exec", true, ssh.Marshal(struct{ Command string }{"cat"})); err != nil || !ok {
		t.Fatalf("exec: %v %v", ok, err)
	}
	return ch
}

// ENG-419 (DECISIONS I-2026): a machine stopped under an open `repose
// exec` (the out-of-memory rule on a host of the user's own) sends no
// reset, and the relay waited three intervals, about two minutes at the
// default. While the guest's answer is late the gateway asks the api,
// and a machine that no longer runs ends the session within about one
// interval.
func TestRelayEndsWhenTheGuestGoesSilentAndTheMachineStopped(t *testing.T) {
	const every = 300 * time.Millisecond
	h := newHarness(t, harnessOpts{keepalive: every})
	proxy := newSilentProxy(t, h.guest.addr())
	h.route(h.project.GuestIP, proxy.addr)
	ch := execCat(t, h)
	time.Sleep(2 * every) // a few answered pings first
	proxy.silence.Store(true)
	h.api.SetState(h.project.ID, "stopped")
	silent := time.Now()
	done := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, ch); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the session never ended after the machine stopped")
	}
	// The silence limit alone is 3 intervals; the api's word ends it at
	// the second late check, about 2/3 of one.
	if took := time.Since(silent); took > every*3/2 {
		t.Fatalf("the session ended %v after the machine stopped, want under %v", took, every*3/2)
	} else {
		t.Logf("ended %v after the machine stopped (interval %v)", took, every)
	}
}

// The day-2 review of ENG-419: a guest that answers late while its
// machine runs (swap, cpu.max) keeps its session for the whole silence
// limit, three intervals, as before ENG-419; and a guest that never
// answers again still ends the session at that limit.
func TestRelayKeepsASlowGuestWhoseMachineRuns(t *testing.T) {
	const every = 300 * time.Millisecond
	h := newHarness(t, harnessOpts{keepalive: every})
	proxy := newHoldProxy(t, h.guest.addr())
	h.route(h.project.GuestIP, proxy.addr)
	ch := execCat(t, h)
	time.Sleep(2 * every)
	proxy.mu.Lock() // the guest stops answering; the api says it runs
	time.Sleep(2 * every)
	proxy.mu.Unlock()
	if _, err := ch.Write([]byte("still here\n")); err != nil {
		t.Fatalf("write after a slow guest: %v", err)
	}
	buf := make([]byte, len("still here\n"))
	got := make(chan error, 1)
	go func() { _, err := io.ReadFull(ch, buf); got <- err }()
	select {
	case err := <-got:
		if err != nil {
			t.Fatalf("a slow guest whose machine runs lost its session: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no echo after the guest answered again")
	}

	// Silent for good with the machine running: the limit still ends it.
	proxy.mu.Lock()
	t.Cleanup(proxy.mu.Unlock)
	silent := time.Now()
	done := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, ch); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the session never ended after the guest went silent for good")
	}
	if took := time.Since(silent); took < 2*every {
		t.Fatalf("a running machine's silent guest was dropped after %v, want the 3-interval limit", took)
	}
}
