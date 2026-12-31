package guest

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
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
	"github.com/heracraft/repose/internal/hostd/vsockclient"
	"github.com/heracraft/repose/internal/layer"
	"github.com/heracraft/repose/internal/machost"
)

// The host's half of the core layer (DECISIONS I-2688, contract
// docs/interfaces/guest-layer.md): it brings the updater to a guest that
// has none, sends the wanted release, gives its word when guestd, the
// Workspace daemon and ssh work, and remembers which release failed where.
//
// The machine decides about itself: it goes back with no word from here.
// What is decided here is only whether to send a release to it again. So a
// release is marked bad for a guest only on what this hostd saw from the
// start of the window to its end. Whether one that fails goes to other
// machines is the api's to say: it sees all of them.

const (
	// FeatureGuestLayer is in Hello.features when hostd takes SetLayer.
	FeatureGuestLayer = "guest_layer"

	layerTickEvery = time.Second
	// layerSoak is how long a release must answer without a miss.
	layerSoak = 20 * time.Second
	// layerCalm is how often a settled guest's guestd is asked.
	layerCalm = 10 * time.Second
	// layerLook is how often its updater is asked all the same: a machine
	// can go back without this host having a part in it.
	layerLook   = 5 * time.Minute
	layerMisses = 3
	// layerGap is the longest hostd may look away and still say that it
	// watched a window. A look at a machine that answers nothing takes the
	// limits of two calls; more than that is a host that slept or stood
	// still. A restart of hostd and a rest of the guest always count.
	layerGap = 25 * time.Second

	layerCallLimit  = 8 * time.Second
	layerProbeLimit = 10 * time.Second
	layerSendLimit  = 2 * time.Minute
	// layerSends bounds packs under way. A guest that reads slowly holds
	// one for layerSendLimit and then waits out its backoff, so it cannot
	// keep the others from theirs.
	layerSends = 4

	layerRetryFirst = 30 * time.Second
	layerRetryMax   = 30 * time.Minute
	// A second silence of guestd on one release within this time sends the
	// machine back; the first restarts guestd.
	layerSilentAgain = 30 * time.Minute
	layerBadKept     = 16
	// layerTrial is how long the idle pause leaves a guest alone after hostd
	// sent it something. It is this clock's and nothing the guest says makes it
	// longer.
	layerTrial = 2 * time.Minute
	// layerSSHLimit is how long sshd has to show its banner.
	layerSSHLimit = 3 * time.Second
	// layerInstallsTold is how many times the updater may fail to arrive
	// before the api is told.
	layerInstallsTold = 3

	guestUpdater = "/run/repose/rw/services/.layer/boot"
)

// pace scales the waits of the layer's rules; tests shorten them together.
func (m *Manager) pace(d time.Duration) time.Duration {
	if m.cfg.LayerSecond > 0 {
		return time.Duration(float64(d) * m.cfg.LayerSecond.Seconds())
	}
	return d
}

// layerWish is the last SetLayer.
type layerWish struct {
	Releases map[string]layerSource `json:"releases"`
	Version  string                 `json:"version"`
	Guests   map[string]string      `json:"guests,omitempty"`
	Revert   bool                   `json:"revert,omitempty"`
	Floor    string                 `json:"floor,omitempty"`
}

// layerNone is the wish for a machine's own files, with no layer.
const layerNone = "base"

// there reports whether a machine whose files are current has what it should.
// Bases and layers share one numbering, and a base carries the layer of its
// day (DECISIONS I-2687): a machine that starts on a base as new as the wish
// needs nothing, and only a revert goes below it.
func (w *layerWish) there(current, want string) bool {
	if want == "" || current == want {
		return true
	}
	b, ok := strings.CutPrefix(current, layer.BasePrefix)
	if want == layerNone {
		return ok
	}
	return ok && !w.Revert && machost.CompareVersions(b, want) >= 0
}

type layerSource struct {
	URL         string `json:"url"`
	Security    bool   `json:"security,omitempty"`
	ForceAfterS int    `json:"force_after_s,omitempty"`
}

func (w *layerWish) of(guest string) string {
	if v, ok := w.Guests[guest]; ok {
		return v
	}
	return w.Version
}

// layerGuest is what hostd keeps of one guest's layer over its restarts.
type layerGuest struct {
	Attempt string            `json:"attempt,omitempty"` // sent, its end not seen
	Version string            `json:"version,omitempty"` // of that attempt
	Back    bool              `json:"back,omitempty"`    // true when Attempt is OpBack
	Current string            `json:"current,omitempty"`
	Good    string            `json:"good,omitempty"` // what all of the guest runs
	Bad     map[string]string `json:"bad,omitempty"`  // version to reason
	Strikes map[string]int    `json:"strikes,omitempty"`
	Fails   int               `json:"fails,omitempty"`
	Next    time.Time         `json:"next,omitzero"`
	Ended   string            `json:"ended,omitempty"` // the version Result is about
	Result  string            `json:"result,omitempty"`
	Reason  string            `json:"reason,omitempty"`
	// NoSSH: port 22 did not answer before the attempt, so the release is not
	// judged by it.
	NoSSH bool `json:"no_ssh,omitempty"`
	// SilentOn and SilentAt are the release whose guestd was restarted for
	// silence, and when.
	SilentOn string    `json:"silent_on,omitempty"`
	SilentAt time.Time `json:"silent_at,omitzero"`

	// Of this hostd's own time.
	busy    bool
	proving bool
	// settled is true once this hostd has seen the machine in no phase. In
	// any other the machine may ask for the word, whosever attempt it is.
	settled bool
	// hush is when the guest is asked again, once there is time.
	hush     time.Time
	sentAt   time.Time
	watch    layerWatch
	goodFrom time.Time
	misses   int
	calmAt   time.Time
	lookAt   time.Time
	noted    string
	told     string // the last GuestLayer event, and when
	toldAt   time.Time
	// installs counts tries to bring the updater since the port answered.
	installs  int
	installAt time.Time
}

