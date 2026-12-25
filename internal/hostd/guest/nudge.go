package guest

import (
	"bytes"
	"context"
	_ "embed"
	"strconv"
	"time"

	"github.com/heracraft/repose/internal/hostd/state"
	"github.com/heracraft/repose/internal/hostd/vsockclient"
)

// A machine that was frozen or saved can hold TCP connections whose far
// side gave up while it was away. A program that waits to read
// on one sends nothing, so nothing tells it: a Claude Code turn frozen for
// 60 s stayed silent for 60 s after the wake, until its own timeout (lab,
// 2026-12-24). The nudge makes the machine's kernel speak on each open
// connection, once, right after the machine is back: a far side that no
// longer knows the connection answers with a reset, the program sees the
// error and retries, and a live connection carries one duplicate
// acknowledgement (RFC 9293 3.10.7.4) and goes on (DECISIONS I-2679).
//
// A pause without a save needs none: the far side's packets wait in the
// tap and are answered at the resume (lab, 2026-12-24).
//
// It runs over the Exec every guestd has, so it needs no base update. A
// firewall that drops the acknowledgement in silence sends no reset; then
// the program's own timeout decides, as before.
//
//go:embed nudge.py
var nudgeScript string

// nudgeTimeout bounds the script in the machine; it took under 0.2 s in
// the lab.
const nudgeTimeout = 10 * time.Second

// Why a machine's connections are nudged, as the log line says it.
const (
	nudgeThaw    = "thaw"
	nudgeUnpark  = "unpark"
	nudgeNetGone = "network_restarted"
)

// nudge checks the machine's open connections in the background. Nothing
// waits for it: a machine that does not answer costs its own goroutine
// nudgeTimeout and holds no wake, unpark or worker.
func (m *Manager) nudge(g *state.Guest, sess vsockclient.Session, why string) {
	l := m.log(g)
	m.bgWG.Add(1)
	go func() {
		defer m.bgWG.Done()
		ctx, cancel := context.WithTimeout(m.ctx, nudgeTimeout+5*time.Second)
		defer cancel()
		t0 := m.d.Now()
		r, err := sess.Exec(ctx, []string{"python3", "-c", nudgeScript}, uint32(nudgeTimeout/time.Second), "")
		if err != nil || r.GetExitCode() != 0 {
			l.Warn("open connections not checked", "event", "conn_nudge", "reason", why)
			return
		}
		n, _ := strconv.Atoi(string(bytes.TrimSpace(r.GetStdout()))) // the script prints one number
		n = min(max(n, 0), 1<<16)                                    // and a machine that prints another says no more than that
		l.Info("open connections checked", "event", "conn_nudge", "reason", why, "connections", n, "took_ms", m.d.Now().Sub(t0).Milliseconds())
	}()
}
