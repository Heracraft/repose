//go:build !desktopd

package cli

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

// Council findings 10 and 12 (I-1522): status names the base and whether
// the machine is Ubuntu or NixOS and says when a newer base waits for a
// restart; ls does not (owner, 2026-12-07).
func TestStatusAndLsSayTheBase(t *testing.T) {
	pending := "2026.11.30"
	ubuntu := Project{ID: "p1", Slug: "app", State: "running", Class: "large", BaseVersion: "2026.11.22", GuestRuntime: "erofs", PendingBaseVersion: &pending, VolumeBytes: 40 << 30}
	stopped := Project{ID: "p3", Slug: "idle-app", State: "stopped", Class: "large", BaseVersion: "2026.11.22", GuestRuntime: "erofs", PendingBaseVersion: &pending, VolumeBytes: 40 << 30}
	legacy := Project{ID: "p2", Slug: "legacy", State: "running", Class: "large", BaseVersion: "2026.09.15", GuestRuntime: "nix", VolumeBytes: 40 << 30}

	var st bytes.Buffer
	writeStatus(&st, statusView{p: &ubuntu, now: time.Now()})
	got := st.String()
	for _, want := range []string{"  base 2026.11.30 is ready; app uses it at its next restart\n", "  base       2026.11.22, Ubuntu\n"} {
		if !strings.Contains(got, want) {
			t.Fatalf("status lacks %q:\n%s", want, got)
		}
	}
	st.Reset()
	writeStatus(&st, statusView{p: &stopped, now: time.Now()})
	if !strings.Contains(st.String(), "  base 2026.11.30 is ready; idle-app uses it at its next start\n") {
		t.Fatalf("stopped status:\n%s", st.String())
	}
	st.Reset()
	writeStatus(&st, statusView{p: &legacy, now: time.Now()})
	if !strings.Contains(st.String(), "2026.09.15, NixOS") || strings.Contains(st.String(), "is ready") {
		t.Fatalf("NixOS status:\n%s", st.String())
	}

	var ls bytes.Buffer
	writeProjectsTableHere(&ls, []Project{ubuntu, stopped, legacy}, "", nil)
	if strings.Contains(ls.String(), ": base ") {
		t.Fatalf("ls:\n%s", ls.String())
	}
}
