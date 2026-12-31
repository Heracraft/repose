package guest

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/hostinfo"
	"github.com/heracraft/repose/internal/hostd/layerimg"
	"github.com/heracraft/repose/internal/hostd/state"
	"github.com/heracraft/repose/internal/layer"
	"github.com/heracraft/repose/internal/machost"
)

// The host's half of live per-agent CLI packs (DECISIONS I-2777, contract
// docs/interfaces/guest-layer.md): fetches signed per-agent packs into a
// host-local verified cache once per host, streams delta packs directly from
// disk over vsock using O(1) RAM per guest, and reports each guest's per-agent
// versions back to the control plane without restarting VMs or active turns.

const (
	// FeatureGuestAgentPacks is in Hello.features when hostd takes SetAgentPacks.
	FeatureGuestAgentPacks = "guest_agent_packs"

	// agentTickEvery bounds the wait between per-agent reconciliation passes.
	agentTickEvery = 2 * time.Second
	// agentLook bounds how long a settled guest is left unpolled before checking
	// agent pack status again.
	agentLook = 5 * time.Minute
	// agentSendLimit bounds streaming one per-agent pack (up to 512 MiB) over
	// vsock and waiting for its selfcheck and atomic symlink flip.
	agentSendLimit = 5 * time.Minute
	// agentSends caps concurrent agent-pack streams to guests on one host.
	agentSends = 4

	// agentRetryFirst and agentRetryMax bound exponential backoff after a
	// transient fetch, transfer, or disk-space failure on one guest/agent.
	agentRetryFirst = 30 * time.Second
	agentRetryMax   = 30 * time.Minute
	agentBadKept    = 16
)

type agentPackSource struct {
	URL string `json:"url"`
}

type agentPackWish struct {
	Agent    string                     `json:"agent"`
	Version  string                     `json:"version"`
	Guests   map[string]string          `json:"guests,omitempty"`
	Revert   bool                       `json:"revert,omitempty"`
	Releases map[string]agentPackSource `json:"releases,omitempty"`
}

func (w *agentPackWish) of(guestID string) string {
	if w == nil {
		return ""
	}
	if v, ok := w.Guests[guestID]; ok {
		return v
	}
	return w.Version
}

func (w *agentPackWish) there(current, want string) bool {
	if want == "" || current == want {
		return true
	}
	if want == layerNone {
		return current == layerNone || strings.HasPrefix(current, layer.BasePrefix)
	}
	if b, ok := strings.CutPrefix(current, layer.BasePrefix); ok {
		return !w.Revert && machost.CompareVersions(b, want) >= 0
	}
	return false
}

type agentPackSlot struct {
	Version        string            `json:"version,omitempty"`
	BaseVersion    string            `json:"base_version,omitempty"`
	Override       bool              `json:"override,omitempty"`
	Target         string            `json:"target,omitempty"`
	AttemptVersion string            `json:"attempt_version,omitempty"`
	Result         string            `json:"result,omitempty"`
	Reason         string            `json:"reason,omitempty"`
	Bad            map[string]string `json:"bad,omitempty"`
	Fails          int               `json:"fails,omitempty"`
	Next           time.Time         `json:"next,omitzero"`
}

type agentPackGuest struct {
	Agents map[string]*agentPackSlot `json:"agents,omitempty"`

	busy   bool
	lookAt time.Time
	told   string
	toldAt time.Time
	noted  map[string]string
}

type agentPackState struct {
	mu     sync.Mutex
	wishes map[string]*agentPackWish
	guests map[string]*agentPackGuest
	cache  *layerimg.AgentCache
	sends  chan struct{}
}

func (m *Manager) agentPacksOn() bool {
	return m.agentPacks != nil && m.agentPacks.cache != nil
}

func (m *Manager) loadAgentPacks() {
	m.agentPacks = &agentPackState{
		wishes: map[string]*agentPackWish{},
		guests: map[string]*agentPackGuest{},
		sends:  make(chan struct{}, agentSends),
	}
	if !m.ErofsOn() || m.d.State == nil {
		return
	}
	keys := m.d.LayerKeys
	if keys == nil {
		keys = layer.TrustedKeys()
	}
	m.agentPacks.cache = &layerimg.AgentCache{
		Dir:  filepath.Join(m.d.Images.Dir, "agent-packs"),
		Arch: layerArch(hostinfo.Arch()),
		Keys: keys,
	}
	var wishes map[string]*agentPackWish
	if err := m.d.State.GetLayer("agent_wish", &wishes); err == nil && wishes != nil {
		m.agentPacks.wishes = wishes
	}
	var guests map[string]*agentPackGuest
	if err := m.d.State.GetLayer("agent_guests", &guests); err == nil && guests != nil {
		m.agentPacks.guests = guests
	} else if err != nil && !errors.Is(err, state.ErrNotFound) {
		m.d.Log.Error("agent pack state not read", "event", "guest_agent_packs", "err", err.Error())
	}
}

