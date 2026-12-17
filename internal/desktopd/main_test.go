package desktopd

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestMain points HOME and XDG_CONFIG_HOME at a throwaway directory for the
// whole package and unsets ambient REPOSE / REPOSE_PROJECT so no test can read
// or overwrite the developer's real ~/.config/repose (such as account.json).
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "repose-desktopd-test-home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	_ = os.Setenv("HOME", home)
	_ = os.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	_ = os.Unsetenv("REPOSE")
	_ = os.Unsetenv("REPOSE_PROJECT")
	code := m.Run()
	_ = os.RemoveAll(home)
	os.Exit(code)
}
