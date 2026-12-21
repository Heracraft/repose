package workspace

import (
	"context"
	"net/http"
	"strings"
	"time"
)

// loginAttempt is one run of a CLI's login in a tmux pane. The record holds
// an id, a state, an error code and times. It never holds the sign-in URL,
// the device code or the pasted code: the first two live in the CLI's own
// screen and are read again for each GET, and the third passes through
// deliverCode.
type loginAttempt struct {
	id     string
	agent  AgentKind
	recipe *loginRecipe
	method string
	ctx    context.Context
	cancel context.CancelFunc
	kick   chan struct{}
	// leftStarting closes when the attempt leaves the starting state.
	leftStarting chan struct{}

	// Guarded by agentLoginManager.mu.
	state         string
	errorCode     string
	needsCode     bool
	startedAt     time.Time
	expiresAt     time.Time
	endedAt       time.Time
	leftClosed    bool
	startLoggedIn bool // the status command did not say logged out at the start
	delivering    bool // deliverCode is typing into the pane
	codeSentAt    time.Time
	lastError     string // why the CLI asks for the code again
	retryBase     int    // re-prompts on the screen when the code was typed
	retriesUsed   int
	exitedOK      bool // the CLI ended with status 0
	verifyBy      time.Time
	panePID       int
	paneStart     string
}

// agentLoginError is an HTTP refusal. msg is fixed text for display; it never
// holds anything a tenant typed or a CLI printed.
type agentLoginError struct {
	status int
	code   string
	msg    string
}

func loginErr(status int, code, msg string) *agentLoginError {
	return &agentLoginError{status: status, code: code, msg: msg}
}

// keptAttemptLocked returns the agent's attempt, live or finished, and drops
// a finished one that is older than keepTerminal.
func (m *agentLoginManager) keptAttemptLocked(agent AgentKind) *loginAttempt {
	a := m.attempts[agent]
	if a == nil {
		return nil
	}
	if !isLiveAttemptState(a.state) && m.now().Sub(a.endedAt) > m.t.keepTerminal {
		delete(m.attempts, agent)
		return nil
	}
	return a
}

func (m *agentLoginManager) liveAttemptLocked(agent AgentKind) *loginAttempt {
	if a := m.attempts[agent]; a != nil && isLiveAttemptState(a.state) {
		return a
	}
	return nil
}

// attemptView renders the agent's attempt. With full, an attempt that waits
// for the person also gets the URL and the device code, read from the pane
// for this one answer.
func (m *agentLoginManager) attemptView(agent AgentKind, full bool) *AgentLoginAttempt {
	m.mu.Lock()
	a := m.keptAttemptLocked(agent)
	if a == nil {
		m.mu.Unlock()
		return nil
	}
	v := &AgentLoginAttempt{
		ID:        a.id,
		State:     a.state,
		Method:    a.method,
		StartedAt: a.startedAt.UTC().Format(time.RFC3339),
		ExpiresAt: a.expiresAt.UTC().Format(time.RFC3339),
		NeedsCode: a.needsCode && a.state == attemptAwaitingUser,
		ErrorCode: a.errorCode,
	}
	if a.state == attemptAwaitingUser {
		v.LastError = a.lastError
	}
	awaiting := a.state == attemptAwaitingUser
	m.mu.Unlock()
	if !full || !awaiting {
		return v
	}
	text, err := m.tmux.capture(agent)
	if err != nil {
		return v
	}
	sc := a.recipe.parse(text, loginPaneCols)
	m.mu.Lock()
	still := m.attempts[agent] == a && a.state == attemptAwaitingUser
	m.mu.Unlock()
	if still {
		v.URL = sc.url.reveal()
		v.DeviceCode = sc.deviceCode.reveal()
	}
	return v
}