// layerWatch says whether this hostd looked at one attempt all along.
type layerWatch struct {
	attempt string
	last    time.Time
	gap     bool
}

func (w *layerWatch) look(attempt string, now time.Time, gap time.Duration) {
	if w.attempt != attempt {
		*w = layerWatch{attempt: attempt, gap: true} // met half way
	}
	if !w.last.IsZero() && now.Sub(w.last) > gap {
		w.gap = true
	}
	w.last = now
}

func (w *layerWatch) whole(attempt string, now time.Time, gap time.Duration) bool {
	return w.attempt == attempt && attempt != "" && !w.gap && now.Sub(w.last) <= gap
}

type layerState struct {
	mu     sync.Mutex
	wish   *layerWish
	guests map[string]*layerGuest
	cache  *layerimg.Cache
	sends  chan struct{}
}

// layerArch is the guests' architecture on a host of this one.
func layerArch(host string) string {
	if host == "aarch64" {
		return "arm64"
	}
	return "amd64"
}

// layerOn reports whether this host can hold layers.
func (m *Manager) layerOn() bool { return m.lay.cache != nil }

func (m *Manager) loadLayers() {
	m.lay = &layerState{guests: map[string]*layerGuest{}, sends: make(chan struct{}, layerSends)}
	if !m.ErofsOn() || m.d.State == nil {
		return
	}
	keys := m.d.LayerKeys
	if keys == nil {
		keys = layer.TrustedKeys()
	}
	m.lay.cache = &layerimg.Cache{Dir: filepath.Join(m.d.Images.Dir, "layer"), Arch: layerArch(hostinfo.Arch()), Keys: keys}
	var w layerWish
	if err := m.d.State.GetLayer("wish", &w); err == nil {
		m.lay.wish = &w
	}
	if err := m.d.State.GetLayer("guests", &m.lay.guests); err != nil && !errors.Is(err, state.ErrNotFound) {
		m.d.Log.Error("layer state not read", "event", "guest_layer", "err", err.Error())
	}
}

// saveLayers is called with lay.mu held.
func (m *Manager) saveLayers() {
	if err := m.d.State.PutLayer("guests", m.lay.guests); err != nil {
		m.d.Log.Error("layer state not saved", "event", "guest_layer", "err", err.Error())
	}
}

func (m *Manager) setLayer(c *hostdv1.SetLayer) *Error {
	if !m.layerOn() {
		return errf(CodeInvalidArgument, "this host has no layer cache")
	}
	w := &layerWish{Releases: map[string]layerSource{}, Version: c.GetVersion(), Guests: c.GetGuests(), Revert: c.GetRevert()}
	for _, r := range c.GetReleases() {
		if !layer.ValidVersion(r.GetVersion()) {
			return errf(CodeInvalidArgument, "layer version")
		}
		url := r.GetAmd64Url()
		if m.lay.cache.Arch == "arm64" {
			url = r.GetArm64Url()
		}
		w.Releases[r.GetVersion()] = layerSource{URL: url, Security: r.GetSecurity(), ForceAfterS: int(min(r.GetForceAfterS(), 7*86400))}
	}
	m.lay.mu.Lock()
	if m.lay.wish != nil {
		w.Floor = m.lay.wish.Floor
	}
	m.lay.mu.Unlock()
	if f := c.GetFloor(); f != "" {
		if !layer.ValidVersion(f) {
			return errf(CodeInvalidArgument, "layer floor")
		}
		if w.Floor == "" || machost.CompareVersions(f, w.Floor) > 0 {
			w.Floor = f
		}
	}
	named := []string{w.Version}
	for _, v := range w.Guests {
		named = append(named, v)
	}
	for _, v := range named {
		if _, ok := w.Releases[v]; !ok && v != "" && v != layerNone {
			return errf(CodeInvalidArgument, "a layer version has no release")
		}
	}
	if err := m.d.State.PutLayer("wish", w); err != nil {
		return errf(CodeInternal, "state write: %v", err)
	}
	m.lay.mu.Lock()
	old := m.lay.wish
	m.lay.wish = w
	for id, g := range m.lay.guests {
		g.settled, g.hush = false, time.Time{} // look at each before anything is concluded from what it was
		if old == nil || old.of(id) != w.of(id) {
			g.Next, g.Fails = time.Time{}, 0 // another release owes nothing to the last one's failures
		}
	}
	m.saveLayers()
	m.lay.mu.Unlock()
	m.d.Log.Info("layer wish", "event", "guest_layer", "version", w.Version, "guests", len(w.Guests), "revert", w.Revert)
	m.wg.Add(1)
	go func() { // it may have to wait for a download
		defer m.wg.Done()
		m.lay.cache.Keep(m.layersWanted)
	}()
	return nil
}

