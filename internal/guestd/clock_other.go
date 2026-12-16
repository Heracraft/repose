//go:build !linux

package guestd

import "errors"

func setSystemClock(int64) error {
	return errors.New("clock step is only supported on linux")
}
