package guest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/hostinfo"
	"github.com/heracraft/repose/internal/hostd/state"
	"github.com/heracraft/repose/internal/hostd/vsockclient"
	"github.com/heracraft/repose/internal/hostd/workspaceimg"
	"github.com/heracraft/repose/internal/workspaceupdate"
)

const (
	// maxConcurrentWorkspaceSwaps bounds host-wide concurrent workspace binary
	// transfers and swaps so 30 guests on a host never spike memory or thin-pool I/O.
	maxConcurrentWorkspaceSwaps = 2

	// maxBadVersionsPerGuest bounds per-guest rollback poison memory (Day-2 invariant).
	maxBadVersionsPerGuest = 8

	// workspaceCircuitThreshold is the number of distinct guests rolling back or
	// failing selfcheck on the same version before hostd halts pushing that version.
	workspaceCircuitThreshold = 2

	// workspaceDrainTimeoutS is the drain timeout passed to guestd SwapWorkspaceBinary.
	workspaceDrainTimeoutS = 10

	// workspaceErrRetryMax bounds exponential backoff for transient swap errors.
	workspaceErrRetryMax = 30 * time.Minute

	// workspaceBusyBackoffCap bounds deferred_busy retry backoff (30s -> 60s -> 2m -> 5m).
	workspaceBusyBackoffCap = 5 * time.Minute

	// defaultWorkspaceRetryBase is the initial retry delay for deferred_busy and errors.
	defaultWorkspaceRetryBase = 30 * time.Second

	// defaultWorkspaceDebounce debounces AgentEvent{completed}/AgentState{idle} retries.
	defaultWorkspaceDebounce = 3 * time.Second
)

type wsTarget struct {
	manifest       workspaceupdate.Manifest
	raw            []byte
	security       bool
	allowDowngrade bool
	deferredByHold bool
}

type wsGuestState struct {
	stagedVersion string
	stagedSHA     string

	deferredBusy bool
	busyAttempts int
	errAttempts  int
	nextRetry    time.Time
	queued       bool
	dirty        bool

	debounceTimer *time.Timer
}

type wsState struct {
	mu                 sync.Mutex
	target             *wsTarget
	cache              *workspaceimg.Cache
	guests             map[string]*wsGuestState
	badVersions        map[string][]string
	badGuestsByVersion map[string]map[string]bool
	circuitOpen        map[string]bool
	sem                chan struct{}
}

func newWSState() *wsState {
	return &wsState{
		guests:             map[string]*wsGuestState{},
		badVersions:        map[string][]string{},
		badGuestsByVersion: map[string]map[string]bool{},
		circuitOpen:        map[string]bool{},
		sem:                make(chan struct{}, maxConcurrentWorkspaceSwaps),
	}
}

func (m *Manager) workspaceArch() string {
	if m.cfg.WorkspaceArch != "" {
		return m.cfg.WorkspaceArch
	}
	return hostinfo.Arch()
}

func (m *Manager) workspaceRetryBase() time.Duration {
	if m.cfg.WorkspaceRetryBase > 0 {
		return m.cfg.WorkspaceRetryBase
	}
	return defaultWorkspaceRetryBase
}

func (m *Manager) workspaceDebounce() time.Duration {
	if m.cfg.WorkspaceDebounce > 0 {
		return m.cfg.WorkspaceDebounce
	}
	return defaultWorkspaceDebounce
}

// workspaceSwapEnabled reports whether this host supports zero-restart
// workspace daemon hot-swaps (any erofs-capable host or one with a workspace cache).
func (m *Manager) workspaceSwapEnabled() bool {
	return m.ErofsOn() || m.d.WorkspaceCache != nil
}

func (m *Manager) workspaceCache() *workspaceimg.Cache {
	if m.d.WorkspaceCache != nil {
		return m.d.WorkspaceCache
	}
	m.ws.mu.Lock()
	defer m.ws.mu.Unlock()
	if m.ws.cache != nil {
		return m.ws.cache
	}
	if m.d.Images != nil && m.d.Images.Dir != "" {
		m.ws.cache = &workspaceimg.Cache{
			Dir: filepath.Join(m.d.Images.Dir, "workspace"),
			Log: m.d.Log,
		}
		return m.ws.cache
	}
	return nil
}