// layersWanted are the versions this host may need again.
func (m *Manager) layersWanted() []string {
	m.lay.mu.Lock()
	defer m.lay.mu.Unlock()
	var o []string
	for v := range m.lay.wish.Releases {
		o = append(o, v)
	}
	for _, g := range m.lay.guests { // its features are read from the manifest
		o = append(o, g.Good)
	}
	return o
}

func (m *Manager) layerLoop() {
	defer m.wg.Done()
	t := time.NewTicker(m.pace(layerTickEvery))
	defer t.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-t.C:
			m.layerTick()
		}
	}
}

func (m *Manager) layerTick() {
	l := m.lay
	l.mu.Lock()
	w := l.wish
	l.mu.Unlock()
	if w == nil {
		return
	}
	gs, err := m.d.State.ListGuests()
	if err != nil {
		return
	}
	for _, g := range gs {
		awake := g.State == StateStarting && isErofs(g) || m.canReconcileWorkspace(g)
		l.mu.Lock()
		lg := l.guests[g.GuestID]
		if lg == nil && awake && w.of(g.GuestID) != "" {
			lg = &layerGuest{}
			l.guests[g.GuestID] = lg
		}
		if lg == nil || lg.busy {
			l.mu.Unlock()
			continue
		}
		if !awake { // what was seen before a rest says nothing after it
			lg.watch.gap, lg.settled, lg.goodFrom, lg.misses, lg.calmAt, lg.hush = true, false, time.Time{}, 0, time.Time{}, time.Time{}
			l.mu.Unlock()
			continue
		}
		lg.busy = true
		l.mu.Unlock()
		m.wg.Add(1)
		go func(g *state.Guest) {
			defer m.wg.Done()
			m.layerStep(g, lg, w)
			l.mu.Lock()
			lg.busy = false
			l.mu.Unlock()
		}(g)
	}
}

// layerNote logs a state once and not at each look.
func (m *Manager) layerNote(g *state.Guest, lg *layerGuest, msg string, kv ...any) {
	line := fmt.Sprint(append([]any{msg}, kv...)...)
	if line == lg.noted {
		return
	}
	lg.noted = line
	m.log(g).Info(msg, append([]any{"event", "guest_layer"}, kv...)...)
}

var errNoUpdater = errors.New("no updater on the port")

// layerCall is one call on the updater's port. Its limit holds for all of
// it, whatever the guest does.
func (m *Manager) layerCall(id string, q layer.Request, body []byte, limit time.Duration) (layer.Answer, error) {
	var r io.Reader
	if len(body) > 0 {
		r = bytes.NewReader(body)
	}
	return m.layerCallStream(id, q, r, limit)
}

