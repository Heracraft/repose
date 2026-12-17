//go:build !linux && !darwin

package relay

import "net"

func verifyUnixPeerPID(_ net.Conn, _ int) error {
	return errWorkspaceSocketMismatch
}
