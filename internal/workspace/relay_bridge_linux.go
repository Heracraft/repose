//go:build linux

package workspace

import "golang.org/x/sys/unix"

func unixPeerUID(fd uintptr) (uint32, bool) {
	cred, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	if err != nil {
		return 0, false
	}
	return cred.Uid, true
}