// saveAgentPacks must be called with m.agentPacks.mu held.
func (m *Manager) saveAgentPacks() {
	if err := m.d.State.PutLayer("agent_guests", m.agentPacks.guests); err != nil {
		m.d.Log.Error("agent pack state not saved", "event", "guest_agent_packs", "err", err.Error())
	}
}

func (m *Manager) setAgentPacks(c *hostdv1.SetAgentPacks) *Error {
	if !m.agentPacksOn() {
		return errf(CodeInvalidArgument, "this host has no agent pack cache")
	}
	next := make(map[string]*agentPackWish, len(c.GetAgents()))
	for _, a := range c.GetAgents() {
		name := a.GetAgent()
		if !layer.ValidAgentName(name) {
			return errf(CodeInvalidArgument, "invalid agent name %q", name)
		}
		if v := a.GetVersion(); v != "" && v != layerNone && !layer.ValidAgentVersion(v) {
			return errf(CodeInvalidArgument, "invalid agent version %q", v)
		}
		w := &agentPackWish{
			Agent:    name,
			Version:  a.GetVersion(),
			Guests:   map[string]string{},
			Revert:   a.GetRevert(),
			Releases: map[string]agentPackSource{},
		}
		for gid, gv := range a.GetGuests() {
			if gv != "" && gv != layerNone && !layer.ValidAgentVersion(gv) {
				return errf(CodeInvalidArgument, "invalid guest agent version %q", gv)
			}
			w.Guests[gid] = gv
		}
		for _, r := range a.GetReleases() {
			if !layer.ValidAgentVersion(r.GetVersion()) {
				return errf(CodeInvalidArgument, "invalid release version %q", r.GetVersion())
			}
			url := r.GetAmd64Url()
			if m.agentPacks.cache.Arch == "arm64" {
				url = r.GetArm64Url()
			}
			w.Releases[r.GetVersion()] = agentPackSource{URL: url}
		}
		named := make([]string, 0, 1+len(w.Guests))
		named = append(named, w.Version)
		for _, v := range w.Guests {
			named = append(named, v)
		}
		for _, v := range named {
			if v != "" && v != layerNone {
				if _, ok := w.Releases[v]; !ok {
					return errf(CodeInvalidArgument, "agent %s version %s has no release", name, v)
				}
			}
		}
		next[name] = w
	}
	if err := m.d.State.PutLayer("agent_wish", next); err != nil {
		return errf(CodeInternal, "state write: %v", err)
	}
	ap := m.agentPacks
	ap.mu.Lock()
	old := ap.wishes
	ap.wishes = next
	for gid, ag := range ap.guests {
		ag.lookAt = time.Time{}
		for name, slot := range ag.Agents {
			if old[name].of(gid) != next[name].of(gid) {
				slot.Next, slot.Fails = time.Time{}, 0
			}
		}
	}
	m.saveAgentPacks()
	ap.mu.Unlock()
	m.d.Log.Info("agent packs wish", "event", "guest_agent_packs", "agents", len(next))
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		ap.cache.Keep(m.agentPacksWanted)
	}()
	return nil
}

func (m *Manager) agentPacksWanted() []string {
	ap := m.agentPacks
	ap.mu.Lock()
	defer ap.mu.Unlock()
	var out []string
	for name, w := range ap.wishes {
		for v := range w.Releases {
			out = append(out, name+"-"+v)
		}
	}
	return out
}

func (m *Manager) agentPackLoop() {
	defer m.wg.Done()
	t := time.NewTicker(m.pace(agentTickEvery))
	defer t.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-t.C:
			m.agentPackTick()
		}
	}
}