// Start begins an attempt, or joins the live one. It returns once the
// attempt has left starting or after startWait.
func (m *agentLoginManager) Start(ctx context.Context, agent AgentKind, method string) (AgentLoginEntry, bool, *agentLoginError) {
	r := loginRecipeFor(agent)
	if r == nil {
		return AgentLoginEntry{}, false, loginErr(http.StatusNotFound, "unknown_agent", "You asked for an agent Workspace does not know.")
	}
	m.mu.Lock()
	live := m.liveAttemptLocked(agent)
	m.mu.Unlock()
	if live != nil {
		m.waitLeftStarting(ctx, live)
		return m.entry(ctx, r, true), true, nil
	}

	if _, err := m.lookPath(r.bin); err != nil {
		return AgentLoginEntry{}, false, loginErr(http.StatusConflict, "agent_not_installed", "You cannot log in to "+r.label+" here: its CLI is not on this machine.")
	}
	if r.flow == loginFlowSecret {
		return AgentLoginEntry{}, false, loginErr(http.StatusConflict, "login_flow_unsupported", "You log in to "+r.label+" with a secret. Set it in the project's secrets.")
	}
	method = strings.TrimSpace(method)
	if method == "" {
		method = r.methods[0]
	}
	known := false
	for _, mth := range r.methods {
		known = known || mth == method
	}
	if !known {
		return AgentLoginEntry{}, false, loginErr(http.StatusConflict, "login_flow_unsupported", "You asked for a login method Workspace does not offer for "+r.label+". Log in from a terminal to use it.")
	}
	if _, err := m.lookPath("tmux"); err != nil {
		return AgentLoginEntry{}, false, loginErr(http.StatusServiceUnavailable, "tmux_unavailable", "You cannot log in from Workspace here: this machine has no tmux. Log in from a terminal.")
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return AgentLoginEntry{}, false, loginErr(http.StatusServiceUnavailable, "daemon_restarting", "You caught Workspace restarting. Try again in a moment.")
	}
	if live = m.liveAttemptLocked(agent); live != nil {
		m.mu.Unlock()
		m.waitLeftStarting(ctx, live)
		return m.entry(ctx, r, true), true, nil
	}
	now := m.now()
	recent := m.starts[agent][:0]
	for _, at := range m.starts[agent] {
		if now.Sub(at) < m.t.rateWindow {
			recent = append(recent, at)
		}
	}
	m.starts[agent] = recent
	if len(recent) >= m.t.rateMax {
		m.mu.Unlock()
		return AgentLoginEntry{}, false, loginErr(http.StatusTooManyRequests, "login_rate_limited", "You started too many logins for "+r.label+". Wait ten minutes, then try again.")
	}
	m.starts[agent] = append(m.starts[agent], now)
	actx, cancel := context.WithCancel(m.ctx)
	a := &loginAttempt{
		id:            shortRandHex(6),
		agent:         agent,
		recipe:        r,
		method:        method,
		ctx:           actx,
		cancel:        cancel,
		kick:          make(chan struct{}, 1),
		leftStarting:  make(chan struct{}),
		state:         attemptStarting,
		startedAt:     now,
		expiresAt:     now.Add(m.t.lifetime),
		startLoggedIn: true,
	}
	m.attempts[agent] = a
	m.usedTmux = true
	m.wg.Add(1)
	go m.watch(a)
	m.mu.Unlock()

	m.logAttempt(a, attemptStarting, "")
	m.publish(agent)
	m.waitLeftStarting(ctx, a)
	return m.entry(ctx, r, true), false, nil
}

func (m *agentLoginManager) waitLeftStarting(ctx context.Context, a *loginAttempt) {
	timer := time.NewTimer(m.t.startWait)
	defer timer.Stop()
	select {
	case <-a.leftStarting:
	case <-timer.C:
	case <-ctx.Done():
	}
}

