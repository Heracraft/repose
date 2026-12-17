//go:build !linux

package sample

import "errors"

// stopStray is Linux-only (pidfd_open/pidfd_send_signal); non-Linux builds never run guestd.
func (s *strayWatcher) stopStray(_ int, _ uint64) error {
	return errors.ErrUnsupported
}
