package guest

import (
	"context"
	"regexp"
	"strings"
	"time"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	"github.com/heracraft/repose/internal/hostd/state"
	"github.com/heracraft/repose/internal/hostd/vsockclient"
)

// hostd keeps a machine's secrets and its ssh identity in memory only, as
// the api sent them with the start. A hostd that restarted under a running
// machine held neither, and when that machine then crashed, the boot that
// brought it back (RestartOnExit) gave it none: sshd trusted no
// certificate, and every ssh said "Permission denied" until a stop and a
// start (lab Mac, 2026-12-24). The running machine still has them, in the
// tmpfs hostd wrote them to, so a hostd that starts reads them back over
// vsock into its memory, where they were (DECISIONS I-2682). Nothing goes
// to the host's disk, and nothing read is logged.
//
// What a machine's root changed in those files comes back to that machine
// and no other.

// secretName is a named secret's rule (docs/interfaces/api.md).
var secretName = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

const (
	readBackTimeout = 20 * time.Second
	// maxSecretBytes is the api's cap on a value; maxSecretFiles bounds
	// what a machine can make hostd hold.
	maxSecretBytes = 64 << 10
	maxSecretFiles = 256
	runRepose      = "/run/repose/"
)

// readBackDue queues the read of a running machine's secrets when this
// hostd holds no identity for it. On the machine's own worker, so an
// UpdateSecrets never crosses it, and with no op slot, so a machine that
// hangs holds up nobody else.
func (m *Manager) readBackDue(g *state.Guest, sess vsockclient.Session) {
	if !m.d.RestartOnExit || m.cachedHostKey(g.GuestID) {
		return
	}
	id := g.GuestID
	m.enqueue(id, job{noSlot: true, internal: func(ctx context.Context) { m.readBack(ctx, id, sess) }})
}

func (m *Manager) readBack(ctx context.Context, id string, sess vsockclient.Session) {
	g, err := m.d.State.GetGuest(id)
	if err != nil || g.State != StateRunning || m.cachedHostKey(id) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, readBackTimeout)
	defer cancel()
	failed := func(step string) {
		m.log(g).Warn("secrets not read back from the running machine", "event", "guest_secrets", "phase", step)
	}
	read := func(path string) ([]byte, bool) {
		r, err := sess.Exec(ctx, []string{"head", "-c", "65537", path}, 5, "")
		if err != nil || r.GetExitCode() != 0 || len(r.GetStdout()) > maxSecretBytes {
			return nil, false
		}
		return r.GetStdout(), true
	}
	var identity, named []*guestdv1.Secret
	for _, n := range []string{SecretHostKey, SecretHostCert, SecretUserCA} {
		v, ok := read(runRepose + n)
		if !ok || len(v) == 0 {
			failed("identity")
			return
		}
		identity = append(identity, &guestdv1.Secret{Name: n, Value: v})
	}
	r, xerr := sess.Exec(ctx, []string{"ls", "-1", runRepose + "secrets"}, 5, "")
	if xerr != nil || r.GetExitCode() != 0 {
		failed("list")
		return
	}
	for _, n := range strings.Fields(string(r.GetStdout())) {
		if !secretName.MatchString(n) || len(named) == maxSecretFiles {
			continue
		}
		v, ok := read(runRepose + "secrets/" + n)
		if !ok {
			failed("named")
			continue // the others are worth having
		}
		named = append(named, &guestdv1.Secret{Name: n, Value: v})
	}
	m.mu.Lock()
	if since, ok := m.secrets[id]; ok {
		named = since // the api sent the named set after hostd started
	}
	m.secrets[id] = append(append([]*guestdv1.Secret(nil), named...), identity...)
	m.mu.Unlock()
	m.log(g).Info("secrets read back from the running machine", "event", "guest_secrets", "count", len(named))
}
