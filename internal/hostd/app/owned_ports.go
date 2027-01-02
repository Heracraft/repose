package app

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"

	hnet "github.com/heracraft/repose/internal/hostd/net"
)

// guestSSHDialer is the optional hnet.Net method implemented by *unet.Net on
// macOS so localedge and layerSSH can reach guests through hostd's userspace
// switch instead of the host kernel's routing table.
type guestSSHDialer interface {
	DialGuestSSH(context.Context, string) (net.Conn, error)
}

// ownedPorts gives each switch port socket a root hostd binds to the
// user its VM runs as (DECISIONS I-1664): a 0755 root socket refuses the
// launcher's datagrams, which left every NIC dead (lab Mac, 16:06Z).
type ownedPorts struct {
	hnet.Net
	dir   string
	chown func(string) error
}

// ownedPortsDialer preserves guestSSHDialer when the wrapped network provides
// DialGuestSSH, without falsely satisfying it for networks that do not
// (DECISIONS I-3057).
type ownedPortsDialer struct {
	ownedPorts
	dialer guestSSHDialer
}

func (p ownedPortsDialer) DialGuestSSH(ctx context.Context, ip string) (net.Conn, error) {
	return p.dialer.DialGuestSSH(ctx, ip)
}

func wireLocalEdgeDialer(set func(func(context.Context, string) (net.Conn, error)), n hnet.Net) bool {
	if dg, ok := n.(guestSSHDialer); ok {
		set(dg.DialGuestSSH)
		return true
	}
	return false
}

func wrapOwnedPorts(base hnet.Net, dir string, chown func(string) error) hnet.Net {
	p := ownedPorts{Net: base, dir: dir, chown: chown}
	if d, ok := base.(guestSSHDialer); ok {
		return ownedPortsDialer{ownedPorts: p, dialer: d}
	}
	return p
}

// The switch binds a port the first time any of these names it (a start,
// or a reconcile under a running VM): each hands its socket to the user.
func (p ownedPorts) AddTap(ctx context.Context, tap string) error {
	if err := p.Net.AddTap(ctx, tap); err != nil {
		return err
	}
	return p.own(tap)
}

func (p ownedPorts) AddGuestRules(ctx context.Context, guestID, ip, mac, tap string) error {
	if err := p.Net.AddGuestRules(ctx, guestID, ip, mac, tap); err != nil {
		return err
	}
	return p.own(tap)
}

func (p ownedPorts) Shape(ctx context.Context, tap string, up, down int) error {
	if err := p.Net.Shape(ctx, tap, up, down); err != nil {
		return err
	}
	return p.own(tap)
}

func (p ownedPorts) own(tap string) error {
	if p.chown == nil {
		return nil
	}
	err := p.chown(filepath.Join(p.dir, tap+".sock"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// Detach passes the rest-by-save's detach through to the switch.
func (p ownedPorts) Detach(tap string) {
	if d, ok := p.Net.(interface{ Detach(tap string) }); ok {
		d.Detach(tap)
	}
}