// layerCallStream streams a pack body directly from an io.Reader onto the
// updater's vsock connection so large packs (such as 250 MB+ agent CLIs) use
// constant memory in hostd regardless of concurrency (DECISIONS I-2777).
func (m *Manager) layerCallStream(id string, q layer.Request, body io.Reader, limit time.Duration) (layer.Answer, error) {
	var a layer.Answer
	ctx, cancel := context.WithTimeout(m.ctx, limit)
	defer cancel()
	c, err := (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(m.guestDir(id), "vsock.sock"))
	if err != nil {
		return a, err
	}
	defer func() { _ = c.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	in := bufio.NewReader(io.LimitReader(c, layer.MaxAnswerBytes))
	if _, err := fmt.Fprintf(c, "CONNECT %d\n", layer.Port); err != nil {
		return a, errNoUpdater
	}
	if l, err := in.ReadString('\n'); err != nil || !strings.HasPrefix(l, "OK ") {
		if ctx.Err() != nil {
			return a, errors.New("the updater does not answer")
		}
		return a, errNoUpdater
	}
	line, err := json.Marshal(q)
	if err != nil {
		return a, err
	}
	if _, err := c.Write(append(line, '\n')); err != nil {
		return a, errors.New("the updater stopped reading")
	}
	if body != nil {
		buf := make([]byte, 256<<10)
		if _, err := io.CopyBuffer(c, body, buf); err != nil {
			return a, errors.New("the updater stopped reading")
		}
	}
	if err := json.NewDecoder(in).Decode(&a); err != nil {
		return a, errors.New("the updater gave no whole answer")
	}
	return a, cleanAnswer(&a)
}

// cleanAnswer keeps a guest's text out of logs, the database and the wire:
// versions and words of ours pass, anything else is refused or replaced.
func cleanAnswer(a *layer.Answer) error {
	okVersion := func(v string) bool {
		return v == "" || layer.ValidVersion(strings.TrimPrefix(v, layer.BasePrefix))
	}
	if !okVersion(a.Current) || !okVersion(a.Good) || !okVersion(a.To) {
		return errors.New("the updater names a version that is none")
	}
	switch a.Phase {
	case layer.PhaseSettled, layer.PhaseTrying, layer.PhaseDaemon, layer.PhaseBack:
	default:
		return errors.New("the updater names a phase that is none")
	}
	a.Err, a.Updater = layer.Reason(a.Err), ""
	if a.Last != nil {
		a.Last.Reason = layer.Reason(a.Last.Reason)
		switch a.Last.Result {
		case layer.ResultGood, layer.ResultBack, layer.ResultRefused:
		default:
			a.Last = nil
		}
	}
	if a.Last != nil && !okVersion(a.Last.Version) {
		a.Last = nil
	}
	if p := a.Proving; p != nil {
		if len(p.Nonce) != 32 {
			a.Proving = nil
		} else if !slices.Contains([]string{"release", "daemon", "back", "start"}, p.Phase) {
			p.Phase = "other"
		}
	}
	if len(a.Agents) > 0 {
		clean := make(map[string]layer.AgentStatus, len(a.Agents))
		okAgentVer := func(v string) bool {
			return v == "" || v == "base" || layer.ValidAgentVersion(strings.TrimPrefix(v, layer.BasePrefix))
		}
		for name, st := range a.Agents {
			if !layer.ValidAgentName(name) || !okAgentVer(st.Version) || !okAgentVer(st.BaseVersion) {
				continue
			}
			if st.Last != nil {
				st.Last.Reason = layer.Reason(st.Last.Reason)
				switch st.Last.Result {
				case layer.ResultGood, layer.ResultBack, layer.ResultRefused:
				default:
					st.Last = nil
				}
				if st.Last != nil && !okAgentVer(st.Last.Version) {
					st.Last = nil
				}
			}
			clean[name] = st
		}
		a.Agents = clean
	}
	return nil
}

func (m *Manager) layerSession(id string) vsockclient.Session {
	if mon := m.monitorOf(id); mon != nil {
		return mon.current()
	}
	return nil
}

// layerProbe asks the guest, through guestd, whether guestd and Workspace of
// the version in place work.
func (m *Manager) layerProbe(id string) error {
	sess := m.layerSession(id)
	if sess == nil {
		return errors.New("guestd")
	}
	ctx, cancel := context.WithTimeout(m.ctx, layerProbeLimit)
	defer cancel()
	r, err := sess.Exec(ctx, []string{guestUpdater, "probe"}, uint32(layerProbeLimit/time.Second)-1, "")
	if err != nil {
		return errors.New("guestd")
	}
	switch r.GetExitCode() {
	case 0:
		return nil
	case 11:
		return errors.New("workspace")
	}
	return errors.New("guestd")
}

// guestDialer is a network whose guests the host's own does not reach: a Mac's.
type guestDialer interface {
	DialGuestSSH(ctx context.Context, ip string) (net.Conn, error)
}

// layerSSH looks at ssh the way a person comes in, from outside the machine: a
// release can leave sshd well and its port shut.
func (m *Manager) layerSSH(g *state.Guest) error {
	dial := func(ctx context.Context, ip string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(ip, "22"))
	}
	if n, ok := m.d.Net.(guestDialer); ok {
		dial = n.DialGuestSSH
	}
	ctx, cancel := context.WithTimeout(m.ctx, layerSSHLimit)
	defer cancel()
	c, err := dial(ctx, g.IP)
	if err != nil {
		return errors.New("ssh")
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(layerSSHLimit))
	b := make([]byte, 4)
	if _, err := io.ReadFull(c, b); err != nil || string(b) != "SSH-" {
		return errors.New("ssh")
	}
	return nil
}

func newAttempt() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b) // never fails (crypto/rand)
	return hex.EncodeToString(b)
}

