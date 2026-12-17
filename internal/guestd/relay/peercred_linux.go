//go:build linux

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
	var peerPID int32
	var credErr error
	if ctrlErr := raw.Control(func(fd uintptr) {
		var cred *unix.Ucred
		cred, credErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if credErr == nil && cred != nil {
			peerPID = cred.Pid
		}
	}); ctrlErr != nil || credErr != nil || int(peerPID) != expectedPID {
		return errWorkspaceSocketMismatch
	}
	return nil
}