// loadWorkspaceTarget restores the last verified SetWorkspaceBinary target
// from bbolt so hostd restarts reconcile booting/waking guests immediately
// before the api finishes OnHello.
func (m *Manager) loadWorkspaceTarget() {
	if m.d.State == nil {
		return
	}
	rec, err := m.d.State.GetWorkspaceBinary()
	if err != nil || rec == nil || len(rec.ManifestJSON) == 0 {
		return
	}
	manifest, err := workspaceupdate.ParseManifest(rec.ManifestJSON, m.d.WorkspacePubKeyPEM)
	if err != nil {
		m.d.Log.Warn("ignoring invalid persisted workspace manifest", "event", "workspace_swap", "err", err.Error())
		return
	}
	held := !rec.Security && m.workspaceHeld()
	m.ws.mu.Lock()
	m.ws.target = &wsTarget{
		manifest:       manifest,
		raw:            append([]byte(nil), rec.ManifestJSON...),
		security:       rec.Security,
		allowDowngrade: rec.AllowDowngrade,
		deferredByHold: held,
	}
	m.ws.mu.Unlock()
}

// workspaceHeld reports whether an owned host currently has an active
// `repose host hold` timestamp in <UpdateStateDir>/hold.
func (m *Manager) workspaceHeld() bool {
	if !m.updates() {
		return false
	}
	b, err := os.ReadFile(filepath.Join(m.cfg.UpdateStateDir, UpdateHoldFile))
	if err != nil {
		return false
	}
	until, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil || until <= 0 {
		return false
	}
	return until > m.d.Now().Unix()
}

// setWorkspaceBinary handles Command.SetWorkspaceBinary (DECISIONS I-2096).
func (m *Manager) setWorkspaceBinary(ctx context.Context, c *hostdv1.SetWorkspaceBinary) *Error {
	if len(c.GetManifestJson()) == 0 {
		return errf(CodeInvalidArgument, "manifest_json required")
	}
	manifest, err := workspaceupdate.ParseManifest(c.GetManifestJson(), m.d.WorkspacePubKeyPEM)
	if err != nil {
		return errf(CodeInvalidArgument, "workspace manifest: %v", err)
	}
	cache := m.workspaceCache()
	if cache == nil {
		return errf(CodeInvalidArgument, "this host has no workspace binary cache")
	}

	rec := &state.WorkspaceBinary{
		ManifestJSON:   append([]byte(nil), c.GetManifestJson()...),
		Security:       c.GetSecurity(),
		AllowDowngrade: c.GetAllowDowngrade(),
		UpdatedAt:      m.d.Now().UTC(),
	}
	if err := m.d.State.PutWorkspaceBinary(rec); err != nil {
		return errf(CodeInternal, "state write: %v", err)
	}

	held := !c.GetSecurity() && m.workspaceHeld()
	m.ws.mu.Lock()
	m.ws.target = &wsTarget{
		manifest:       manifest,
		raw:            rec.ManifestJSON,
		security:       c.GetSecurity(),
		allowDowngrade: c.GetAllowDowngrade(),
		deferredByHold: held,
	}
	// Reset retry backoff so a newly published target applies immediately.
	for _, gs := range m.ws.guests {
		gs.busyAttempts = 0
		gs.errAttempts = 0
		gs.nextRetry = time.Time{}
	}
	m.ws.mu.Unlock()

	if held {
		m.d.Log.Info("workspace binary update deferred by owner hold", "event", "workspace_swap", "outcome", "held", "version", manifest.Version)
		return nil
	}

	if _, _, err := cache.Ensure(ctx, manifest, m.workspaceArch()); err != nil {
		m.d.Log.Warn("workspace binary fetch failed", "event", "workspace_swap", "outcome", "fetch_failed", "version", manifest.Version, "err", err.Error())
		return errf(CodeInternal, "workspace binary fetch: %v", err)
	}

	m.fanOutWorkspaceSync()
	return nil
}

