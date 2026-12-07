package cli

import (
	"os/exec"
	"syscall"
)

// setParentDeathSignal ends the forward's ssh with the forward process,
// whatever ends it, so a killed forward leaves no ssh holding a private
// port.
func setParentDeathSignal(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
}
