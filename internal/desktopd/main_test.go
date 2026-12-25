package desktopd

import (
	"os"
	"testing"

	"github.com/heracraft/repose/internal/testagents"
)

// TestMain gives the package an empty home and none of this machine's agents,
// and unsets ambient REPOSE / REPOSE_PROJECT, so no test can read or overwrite
// the developer's real ~/.config/repose (such as account.json).
func TestMain(m *testing.M) {
	_ = os.Unsetenv("REPOSE")
	_ = os.Unsetenv("REPOSE_PROJECT")
	os.Exit(testagents.Run(m))
}
