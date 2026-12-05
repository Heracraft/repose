package hostinfo

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// The burst controller's cgroup operations (DECISIONS I-1126, I-1798):
// the host's own CPU time, one guest unit's CPU time, and the cap it may
// use, written and read back.
// They are here rather than in internal/hostd/guest because every other
// read of /sys and /proc hostd does is here, and because a controller that
// takes them as function fields can be tested against a directory tree
// instead of a host.

// CPUPeriodUSec is the CFS period the cap is written against: systemd's
// own default, so a cap hostd writes and a CPUQuota systemd wrote are the
// same shape and a daemon reload that re-asserts the unit's property puts
// the guest back at its base rather than somewhere unreadable. The period
// is what bounds how long a throttled guest stalls, and the figure to
// shorten it is one of the measurements the gate is still waiting for
// (proposals/2026-11-10-burst-cores.md §6.2 c).
const CPUPeriodUSec = 100_000

// CgroupCPUUsage returns the cumulative CPU time, in microseconds, of a
// cgroup as systemd's ControlGroup property names it
// ("/guests.slice/guest@g-x.service"), from its cpu.stat usage_usec. The
// root cgroup is "/", whose figure is every process on the host: guests,
// virtiofsd, host builds, WireGuard and hostd. That is the quantity the
// typing latency depends on, so it is the one the gate is set against.
func CgroupCPUUsage(cgroup string) (uint64, error) {
	return cgroupCPUUsageFrom(cgroupRoot, cgroup)
}

func cgroupCPUUsageFrom(root, cgroup string) (uint64, error) {
	dir, err := cgroupDir(root, cgroup)
	if err != nil {
		return 0, err
	}
	b, err := os.ReadFile(filepath.Join(dir, "cpu.stat"))
	if err != nil {
		return 0, err
	}
	return cpuStatUsage(b)
}

// cpuStatUsage parses the usage_usec line of a cgroup v2 cpu.stat.
func cpuStatUsage(data []byte) (uint64, error) {
	for _, line := range bytes.Split(data, []byte("\n")) {
		f := bytes.Fields(line)
		if len(f) == 2 && string(f[0]) == "usage_usec" {
			return strconv.ParseUint(string(f[1]), 10, 64)
		}
	}
	return 0, fmt.Errorf("hostinfo: no usage_usec in cpu.stat")
}

// SetCgroupCPUMax writes a cgroup's cpu.max: the CPU time, in
// microseconds, its tasks may use in each CPUPeriodUSec. millicores is
// thousandths of one core, so 2000 is two cores; 0 writes "max", no cap
// at all, which is how a guest allowed to burst runs (DECISIONS I-1798).
//
// A cap also gets cpu.max.burst equal to its quota, so a guest that used
// less than its share in one period may spend the rest in the next
// instead of freezing for the remainder of a 100 ms period the moment its
// vCPUs run together. The long-run average stays at the quota; the
// kernel enforces that. cpu.max.burst is cleared before the cap is
// lowered, because the kernel refuses a quota smaller than the burst
// already set, and a kernel without the file (before 5.14) still gets
// the cap.
//
// The cap is written straight to the cgroup rather than set as a runtime
// CPUQuota over systemd's D-Bus. A daemon reload re-asserts the unit's own
// CPUQuota, the base, and hostd's controller reads cpu.max back every
// tick and puts the guest where it belongs (DECISIONS I-1798).
func SetCgroupCPUMax(cgroup string, millicores uint64) error {
	return setCgroupCPUMaxIn(cgroupRoot, cgroup, millicores)
}

func setCgroupCPUMaxIn(root, cgroup string, millicores uint64) error {
	dir, err := cgroupDir(root, cgroup)
	if err != nil {
		return err
	}
	if millicores == 0 {
		return os.WriteFile(filepath.Join(dir, "cpu.max"), []byte(fmt.Sprintf("max %d", CPUPeriodUSec)), 0o644)
	}
	quota := millicores * CPUPeriodUSec / 1000
	burst := filepath.Join(dir, "cpu.max.burst")
	_, serr := os.Stat(burst)
	hasBurst := serr == nil
	if serr != nil && !errors.Is(serr, fs.ErrNotExist) {
		return serr
	}
	if hasBurst {
		if err := os.WriteFile(burst, []byte("0"), 0o644); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "cpu.max"), []byte(fmt.Sprintf("%d %d", quota, CPUPeriodUSec)), 0o644); err != nil {
		return err
	}
	if hasBurst {
		return os.WriteFile(burst, []byte(strconv.FormatUint(quota, 10)), 0o644)
	}
	return nil
}

// CgroupCPUMax reads a cgroup's cpu.max back as thousandths of a core,
// 0 for "max". The controller compares it with what the guest should
// have, so a cap a daemon reload put back is noticed at the next tick
// rather than trusted from hostd's own memory.
func CgroupCPUMax(cgroup string) (uint64, error) {
	return cgroupCPUMaxFrom(cgroupRoot, cgroup)
}

func cgroupCPUMaxFrom(root, cgroup string) (uint64, error) {
	dir, err := cgroupDir(root, cgroup)
	if err != nil {
		return 0, err
	}
	b, err := os.ReadFile(filepath.Join(dir, "cpu.max"))
	if err != nil {
		return 0, err
	}
	return parseCPUMax(b)
}

// parseCPUMax turns "200000 100000" into 2000 and "max 100000" into 0.
func parseCPUMax(b []byte) (uint64, error) {
	f := bytes.Fields(b)
	if len(f) != 2 {
		return 0, fmt.Errorf("hostinfo: cpu.max %q is not two fields", strings.TrimSpace(string(b)))
	}
	if string(f[0]) == "max" {
		return 0, nil
	}
	quota, err := strconv.ParseUint(string(f[0]), 10, 64)
	if err != nil {
		return 0, err
	}
	period, err := strconv.ParseUint(string(f[1]), 10, 64)
	if err != nil || period == 0 {
		return 0, fmt.Errorf("hostinfo: cpu.max period %q", f[1])
	}
	return quota * 1000 / period, nil
}

// cgroupDir joins a cgroup path under the hierarchy root, refusing
// anything that is not an absolute path inside it.
func cgroupDir(root, cgroup string) (string, error) {
	if !strings.HasPrefix(cgroup, "/") || strings.Contains(cgroup, "..") {
		return "", fmt.Errorf("hostinfo: cgroup %q is not an absolute path", cgroup)
	}
	return filepath.Join(root, cgroup), nil
}
