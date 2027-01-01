//go:build !unix

package voice

import (
	"context"
	"errors"
)

func defaultDiskFree(string) (uint64, uint64, error) {
	return 0, 0, errors.New("disk free unsupported on this platform")
}

func defaultStartProcess(context.Context, string, []string, int, int) (Process, error) {
	return nil, errors.New("host voice sidecar unsupported on this platform")
}