func (m *Manager) agentPackTick() {
	ap := m.agentPacks
	ap.mu.Lock()
	if len(ap.wishes) == 0 && len(ap.guests) == 0 {
		ap.mu.Unlock()
		return
	}
	wishes := make(map[string]*agentPackWish, len(ap.wishes))
	for k, v := range ap.wishes {
		wishes[k] = v
	}
	ap.mu.Unlock()

	gs, err := m.d.State.ListGuests()
	if err != nil {
		return
	}
	for _, g := range gs {
		awake := m.canReconcileWorkspace(g)
		ap.mu.Lock()
		ag := ap.guests[g.GuestID]
		if ag == nil && awake && len(wishes) > 0 {
			ag = &agentPackGuest{Agents: map[string]*agentPackSlot{}}
			ap.guests[g.GuestID] = ag
		}
		if ag == nil || ag.busy {
			ap.mu.Unlock()
			continue
		}
		if !awake {
			ag.lookAt = time.Time{}
			ap.mu.Unlock()
			continue
		}
		ag.busy = true
		ap.mu.Unlock()

		m.wg.Add(1)
		go func(g *state.Guest, ag *agentPackGuest) {
			defer m.wg.Done()
			m.agentPackStep(g, ag, wishes)
			ap.mu.Lock()
			ag.busy = false
			ap.mu.Unlock()
		}(g, ag)
	}
}

func (m *Manager) agentPackNote(g *state.Guest, ag *agentPackGuest, key, msg string, kv ...any) {
	line := fmt.Sprint(append([]any{msg}, kv...)...)
	ap := m.agentPacks
	ap.mu.Lock()
	if ag.noted == nil {
		ag.noted = map[string]string{}
	}
	if ag.noted[key] == line {
		ap.mu.Unlock()
		return
	}
	ag.noted[key] = line
	ap.mu.Unlock()
	m.log(g).Info(msg, append([]any{"event", "guest_agent_packs"}, kv...)...)
}

func (m *Manager) agentPackSettled(g *state.Guest, ag *agentPackGuest, wishes map[string]*agentPackWish, now time.Time) bool {
	ap := m.agentPacks
	ap.mu.Lock()
	defer ap.mu.Unlock()
	if !now.Before(ag.lookAt) {
		return false
	}
	for _, name := range layer.CanonicalAgents {
		w := wishes[name]
		if w == nil {
			continue
		}
		want := w.of(g.GuestID)
		if want == "" {
			continue
		}
		slot := ag.Agents[name]
		if slot == nil || slot.Version == "" {
			return false
		}
		if w.there(slot.Version, want) {
			continue
		}
		if slot.Bad[want] != "" || now.Before(slot.Next) {
			continue
		}
		return false
	}
	return true
}

func (m *Manager) agentPackStep(g *state.Guest, ag *agentPackGuest, wishes map[string]*agentPackWish) {
	now := time.Now()
	defer m.agentPackTell(g, ag, now)
	if m.agentPackSettled(g, ag, wishes, now) {
		return
	}
	a, err := m.layerCall(g.GuestID, layer.Request{Op: layer.OpAgentStatus}, nil, m.pace(layerCallLimit))
	if err != nil {
		m.agentPacks.mu.Lock()
		ag.lookAt = now.Add(m.pace(agentRetryFirst))
		m.agentPacks.mu.Unlock()
		m.agentPackNote(g, ag, "status", "agent status unavailable", "why", err.Error())
		return
	}
	if !a.OK {
		// Older repose-layer binary before I-2777 returns unknown op. Wait cleanly
		// for core-layer update without marking any agent pack bad.
		m.agentPacks.mu.Lock()
		ag.lookAt = now.Add(m.pace(agentLook))
		m.agentPacks.mu.Unlock()
		m.agentPackNote(g, ag, "status", "agent status refused", "why", a.Err)
		return
	}
	have := make(map[string]bool, len(a.Blobs))
	for _, b := range a.Blobs {
		have[b] = true
	}

	ap := m.agentPacks
	ap.mu.Lock()
	if ag.Agents == nil {
		ag.Agents = map[string]*agentPackSlot{}
	}
	for name, st := range a.Agents {
		slot := ag.Agents[name]
		if slot == nil {
			slot = &agentPackSlot{}
			ag.Agents[name] = slot
		}
		slot.Version = st.Version
		slot.BaseVersion = st.BaseVersion
		slot.Override = st.Override
		if st.Last != nil {
			slot.AttemptVersion = st.Last.Version
			slot.Result = st.Last.Result
			slot.Reason = st.Last.Reason
		}
	}
	ag.lookAt = now.Add(m.pace(agentLook))
	m.saveAgentPacks()
	ap.mu.Unlock()

	for _, name := range layer.CanonicalAgents {
		w := wishes[name]
		if w == nil {
			continue
		}
		want := w.of(g.GuestID)
		ap.mu.Lock()
		slot := ag.Agents[name]
		if slot == nil {
			slot = &agentPackSlot{}
			ag.Agents[name] = slot
		}
		slot.Target = want
		cur := slot.Version
		bad := slot.Bad[want]
		nextAt := slot.Next
		ap.mu.Unlock()

		if w.there(cur, want) {
			ap.mu.Lock()
			slot.Fails, slot.Next = 0, time.Time{}
			m.saveAgentPacks()
			ap.mu.Unlock()
			continue
		}
		if bad != "" {
			m.agentPackNote(g, ag, name, "agent pack skipped", "agent", name, "version", want, "why", "bad:"+bad)
			continue
		}
		if now.Before(nextAt) {
			continue
		}
		if want == layerNone {
			m.agentPackBack(g, ag, name, slot, now)
			continue
		}
		m.agentPackSend(g, ag, name, w, want, slot, have, now)
	}
}

