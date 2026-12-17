package hostinfo

import "golang.org/x/sys/unix"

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