// onUpdateHoldCleared is called when SetUpdateHold clears an owned host's hold
// (until_unix <= 0). If a non-security workspace rollout was deferred, it begins now.
func (m *Manager) onUpdateHoldCleared() {
	m.ws.mu.Lock()
	t := m.ws.target
	if t == nil || !t.deferredByHold {
		m.ws.mu.Unlock()
		return
	}
	t.deferredByHold = false
	ver := t.manifest.Version
	m.ws.mu.Unlock()

	m.d.Log.Info("resuming deferred workspace binary update after hold cleared", "event", "workspace_swap", "version", ver)
	m.fanOutWorkspaceSync()
}

// fanOutWorkspaceSync enqueues workspace reconciliation on every currently
// awake, running, erofs guest. Never touches resting, saved, or held guests.
func (m *Manager) fanOutWorkspaceSync() {
	gs, err := m.d.State.ListGuests()
	if err != nil {
		return
	}
	for _, g := range gs {
		if !m.canReconcileWorkspace(g) {
			continue
		}
		m.enqueueWorkspaceReconcile(g.GuestID)
	}
}

// canReconcileWorkspace enforces the critical resting-guest invariant across
// Cloud Linux, Own Linux, and Mac mini: NEVER wake or dial a resting, paused,
// frozen, saved, held, stopped, or non-erofs guest.
func (m *Manager) canReconcileWorkspace(g *state.Guest) bool {
	if g == nil || g.State != StateRunning || !isErofs(g) {
		return false
	}
	if m.restingMark(g.GuestID) != nil || m.restSaved(g) || m.heldSince(g.GuestID) > 0 {
		return false
	}
	return true
}

func (m *Manager) enqueueWorkspaceReconcile(id string) {
	m.ws.mu.Lock()
	if m.ws.target == nil {
		m.ws.mu.Unlock()
		return
	}
	gs := m.ws.guests[id]
	if gs == nil {
		gs = &wsGuestState{}
		m.ws.guests[id] = gs
	}
	if gs.queued {
		gs.dirty = true
		m.ws.mu.Unlock()
		return
	}
	gs.queued = true
	gs.dirty = false
	m.ws.mu.Unlock()

	m.enqueue(id, job{
		noSlot: true,
		internal: func(ctx context.Context) {
			m.reconcileWorkspaceGuest(ctx, id)
		},
	})
}

// pokeWorkspaceRetry schedules a debounced SwapWorkspaceBinary retry when a
// guest marked deferred_busy finishes a turn (AgentEvent{completed} or AgentState{idle}).
func (m *Manager) pokeWorkspaceRetry(id string) {
	debounce := m.workspaceDebounce()
	m.ws.mu.Lock()
	gs := m.ws.guests[id]
	if m.ws.target == nil || gs == nil || !gs.deferredBusy {
		m.ws.mu.Unlock()
		return
	}
	if gs.debounceTimer != nil {
		gs.debounceTimer.Stop()
	}
	gs.debounceTimer = time.AfterFunc(debounce, func() {
		if m.ctx.Err() != nil {
			return
		}
		m.enqueueWorkspaceReconcile(id)
	})
	m.ws.mu.Unlock()
}

// tickWorkspaceSync runs on the periodic sampler tick (60s): lifts expired
// owner holds and retries due deferred_busy or transient-error guests.
func (m *Manager) tickWorkspaceSync() {
	now := m.d.Now()
	var wakeAll bool
	var due []string

	m.ws.mu.Lock()
	t := m.ws.target
	if t != nil && t.deferredByHold {
		if !m.workspaceHeld() {
			t.deferredByHold = false
			wakeAll = true
		}
		m.ws.mu.Unlock()
		if wakeAll {
			m.d.Log.Info("resuming deferred workspace binary update after hold expired", "event", "workspace_swap", "version", t.manifest.Version)
			m.fanOutWorkspaceSync()
		}
		return
	}
	if t == nil {
		m.ws.mu.Unlock()
		return
	}
	for id, gs := range m.ws.guests {
		if gs.queued {
			continue
		}
		if (gs.deferredBusy || gs.errAttempts > 0) && !gs.nextRetry.IsZero() && !now.Before(gs.nextRetry) {
			due = append(due, id)
		}
	}
	m.ws.mu.Unlock()

	for _, id := range due {
		g, err := m.d.State.GetGuest(id)
		if err != nil || !m.canReconcileWorkspace(g) {
			continue
		}
		m.enqueueWorkspaceReconcile(id)
	}
}

