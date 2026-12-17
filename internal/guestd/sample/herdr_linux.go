//go:build linux

package sample

import (
	"net"

	"golang.org/x/sys/unix"
)

// peerUID reads SO_PEERCRED's uid.
func peerUID(c net.Conn) (int, bool) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return 0, false
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return 0, false
	}
	uid, got := 0, false
	_ = raw.Control(func(fd uintptr) {
		cred, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if err == nil {
			uid, got = int(cred.Uid), true
		}
	})
	return uid, got
}
