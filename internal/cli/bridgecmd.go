package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// bridgeUpLine is the line that says the bridge is on.
func bridgeUpLine(c laptopChrome, slug string, allow bridgeAllow) string {
	s := fmt.Sprintf("%s → %s: the agents there browse in your Chrome (Ctrl-C ends it).", c.Name(), slug)
	if c.Switch {
		s += "\nChrome asks you to allow each new connection."
	}
	if allow != nil {
		s += "\nOnly " + strings.Join(allow, ", ") + ": other sites fail in the agents' tabs."
	}
	return s + "\nPages the agents open are listed below (host and path only)."
}

// bridgeTmuxLine is shown in the project's tmux session, for whoever is
// attached.
func bridgeTmuxLine(on bool) string {
	if on {
		return "Your laptop's Chrome is bridged in: the browser tools on this machine drive it now."
	}
	return "The bridge to your laptop's Chrome closed; the browser tools are back on this machine's browser."
}

// bridgeWardenHint is said before the warden connects through Chrome's
// switch, where Chrome asks first.
const bridgeWardenHint = "Chrome asks you to allow the bridge's own connection first."

// errWardenLost is the warden's connection ending mid-bridge.
var errWardenLost = errors.New("the bridge's own connection to Chrome closed")

// errBridgeEndedByGuest is the hold ending with the tunnel still wanted.
var errBridgeEndedByGuest = errors.New("the bridge closed from the machine's side")

// bridgeLiveControl lets DesktopBridgeSession update the allowlist on a live
// bridge session without tearing down the SSH tunnel or re-prompting Chrome.
type bridgeLiveControl struct {
	updateMu sync.Mutex // serializes live updateAllow calls

	mu         sync.Mutex
	sessionCtx context.Context
	front      *cdpFront
	policy     *bridgePolicy
	chrome     laptopChrome
	warden     *cdpWarden
	cancel     context.CancelFunc
	lostCh     chan struct{}
	lostSet    bool
	closed     bool
}

func (lc *bridgeLiveControl) watchWarden(ctx context.Context, w *cdpWarden) {
	go func() {
		select {
		case <-w.Done():
			lc.mu.Lock()
			if !lc.closed && lc.warden == w && !lc.lostSet {
				lc.lostSet = true
				close(lc.lostCh)
				if lc.cancel != nil {
					lc.cancel()
				}
			}
			lc.mu.Unlock()
		case <-ctx.Done():
		}
	}()
}

// updateAllow atomically changes the allowlist on a running bridge session.
// If a warden is already attached (or the new list is unrestricted), this
// completes in <1ms with zero Chrome reconnection. If upgrading from
// unrestricted to allowlisted, it starts a warden in place without tearing
// down the SSH tunnel.
func (lc *bridgeLiveControl) updateAllow(ctx context.Context, allow bridgeAllow, say func(string)) error {
	lc.updateMu.Lock()
	defer lc.updateMu.Unlock()

	lc.mu.Lock()
	if lc.closed || lc.policy == nil || lc.sessionCtx == nil {
		lc.mu.Unlock()
		return errors.New("bridge session is not active")
	}
	needWarden := len(allow) > 0 && lc.warden == nil
	front := lc.front
	policy := lc.policy
	chrome := lc.chrome
	sessCtx := lc.sessionCtx
	lc.mu.Unlock()

	if !needWarden {
		policy.setAllow(allow)
		return nil
	}

	// Upgrading unrestricted -> allowlisted: gate new tool upgrades while the
	// warden attaches to Chrome, then atomically install the new allowlist.
	gate := make(chan struct{})
	if front != nil {
		front.setGate(gate)
		defer func() {
			close(gate)
			front.setGate(nil)
		}()
	}
	if chrome.Switch && say != nil {
		say(bridgeWardenHint)
	}
	// Cancel warden startup if either the caller's request or the bridge
	// session itself ends.
	wctx, cancel := context.WithTimeout(ctx, bridgeToggleWait)
	stopSessWatch := context.AfterFunc(sessCtx, cancel)
	w, err := startWarden(wctx, chrome, policy)
	stopSessWatch()
	cancel()
	if err != nil {
		return err
	}
	lc.mu.Lock()
	if lc.closed || sessCtx.Err() != nil {
		lc.mu.Unlock()
		w.Close()
		return errors.New("bridge session closed")
	}
	lc.warden = w
	lc.mu.Unlock()
	policy.setAllow(allow)
	// Watch the warden for the lifetime of the bridge session (sessCtx), NOT
	// the HTTP request's ctx (which cancels as soon as UpdateAllow returns).
	lc.watchWarden(sessCtx, w)
	return nil
}

