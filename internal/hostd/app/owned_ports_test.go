package app

import (
	"context"
	"net"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/heracraft/repose/internal/hostd/localedge"
	hnet "github.com/heracraft/repose/internal/hostd/net"
	"github.com/heracraft/repose/internal/hostd/unet"
)

// Compile-time guard: *unet.Net satisfies the optional interfaces forwarded
// by wrapOwnedPorts.
var (
	_ guestSSHDialer             = (*unet.Net)(nil)
	_ interface{ Detach(string) } = (*unet.Net)(nil)
)

type stubDialDetachNet struct {
	*hnet.Fake
	dialedIP  string
	dialConn  net.Conn
	dialErr   error
	detached  []string
}

func (s *stubDialDetachNet) DialGuestSSH(_ context.Context, ip string) (net.Conn, error) {
	s.dialedIP = ip
	return s.dialConn, s.dialErr
}

func (s *stubDialDetachNet) Detach(tap string) {
	s.detached = append(s.detached, tap)
}

type plainNetOnly struct {
	hnet.Net
}

func TestOwnedPortsForwardsDialGuestSSHAndDetach(t *testing.T) {
	base := &stubDialDetachNet{Fake: hnet.NewFake()}
	c1, c2 := net.Pipe()
	defer func() { _ = c1.Close() }()
	defer func() { _ = c2.Close() }()
	base.dialConn = c1

	dir := t.TempDir()
	var chowned []string
	wrapped := wrapOwnedPorts(base, dir, func(p string) error {
		chowned = append(chowned, p)
		return nil
	})

	ctx := context.Background()
	if err := wrapped.AddTap(ctx, "tap-1"); err != nil {
		t.Fatalf("AddTap: %v", err)
	}
	if err := wrapped.AddGuestRules(ctx, "g-1", "10.64.16.2", "02:00:00:00:00:02", "tap-1"); err != nil {
		t.Fatalf("AddGuestRules: %v", err)
	}
	if err := wrapped.Shape(ctx, "tap-1", 100, 100); err != nil {
		t.Fatalf("Shape: %v", err)
	}
	wantSock := filepath.Join(dir, "tap-1.sock")
	if !reflect.DeepEqual(chowned, []string{wantSock, wantSock, wantSock}) {
		t.Fatalf("chown paths = %v, want 3x %s", chowned, wantSock)
	}

	dg, ok := wrapped.(interface {
		DialGuestSSH(context.Context, string) (net.Conn, error)
	})
	if !ok {
		t.Fatalf("wrapped net (%T) does not satisfy DialGuestSSH", wrapped)
	}
	got, err := dg.DialGuestSSH(ctx, "10.64.16.2")
	if err != nil {
		t.Fatalf("DialGuestSSH: %v", err)
	}
	if got != c1 || base.dialedIP != "10.64.16.2" {
		t.Fatalf("DialGuestSSH got (%v, ip=%q), want (%v, 10.64.16.2)", got, base.dialedIP, c1)
	}

	dt, ok := wrapped.(interface{ Detach(tap string) })
	if !ok {
		t.Fatalf("wrapped net (%T) does not satisfy Detach", wrapped)
	}
	dt.Detach("tap-1")
	if !reflect.DeepEqual(base.detached, []string{"tap-1"}) {
		t.Fatalf("detached = %v, want [tap-1]", base.detached)
	}
}

func TestOwnedPortsDoesNotFalselySatisfyDialGuestSSH(t *testing.T) {
	// plainNetOnly intentionally does not expose DialGuestSSH.
	base := plainNetOnly{Net: hnet.NewFake()}
	wrapped := wrapOwnedPorts(base, t.TempDir(), nil)

	if _, ok := wrapped.(guestSSHDialer); ok {
		t.Fatalf("wrapped net (%T) falsely satisfies DialGuestSSH when base does not", wrapped)
	}
	if wireLocalEdgeDialer(func(func(context.Context, string) (net.Conn, error)) {
		t.Fatal("SetDialGuest should not be called when base net lacks DialGuestSSH")
	}, wrapped) {
		t.Fatal("wireLocalEdgeDialer returned true for net without DialGuestSSH")
	}
}

func TestWireLocalEdgeDialerWithOwnedPorts(t *testing.T) {
	base := &stubDialDetachNet{Fake: hnet.NewFake()}
	c1, c2 := net.Pipe()
	defer func() { _ = c1.Close() }()
	defer func() { _ = c2.Close() }()
	base.dialConn = c1

	wrapped := wrapOwnedPorts(base, t.TempDir(), nil)

	le, err := localedge.New(localedge.Options{
		Port:     2222,
		StateDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("localedge.New: %v", err)
	}

	var installed func(context.Context, string) (net.Conn, error)
	if !wireLocalEdgeDialer(func(fn func(context.Context, string) (net.Conn, error)) {
		installed = fn
		le.SetDialGuest(fn)
	}, wrapped) {
		t.Fatal("wireLocalEdgeDialer returned false for ownedPorts-wrapped dialer")
	}
	if installed == nil {
		t.Fatal("SetDialGuest received nil dialer")
	}
	conn, err := installed(context.Background(), "10.64.16.2")
	if err != nil {
		t.Fatalf("installed dialer error: %v", err)
	}
	if conn != c1 || base.dialedIP != "10.64.16.2" {
		t.Fatalf("installed dialer got (%v, ip=%q), want (%v, 10.64.16.2)", conn, base.dialedIP, c1)
	}
}
