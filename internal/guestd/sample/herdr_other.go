//go:build !linux

package sample

import "net"

// peerUID is Linux-only (SO_PEERCRED); non-Linux builds never run guestd.
func peerUID(_ net.Conn) (int, bool) {
	return 0, false
}