func (m *Manager) forgetWorkspace(id string) {
	m.ws.mu.Lock()
	if gs := m.ws.guests[id]; gs != nil && gs.debounceTimer != nil {
		gs.debounceTimer.Stop()
	}
	delete(m.ws.guests, id)
	delete(m.ws.badVersions, id)
	m.ws.mu.Unlock()
}

func (m *Manager) closeWorkspace() {
	m.ws.mu.Lock()
	for _, gs := range m.ws.guests {
		if gs.debounceTimer != nil {
			gs.debounceTimer.Stop()
			gs.debounceTimer = nil
		}
	}
	m.ws.mu.Unlock()
}

func (m *Manager) countWorkspaceSwap(result string) {
	if m.d.Metrics != nil && m.d.Metrics.WorkspaceSwapTotal != nil {
		m.d.Metrics.WorkspaceSwapTotal.WithLabelValues(result).Inc()
	}
}

func (m *Manager) isWorkspaceVersionBad(guestID, version string) bool {
	m.ws.mu.Lock()
	defer m.ws.mu.Unlock()
	if m.ws.circuitOpen[version] {
		return true
	}
	return slices.Contains(m.ws.badVersions[guestID], version)
}

func (m *Manager) markWorkspaceVersionBad(g *state.Guest, version, reason string) {
	var trip bool
	var affected int

	m.ws.mu.Lock()
	list := m.ws.badVersions[g.GuestID]
	if !slices.Contains(list, version) {
		list = append(list, version)
		if len(list) > maxBadVersionsPerGuest {
			list = list[len(list)-maxBadVersionsPerGuest:]
		}
		m.ws.badVersions[g.GuestID] = list
	}
	byVer := m.ws.badGuestsByVersion[version]
	if byVer == nil {
		byVer = map[string]bool{}
		m.ws.badGuestsByVersion[version] = byVer
	}
	byVer[g.GuestID] = true
	affected = len(byVer)
	if affected >= workspaceCircuitThreshold && !m.ws.circuitOpen[version] {
		m.ws.circuitOpen[version] = true
		trip = true
	}
	if gs := m.ws.guests[g.GuestID]; gs != nil {
		gs.stagedVersion = ""
		gs.stagedSHA = ""
		gs.deferredBusy = false
		gs.busyAttempts = 0
		gs.errAttempts = 0
		gs.nextRetry = time.Time{}
	}
	m.ws.mu.Unlock()

	if trip {
		m.countWorkspaceSwap("circuit_open")
		detail := fmt.Sprintf("workspace hot-swap halted for version %s after %d guests failed (%s)", version, affected, reason)
		m.Warn("workspace_swap_circuit_open", detail)
	}
}

