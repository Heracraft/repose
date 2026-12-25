//go:build linux

package console

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// serialThread is the thread of Cloud Hypervisor that serves the console
// socket.
const serialThread = "serial-manager"

// readerGone reports whether the hypervisor pid lost the thread that serves
// its console socket (I-2713). A hypervisor that just starts has none yet
// either.
func readerGone(pid int) bool {
	comms, err := filepath.Glob(fmt.Sprintf("/proc/%d/task/*/comm", pid))
	if err != nil || len(comms) == 0 {
		return false
	}
	for _, c := range comms {
		b, err := os.ReadFile(c)
		if err != nil || strings.TrimSpace(string(b)) == serialThread {
			return false // an error: the process or a thread is on its way out
		}
	}
	return true
}