func (m *Manager) agentPackLater(slot *agentPackSlot, now time.Time) {
	slot.Next = now.Add(m.pace(min(agentRetryFirst<<min(slot.Fails, 10), agentRetryMax)))
	slot.Fails++
}

func (m *Manager) agentPackBad(slot *agentPackSlot, v, reason string) {
	if slot.Bad == nil {
		slot.Bad = map[string]string{}
	}
	slot.Bad[v] = reason
	for len(slot.Bad) > agentBadKept {
		delete(slot.Bad, oldestVersion(slot.Bad))
	}
}

func (m *Manager) agentPackBack(g *state.Guest, ag *agentPackGuest, agent string, slot *agentPackSlot, now time.Time) {
	q := layer.Request{Op: layer.OpAgentBack, Agent: agent, Attempt: newAttempt(), Reason: layer.ReasonPulled}
	a, err := m.layerCall(g.GuestID, q, nil, m.pace(layerCallLimit))
	ap := m.agentPacks
	ap.mu.Lock()
	defer ap.mu.Unlock()
	if err != nil || !a.OK {
		m.agentPackLater(slot, now)
		m.saveAgentPacks()
		why := a.Err
		if err != nil {
			why = err.Error()
		}
		m.log(g).Warn("agent pack revert failed", "event", "guest_agent_packs", "agent", agent, "err", why)
		return
	}
	if st, ok := a.Agents[agent]; ok {
		slot.Version = st.Version
		slot.BaseVersion = st.BaseVersion
		slot.Override = st.Override
		if st.Last != nil {
			slot.AttemptVersion, slot.Result, slot.Reason = st.Last.Version, st.Last.Result, st.Last.Reason
		}
	}
	slot.Fails, slot.Next = 0, time.Time{}
	m.saveAgentPacks()
	m.log(g).Info("agent pack reverted", "event", "guest_agent_packs", "agent", agent, "version", slot.Version)
}

