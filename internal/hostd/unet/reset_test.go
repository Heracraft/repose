//go:build unix

package unet

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"
)

const gTap = "tap-aaaaaaaa"

// I-2681: a save that keeps the port keeps its connections, and a port
// that goes away ends them, so the guest never waits on silence.
func TestConnectionsAcrossASave(t *testing.T) {
	ctx := context.Background()
	for _, keep := range []bool{true, false} {
		in := newInternet(t)
		n := newTestNet(t, in, nil)
		g := newTestGuest(t, n, gTap, gA, ipA, macA, testGW)
		c, err := g.dial(ctx, "1.1.1.1:443")
		if err != nil {
			t.Fatal(err)
		}
		echoOnce(t, c, "before")
		if keep {
			n.Detach(gTap)
		} else {
			_ = n.DelGuestRules(ctx, gA, ipA, macA, gTap)
			_ = n.DelTap(ctx, gTap)
			_ = n.AddTap(ctx, gTap)
			_ = n.AddGuestRules(ctx, gA, ipA, macA, gTap)
		}
		hostEnd, guestEnd := dgramPair(t)
		n.Attach(gTap, hostEnd)
		g.rewire(guestEnd)
		if keep {
			echoOnce(t, c, "after")
			continue
		}
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		_, _ = c.Write([]byte("after")) // the answer is what counts
		_, err = c.Read(make([]byte, 8))
		var ne net.Error
		if err == nil || errors.Is(err, io.EOF) || (errors.As(err, &ne) && ne.Timeout()) {
			t.Fatalf("after the port went away: %v, want a reset", err)
		}
	}
}

// A reset crosses the splice as a reset, either way, and an end as an
// end: a cut transfer must not read as a whole one.
func TestResetStaysAReset(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	far := make(chan *net.TCPConn, 1)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			far <- c.(*net.TCPConn)
		}
	}()
	in := newInternet(t)
	n := newTestNet(t, in, nil)
	n.dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, l.Addr().String())
	}
	g := newTestGuest(t, n, gTap, gA, ipA, macA, testGW)
	open := func() (net.Conn, *net.TCPConn) {
		c, err := g.dial(context.Background(), "1.1.1.1:443")
		if err != nil {
			t.Fatal(err)
		}
		f := <-far
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		_ = f.SetDeadline(time.Now().Add(10 * time.Second))
		if _, err := f.Write([]byte("half")); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(c, make([]byte, 4)); err != nil {
			t.Fatal(err)
		}
		return c, f
	}
	c, f := open()
	_ = f.SetLinger(0)
	_ = f.Close()
	if _, err := c.Read(make([]byte, 1)); err == nil || errors.Is(err, io.EOF) {
		t.Fatalf("the guest read %v after a reset", err)
	}
	c, f = open()
	if _, err := f.Write([]byte("more")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond) // it waits unread in the guest, whose close is then a reset
	_ = c.Close()
	if _, err := f.Read(make([]byte, 1)); err == nil || errors.Is(err, io.EOF) {
		t.Fatalf("the far side read %v after the guest's reset", err)
	}
	// An end stays an end.
	c, f = open()
	_ = f.CloseWrite()
	if _, err := c.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("the guest read %v after an orderly end", err)
	}
}

// What a server sent while the guest was in a save arrives within keptRTO
// of the wake, however long the save was: TCP's own wait doubles each time.
func TestAStreamGoesOnSoonAfterALongSave(t *testing.T) {
	t.Parallel()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	n := newTestNet(t, newInternet(t), nil)
	n.dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, l.Addr().String())
	}
	g := newTestGuest(t, n, gTap, gA, ipA, macA, testGW)
	c, err := g.dial(context.Background(), "1.1.1.1:443")
	if err != nil {
		t.Fatal(err)
	}
	far, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	// Finish the 3-way handshake on hostd's side before the VM ends:
	// g.dial returns as soon as the guest queues its final ACK, and
	// closing g.conn before that frame crosses leaves hostd in SYN-RCVD,
	// whose handshake backoff is not capped by keptRTO.
	if _, err := c.Write([]byte("go")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(far, make([]byte, 2)); err != nil {
		t.Fatal(err)
	}
	_ = g.conn.Close() // the VM's process ends
	n.Detach(gTap)
	defer func() { _ = far.Close() }()
	go func() { // a stream of small writes, as a model's answer is
		for {
			if _, err := far.Write([]byte("late")); err != nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	}()
	time.Sleep(17 * time.Second) // the defaults send at 12.6 or 15 s, and next at 25.4 or 31
	hostEnd, guestEnd := dgramPair(t)
	n.Attach(gTap, hostEnd)
	g.rewire(guestEnd)
	_ = c.SetDeadline(time.Now().Add(keptRTO + 2*time.Second))
	if _, err := io.ReadFull(c, make([]byte, 4)); err != nil {
		t.Fatalf("%v after the wake", err)
	}
}