// runBridge is the bridge's life, shared by `repose browser bridge` and
// `--bridge`: the warden when there is an allowlist, the front, the
// tunnel. up is called once the machine's endpoint points at the laptop
// (and the warden is attached when allowlisted). It returns when ctx ends
// (nil), the warden's connection ends (errWardenLost), or the tunnel does.
func runBridge(ctx context.Context, t sshTarget, chrome laptopChrome, policy *bridgePolicy, say func(string), onAttach, up func()) error {
	_, err := runBridgeManaged(ctx, t, chrome, policy, say, onAttach, up, nil)
	return err
}

func runBridgeManaged(ctx context.Context, t sshTarget, chrome laptopChrome, policy *bridgePolicy, say func(string), onAttach, up func(), ctrl *bridgeLiveControl) (cleanExit bool, err error) {
	needWarden := policy.allowlisted()
	var gate chan struct{}
	if needWarden {
		gate = make(chan struct{})
	}
	front, err := startCDPFrontGated(chrome, policy, onAttach, gate)
	if err != nil {
		return false, stepFailed("listen on this laptop for the machine", err, "")
	}
	defer front.Close()

	hctx, cancel := context.WithCancel(ctx)
	defer cancel()
	lost := make(chan struct{})

	if ctrl == nil {
		ctrl = &bridgeLiveControl{}
	}
	ctrl.mu.Lock()
	ctrl.sessionCtx = hctx
	ctrl.front = front
	ctrl.policy = policy
	ctrl.chrome = chrome
	ctrl.cancel = cancel
	ctrl.lostCh = lost
	ctrl.mu.Unlock()
	defer func() {
		ctrl.mu.Lock()
		ctrl.closed = true
		w := ctrl.warden
		ctrl.warden = nil
		ctrl.mu.Unlock()
		if w != nil {
			w.Close()
		}
	}()

	// Coordinate `up()`: fire once BOTH the guest tunnel reports "on" AND (if
	// allowlisted) the warden has attached, while running both handshakes in
	// parallel so cold SSH + Chrome warden attach overlap instead of serializing.
	var upMu sync.Mutex
	tunnelReady := false
	wardenReady := !needWarden
	upFired := false
	maybeUp := func() {
		upMu.Lock()
		fire := tunnelReady && wardenReady && !upFired
		if fire {
			upFired = true
		}
		upMu.Unlock()
		if fire && up != nil {
			up()
		}
	}

	var wardenErr atomic.Pointer[error]
	var wardenWG sync.WaitGroup
	if needWarden {
		if chrome.Switch && say != nil {
			say(bridgeWardenHint)
		}
		wardenWG.Add(1)
		go func() {
			defer wardenWG.Done()
			wctx, wcancel := context.WithTimeout(hctx, bridgeToggleWait)
			w, werr := startWarden(wctx, chrome, policy)
			wcancel()
			if werr != nil {
				// Only record wardenErr if the warden failed on its own (not
				// because holdBridge failed and cancelled hctx).
				if hctx.Err() == nil {
					wardenErr.Store(&werr)
					cancel()
				}
				return
			}
			ctrl.mu.Lock()
			if ctrl.closed || hctx.Err() != nil {
				ctrl.mu.Unlock()
				w.Close()
				return
			}
			ctrl.warden = w
			ctrl.mu.Unlock()
			close(gate)
			front.setGate(nil)
			ctrl.watchWarden(hctx, w)
			upMu.Lock()
			wardenReady = true
			upMu.Unlock()
			maybeUp()
		}()
	}

	onTunnelReady := func() {
		upMu.Lock()
		tunnelReady = true
		upMu.Unlock()
		maybeUp()
	}

	// Connect directly first to avoid an unnecessary extra SSH round-trip in the
	// common case where no stale bridge holds port 9226. Only if the guest port
	// is already held (e.g. from a laptop that slept), ask the guest to release
	// it and retry the hold once.
	cleanExit, err = holdBridgeTracked(hctx, t, front.Port(), onTunnelReady)
	if errors.Is(err, errBridgeHeld) && hctx.Err() == nil {
		bridgeRelease(hctx, t)
		if hctx.Err() == nil {
			cleanExit, err = holdBridgeTracked(hctx, t, front.Port(), onTunnelReady)
		}
	}
	cancel()
	wardenWG.Wait()

	if werrPtr := wardenErr.Load(); werrPtr != nil && ctx.Err() == nil {
		return cleanExit, exitf(ExitGeneric, "Could not connect to Chrome to hold the agents to --allow (%s). Allow the connection in Chrome and run it again.", oneLine((*werrPtr).Error()))
	}
	select {
	case <-lost:
		return cleanExit, errWardenLost
	default:
	}
	if ctx.Err() != nil {
		return cleanExit, nil
	}
	if err == nil {
		// The guest ended the hold on its own: the tunnel listener vanished.
		return cleanExit, errBridgeEndedByGuest
	}
	return cleanExit, err
}

