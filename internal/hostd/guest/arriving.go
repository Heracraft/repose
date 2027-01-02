package guest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/basedisk"
	"github.com/heracraft/repose/internal/hostd/baseimg"
	"github.com/heracraft/repose/internal/hostd/state"
	"github.com/heracraft/repose/internal/hostd/vsockclient"
)

// A host's first machine starts while its base image is still arriving
// (DECISIONS I-2678). Its root is then a device that basedisk's server
// answers, and a read of what is not here yet waits. Cloud Hypervisor's
// pause waits for such a read too, so nothing here pauses the machine until
// the image is whole, which the server says by turning the device into a
// link to the file.

// ArrivingDisks gives machines their root while an image arrives
// (basedisk.Host).
type ArrivingDisks interface {
	Attach(ctx context.Context, dir, guest, guestDir string, uid, gid int) (basedisk.Disk, error)
	Drop(ctx context.Context, dir, guest string)
	// OnImage is whether the machine whose directory is guestDir reads an
	// image that is still arriving.
	OnImage(guestDir string) bool
}

// onArriving is whether id reads an image that is still arriving.
func (m *Manager) onArriving(id string) bool {
	return m.d.Arriving != nil && m.d.Arriving.OnImage(m.guestDir(id))
}

// onNBD reports whether id's running VM still reads its root from a Mac NBD
// socket (including after the image finishes, until the VM's next cold start).
func (m *Manager) onNBD(id string) bool {
	return basedisk.OnNBD(m.guestDir(id))
}

// arrivingRoot gives g a root on the image that arrives in b. When it can
// not, the start waits for the whole image.
func (m *Manager) arrivingRoot(ctx context.Context, g *state.Guest, dir string, b baseimg.Bundle) (baseimg.Bundle, string, error) {
	lookup := m.cfg.Lookup
	if lookup == nil {
		lookup = LookupUser
	}
	uid, gid, err := lookup(m.cfg.GuestUser)
	if err != nil {
		return b, "", err
	}
	ctx, stopLeft := untilLeft(ctx)
	defer stopLeft()
	for {
		if m.d.Arriving != nil {
			d, err := m.d.Arriving.Attach(ctx, b.Dir, g.GuestID, dir, uid, gid)
			if err == nil && !d.Whole {
				b.Rootfs = d.Path
				m.log(g).Info("guest starts on part of the base image", "event", "base_image", "base_version", g.BaseVersion)
				return b, d.Dev, nil
			}
			if err != nil {
				m.log(g).Warn("no disk on part of the base image; it is asked for again until all of it is here", "event", "base_image", "base_version", g.BaseVersion, "err", err.Error())
			}
		}
		wctx, cancel := context.WithTimeout(ctx, arrivingTick)
		err := m.d.Images.Whole(wctx, g.BaseVersion)
		again := wctx.Err() != nil && ctx.Err() == nil
		cancel()
		switch {
		case err == nil:
			return m.d.Images.Paths(g.BaseVersion), "", nil
		case !again:
			return b, "", err
		}
	}
}

// A stop or a destroy that is asked for while a create or start waits for the
// base image ends that wait: commands for a machine run one after another, and
// the image can be minutes away.

type leftKey struct{}

