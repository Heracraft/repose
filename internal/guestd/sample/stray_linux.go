//go:build linux

package sample

import (
	"time"

	"golang.org/x/sys/unix"
)

// stopStray sends SIGTERM through a pidfd and SIGKILL StrayTermGrace
// later. The pidfd is opened once and refers to that process for as long
// as it is held, so neither signal can reach a pid the kernel handed out
// again; the start time is checked as well, for the window between the
// walk and the open.
func (s *strayWatcher) stopStray(pid int, startTime uint64) error {
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return err
	}
	if st, ok := s.startTime(pid); !ok || st != startTime {
		return unix.Close(fd)
	}
	if err := unix.PidfdSendSignal(fd, unix.SIGTERM, nil, 0); err != nil {
		_ = unix.Close(fd)
		return err
	}
	go func() {
		defer unix.Close(fd) //nolint:errcheck // nothing to do with it
		time.Sleep(StrayTermGrace)
		// ESRCH when it is gone, which is the ordinary outcome.
		_ = unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0)
	}()
	return nil
}