// layerStep does the next thing for one guest. Every call in it is bounded.
func (m *Manager) layerStep(g *state.Guest, lg *layerGuest, w *layerWish) {
	id, l, now := g.GuestID, m.lay, time.Now()
	want := w.of(id)
	defer m.layerTell(g, lg, now)
	// A guest where the wish came true is asked through guestd's own
	// session, and its updater is not started for it.
	l.mu.Lock()
	settled, hush := lg.settled, lg.hush // a new wish clears both meanwhile
	l.mu.Unlock()
	if now.Before(hush) {
		return
	}
	calm := lg.Attempt == "" && settled && now.Before(lg.lookAt) && !lg.proving && g.State == StateRunning && lg.Current != ""
	if calm && lg.misses == 0 && (w.there(lg.Current, want) || !m.layerMaySend(g, lg, w, want, now)) {
		if now.Before(lg.calmAt) {
			return
		}
		lg.calmAt = now.Add(m.pace(layerCalm))
		if m.layerPing(id) == nil {
			return
		}
	}
	a, err := m.layerCall(id, layer.Request{Op: layer.OpStatus}, nil, m.pace(layerCallLimit))
	if err != nil {
		if lg.Attempt != "" {
			lg.watch.look(lg.Attempt, now, m.pace(layerGap)) // looking and getting nothing is watching
		}
		lg.goodFrom = time.Time{}
		l.mu.Lock()
		lg.settled = false
		l.mu.Unlock()
		if errors.Is(err, errNoUpdater) && lg.Attempt == "" && g.State == StateRunning && want != layerNone && !w.there(layer.BasePrefix+g.BaseVersion, want) {
			if m.layerMaySend(g, lg, w, want, now) {
				m.layerInstall(g, lg, now)
			}
			return
		}
		m.layerNote(g, lg, "updater silent", "why", err.Error())
		return
	}
	if lg.Current != a.Current || lg.Good != a.Good {
		l.mu.Lock()
		lg.Current, lg.Good = a.Current, a.Good
		m.saveLayers()
		l.mu.Unlock()
	}
	lg.installAt, lg.lookAt = time.Time{}, now.Add(m.pace(layerLook))
	here := lg.Attempt != "" && (a.Attempt == lg.Attempt || a.Queued == lg.Attempt)
	if here {
		lg.watch.look(lg.Attempt, now, m.pace(layerGap))
	}
	l.mu.Lock()
	lg.installs = 0
	lg.proving, lg.settled = a.Proving != nil, a.Phase == layer.PhaseSettled && a.Queued == ""
	if a.Phase == layer.PhaseDaemon && !lg.proving {
		lg.hush = now.Add(m.pace(layerCalm)) // somebody works in Workspace, for hours perhaps
	}
	l.mu.Unlock()
	if a.Proving != nil {
		lg.misses = 0
		m.layerWord(g, lg, a, now)
		return
	}
	lg.goodFrom = time.Time{}
	if a.Last != nil && lg.Attempt != "" && a.Last.Attempt == lg.Attempt && a.Phase != layer.PhaseTrying && a.Phase != layer.PhaseBack {
		m.layerEnded(g, lg, a, *a.Last, now)
	} else if a.Last != nil && lg.Attempt == "" && a.Last.Attempt == "" && a.Last.Result == layer.ResultBack && a.Last.Version == want && a.Current != want {
		m.layerEnded(g, lg, a, *a.Last, now) // it went back by itself, at a start
	}
	if g.State != StateRunning || a.Queued != "" || a.Phase == layer.PhaseTrying || a.Phase == layer.PhaseBack {
		return
	}
	if m.layerPing(id) != nil {
		m.layerSilent(g, lg, a, now)
		return
	}
	lg.misses = 0
	lg.calmAt = now.Add(m.pace(layerCalm))
	if lg.Attempt != "" && !here {
		// The machine knows nothing of what was sent: it was cut off before
		// the machine had it.
		l.mu.Lock()
		lg.Attempt, lg.Back = "", false
		m.layerLater(lg, now)
		m.saveLayers()
		l.mu.Unlock()
		return
	}
	if a.Queued != "" || w.there(a.Current, want) || lg.Attempt != "" && lg.Version == want || !m.layerMaySend(g, lg, w, want, now) {
		return
	}
	if want == layerNone {
		m.layerBack(g, lg, a.Current, layer.ReasonPulled, now)
		return
	}
	m.layerSend(g, lg, w, want, now)
}

// layerBack sends a machine one step back. The wish for no layer takes one
// or two of them.
func (m *Manager) layerBack(g *state.Guest, lg *layerGuest, from, reason string, now time.Time) {
	q := layer.Request{Op: layer.OpBack, Attempt: newAttempt(), Reason: reason}
	m.lay.mu.Lock()
	lg.Attempt, lg.Version, lg.Back = q.Attempt, from, true
	lg.watch, lg.sentAt, lg.hush = layerWatch{attempt: q.Attempt, last: now}, now, time.Time{}
	m.saveLayers()
	m.lay.mu.Unlock()
	a, err := m.layerCall(g.GuestID, q, nil, m.pace(layerCallLimit))
	m.log(g).Warn("guest sent back", "event", "guest_layer", "from", from, "reason", reason, "ok", err == nil && a.OK)
}

func (m *Manager) layerPing(id string) error {
	sess := m.layerSession(id)
	if sess == nil {
		return errors.New("no session")
	}
	ctx, cancel := context.WithTimeout(m.ctx, 4*time.Second)
	defer cancel()
	_, err := sess.Ping(ctx)
	return err
}

// layerWord watches a machine that waits for the host's word and gives it.
func (m *Manager) layerWord(g *state.Guest, lg *layerGuest, a layer.Answer, now time.Time) {
	if err := m.layerProbe(g.GuestID); err != nil {
		lg.goodFrom = time.Time{} // any miss starts the soak again
		// Said in so many words: the machine must not read a hostd that is
		// away, or only asked how it is, as one that is not content.
		_, _ = m.layerCall(g.GuestID, layer.Request{Op: layer.OpDoubt, Nonce: a.Proving.Nonce}, nil, m.pace(layerCallLimit))
		m.layerNote(g, lg, "no word yet", "phase", a.Proving.Phase, "on", a.Current, "why", err.Error())
		return
	}
	if lg.goodFrom.IsZero() {
		lg.goodFrom = now
	}
	soak := m.pace(layerSoak)
	if a.Proving.Phase == "back" || a.Proving.Phase == "start" {
		soak = 0
	}
	if time.Since(lg.goodFrom) < soak {
		return
	}
	// A step back and a start need guestd alone, and a daemon that comes later
	// has no part in ssh.
	if a.Proving.Phase == "release" && !lg.NoSSH && m.layerSSH(g) != nil {
		_, _ = m.layerCall(g.GuestID, layer.Request{Op: layer.OpDoubt, Nonce: a.Proving.Nonce}, nil, m.pace(layerCallLimit))
		m.layerNote(g, lg, "no word yet", "phase", a.Proving.Phase, "on", a.Current, "why", "ssh")
		return
	}
	_, err := m.layerCall(g.GuestID, layer.Request{Op: layer.OpConfirm, Nonce: a.Proving.Nonce}, nil, m.pace(layerCallLimit))
	m.layerNote(g, lg, "word given", "phase", a.Proving.Phase, "on", a.Current, "ok", err == nil)
}

