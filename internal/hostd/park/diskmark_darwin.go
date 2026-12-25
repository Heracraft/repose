package park

import "errors"

// DiskMark is Linux's: a Mac's guest disk is a file, whose writes nobody
// counts.
func DiskMark(string) (string, error) { return "", errors.New("no disk mark on macOS") }
