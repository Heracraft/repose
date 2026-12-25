package app

import (
	"context"
	"net"
	"net/netip"
	"os/exec"
	"syscall"
	"time"

	"github.com/heracraft/repose/internal/hostd/hostdns"
)

func newHostNames() *hostdns.Proxy {
	p := hostdns.New(&hostdns.MacConfig{Keep: 2 * time.Second, Read: func() ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		return exec.CommandContext(ctx, "/usr/sbin/scutil", "--dns").Output()
	}})
	// Go asks macOS itself for an address here (getaddrinfo, with no cgo),
	// which knows encrypted DNS profiles and DNS apps.
	p.System = func(ctx context.Context, name string, v6 bool) ([]netip.Addr, bool) {
		network := "ip4"
		if v6 {
			network = "ip6"
		}
		addrs, err := net.DefaultResolver.LookupNetIP(ctx, network, name)
		return addrs, err == nil // "not found" is also what an offline Mac says
	}
	return p
}

// onlyOn is Linux's: a Mac opens no socket for the machines' lookups.
func onlyOn(string) func(string, string, syscall.RawConn) error { return nil }