// layerEnded takes an attempt's result in.
func (m *Manager) layerEnded(g *state.Guest, lg *layerGuest, a layer.Answer, o layer.Outcome, now time.Time) {
	l := m.lay
	l.mu.Lock()
	defer l.mu.Unlock()
	v, wasBack := lg.Version, lg.Back
	if lg.Attempt == "" {
		v = o.Version
		if lg.Result == o.Result && lg.Reason == o.Reason && now.Before(lg.Next) {
			return // seen
		}
	} else if o.Version != v || o.Result == layer.ResultGood && (wasBack || a.Current != v) {
		o.Version, o.Result, o.Reason = v, layer.ResultBack, layer.ReasonUnconfirmed
	}
	watched := lg.watch.whole(lg.Attempt, now, m.pace(layerGap))
	if o.Reason == layer.ReasonHostAbsent && watched {
		o.Reason = layer.ReasonPortSilent // nobody called, it says, and this hostd did
	}
	lg.Attempt, lg.Version, lg.Back, lg.Ended, lg.Result, lg.Reason = "", "", false, v, o.Result, o.Reason
	m.log(g).Info("layer attempt ended", "event", "guest_layer", "version", v, "result", o.Result, "reason", o.Reason, "watched", watched)
	if o.Result == layer.ResultGood {
		lg.Fails, lg.Next = 0, time.Time{}
		delete(lg.Strikes, v)
		m.saveLayers()
		return
	}
	if o.Result == layer.ResultBack && o.Reason == layer.ReasonPulled && a.Current != v {
		m.saveLayers()
		return // it did what it was told; a second step may follow at once
	}
	m.layerLater(lg, now)
	switch o.Reason {
	case layer.ReasonSignature, layer.ReasonPack, layer.ReasonArch, layer.ReasonTooOld, layer.ReasonSelfcheck:
		// The machine looked at the bytes: time changes nothing.
		m.layerBad(lg, v, o.Reason)
	case layer.ReasonSilent:
		m.layerBad(lg, v, o.Reason) // this hostd counted the silence, twice
	case layer.ReasonAtStart:
		// A slow host can look like this once.
		if lg.Strikes == nil {
			lg.Strikes = map[string]int{}
		}
		if lg.Strikes[v]++; lg.Strikes[v] > 1 {
			m.layerBad(lg, v, o.Reason)
		}
	default:
		if watched && layer.ReleaseAtFault(o.Reason) {
			m.layerBad(lg, v, o.Reason)
		}
	}
	m.saveLayers()
}

func (m *Manager) layerLater(lg *layerGuest, now time.Time) {
	lg.Next = now.Add(m.pace(min(layerRetryFirst<<min(lg.Fails, 10), layerRetryMax)))
	lg.Fails++
}

// layerBad marks a version bad for one guest. A guest can lie, so what it says
// stops nobody else here.
func (m *Manager) layerBad(lg *layerGuest, v, reason string) {
	if lg.Bad == nil {
		lg.Bad = map[string]string{}
	}
	lg.Bad[v] = reason
	for len(lg.Bad) > layerBadKept {
		delete(lg.Bad, oldestVersion(lg.Bad))
	}
}

func oldestVersion[T any](in map[string]T) string {
	old := ""
	for v := range in {
		if old == "" || layerOlder(v, old) {
			old = v
		}
	}
	return old
}

func layerOlder(a, b string) bool { return machost.CompareVersions(a, b) < 0 }

// layerSilent is the rule for a machine that was confirmed and whose guestd
// then stops answering: a restart first, the way back the second time.
func (m *Manager) layerSilent(g *state.Guest, lg *layerGuest, a layer.Answer, now time.Time) {
	lg.misses++
	m.layerNote(g, lg, "guestd silent", "on", a.Current, "misses", lg.misses)
	if lg.misses < layerMisses {
		m.lay.mu.Lock()
		lg.hush = now.Add(m.pace(layerCalm))
		m.lay.mu.Unlock()
		return
	}
	lg.misses = 0
	l := m.lay
	l.mu.Lock()
	again := lg.SilentOn == a.Current && now.Sub(lg.SilentAt) < layerSilentAgain && !strings.HasPrefix(a.Current, layer.BasePrefix)
	lg.SilentOn, lg.SilentAt = a.Current, now
	if again {
		lg.SilentOn = ""
	}
	m.saveLayers()
	l.mu.Unlock()
	if again {
		m.layerBack(g, lg, a.Current, layer.ReasonSilent, now)
		return
	}
	_, err := m.layerCall(g.GuestID, layer.Request{Op: layer.OpRestartGuestd}, nil, m.pace(time.Minute))
	m.log(g).Warn("guestd silent", "event", "guest_layer", "did", "restart", "on", a.Current, "ok", err == nil)
}

