//go:build !darwin

package hostinfo

import "path/filepath"

func platformCPUModel() string {
	return cpuModelFromFile(filepath.Join(procRoot, "cpuinfo"))
}

func platformMacModel() string {
	return ""
}