// BrowserBridgeCmd implements `repose browser bridge [PROJECT]`.
func BrowserBridgeCmd(ctx context.Context, e *Env, projectArg string, opts BridgeOptions) error {
	allow, err := parseBridgeAllow(opts.Allow)
	if err != nil {
		return exitf(ExitUsage, "--allow %s.", err.Error())
	}

	// Probe local Chrome in parallel with connectRunning (API + SSH check) so
	// local DevTools discovery adds zero latency to initiation; we only open
	// chrome://inspect after connectRunning confirms the machine is running.
	type probeRes struct {
		chrome laptopChrome
		dir    string
		found  bool
		err    error
	}
	probeCtx, probeCancel := context.WithCancel(ctx)
	defer probeCancel()
	probeCh := make(chan probeRes, 1)
	go func() {
		c, dir, found, perr := probeLaptopChrome(probeCtx, e, opts)
		probeCh <- probeRes{chrome: c, dir: dir, found: found, err: perr}
	}()

	// A running machine only, like code, exec and ssh (connectRunning):
	// the bridge is for an agent that is working, and starting a machine
	// is `repose start`'s job (I-312).
	project, target, err := connectRunning(ctx, e, projectArg)
	if err != nil {
		return err
	}
	say := func(m string) { _, _ = fmt.Fprintln(e.ErrOut, m) }
	pr := <-probeCh
	var chrome laptopChrome
	if pr.err != nil {
		if errors.Is(pr.err, context.Canceled) {
			return nil
		}
		return pr.err
	}
	if pr.found {
		chrome = pr.chrome
	} else {
		chrome, err = waitLaptopChrome(ctx, pr.dir, opts, say)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return nil
			}
			return err
		}
	}
	var outMu sync.Mutex
	out := func(s string) {
		outMu.Lock()
		defer outMu.Unlock()
		_, _ = fmt.Fprintln(e.Out, s)
	}
	policy := newBridgePolicy(allow, func(n bridgeNav) { out(n.String()) })
	var wasUp atomic.Bool
	cleanExit, err := runBridgeManaged(ctx, target, chrome, policy, say,
		func() { out(fmt.Sprintf("An agent on %s is in your Chrome.", project.Slug)) },
		func() {
			wasUp.Store(true)
			out(bridgeUpLine(chrome, project.Slug, allow))
			go func() {
				mctx, cancel := context.WithTimeout(ctx, bridgeStopWait)
				defer cancel()
				_ = runSSHOK(mctx, target, tmuxIfAttached(project.Slug, bridgeTmuxLine(true)))
			}()
		}, nil)
	if ctx.Err() != nil {
		// Ctrl-C is how a bridge ends: not an interruption.
		if wasUp.Load() {
			out(fmt.Sprintf("\nBridge closed. The agents on %s are back on the machine's browser.", project.Slug))
		}
		if cleanExit {
			// Remote hold exited 0 so its EXIT trap already switched 9224 back.
			// Only send the attached tmux notice (bounded).
			tctx, tcancel := context.WithTimeout(context.Background(), bridgeStopWait)
			_ = runSSHOK(tctx, target, tmuxIfAttached(project.Slug, bridgeTmuxLine(false)))
			tcancel()
		} else {
			bridgeStop(target, project.Slug, bridgeTmuxLine(false))
		}
		return nil
	}
	var xe *exitError
	if errors.As(err, &xe) {
		return err
	}
	if !cleanExit {
		bridgeStop(target, project.Slug, bridgeTmuxLine(false))
	} else {
		tctx, tcancel := context.WithTimeout(context.Background(), bridgeStopWait)
		_ = runSSHOK(tctx, target, tmuxIfAttached(project.Slug, bridgeTmuxLine(false)))
		tcancel()
	}
	switch {
	case errors.Is(err, errWardenLost):
		return exitf(ExitGeneric, "Chrome's connection to the bridge closed (Chrome quit, or remote debugging was turned off). The agents on %s are back on the machine's browser.", project.Slug)
	case errors.Is(err, errBridgeHeld):
		return exitf(ExitGeneric, "Another bridge to %s is still open (a laptop that went to sleep keeps its bridge for up to two minutes). Try again in a moment.", project.Slug)
	case errors.Is(err, errBridgeEndedByGuest):
		return exitf(ExitGeneric, "The bridge to %s closed from the machine's side. The agents there are back on the machine's browser; run repose browser bridge again to reopen it.", project.Slug)
	}
	return stepFailed("keep the bridge to "+project.Slug+" open", err, "")
}

