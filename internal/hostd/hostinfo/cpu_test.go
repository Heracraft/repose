package hostinfo

import (
	"os"
	"path/filepath"
	"testing"
)

const sampleCPUStat = `usage_usec 1234567
user_usec 900000
system_usec 334567
nr_periods 10
nr_throttled 2
throttled_usec 5000
`

func TestCgroupCPUUsageReadsUsageUsec(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "guests.slice", "guest@g-abc.service")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cpu.stat"), []byte(sampleCPUStat), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := cgroupCPUUsageFrom(root, "/guests.slice/guest@g-abc.service")
	if err != nil || got != 1234567 {
		t.Fatalf("usage = %d, %v; want 1234567", got, err)
	}
	if _, err := cgroupCPUUsageFrom(root, "guests.slice"); err == nil {
		t.Error("a relative cgroup path was accepted")
	}
	if _, err := cgroupCPUUsageFrom(root, "/../etc"); err == nil {
		t.Error("a path with .. was accepted")
	}
	if _, err := cgroupCPUUsageFrom(root, "/nosuch"); err == nil {
		t.Error("a missing cgroup read succeeded")
	}
	if _, err := cpuStatUsage([]byte("nr_periods 3\n")); err == nil {
		t.Error("a cpu.stat without usage_usec parsed")
	}
}

func TestSetCgroupCPUMaxWritesQuotaAndPeriod(t *testing.T) {
	root := t.TempDir()
	cg := "/guests.slice/guest@g-abc.service"
	if err := os.MkdirAll(filepath.Join(root, cg), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		milli uint64
		want  string
	}{
		{1000, "100000 100000"}, // one core: the small's base
		{2000, "200000 100000"}, // the large's base
		{6000, "600000 100000"}, // the large's ceiling
	} {
		if err := setCgroupCPUMaxIn(root, cg, tc.milli); err != nil {
			t.Fatalf("%d millicores: %v", tc.milli, err)
		}
		b, err := os.ReadFile(filepath.Join(root, cg, "cpu.max"))
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != tc.want {
			t.Errorf("%d millicores wrote %q; want %q", tc.milli, b, tc.want)
		}
	}
	if err := setCgroupCPUMaxIn(root, "relative", 1000); err == nil {
		t.Error("a relative cgroup path was accepted")
	}
}

// A guest allowed to burst has no cap; a capped one carries its quota as
// cpu.max.burst, so a spike spends what it saved instead of freezing the
// guest for the rest of the period (DECISIONS I-1798).
func TestSetCgroupCPUMaxUncapsAndCarriesOver(t *testing.T) {
	root := t.TempDir()
	cg := "/guests.slice/guest@g-abc.service"
	dir := filepath.Join(root, cg)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	// A kernel without cpu.max.burst: the cap is still written, and no
	// burst file is invented.
	if err := setCgroupCPUMaxIn(root, cg, 2000); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "cpu.max.burst")); err == nil {
		t.Fatal("a cpu.max.burst file was created where the kernel has none")
	}
	if err := os.WriteFile(filepath.Join(dir, "cpu.max.burst"), []byte("0"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := setCgroupCPUMaxIn(root, cg, 2000); err != nil {
		t.Fatal(err)
	}
	if got := read("cpu.max"); got != "200000 100000" {
		t.Errorf("cpu.max = %q; want 200000 100000", got)
	}
	if got := read("cpu.max.burst"); got != "200000" {
		t.Errorf("cpu.max.burst = %q; want the quota, 200000", got)
	}
	if err := setCgroupCPUMaxIn(root, cg, 0); err != nil {
		t.Fatal(err)
	}
	if got := read("cpu.max"); got != "max 100000" {
		t.Errorf("an uncapped guest wrote %q; want max 100000", got)
	}
	for _, tc := range []struct {
		in   string
		want uint64
	}{{"max 100000\n", 0}, {"200000 100000\n", 2000}, {"50000 100000", 500}, {"600000 100000", 6000}} {
		got, err := parseCPUMax([]byte(tc.in))
		if err != nil || got != tc.want {
			t.Errorf("parseCPUMax(%q) = %d, %v; want %d", tc.in, got, err, tc.want)
		}
	}
	for _, bad := range []string{"", "max", "abc 100000", "100000 0"} {
		if _, err := parseCPUMax([]byte(bad)); err == nil {
			t.Errorf("parseCPUMax(%q) parsed", bad)
		}
	}
	if got, err := cgroupCPUMaxFrom(root, cg); err != nil || got != 0 {
		t.Errorf("read back %d, %v; want 0 (max)", got, err)
	}
}