// Cancel ends the agent's live attempt. With none live it does nothing.
func (m *agentLoginManager) Cancel(ctx context.Context, agent AgentKind) (AgentLoginEntry, *agentLoginError) {
	r := loginRecipeFor(agent)
	if r == nil {
		return AgentLoginEntry{}, loginErr(http.StatusNotFound, "unknown_agent", "You asked for an agent Workspace does not know.")
	}
	m.mu.Lock()
	live := m.liveAttemptLocked(agent)
	m.mu.Unlock()
	if live != nil {
		m.finish(live, attemptCancelled, "")
	}
	return m.entry(ctx, r, true), nil
}

// checkLoginCode applies the contract's rule to a pasted code: one line of
// printable ASCII, 1 to 2048 bytes. A control character or a newline could
// drive the CLI's interface, and the wrapper's exit line could forge an exit.
func checkLoginCode(code hiddenText) bool {
	s := code.reveal()
	if len(s) == 0 || len(s) > maxAgentLoginCodeBytes {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return !strings.Contains(s, strings.TrimSpace(loginExitMarker))
}

// DeliverCode types the pasted code into the live attempt's pane. The code
// goes to tmux on stdin and is dropped when this returns.
func (m *agentLoginManager) DeliverCode(ctx context.Context, agent AgentKind, attemptID string, code hiddenText) (AgentLoginEntry, *agentLoginError) {
	r := loginRecipeFor(agent)
	if r == nil {
		return AgentLoginEntry{}, loginErr(http.StatusNotFound, "unknown_agent", "You asked for an agent Workspace does not know.")
	}
	if !checkLoginCode(code) {
		return AgentLoginEntry{}, loginErr(http.StatusBadRequest, "invalid_code", "You pasted a code the CLI cannot take. Copy the whole code, on one line, and paste it again.")
	}
	m.mu.Lock()
	a := m.liveAttemptLocked(agent)
	switch {
	case a == nil:
		m.mu.Unlock()
		return AgentLoginEntry{}, loginErr(http.StatusConflict, "no_attempt", "You have no login in progress for "+r.label+". Start it again.")
	case a.id != attemptID:
		m.mu.Unlock()
		return AgentLoginEntry{}, loginErr(http.StatusConflict, "attempt_mismatch", "You sent a code for an older login. Use the code from the newest sign-in page.")
	case a.state != attemptAwaitingUser || !a.needsCode:
		m.mu.Unlock()
		return AgentLoginEntry{}, loginErr(http.StatusConflict, "not_awaiting_code", "You have nothing to paste right now: this login is not waiting for a code.")
	}
	a.state = attemptSubmitting
	a.delivering = true
	m.mu.Unlock()
	m.logAttempt(a, attemptSubmitting, "")
	m.publish(agent)

	// The pane is this attempt's for as long as paneMu is held: a cancel and
	// a new start in another tab wait, so the code cannot land in the next
	// attempt's pane.
	pane := m.paneMu[agent]
	pane.Lock()
	m.mu.Lock()
	mine := m.attempts[agent] == a && a.state == attemptSubmitting
	m.mu.Unlock()
	if !mine {
		pane.Unlock()
		return AgentLoginEntry{}, loginErr(http.StatusConflict, "no_attempt", "You have no login in progress for "+r.label+". Start it again.")
	}
	// Nothing is typed into a screen the parser does not recognise.
	text, err := m.tmux.capture(agent)
	sc := loginScreen{}
	if err == nil {
		sc = r.parse(text, loginPaneCols)
	}
	if err != nil || sc.url.empty() || !sc.codePrompt {
		pane.Unlock()
		m.mu.Lock()
		if a.state == attemptSubmitting {
			a.state = attemptAwaitingUser
			a.delivering = false
		}
		m.mu.Unlock()
		m.publish(agent)
		return AgentLoginEntry{}, loginErr(http.StatusConflict, "not_awaiting_code", "You have nothing to paste right now: this login is not waiting for a code.")
	}
	pasteErr := m.tmux.paste(agent, a.id, code)
	gone := pasteErr != nil && !m.tmux.hasSession(agent)
	pane.Unlock()
	if pasteErr != nil {
		// The pane may hold half a code. End the attempt, which ends the pane.
		errorCode := loginErrUnexpectedScreen
		if gone {
			errorCode = loginErrCLIExited
		}
		m.finish(a, attemptFailed, errorCode)
		return m.entry(ctx, r, true), nil
	}
	m.mu.Lock()
	a.delivering = false
	a.codeSentAt = m.now()
	a.verifyBy = a.codeSentAt.Add(m.t.verifyWindow)
	a.retryBase = sc.retries
	a.lastError = ""
	m.mu.Unlock()
	select {
	case a.kick <- struct{}{}:
	default:
	}
	return m.entry(ctx, r, true), nil
}

func (m *agentLoginManager) logAttempt(a *loginAttempt, state, errorCode string) {
	m.log.Info("agent_login",
		"event", "agent_login",
		"agent", string(a.agent),
		"state", state,
		"error_code", errorCode,
		"duration_ms", m.now().Sub(a.startedAt).Milliseconds(),
	)
}

// move takes a live attempt from one state to another, if it is still in
// from. A code post and the watcher can both want to move it.
func (m *agentLoginManager) move(a *loginAttempt, from, to string, mutate func()) bool {
	m.mu.Lock()
	if a.state != from {
		m.mu.Unlock()
		return false
	}
	a.state = to
	if mutate != nil {
		mutate()
	}
	if from == attemptStarting && !a.leftClosed {
		a.leftClosed = true
		close(a.leftStarting)
	}
	m.mu.Unlock()
	m.logAttempt(a, to, "")
	m.publish(a.agent)
	return true
}

// finish ends a live attempt: it kills the pane, which also drops the CLI's
// echo of a pasted code, and tells every tab.
func (m *agentLoginManager) finish(a *loginAttempt, state, errorCode string) bool {
	pane := m.paneMu[a.agent]
	pane.Lock()
	m.mu.Lock()
	if !isLiveAttemptState(a.state) {
		m.mu.Unlock()
		pane.Unlock()
		return false
	}
	a.state, a.errorCode, a.endedAt = state, errorCode, m.now()
	a.delivering = false
	if !a.leftClosed {
		a.leftClosed = true
		close(a.leftStarting)
	}
	pid, paneStart := a.panePID, a.paneStart
	if state == attemptDone {
		delete(m.overrides, a.agent)
	} else if ps := m.probes[a.agent]; ps != nil {
		ps.at = time.Time{}
	}
	m.mu.Unlock()

	a.cancel()
	m.tmux.killSession(a.agent)
	// The next attempt's pane may start from here on.
	pane.Unlock()
	reapLoginProcessGroup(pid, paneStart, m.t.reapGrace)
	if state == attemptDone && m.onLoggedIn != nil {
		m.onLoggedIn(a.agent)
	}
	m.logAttempt(a, state, errorCode)
	m.publish(a.agent)
	return true
}

// loginWatch is the watcher goroutine's own memory of one attempt.
type loginWatch struct {
	captureFails int
	missing      int
	enterSent    bool
	lastStatus   time.Time
}

// watch owns an attempt's pane: it starts it, reads it on a timer and makes
// every transition but the code post and the cancel.
func (m *agentLoginManager) watch(a *loginAttempt) {
	defer m.wg.Done()
	r := a.recipe

	// The state at the start decides how much a later "logged in" proves.
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		if st, _ := m.probe(a.ctx, r, true); st == loginNotLoggedIn {
			m.mu.Lock()
			a.startLoggedIn = false
			m.mu.Unlock()
		}
	}()

	pane := m.paneMu[a.agent]
	pane.Lock()
	m.mu.Lock()
	live := isLiveAttemptState(a.state)
	m.mu.Unlock()
	if !live {
		// Cancelled before the pane started.
		pane.Unlock()
		return
	}
	m.tmux.killSession(a.agent) // a pane an earlier kill failed to end
	startErr := m.tmux.start(a.agent, r.loginArgv)
	pid := 0
	paneStart := ""
	if startErr == nil {
		pid = m.tmux.panePID(a.agent)
		paneStart = procStartTime(pid)
		m.mu.Lock()
		a.panePID, a.paneStart = pid, paneStart
		m.mu.Unlock()
	}
	pane.Unlock()
	if startErr != nil {
		m.finish(a, attemptFailed, loginErrStartFailed)
		return
	}

	w := &loginWatch{}
	for {
		m.mu.Lock()
		interval := m.t.livePoll
		if a.state == attemptStarting {
			interval = m.t.startPoll
		}
		m.mu.Unlock()
		timer := time.NewTimer(interval)
		select {
		case <-a.ctx.Done():
			timer.Stop()
			return
		case <-a.kick:
			timer.Stop()
		case <-timer.C:
		}
		if !m.step(a, w) {
			return
		}
	}
}