func (m *Manager) reconcileWorkspaceGuest(ctx context.Context, id string) {
	defer func() {
		var reenqueue bool
		m.ws.mu.Lock()
		if gs := m.ws.guests[id]; gs != nil {
			gs.queued = false
			if gs.dirty && m.ws.target != nil {
				gs.dirty = false
				reenqueue = true
			}
		}
		m.ws.mu.Unlock()
		if reenqueue && m.ctx.Err() == nil {
			m.enqueueWorkspaceReconcile(id)
		}
	}()

	g, err := m.d.State.GetGuest(id)
	if err != nil {
		m.forgetWorkspace(id)
		return
	}
	// CRITICAL: Never wake or dial resting, paused, frozen, saved, held, or non-erofs guests.
	if !m.canReconcileWorkspace(g) || m.hasLayerWish(id) {
		return
	}

	m.ws.mu.Lock()
	t := m.ws.target
	if t == nil {
		m.ws.mu.Unlock()
		return
	}
	target := *t
	m.ws.mu.Unlock()

	if !target.security && (target.deferredByHold || m.workspaceHeld()) {
		m.ws.mu.Lock()
		if m.ws.target != nil && m.ws.target.manifest.Version == target.manifest.Version {
			m.ws.target.deferredByHold = true
		}
		m.ws.mu.Unlock()
		return
	}

	if m.isWorkspaceVersionBad(id, target.manifest.Version) {
		return
	}

	mon := m.monitorOf(id)
	if mon == nil {
		return
	}
	sess := mon.current()
	if sess == nil {
		return
	}

	ping := mon.lastPing()
	if ping == nil {
		pctx, pcancel := context.WithTimeout(ctx, 10*time.Second)
		p, perr := sess.Ping(pctx)
		pcancel()
		if perr != nil || p == nil {
			m.scheduleWorkspaceErrorRetry(id)
			return
		}
		mon.setPing(p)
		ping = p
	}

	if !slices.Contains(ping.GetFeatures(), workspaceupdate.FeatureWorkspaceSwap) {
		// Older erofs base or Nix guestd without workspace_swap: skip cleanly with zero error spam.
		return
	}

	_, asset, err := target.manifest.AssetForHostArch(m.workspaceArch())
	if err != nil {
		m.log(g).Warn("workspace binary arch unsupported", "event", "workspace_swap", "version", target.manifest.Version, "err", err.Error())
		return
	}
	targetSHA := strings.ToLower(strings.TrimSpace(asset.SHA256))

	if ping.GetWorkspaceSha256() != "" && strings.EqualFold(ping.GetWorkspaceSha256(), targetSHA) {
		m.clearWorkspaceGuestPending(id)
		return
	}

	guestVer := strings.TrimSpace(ping.GetWorkspaceVersion())
	// Base builds embed "+<git-sha>" in main.version (images/guest/build.sh).
	if baseVer, _, ok := strings.Cut(guestVer, "+"); ok {
		guestVer = baseVer
	}
	if !target.allowDowngrade && guestVer != "" && workspaceupdate.ValidVersion(guestVer) &&
		workspaceupdate.CompareVersions(target.manifest.Version, guestVer) < 0 {
		// Never downgrade a guest booted from a newer erofs base unless explicitly requested.
		m.clearWorkspaceGuestPending(id)
		return
	}

	cache := m.workspaceCache()
	if cache == nil {
		return
	}
	binPath, verifiedSHA, err := cache.Ensure(ctx, target.manifest, m.workspaceArch())
	if err != nil {
		m.countWorkspaceSwap("error")
		m.log(g).Warn("workspace binary cache ensure failed", "event", "workspace_swap", "version", target.manifest.Version, "err", err.Error())
		m.scheduleWorkspaceErrorRetry(id)
		return
	}
	targetSHA = verifiedSHA

	// Bound host-wide concurrent transfers/swaps.
	select {
	case m.ws.sem <- struct{}{}:
		defer func() { <-m.ws.sem }()
	case <-ctx.Done():
		return
	}

	// Re-check resting invariant after waiting for semaphore.
	g, err = m.d.State.GetGuest(id)
	if err != nil || !m.canReconcileWorkspace(g) {
		return
	}
	if m.isWorkspaceVersionBad(id, target.manifest.Version) {
		return
	}

	m.ws.mu.Lock()
	gs := m.ws.guests[id]
	alreadyStaged := gs != nil && gs.stagedVersion == target.manifest.Version && gs.stagedSHA == targetSHA
	m.ws.mu.Unlock()

	if !alreadyStaged {
		if ok := m.stageWorkspaceBinary(ctx, g, sess, binPath, target.manifest.Version, targetSHA); !ok {
			return
		}
	}

	res, serr := sess.SwapWorkspaceBinary(ctx, &guestdv1.SwapWorkspaceBinary{
		Version:       target.manifest.Version,
		Sha256:        targetSHA,
		DrainTimeoutS: workspaceDrainTimeoutS,
	})
	if serr != nil {
		if re, ok := vsockclient.IsRemote(serr); ok {
			if re.Code == "failed_precondition" && alreadyStaged {
				// guestd restarted or cleaned .stage between retries; re-stage and retry once.
				m.clearWorkspaceStaged(id)
				if !m.stageWorkspaceBinary(ctx, g, sess, binPath, target.manifest.Version, targetSHA) {
					return
				}
				res, serr = sess.SwapWorkspaceBinary(ctx, &guestdv1.SwapWorkspaceBinary{
					Version:       target.manifest.Version,
					Sha256:        targetSHA,
					DrainTimeoutS: workspaceDrainTimeoutS,
				})
			} else if re.Code == "unimplemented" {
				return
			}
		}
	}
	if serr != nil {
		if re, ok := vsockclient.IsRemote(serr); ok && re.Code == "unimplemented" {
			return
		}
		m.countWorkspaceSwap("error")
		m.log(g).Warn("workspace swap failed", "event", "workspace_swap", "outcome", "error", "version", target.manifest.Version, "err", serr.Error())
		m.scheduleWorkspaceErrorRetry(id)
		return
	}

	stateStr := res.GetState()
	switch stateStr {
	case "swapped", "already_current":
		ver := res.GetActiveVersion()
		if ver == "" {
			ver = target.manifest.Version
		}
		sha := res.GetActiveSha256()
		if sha == "" {
			sha = targetSHA
		}
		mon.updateWorkspacePing(ver, sha)
		m.clearWorkspaceGuestPending(id)
		m.countWorkspaceSwap(stateStr)
		m.log(g).Info("workspace binary reconciled", "event", "workspace_swap", "outcome", stateStr, "version", target.manifest.Version, "active", ver == target.manifest.Version)
	case "deferred_busy":
		m.scheduleWorkspaceBusyRetry(id)
		m.countWorkspaceSwap("deferred_busy")
		m.log(g).Info("workspace swap deferred while guest is busy", "event", "workspace_swap", "outcome", "deferred_busy",
			"version", target.manifest.Version, "active_turns", res.GetActiveTurns(), "active_sessions", res.GetActiveSessions())
	case "rolled_back":
		m.countWorkspaceSwap("rolled_back")
		m.log(g).Warn("workspace swap rolled back by guest", "event", "workspace_swap", "outcome", "rolled_back", "version", target.manifest.Version)
		m.markWorkspaceVersionBad(g, target.manifest.Version, "rolled_back")
	default:
		m.countWorkspaceSwap("error")
		m.log(g).Warn("workspace swap unexpected state", "event", "workspace_swap", "outcome", "error", "version", target.manifest.Version)
		m.scheduleWorkspaceErrorRetry(id)
	}
}

