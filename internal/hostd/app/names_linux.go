package app

import (
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/heracraft/repose/internal/hostd/hostdns"
)

func newHostNames() *hostdns.Proxy {
	return hostdns.New(&hostdns.ResolvConf{Path: "/etc/resolv.conf"})
}

// onlyOn binds a socket to one network device: what arrives anywhere else
// never reaches it, whatever the host's firewall lets through.
func onlyOn(device string) func(string, string, syscall.RawConn) error {
	return func(_, _ string, c syscall.RawConn) error {
		var serr error
		if err := c.Control(func(fd uintptr) { serr = unix.BindToDevice(int(fd), device) }); err != nil {
			return err
		}
		return serr
	}
}