// statusDue runs the status command when the interval has passed.
func (m *agentLoginManager) statusDue(a *loginAttempt, w *loginWatch, every time.Duration) (string, bool) {
	if now := m.now(); !w.lastStatus.IsZero() && now.Sub(w.lastStatus) < every {
		return "", false
	}
	st, _ := m.probe(a.ctx, a.recipe, true)
	w.lastStatus = m.now()
	return st, true
}

// step reads the pane once and applies the state machine. It returns false
// when the attempt has ended.
func (m *agentLoginManager) step(a *loginAttempt, w *loginWatch) bool {
	r := a.recipe
	now := m.now()
	m.mu.Lock()
	state := a.state
	delivering := a.delivering
	expiresAt := a.expiresAt
	startedAt := a.startedAt
	startLoggedIn := a.startLoggedIn
	codeSentAt := a.codeSentAt
	exitedOK := a.exitedOK
	verifyBy := a.verifyBy
	retryBase := a.retryBase
	retriesUsed := a.retriesUsed
	m.mu.Unlock()

	if !isLiveAttemptState(state) {
		return false
	}
	if delivering {
		return true
	}
	// The lifetime bounds the wait for the person. Once a code is in, or the
	// CLI has ended, the verify window bounds the rest: an attempt whose code
	// arrived in its last minute still gets its answer.
	if (state == attemptStarting || state == attemptAwaitingUser) && !now.Before(expiresAt) {
		m.finish(a, attemptExpired, "")
		return false
	}

	text, err := m.tmux.capture(a.agent)
	if err != nil {
		w.captureFails++
		if w.captureFails < 3 {
			return true
		}
		errorCode := loginErrCLIExited
		if state == attemptStarting {
			errorCode = loginErrStartFailed
		}
		m.finish(a, attemptFailed, errorCode)
		return false
	}
	w.captureFails = 0
	sc := r.parse(text, loginPaneCols)
	device := r.flow == loginFlowDeviceCode
	ready := !sc.url.empty() && ((device && !sc.deviceCode.empty()) || (!device && sc.codePrompt))

	switch state {
	case attemptStarting:
		switch {
		case sc.exited:
			m.finish(a, attemptFailed, loginErrStartFailed)
			return false
		case sc.foreign:
			m.finish(a, attemptFailed, loginErrUnexpectedScreen)
			return false
		case ready:
			m.move(a, attemptStarting, attemptAwaitingUser, func() {
				a.needsCode = !device
				if sc.validFor > 0 && startedAt.Add(sc.validFor).Before(a.expiresAt) {
					a.expiresAt = startedAt.Add(sc.validFor)
				}
			})
			return true
		case sc.menu && r.menuEnter && !w.enterSent:
			// Enter goes only to the menu the parser knows, once.
			w.enterSent = true
			if m.tmux.sendEnter(a.agent) != nil {
				m.finish(a, attemptFailed, loginErrStartFailed)
				return false
			}
			return true
		}
		elapsed := now.Sub(startedAt)
		if r.menuEnter && !sc.blank && !sc.menu && !w.enterSent && elapsed >= m.t.signedInAfter {
			// The CLI opened with no login screen. Its status command says
			// whether that is because it is logged in already.
			if st, ran := m.statusDue(a, w, m.t.statusEvery); ran && st == loginLoggedIn {
				m.finish(a, attemptDone, "")
				return false
			}
		}
		if elapsed >= m.t.urlTimeout {
			errorCode := loginErrUnexpectedScreen
			if sc.blank {
				errorCode = loginErrStartFailed
			}
			m.finish(a, attemptFailed, errorCode)
			return false
		}
		return true

	case attemptAwaitingUser:
		if sc.exited {
			if sc.exitCode != 0 {
				m.finish(a, attemptFailed, loginErrCLIExited)
				return false
			}
			// The CLI finished by itself: a device code, or a browser that
			// reached its callback.
			m.move(a, attemptAwaitingUser, attemptVerifying, func() {
				a.exitedOK = true
				a.verifyBy = now.Add(m.t.verifyWindow)
			})
			return true
		}
		if ready {
			w.missing = 0
		} else {
			w.missing++
		}
		gone := w.missing >= 3
		if gone || (device && !startLoggedIn) {
			every := m.t.awaitStatus
			if gone {
				every = 0
			}
			if st, ran := m.statusDue(a, w, every); ran && st == loginLoggedIn && !startLoggedIn {
				m.finish(a, attemptDone, "")
				return false
			}
		}
		if gone {
			// The sign-in screen went away and the CLI is not logged in.
			m.mu.Lock()
			moved := a.state != attemptAwaitingUser
			m.mu.Unlock()
			if moved {
				return true
			}
			m.finish(a, attemptFailed, loginErrUnexpectedScreen)
			return false
		}
		return true

	case attemptSubmitting, attemptVerifying:
		switch {
		case sc.refused:
			m.finish(a, attemptFailed, loginErrCodeRejected)
			return false
		case sc.exited && sc.exitCode != 0:
			m.finish(a, attemptFailed, loginErrCLIExited)
			return false
		case sc.retries > retryBase && sc.codePrompt && !sc.exited:
			// The CLI checked the code's shape itself and asks again. The
			// sign-in page is still good, so the person pastes once more.
			if retriesUsed >= maxLoginCodeRetries {
				m.finish(a, attemptFailed, loginErrCodeRejected)
				return false
			}
			m.move(a, state, attemptAwaitingUser, func() {
				a.lastError = loginLastErrCodeIncomplete
				a.retriesUsed++
				a.codeSentAt = time.Time{}
			})
			w.missing = 0
			return true
		case sc.exited && !exitedOK:
			exitedOK = true
			verifyBy = now.Add(m.t.verifyWindow)
			m.mu.Lock()
			a.exitedOK, a.verifyBy = true, verifyBy
			m.mu.Unlock()
		}
		if state == attemptSubmitting && (exitedOK || !sc.codePrompt || now.Sub(codeSentAt) >= 3*m.t.livePoll) {
			m.move(a, attemptSubmitting, attemptVerifying, nil)
		}
		// Success rests on the status command, never on the screen. A CLI that
		// read as logged in before the attempt must also have ended with
		// status 0: a revoked token can still read as logged in (I-283).
		if st, ran := m.statusDue(a, w, m.t.statusEvery); ran && st == loginLoggedIn && (exitedOK || !r.exits || !startLoggedIn) {
			m.finish(a, attemptDone, "")
			return false
		}
		if !m.now().Before(verifyBy) {
			errorCode := loginErrUnexpectedScreen
			if exitedOK {
				errorCode = loginErrStillNotLoggedIn
			}
			m.finish(a, attemptFailed, errorCode)
			return false
		}
		return true
	}
	return true
}