func (m *Manager) stageWorkspaceBinary(ctx context.Context, g *state.Guest, sess vsockclient.Session, binPath, version, sha string) bool {
	f, err := os.Open(binPath)
	if err != nil {
		m.countWorkspaceSwap("error")
		m.log(g).Warn("workspace binary open failed", "event", "workspace_swap", "version", version, "err", err.Error())
		m.scheduleWorkspaceErrorRetry(g.GuestID)
		return false
	}
	defer func() { _ = f.Close() }()

	st, err := f.Stat()
	if err != nil || st.Size() <= 0 {
		m.countWorkspaceSwap("error")
		m.scheduleWorkspaceErrorRetry(g.GuestID)
		return false
	}
	totalBytes := uint64(st.Size())
	transferID := uuid.NewString()
	buf := make([]byte, workspaceupdate.MaxChunkBytes)
	var offset uint64

	for offset < totalBytes {
		n, rerr := io.ReadFull(f, buf)
		if rerr != nil && !errors.Is(rerr, io.EOF) && !errors.Is(rerr, io.ErrUnexpectedEOF) {
			m.countWorkspaceSwap("error")
			m.log(g).Warn("workspace binary read failed", "event", "workspace_swap", "version", version, "err", rerr.Error())
			m.scheduleWorkspaceErrorRetry(g.GuestID)
			return false
		}
		if n == 0 {
			break
		}
		final := offset+uint64(n) >= totalBytes
		res, serr := sess.StageWorkspaceBinary(ctx, &guestdv1.StageWorkspaceBinary{
			TransferId: transferID,
			Version:    version,
			Sha256:     sha,
			TotalBytes: totalBytes,
			Offset:     offset,
			Data:       buf[:n],
			Final:      final,
		})
		if serr != nil {
			if re, ok := vsockclient.IsRemote(serr); ok {
				switch re.Code {
				case "unimplemented":
					return false
				case "selftest_failed":
					m.countWorkspaceSwap("selftest_failed")
					m.log(g).Warn("workspace binary selfcheck failed on guest", "event", "workspace_swap", "outcome", "selftest_failed", "version", version)
					m.markWorkspaceVersionBad(g, version, "selftest_failed")
					return false
				case "invalid_argument":
					if final {
						// Final-chunk invalid_argument is ELF magic/arch rejection on the binary itself:
						// never retry transferring the wrong-arch binary forever.
						m.countWorkspaceSwap("selftest_failed")
						m.log(g).Warn("workspace binary rejected by guest ELF validation", "event", "workspace_swap", "outcome", "selftest_failed", "version", version)
						m.markWorkspaceVersionBad(g, version, "invalid_binary")
						return false
					}
				}
			}
			m.countWorkspaceSwap("error")
			m.log(g).Warn("workspace binary stage failed", "event", "workspace_swap", "outcome", "error", "version", version, "err", serr.Error())
			m.scheduleWorkspaceErrorRetry(g.GuestID)
			return false
		}
		offset += uint64(n)
		if res.GetVerified() {
			break
		}
	}

	m.ws.mu.Lock()
	gs := m.ws.guests[g.GuestID]
	if gs == nil {
		gs = &wsGuestState{}
		m.ws.guests[g.GuestID] = gs
	}
	gs.stagedVersion = version
	gs.stagedSHA = sha
	m.ws.mu.Unlock()
	return true
}

