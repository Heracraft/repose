package hostinfo

import (
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

func platformCPUModel() string {
	v, err := unix.Sysctl("machdep.cpu.brand_string")
	if err != nil {
		return ""
	}
	return v
}

func platformMacModel() string {
	v, err := unix.Sysctl("hw.model")
	if err != nil {
		return ""
	}
	return v
}

// MacOSMajorVersion returns the host's macOS major version (e.g. 15, 27)
// from kern.osproductversion, or 0 when unavailable (DECISIONS I-2808).
func MacOSMajorVersion() int {
	v, err := unix.Sysctl("kern.osproductversion")
	if err != nil {
		return 0
	}
	major, _, _ := strings.Cut(strings.TrimSpace(v), ".")
	n, err := strconv.Atoi(major)
	if err != nil {
		return 0
	}
	return n
}