// layerMaySend says whether a release may go to a guest now.
func (m *Manager) layerMaySend(g *state.Guest, lg *layerGuest, w *layerWish, v string, now time.Time) bool {
	l := m.lay
	l.mu.Lock()
	defer l.mu.Unlock()
	why := ""
	// A hold keeps new releases out. It does not keep a machine on one that was
	// taken back.
	down := v == layerNone || layerOlder(v, strings.TrimPrefix(lg.Current, layer.BasePrefix))
	switch {
	case lg.Bad[v] != "":
		why = "bad"
	case w.Floor != "" && v != layerNone && machost.CompareVersions(v, w.Floor) < 0:
		why = "below_floor"
	case !down && !w.Releases[v].Security && m.workspaceHeld():
		why = "held"
	case now.Before(lg.Next):
		return false
	}
	if why != "" {
		m.layerNote(g, lg, "layer not sent", "version", v, "why", why)
	}
	return why == ""
}

func (m *Manager) layerSend(g *state.Guest, lg *layerGuest, w *layerWish, v string, now time.Time) {
	l := m.lay
	select {
	case l.sends <- struct{}{}:
		defer func() { <-l.sends }()
	default:
		return // the next tick asks again
	}
	later := func(msg string, err error) {
		l.mu.Lock()
		m.layerLater(lg, now)
		m.saveLayers()
		l.mu.Unlock()
		m.log(g).Warn(msg, "event", "guest_layer", "version", v, "err", err.Error())
	}
	r, err := l.cache.Ensure(m.ctx, v, w.Releases[v].URL)
	if err != nil {
		later("layer not fetched", err)
		return
	}
	a, err := m.layerCall(g.GuestID, layer.Request{Op: layer.OpHave}, nil, m.pace(layerCallLimit))
	if err != nil {
		later("layer not sent", err)
		return
	}
	have := map[string]bool{}
	for _, b := range a.Blobs {
		have[b] = true
	}
	packFile, err := os.CreateTemp(m.lay.cache.Dir, ".pack-*")
	if err != nil {
		later("layer temp pack", err)
		return
	}
	packPath := packFile.Name()
	defer func() {
		_ = packFile.Close()
		_ = os.Remove(packPath)
	}()
	h := sha256.New()
	if err := r.WritePack(io.MultiWriter(packFile, h), have); err != nil {
		l.cache.Drop(v)
		later("layer not packed", err)
		return
	}
	st, err := packFile.Stat()
	if err != nil {
		later("layer pack stat", err)
		return
	}
	if _, err := packFile.Seek(0, io.SeekStart); err != nil {
		later("layer pack seek", err)
		return
	}
	noSSH := true
	for range 3 {
		if noSSH = m.layerSSH(g) != nil; !noSSH {
			break
		}
	}
	t0 := time.Now()
	q := layer.Request{Op: layer.OpApply, Attempt: newAttempt(), Version: v, Size: st.Size(), SHA: hex.EncodeToString(h.Sum(nil)), ForceAfterS: w.Releases[v].ForceAfterS}
	l.mu.Lock()
	lg.Attempt, lg.Version, lg.Back, lg.NoSSH = q.Attempt, v, false, noSSH
	lg.watch, lg.sentAt, lg.hush = layerWatch{attempt: q.Attempt, last: t0.Add(layerSendLimit)}, t0, time.Time{}
	m.saveLayers()
	l.mu.Unlock()
	a, err = m.layerCallStream(g.GuestID, q, packFile, m.pace(layerSendLimit))
	lg.watch.last = time.Now()
	if err == nil && !a.OK {
		err = errors.New(a.Err)
	}
	if err != nil {
		l.mu.Lock()
		lg.Attempt, lg.Version, lg.Back = "", "", false
		l.mu.Unlock()
		later("layer not taken", err)
		return
	}
	m.log(g).Info("layer sent", "event", "guest_layer", "version", v, "bytes", st.Size(), "ms", time.Since(t0).Milliseconds())
}