func (m *Manager) clearWorkspaceStaged(id string) {
	m.ws.mu.Lock()
	if gs := m.ws.guests[id]; gs != nil {
		gs.stagedVersion = ""
		gs.stagedSHA = ""
	}
	m.ws.mu.Unlock()
}

func (m *Manager) clearWorkspaceGuestPending(id string) {
	m.ws.mu.Lock()
	if gs := m.ws.guests[id]; gs != nil {
		if gs.debounceTimer != nil {
			gs.debounceTimer.Stop()
			gs.debounceTimer = nil
		}
		gs.stagedVersion = ""
		gs.stagedSHA = ""
		gs.deferredBusy = false
		gs.busyAttempts = 0
		gs.errAttempts = 0
		gs.nextRetry = time.Time{}
	}
	m.ws.mu.Unlock()
}

func (m *Manager) scheduleWorkspaceBusyRetry(id string) {
	base := m.workspaceRetryBase()
	m.ws.mu.Lock()
	gs := m.ws.guests[id]
	if gs == nil {
		gs = &wsGuestState{}
		m.ws.guests[id] = gs
	}
	gs.deferredBusy = true
	gs.errAttempts = 0
	gs.busyAttempts++
	// Backoff schedule: 30s -> 60s -> 2m -> 5m (scaled from base).
	wait := base
	for i := 1; i < gs.busyAttempts && wait < workspaceBusyBackoffCap; i++ {
		wait *= 2
	}
	if wait > workspaceBusyBackoffCap {
		wait = workspaceBusyBackoffCap
	}
	gs.nextRetry = m.d.Now().Add(wait)
	m.ws.mu.Unlock()
}

func (m *Manager) scheduleWorkspaceErrorRetry(id string) {
	base := m.workspaceRetryBase()
	m.ws.mu.Lock()
	gs := m.ws.guests[id]
	if gs == nil {
		gs = &wsGuestState{}
		m.ws.guests[id] = gs
	}
	gs.errAttempts++
	wait := base
	for i := 1; i < gs.errAttempts && wait < workspaceErrRetryMax; i++ {
		wait *= 2
	}
	if wait > workspaceErrRetryMax {
		wait = workspaceErrRetryMax
	}
	gs.nextRetry = m.d.Now().Add(wait)
	m.ws.mu.Unlock()
}

// monitor ping cache helpers (guarded by mon.mu).

func (mon *monitor) setPing(p *guestdv1.PingResult) {
	if p == nil {
		return
	}
	mon.mu.Lock()
	mon.ping = proto.Clone(p).(*guestdv1.PingResult)
	mon.mu.Unlock()
}

func (mon *monitor) lastPing() *guestdv1.PingResult {
	mon.mu.Lock()
	defer mon.mu.Unlock()
	if mon.ping == nil {
		return nil
	}
	return proto.Clone(mon.ping).(*guestdv1.PingResult)
}

func (mon *monitor) updateWorkspacePing(version, sha string) {
	mon.mu.Lock()
	if mon.ping != nil {
		mon.ping.WorkspaceVersion = version
		mon.ping.WorkspaceSha256 = sha
	}
	mon.mu.Unlock()
}
