package app

import (
	"os"
	"path/filepath"
	"runtime"
)

// defaultLinuxUpdateStateDir is where ops/install-host-x86.sh (owned and
// --fleet) and repose-hostd-update keep updater state (DECISIONS I-2063,
// I-2595).
const defaultLinuxUpdateStateDir = "/var/lib/repose/hostd-update"

// updateStateDirExists is replaced in unit tests so they need not create
// /var/lib/repose/hostd-update on the build machine.
var updateStateDirExists = func(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

func init() {
	updateStateDirFunc = fleetAwareUpdateStateDir
}

// fleetAwareUpdateStateDir resolves repose-hostd-update's state directory for
// both owned hosts and unified --fleet Ubuntu hosts (DECISIONS I-2595):
//   - an explicit --update-state flag always wins;
//   - an owned host uses its platform default (<state>/../update on darwin,
//     /var/lib/repose/hostd-update on Linux);
//   - a Linux fleet host enables the updater when /var/lib/repose/hostd-update
//     exists (created by ops/install-host-x86.sh --fleet). NixOS fleet hosts
//     never create that directory and stay outside the rollout channel.
func fleetAwareUpdateStateDir(o Options) string {
	if o.UpdateStateDir != "" {
		return o.UpdateStateDir
	}
	if o.OwnedHost {
		if runtime.GOOS == "darwin" {
			return filepath.Join(filepath.Dir(o.StateDir), "update")
		}
		return defaultLinuxUpdateStateDir
	}
	if runtime.GOOS == "linux" && updateStateDirExists(defaultLinuxUpdateStateDir) {
		return defaultLinuxUpdateStateDir
	}
	return ""
}
