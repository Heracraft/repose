package main

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// harden keeps the seed out of a core file and out of another process's
// reach (proposal §4.3, F22): no core dumps, and the process not
// dumpable, which also stops a ptrace attach by the same user. The
// Coolify resource sets the same limit and no swap
// (ops/coolify/connector-proxy.env.example); this holds when the
// resource does not.
func harden() {
	if err := unix.Setrlimit(unix.RLIMIT_CORE, &unix.Rlimit{Cur: 0, Max: 0}); err != nil {
		fmt.Fprintln(os.Stderr, "connector-proxy: core limit not set:", err)
	}
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		fmt.Fprintln(os.Stderr, "connector-proxy: not made undumpable:", err)
	}
}