// leaveable is ctx for a command that may wait for the base image of id.
func (m *Manager) leaveable(ctx context.Context, id string) (context.Context, func()) {
	left, cancel := context.WithCancel(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.leaving[id] > 0 {
		cancel()
	}
	m.leave[id] = cancel
	return context.WithValue(ctx, leftKey{}, left), func() {
		cancel()
		m.mu.Lock()
		defer m.mu.Unlock()
		delete(m.leave, id)
	}
}

// untilLeft ends when ctx does or somebody no longer wants the machine up.
func untilLeft(ctx context.Context) (context.Context, func()) {
	l, ok := ctx.Value(leftKey{}).(context.Context)
	if !ok || l == ctx {
		return ctx, func() {}
	}
	out, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(l, cancel)
	return out, func() {
		stop()
		cancel()
	}
}

// wasLeft reports whether a stop or destroy ended the wait for ctx's machine.
func wasLeft(ctx context.Context) bool {
	l, ok := ctx.Value(leftKey{}).(context.Context)
	return ok && l.Err() != nil
}

func ends(cmd *hostdv1.Command) bool {
	k := Kind(cmd)
	return k == "StopGuest" || k == "DestroyGuest"
}

// leaves notes a stop or destroy that waits for its turn, and left that it
// has it.
func (m *Manager) leaves(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.leaving[id]++
	if cancel := m.leave[id]; cancel != nil {
		cancel()
	}
}

func (m *Manager) left(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.leaving[id]--; m.leaving[id] <= 0 {
		delete(m.leaving, id)
	}
}

// errLeft is what a create or start says that a stop or destroy ended.
func errLeft() *Error {
	return errf(CodeInternal, "the machine was stopped while Ubuntu was still on its way to this host")
}

// dropArriving fails the reads g's hypervisor waits for, so that it can end.
func (m *Manager) dropArriving(ctx context.Context, g *state.Guest) {
	if m.d.Arriving != nil && isErofs(g) && m.d.Images != nil && (m.onArriving(g.GuestID) || m.onNBD(g.GuestID)) {
		m.d.Arriving.Drop(ctx, m.d.Images.BundleDir(g.BaseVersion), g.GuestID)
	}
}

// arrivingTick is how often a boot that is late is looked at again.
const arrivingTick = 10 * time.Second

// waitBoot waits for g's guestd. A machine on an arriving image has longer
// than others, for as long as the image goes on arriving: its reads wait for
// the line, and to give up would mean to wait for all of the image instead.
func (m *Manager) waitBoot(ctx context.Context, mon *monitor, g *state.Guest, commandID string) (vsockclient.Session, error) {
	if m.onArriving(g.GuestID) {
		var stopLeft func()
		ctx, stopLeft = untilLeft(ctx)
		defer stopLeft()
	}
	start := m.d.Now()
	sess, err := mon.waitReady(ctx, m.cfg.ReadyTimeout)
	var late noReadyError
	if !errors.As(err, &late) || !m.onArriving(g.GuestID) {
		return sess, err
	}
	defer m.tellBase(commandID, g.BaseVersion)()
	tick := min(arrivingTick, m.cfg.ReadyTimeout)
	for last := int64(-1); errors.As(err, &late) && m.onArriving(g.GuestID); {
		got, _, ok := m.d.Images.Progress(g.BaseVersion)
		if !ok || got <= last {
			break
		}
		last = got
		sess, err = mon.waitReady(ctx, tick)
	}
	if errors.As(err, &late) {
		err = noReadyError{m.d.Now().Sub(start).Round(time.Second)}
	}
	return sess, err
}

// bootPart is boot, and once more when a machine that started on part of its
// image did not come up: the line may have gone away under it, so the second
// time it has the whole image.
func (m *Manager) bootPart(ctx context.Context, g *state.Guest, op string, bo bootOpts) *Error {
	err := m.boot(ctx, g, stepRunner, op, bo)
	ctx, stopLeft := untilLeft(ctx)
	defer stopLeft()
	if err == nil || !err.NoReady || err.exited || ctx.Err() != nil || m.HostStopping(ctx) {
		return err
	}
	if _, serr := os.Lstat(filepath.Join(m.guestDir(g.GuestID), basedisk.RootNode)); serr != nil {
		return err // it had the whole image
	}
	m.log(g).Warn("guest did not start on part of the base image; it waits for all of it", "event", "base_image", "base_version", g.BaseVersion, "code", err.Code)
	done := m.tellBase(bo.commandID, g.BaseVersion)
	werr := m.d.Images.Whole(ctx, g.BaseVersion)
	done()
	if werr != nil {
		if ctx.Err() != nil {
			return errLeft()
		}
		return baseErr(werr)
	}
	return m.boot(ctx, g, stepRunner, op, bo)
}
