//go:build !linux

package console

import (
	"context"
	"log/slog"
	"net"

	"github.com/heracraft/repose/internal/hostd/shell"
)

// Store is a Linux host's; a Mac's launcher reads its machine's console
// itself and outlives any reader (cmd/repose-vm).
type Store struct{}

func (s *Store) Take(string) *net.UnixConn { return nil }
func (s *Store) drop(string)               {}
func (s *Store) left() []string            { return nil }

func (s *Store) dial(_, path string) (*net.UnixConn, error) {
	return net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
}

func peerPID(*net.UnixConn) int { return 0 }

func readerGone(int) bool { return false }

// OpenStore has nothing to open here.
func OpenStore(context.Context, shell.Runner, *slog.Logger) *Store { return nil }
