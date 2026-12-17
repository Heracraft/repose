package guest

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// An owned host reports its version, its updater's last install and the
// owner's hold in Hello, and SetUpdateHold writes the hold where
// repose-hostd-update reads it (DECISIONS I-2065, I-2066).
func TestOwnedHostReportsUpdatesAndTakesAHold(t *testing.T) {
	dir := t.TempDir()
	h := newHarness(t, func(c *Config) {
		c.Owned, c.UpdateStateDir, c.Version = true, dir, "2026.12.2"
	})
	if err := os.WriteFile(filepath.Join(dir, UpdateResultFile), []byte(`{"outcome":"rolled_back","version":"2026.12.3","from":"2026.12.2","at":1796680000}`), 0o600); err != nil {
		t.Fatal(err)
	}
	hello := h.m.Hello()
	if hello.HostdVersion != "2026.12.2" || !slices.Contains(hello.Features, FeatureUpdateHold) {
		t.Fatalf("Hello version %q features %v", hello.HostdVersion, hello.Features)
	}
	if u := hello.LastUpdate; u == nil || u.Outcome != "rolled_back" || u.Version != "2026.12.3" || u.From != "2026.12.2" || u.At != 1796680000 {
		t.Fatalf("Hello last_update %v", hello.LastUpdate)
	}

	h.mustOK(&hostdv1.Command{CommandId: "hold-1", Cmd: &hostdv1.Command_SetUpdateHold{SetUpdateHold: &hostdv1.SetUpdateHold{UntilUnix: 1797000000}}})
	b, err := os.ReadFile(filepath.Join(dir, UpdateHoldFile))
	if err != nil || strings.TrimSpace(string(b)) != "1797000000" {
		t.Fatalf("hold file %q (%v)", b, err)
	}
	if got := h.m.Hello().UpdateHoldUntil; got != 1797000000 {
		t.Fatalf("Hello update_hold_until %d", got)
	}
	h.mustOK(&hostdv1.Command{CommandId: "hold-2", Cmd: &hostdv1.Command_SetUpdateHold{SetUpdateHold: &hostdv1.SetUpdateHold{}}})
	if _, err := os.Stat(filepath.Join(dir, UpdateHoldFile)); !os.IsNotExist(err) {
		t.Fatalf("a 0 hold left the file: %v", err)
	}
}

// A NixOS fleet host leaves UpdateStateDir empty, so it reports its version
// and nothing else, and refuses a hold (DECISIONS I-2595).
func TestNixOSFleetHostHasNoUpdater(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.Version = "2026.12.2" })
	hello := h.m.Hello()
	if hello.HostdVersion != "2026.12.2" || hello.LastUpdate != nil || slices.Contains(hello.Features, FeatureUpdateHold) {
		t.Fatalf("a NixOS fleet host's Hello: version %q last_update %v features %v", hello.HostdVersion, hello.LastUpdate, hello.Features)
	}
	h.mustFail(&hostdv1.Command{CommandId: "hold-1", Cmd: &hostdv1.Command_SetUpdateHold{SetUpdateHold: &hostdv1.SetUpdateHold{UntilUnix: 1797000000}}}, CodeInvalidArgument)
}

// A unified Ubuntu --fleet host (Owned == false, UpdateStateDir != "") uses
// repose-hostd-update, advertises update_hold, reports its updater's last
// install, and accepts SetUpdateHold (DECISIONS I-2595).
func TestUnifiedFleetHostHasUpdater(t *testing.T) {
	dir := t.TempDir()
	h := newHarness(t, func(c *Config) {
		c.Owned, c.UpdateStateDir, c.Version = false, dir, "2026.12.17"
	})
	if err := os.WriteFile(filepath.Join(dir, UpdateResultFile), []byte(`{"outcome":"updated","version":"2026.12.17","from":"2026.12.16","at":1797500000}`), 0o600); err != nil {
		t.Fatal(err)
	}
	hello := h.m.Hello()
	if hello.HostdVersion != "2026.12.17" || !slices.Contains(hello.Features, FeatureUpdateHold) {
		t.Fatalf("Hello version %q features %v", hello.HostdVersion, hello.Features)
	}
	if u := hello.LastUpdate; u == nil || u.Outcome != "updated" || u.Version != "2026.12.17" || u.From != "2026.12.16" || u.At != 1797500000 {
		t.Fatalf("Hello last_update %v", hello.LastUpdate)
	}
	h.mustOK(&hostdv1.Command{CommandId: "fleet-hold-1", Cmd: &hostdv1.Command_SetUpdateHold{SetUpdateHold: &hostdv1.SetUpdateHold{UntilUnix: 1797600000}}})
	b, err := os.ReadFile(filepath.Join(dir, UpdateHoldFile))
	if err != nil || strings.TrimSpace(string(b)) != "1797600000" {
		t.Fatalf("hold file %q (%v)", b, err)
	}
	if got := h.m.Hello().UpdateHoldUntil; got != 1797600000 {
		t.Fatalf("Hello update_hold_until %d", got)
	}
	h.mustOK(&hostdv1.Command{CommandId: "fleet-hold-2", Cmd: &hostdv1.Command_SetUpdateHold{SetUpdateHold: &hostdv1.SetUpdateHold{}}})
	if _, err := os.Stat(filepath.Join(dir, UpdateHoldFile)); !os.IsNotExist(err) {
		t.Fatalf("clearing hold left the file: %v", err)
	}
}
