//go:build darwin

package workspace

import "golang.org/x/sys/unix"

func unixPeerUID(fd uintptr) (uint32, bool) {
	cred, err := unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	if err != nil {
		return 0, false
	}
	return cred.Uid, true
}
