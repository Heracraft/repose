package app

import (
	"path/filepath"
	"runtime"
	"testing"
)

func TestFleetAwareUpdateStateDir(t *testing.T) {
	orig := updateStateDirExists
	t.Cleanup(func() { updateStateDirExists = orig })

	t.Run("explicit flag wins on fleet host", func(t *testing.T) {
		updateStateDirExists = func(string) bool { return false }
		got := updateStateDir(Options{OwnedHost: false, UpdateStateDir: "/custom/update"})
		if got != "/custom/update" {
			t.Fatalf("got %q, want /custom/update", got)
		}
	})

	t.Run("owned host uses platform default", func(t *testing.T) {
		updateStateDirExists = func(string) bool { return false }
		got := updateStateDir(Options{OwnedHost: true, StateDir: "/var/lib/repose/hostd"})
		want := defaultLinuxUpdateStateDir
		if runtime.GOOS == "darwin" {
			want = filepath.Join("/var/lib/repose", "update")
		}
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	if runtime.GOOS == "linux" {
		t.Run("unified ubuntu fleet host enables updater when dir exists", func(t *testing.T) {
			updateStateDirExists = func(p string) bool { return p == defaultLinuxUpdateStateDir }
			if got := updateStateDir(Options{OwnedHost: false}); got != defaultLinuxUpdateStateDir {
				t.Fatalf("got %q, want %q", got, defaultLinuxUpdateStateDir)
			}
		})

		t.Run("nixos fleet host disables updater when dir absent", func(t *testing.T) {
			updateStateDirExists = func(string) bool { return false }
			if got := updateStateDir(Options{OwnedHost: false}); got != "" {
				t.Fatalf("got %q, want empty", got)
			}
		})
	}
}
