package park

import (
	"fmt"
	"os"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// DiskMark is what the kernel has counted of writes and discards on a
// block device since the device was made, with the device's own number and
// the boot: two equal marks mean that nothing was written in between.
// Fingerprint cannot say that of a disk a guest had mounted, since ext4
// writes its superblock seldom.
func DiskMark(dev string) (string, error) {
	fi, err := os.Stat(dev)
	if err != nil {
		return "", err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || fi.Mode()&os.ModeDevice == 0 {
		return "", fmt.Errorf("%s is no block device", dev)
	}
	dir := fmt.Sprintf("/sys/dev/block/%d:%d/", unix.Major(st.Rdev), unix.Minor(st.Rdev))
	read := func(p string) string {
		b, rerr := os.ReadFile(p)
		if rerr != nil && err == nil {
			err = rerr
		}
		return strings.TrimSpace(string(b))
	}
	boot, seq, stat := read("/proc/sys/kernel/random/boot_id"), read(dir+"diskseq"), strings.Fields(read(dir+"stat"))
	if err != nil {
		return "", err
	}
	if len(stat) < 14 {
		return "", fmt.Errorf("%s: %d counters", dev, len(stat))
	}
	// Documentation/block/stat.rst: stat[8] is I/Os currently in flight.
	// Refuse to stamp or match while an I/O is in flight whose write counter
	// may not have ticked yet.
	if stat[8] != "0" {
		return "", fmt.Errorf("%s: %s I/Os in flight", dev, stat[8])
	}
	// Documentation/block/stat.rst: writes, sectors written, discards,
	// sectors discarded.
	return strings.Join([]string{boot, seq, stat[4], stat[6], stat[11], stat[13]}, " "), nil
}