// runSessionBridge is --bridge on `run` and `attach`: the same bridge,
// beside the attach, for as long as it lasts, reporting through tmux.
// There is no terminal of its own, so the navigation log is only the
// blocked lines, as tmux messages.
func runSessionBridge(ctx context.Context, t sshTarget, slug string, allowVals []string, say func(string), alive func() bool) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		for alive() && ctx.Err() == nil {
			if sleepOrDone(ctx, time.Second) != nil {
				return
			}
		}
		cancel()
	}()
	allow, err := parseBridgeAllow(allowVals)
	if err != nil {
		say("repose could not bridge your Chrome: " + err.Error())
		return
	}
	home, _ := os.UserHomeDir()
	chrome, err := findLaptopChrome(ctx, &Env{HomeDir: home}, BridgeOptions{}, say)
	if err != nil {
		if ctx.Err() == nil {
			say("repose could not bridge your Chrome: " + oneLine(err.Error()))
		}
		return
	}
	policy := newBridgePolicy(allow, func(n bridgeNav) {
		if n.Blocked {
			say("The bridge blocked " + n.Place + ": it isn't on --bridge-allow.")
		}
	})
	cleanExit, err := runBridgeManaged(ctx, t, chrome, policy, say, nil, func() { say(bridgeTmuxLine(true)) }, nil)
	if !cleanExit {
		bridgeStop(t, slug, "")
	}
	switch {
	case ctx.Err() != nil:
	case errors.Is(err, errWardenLost):
		say("The bridge's own connection to your Chrome closed, so the bridge closed: --bridge-allow can't hold without it.")
	case errors.Is(err, errBridgeHeld):
		say("repose could not bridge your Chrome: another bridge to " + slug + " is still open.")
	case errors.Is(err, errBridgeEndedByGuest):
		say(bridgeTmuxLine(false))
	case err != nil:
		say("repose could not keep the bridge to your Chrome open: " + oneLine(err.Error()))
	}
}
