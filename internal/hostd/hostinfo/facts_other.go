//go:build !darwin

package hostinfo

import "path/filepath"

func platformCPUModel() string {
	return cpuModelFromFile(filepath.Join(procRoot, "cpuinfo"))
}

func platformMacModel() string {
	return ""
}

// MacOSMajorVersion returns 0 on non-macOS hosts.
func MacOSMajorVersion() int { return 0 }
