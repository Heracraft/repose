//go:build darwin

package relay

import (
	"net"

	"golang.org/x/sys/unix"
)

func verifyUnixPeerPID(conn net.Conn, expectedPID int) error {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return errWorkspaceSocketMismatch
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return errWorkspaceSocketMismatch
	}
	var peerPID int
	var credErr error
	if ctrlErr := raw.Control(func(fd uintptr) {
		peerPID, credErr = unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID)
	}); ctrlErr != nil || credErr != nil || peerPID != expectedPID {
		return errWorkspaceSocketMismatch
	}
	return nil
}