// layerInstall brings the updater to a guest that has none, with what every
// guestd has: Exec. It does nothing to a guest that has one.
func (m *Manager) layerInstall(g *state.Guest, lg *layerGuest, now time.Time) {
	l := m.lay
	sess := m.layerSession(g.GuestID)
	if sess == nil || now.Before(lg.installAt) {
		return
	}
	l.mu.Lock()
	w := l.wish
	l.mu.Unlock()
	v := w.of(g.GuestID)
	select {
	case l.sends <- struct{}{}:
		defer func() { <-l.sends }()
	default:
		return
	}
	// Whether it helped shows on the port, not here: a guest that keeps its
	// port shut must not get 8 MB a second.
	lg.installAt = now.Add(m.pace(min(layerRetryFirst<<min(lg.installs, 10), layerRetryMax)))
	l.mu.Lock()
	lg.installs++
	l.mu.Unlock()
	t0 := time.Now()
	err := func() error {
		r, err := l.cache.Ensure(m.ctx, v, w.Releases[v].URL)
		if err != nil {
			return err
		}
		f, ok := r.Manifest.ByPath()["/usr/local/bin/repose-layer"]
		if !ok {
			return errors.New("the layer has no updater")
		}
		b, err := r.Open(f.SHA)
		if err != nil {
			return err
		}
		bin, err := io.ReadAll(b)
		_ = b.Close()
		if err != nil {
			l.cache.Drop(v)
			return err
		}
		ctx, cancel := context.WithTimeout(m.ctx, layerSendLimit)
		defer cancel()
		return bringUpdater(ctx, sess, bin)
	}()
	if err != nil {
		m.log(g).Warn("updater not installed", "event", "guest_layer", "err", err.Error())
		return
	}
	m.log(g).Info("updater installed", "event", "guest_layer", "ms", time.Since(t0).Milliseconds())
}

const updaterDir = "/run/repose-layer-install"

func bringUpdater(ctx context.Context, s vsockclient.Session, bin []byte) error {
	sh := func(script string) error {
		r, err := s.Exec(ctx, []string{"/bin/sh", "-c", script}, 60, "")
		if err != nil {
			return errors.New("guestd did not run it")
		}
		if r.GetExitCode() != 0 {
			return fmt.Errorf("exit %d", r.GetExitCode()) // what it printed is the guest's text
		}
		return nil
	}
	if err := sh("rm -rf " + updaterDir + " && mkdir -m 0700 " + updaterDir); err != nil {
		return err
	}
	const chunk = 90000 // one argument holds 128 KiB
	for i := 0; i < len(bin); i += chunk {
		part := base64.StdEncoding.EncodeToString(bin[i:min(i+chunk, len(bin))])
		if err := sh("echo " + part + " | base64 -d >> " + updaterDir + "/repose-layer"); err != nil {
			return err
		}
	}
	sum := sha256.Sum256(bin)
	return sh("cd " + updaterDir + " && echo '" + hex.EncodeToString(sum[:]) + "  repose-layer' | sha256sum -c --quiet && chmod 0755 repose-layer && ./repose-layer install && cd / && rm -rf " + updaterDir)
}

// layerOnTrial reports whether hostd sent a guest something a moment ago: one
// that rests meanwhile would find its window half gone.
func (m *Manager) layerOnTrial(id string) bool {
	m.lay.mu.Lock()
	defer m.lay.mu.Unlock()
	lg := m.lay.guests[id]
	return lg != nil && time.Since(lg.sentAt) < m.pace(layerTrial)
}

func (m *Manager) forgetLayer(id string) {
	m.lay.mu.Lock()
	defer m.lay.mu.Unlock()
	if _, ok := m.lay.guests[id]; ok {
		delete(m.lay.guests, id)
		m.saveLayers()
	}
}

// layerReport is what the api hears of a guest's layer; nil before hostd has
// looked. The features come from the signed manifest on this host.
func (m *Manager) layerReport(g *state.Guest) *hostdv1.GuestLayer {
	id := g.GuestID
	m.lay.mu.Lock()
	lg, w := m.lay.guests[id], m.lay.wish
	if lg == nil || w == nil || lg.Good == "" && lg.installs < layerInstallsTold {
		m.lay.mu.Unlock()
		return nil
	}
	r := &hostdv1.GuestLayer{GuestId: id, Target: w.of(id), Version: lg.Good, AttemptVersion: lg.Ended, Result: lg.Result, Reason: lg.Reason}
	if lg.installs >= layerInstallsTold {
		r.AttemptVersion, r.Result, r.Reason = r.Target, layer.ResultRefused, layer.ReasonNoUpdater
		if r.Version == "" {
			r.Version = layer.BasePrefix + g.BaseVersion
		}
	}
	m.lay.mu.Unlock()
	r.Features = m.lay.cache.Features(r.Version)
	return r
}

// layerTell sends an event when something of the report changed, at most one
// each layerCalm: a guest can change its answer as often as it is asked.
func (m *Manager) layerTell(g *state.Guest, lg *layerGuest, now time.Time) {
	if now.Sub(lg.toldAt) < m.pace(layerCalm) {
		return
	}
	r := m.layerReport(g)
	if r == nil {
		return
	}
	line := fmt.Sprint(r.Version, r.Target, r.AttemptVersion, r.Result, r.Reason, r.Features)
	if line == lg.told {
		return
	}
	lg.told, lg.toldAt = line, now
	m.emitEvent(&hostdv1.Event_GuestLayer{GuestLayer: r})
}

// hasLayerWish reports whether the layer is this guest's updater, so the
// older swap of the Workspace binary leaves it alone.
func (m *Manager) hasLayerWish(id string) bool {
	m.lay.mu.Lock()
	defer m.lay.mu.Unlock()
	if m.lay.wish == nil {
		return false
	}
	v := m.lay.wish.of(id)
	return v != "" && v != layerNone
}
