//go:build linux

package guestd

import "golang.org/x/sys/unix"

func setSystemClock(unixNs int64) error {
	ts := unix.NsecToTimespec(unixNs)
	return unix.ClockSettime(unix.CLOCK_REALTIME, &ts)
}