func (m *Manager) agentPackSend(g *state.Guest, ag *agentPackGuest, agent string, w *agentPackWish, v string, slot *agentPackSlot, have map[string]bool, now time.Time) {
	ap := m.agentPacks
	select {
	case ap.sends <- struct{}{}:
		defer func() { <-ap.sends }()
	default:
		return
	}
	later := func(msg string, err error) {
		ap.mu.Lock()
		m.agentPackLater(slot, now)
		m.saveAgentPacks()
		ap.mu.Unlock()
		m.log(g).Warn(msg, "event", "guest_agent_packs", "agent", agent, "version", v, "err", err.Error())
	}
	r, err := ap.cache.Ensure(m.ctx, agent, v, w.Releases[v].URL)
	if err != nil {
		later("agent pack not fetched", err)
		return
	}
	// If the guest has none of this release's blobs, stream the shared cached
	// full.pack directly from the host's page cache with zero per-guest
	// re-compression CPU or temp disk writes.
	hasAnyBlob := false
	for _, f := range r.Manifest.Files {
		if f.SHA != "" && have[f.SHA] {
			hasAnyBlob = true
			break
		}
	}
	var (
		packFile *os.File
		packSize int64
		packSHA  string
	)
	if !hasAnyBlob {
		fullPath, sz, s, ferr := ap.cache.FullPack(r)
		if ferr != nil {
			ap.cache.Drop(agent, v)
			later("agent pack not packed", ferr)
			return
		}
		f, oerr := os.Open(fullPath)
		if oerr != nil {
			later("agent pack open", oerr)
			return
		}
		packFile, packSize, packSHA = f, sz, s
		defer func() { _ = packFile.Close() }()
	} else {
		if err := os.MkdirAll(ap.cache.Dir, 0o755); err != nil {
			later("agent pack dir", err)
			return
		}
		f, terr := os.CreateTemp(ap.cache.Dir, ".pack-*")
		if terr != nil {
			later("agent pack temp", terr)
			return
		}
		packPath := f.Name()
		defer func() {
			_ = f.Close()
			_ = os.Remove(packPath)
		}()
		h := sha256.New()
		if err := r.WritePack(io.MultiWriter(f, h), have); err != nil {
			ap.cache.Drop(agent, v)
			later("agent pack not packed", err)
			return
		}
		st, serr := f.Stat()
		if serr != nil {
			later("agent pack stat", serr)
			return
		}
		if _, serr := f.Seek(0, io.SeekStart); serr != nil {
			later("agent pack seek", serr)
			return
		}
		packFile, packSize, packSHA = f, st.Size(), hex.EncodeToString(h.Sum(nil))
	}
	t0 := time.Now()
	q := layer.Request{
		Op:      layer.OpAgentApply,
		Agent:   agent,
		Attempt: newAttempt(),
		Version: v,
		Size:    packSize,
		SHA:     packSHA,
	}
	a, err := m.layerCallStream(g.GuestID, q, packFile, m.pace(agentSendLimit))
	if err != nil {
		later("agent pack not taken", err)
		return
	}
	ap.mu.Lock()
	if as, ok := a.Agents[agent]; ok {
		slot.Version = as.Version
		slot.BaseVersion = as.BaseVersion
		slot.Override = as.Override
		if as.Last != nil {
			slot.AttemptVersion, slot.Result, slot.Reason = as.Last.Version, as.Last.Result, as.Last.Reason
		}
	}
	if !a.OK {
		reason := layer.Reason(a.Err)
		slot.AttemptVersion, slot.Result, slot.Reason = v, layer.ResultRefused, reason
		m.agentPackLater(slot, now)
		switch reason {
		case layer.ReasonSignature, layer.ReasonPack, layer.ReasonArch, layer.ReasonTooOld, layer.ReasonSelfcheck:
			m.agentPackBad(slot, v, reason)
		}
		m.saveAgentPacks()
		ap.mu.Unlock()
		m.log(g).Warn("agent pack refused", "event", "guest_agent_packs", "agent", agent, "version", v, "reason", reason)
		return
	}
	slot.Fails, slot.Next = 0, time.Time{}
	delete(slot.Bad, v)
	m.saveAgentPacks()
	ap.mu.Unlock()
	m.log(g).Info("agent pack applied", "event", "guest_agent_packs", "agent", agent, "version", v, "bytes", packSize, "ms", time.Since(t0).Milliseconds())
}

func (m *Manager) forgetAgentPacks(id string) {
	if m.agentPacks == nil {
		return
	}
	ap := m.agentPacks
	ap.mu.Lock()
	if _, ok := ap.guests[id]; ok {
		delete(ap.guests, id)
		m.saveAgentPacks()
	}
	ap.mu.Unlock()
}

func (m *Manager) agentPackReport(g *state.Guest) *hostdv1.GuestAgentPacks {
	if m.agentPacks == nil {
		return nil
	}
	ap := m.agentPacks
	ap.mu.Lock()
	defer ap.mu.Unlock()
	ag := ap.guests[g.GuestID]
	if ag == nil || len(ag.Agents) == 0 {
		return nil
	}
	names := make([]string, 0, len(ag.Agents))
	for name := range ag.Agents {
		names = append(names, name)
	}
	slices.Sort(names)
	out := &hostdv1.GuestAgentPacks{GuestId: g.GuestID}
	for _, name := range names {
		slot := ag.Agents[name]
		if slot == nil || slot.Version == "" {
			continue
		}
		want := ""
		if w := ap.wishes[name]; w != nil {
			want = w.of(g.GuestID)
		}
		out.Agents = append(out.Agents, &hostdv1.GuestAgentPack{
			Agent:          name,
			Version:        slot.Version,
			Target:         want,
			AttemptVersion: slot.AttemptVersion,
			Result:         slot.Result,
			Reason:         slot.Reason,
		})
	}
	if len(out.Agents) == 0 {
		return nil
	}
	return out
}

func (m *Manager) agentPackTell(g *state.Guest, ag *agentPackGuest, now time.Time) {
	r := m.agentPackReport(g)
	if r == nil {
		return
	}
	var sb strings.Builder
	for _, a := range r.Agents {
		fmt.Fprintf(&sb, "%s=%s:%s:%s:%s:%s;", a.Agent, a.Version, a.Target, a.AttemptVersion, a.Result, a.Reason)
	}
	key := sb.String()
	ap := m.agentPacks
	ap.mu.Lock()
	same := key == ag.told && now.Sub(ag.toldAt) < time.Hour
	if !same {
		ag.told, ag.toldAt = key, now
	}
	ap.mu.Unlock()
	if !same {
		m.emitEvent(&hostdv1.Event_GuestAgentPacks{GuestAgentPacks: r})
	}
}
