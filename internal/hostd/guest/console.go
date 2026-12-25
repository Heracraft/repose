package guest

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"time"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/console"
)

//go:embed console-release.sh
var consoleReleaseScript string

// consoleReleaseTimeout bounds the script in the machine; it took under
// 0.1 s in the lab.
const consoleReleaseTimeout = 10 * time.Second

// WarnConsoleBlocked is the HostWarning kind, with guest_id, for a guest
// that waits on a console nobody reads and that hostd could not release.
const WarnConsoleBlocked = "console_blocked"

// ReleaseConsole has a running guest let go of its console (DECISIONS
// I-2714). guestd runs it, so a guest whose guestd waits on the console too
// cannot be released.
func (m *Manager) ReleaseConsole(ctx context.Context, id string) error {
	if m.Resting(id) {
		return console.ErrNotNow // its vCPUs are stopped, and nobody waits
	}
	sess, serr := m.session(id)
	if serr != nil {
		return serr
	}
	ctx, cancel := context.WithTimeout(ctx, consoleReleaseTimeout+5*time.Second)
	defer cancel()
	r, err := sess.Exec(ctx, []string{"/bin/sh", "-c", consoleReleaseScript}, uint32(consoleReleaseTimeout/time.Second), "")
	if err != nil {
		return errors.New("guestd did not answer")
	}
	if c := r.GetExitCode(); c != 0 {
		return fmt.Errorf("the guest's script exited %d", c) // never its output: tenant content
	}
	return nil
}

// ConsoleBlocked tells the api that a guest could not be released.
func (m *Manager) ConsoleBlocked(id string) {
	m.emitEvent(&hostdv1.Event_HostWarning{HostWarning: &hostdv1.HostWarning{Kind: WarnConsoleBlocked, GuestId: id}})
}
