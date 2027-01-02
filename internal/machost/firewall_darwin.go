//go:build darwin

package machost

import (
	"os/exec"
	"path/filepath"
)

// AllowFirewall adds the resolved hostd binary to macOS's Application Firewall
// allowlist (best-effort, silent when the firewall is off or unsupported) so
// headless Macs never stall on a GUI prompt when localedge binds :22220
// (DECISIONS I-3041).
func AllowFirewall(hostdPath string) {
	if hostdPath == "" {
		return
	}
	if resolved, err := filepath.EvalSymlinks(hostdPath); err == nil && resolved != "" {
		hostdPath = resolved
	}
	const fw = "/usr/libexec/ApplicationFirewall/socketfilterfw"
	_ = exec.Command(fw, "--add", hostdPath).Run()
	_ = exec.Command(fw, "--unblockapp", hostdPath).Run()
}
