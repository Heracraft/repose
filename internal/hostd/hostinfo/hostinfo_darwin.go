package hostinfo

import (
	"encoding/binary"
	"os/exec"
	"time"

	"golang.org/x/sys/unix"
)

// The host figures of a Mac (design 2, DECISIONS I-1664), from sysctl and
// vm_stat where Linux reads /proc.

// BootID returns kern.bootsessionuuid, new at every boot.
func BootID() (string, error) {
	return unix.Sysctl("kern.bootsessionuuid")
}

// BootTime returns kern.boottime.
func BootTime() (time.Time, error) {
	tv, err := unix.SysctlTimeval("kern.boottime")
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(tv.Sec, int64(tv.Usec)*1000).UTC(), nil
}

// MemInfo returns hw.memsize and what macOS can give without compressing
// or swapping: free, file-backed, purgeable and reusable pages. Inactive
// pages are not that: macOS files a VM's quiet memory under them, and
// counting them hid 1.7 GB of machines as free while the Mac swapped
// (DECISIONS I-2698).
func MemInfo() (total, avail uint64, err error) {
	total, err = unix.SysctlUint64("hw.memsize")
	if err != nil {
		return 0, 0, err
	}
	out, err := exec.Command("/usr/bin/vm_stat").Output()
	if err != nil {
		return total, 0, err
	}
	v, err := parseVMStat(out)
	if err != nil {
		return total, 0, err
	}
	avail = v.free + v.fileBacked + v.purgeable
	if n, err := unix.SysctlUint32("vm.page_reusable_count"); err == nil {
		avail += uint64(n) * v.page
	}
	return total, avail, nil
}

// MemPressure reads macOS's own memory pressure level
// (kern.memorystatus_vm_pressure_level: 1 normal, 2 warn, 4 critical), the
// bytes it has written to swap since it booted, and what all programs on
// the Mac hold, machines included, packed and swapped memory at its full
// size.
func MemPressure() (level int, swappedOut, held uint64, err error) {
	n, err := unix.SysctlUint32("kern.memorystatus_vm_pressure_level")
	if err != nil {
		return 0, 0, 0, err
	}
	out, err := exec.Command("/usr/bin/vm_stat").Output()
	if err != nil {
		return int(n), 0, 0, err
	}
	v, err := parseVMStat(out)
	return int(n), v.swapOuts, v.anonymous + v.packed, err
}

// Load1 reads vm.loadavg.
func Load1() float64 {
	b, err := unix.SysctlRaw("vm.loadavg")
	if err != nil || len(b) < 16 {
		return 0
	}
	// struct loadavg { fixpt_t ldavg[3]; long fscale; }: 32-bit fixed
	// point, then (padded) a 64-bit scale.
	l0 := binary.LittleEndian.Uint32(b[0:4])
	scale := binary.LittleEndian.Uint64(b[len(b)-8:])
	if scale == 0 {
		return 0
	}
	return float64(l0) / float64(scale)
}
