package sample

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDevServicesOutliveAnOOMKill: a system service that runs as dev and
// can hold an agent, or work an agent started, sets OOMPolicy=continue.
// systemd's default stops the whole service when the kernel kills any one
// process in it (DECISIONS I-733). A new service has to set it or be named
// in fixedPrograms.
func TestDevServicesOutliveAnOOMKill(t *testing.T) {
	const units = "../../../images/guest/rootfs/etc/systemd/system"
	if _, err := os.Stat(units); os.IsNotExist(err) {
		t.Skipf("%s is not in this source tree", units)
	}
	// The desktop's own programs: none of them starts anything of dev's.
	fixedPrograms := map[string]bool{
		"repose-novnc.service":     true,
		"repose-openbox.service":   true,
		"repose-vncconfig.service": true,
		"repose-xvnc.service":      true,
	}
	files, err := filepath.Glob(filepath.Join(units, "*.service"))
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		set := map[string]bool{}
		for _, line := range strings.Split(string(b), "\n") {
			set[strings.TrimSpace(line)] = true
		}
		name := filepath.Base(f)
		if !set["User=dev"] || set["Type=oneshot"] || fixedPrograms[name] {
			continue
		}
		checked++
		if !set["OOMPolicy=continue"] {
			t.Errorf("%s runs as dev without OOMPolicy=continue: one process killed for memory stops all of it", name)
		}
	}
	if checked == 0 {
		t.Fatalf("no service in %s was checked", units)
	}
}
