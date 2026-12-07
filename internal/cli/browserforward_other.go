//go:build !linux

package cli

import "os/exec"

// setParentDeathSignal has no equivalent off Linux: the forward ends its
// ssh itself on every exit it gets to run code for.
func setParentDeathSignal(cmd *exec.Cmd) {}
