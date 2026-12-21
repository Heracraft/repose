package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Agent logins: a person in Workspace connects or reconnects an agent's login
// with no SSH and no terminal. The agent's own CLI runs its own login in a
// pane of a private tmux server; this file's manager reads the sign-in URL
// from that pane and pastes back the code the person typed. The contract is
// docs/interfaces/workspace-agent-logins.md (DECISIONS I-2610).
//
// Three rules shape the code:
//   - Login state comes from the CLI's status command. Nothing here opens a
//     credential file or a keyring.
//   - The sign-in URL, the device code and the pasted code are hiddenText.
//     They reach no log line, no error, no SSE event and no disk.
//   - Success rests on the status command, never on what the CLI printed
//     after the code was sent.

const (
	loginLoggedIn    = "logged_in"
	loginNotLoggedIn = "not_logged_in"
	loginUnknown     = "unknown"

	loginFlowPasteCode  = "paste_code"
	loginFlowDeviceCode = "device_code"
	loginFlowSecret     = "secret"

	loginSourceStatus = "status"
	loginSourceTurn   = "turn"

	attemptStarting     = "starting"
	attemptAwaitingUser = "awaiting_user"
	attemptSubmitting   = "submitting"
	attemptVerifying    = "verifying"
	attemptDone         = "done"
	attemptFailed       = "failed"
	attemptExpired      = "expired"
	attemptCancelled    = "cancelled"

	loginErrStartFailed        = "start_failed"
	loginErrUnexpectedScreen   = "unexpected_screen"
	loginErrCodeRejected       = "code_rejected"
	loginErrCLIExited          = "cli_exited"
	loginErrStillNotLoggedIn   = "still_not_logged_in"
	loginLastErrCodeIncomplete = "code_incomplete"
	// maxLoginCodeRetries bounds how often one attempt takes the code again.
	// It also keeps the sign-in URL on the pane's 50 rows.
	maxLoginCodeRetries       = 5
	turnErrorCodeNotLoggedIn  = "not_logged_in"
	agentLoginEventType       = "agent_login.updated"
	maxAgentLoginBodyBytes    = 4 << 10
	maxAgentLoginCodeBytes    = 2048
	maxLoginStatusOutputBytes = 64 << 10
)

func isLiveAttemptState(s string) bool {
	switch s {
	case attemptStarting, attemptAwaitingUser, attemptSubmitting, attemptVerifying:
		return true
	}
	return false
}

// AgentLoginAttempt is one run of a CLI's login in a tmux pane.
type AgentLoginAttempt struct {
	ID         string `json:"id"`
	State      string `json:"state"`
	Method     string `json:"method"`
	StartedAt  string `json:"started_at"`
	ExpiresAt  string `json:"expires_at"`
	URL        string `json:"url,omitempty"`
	DeviceCode string `json:"device_code,omitempty"`
	NeedsCode  bool   `json:"needs_code"`
	ErrorCode  string `json:"error_code"`
	// LastError says why a live attempt asks for the code again. The only
	// value is code_incomplete.
	LastError string `json:"last_error,omitempty"`
}

// AgentLoginEntry is one agent on the connect screen.
type AgentLoginEntry struct {
	Agent       AgentKind          `json:"agent"`
	Label       string             `json:"label"`
	Installed   bool               `json:"installed"`
	Flow        string             `json:"flow"`
	Methods     []string           `json:"methods,omitempty"`
	SecretNames *[]string          `json:"secret_names,omitempty"`
	Login       string             `json:"login"`
	LoginSource string             `json:"login_source,omitempty"`
	CheckedAt   string             `json:"checked_at,omitempty"`
	Attempt     *AgentLoginAttempt `json:"attempt"`
}

// agentLoginEventPayload is the whole payload of agent_login.updated. It has
// no field that could carry a URL or a code.
type agentLoginEventPayload struct {
	Agent        AgentKind `json:"agent"`
	Login        string    `json:"login"`
	AttemptState string    `json:"attempt_state,omitempty"`
}

// loginRecipe is what this repose version knows about one CLI's login.
// Tested versions: Claude Code 2.1.332, Codex 0.172.0, Antigravity CLI 1.5.20.
type loginRecipe struct {
	kind        AgentKind
	label       string
	bin         string
	flow        string
	methods     []string
	secretNames []string

	// loginArgv is the CLI's login command. It is a constant: the wrapper in
	// the pane gets it as argv and no tenant data enters it.
	loginArgv []string
	// statusArgv is the CLI's own status command.
	statusArgv []string
	// readStatus turns the status command's exit code and output into a login
	// state. It returns nothing else from the output.
	readStatus func(exit int, stdout, stderr []byte) string
	parse      func(text string, cols int) loginScreen
	// menuEnter: the login starts behind a menu, and Enter picks the option
	// the parser knows.
	menuEnter bool
	// exits: the CLI ends when its login ends. The Antigravity CLI stays in
	// its interface, and its exit status says nothing.
	exits bool
}

var loginRecipes = []*loginRecipe{
	{
		kind: AgentClaude, bin: "claude", flow: loginFlowPasteCode,
		methods:    []string{"subscription"},
		loginArgv:  []string{"claude", "auth", "login"},
		statusArgv: []string{"auth", "status"},
		readStatus: readClaudeLoginStatus,
		parse:      parseClaudeLoginScreen,
		exits:      true,
	},
	{
		kind: AgentCodex, bin: "codex", flow: loginFlowDeviceCode,
		methods:    []string{"device_code"},
		loginArgv:  []string{"codex", "login", "--device-auth"},
		statusArgv: []string{"login", "status"},
		readStatus: readCodexLoginStatus,
		parse:      parseCodexLoginScreen,
		exits:      true,
	},
	{
		kind: AgentAgy, bin: "agy", flow: loginFlowPasteCode,
		methods:    []string{"google"},
		loginArgv:  []string{"agy"},
		statusArgv: []string{"models"},
		readStatus: readAgyLoginStatus,
		parse:      parseAgyLoginScreen,
		menuEnter:  true,
	},
	{kind: AgentGemini, bin: "gemini", flow: loginFlowSecret, secretNames: []string{"GEMINI_API_KEY"}},
	{kind: AgentOpenCode, bin: "opencode", flow: loginFlowSecret},
	{kind: AgentPi, bin: "pi", flow: loginFlowSecret},
}

func init() {
	for _, r := range loginRecipes {
		for _, spec := range canonicalAgentSpecs {
			if spec.kind == r.kind {
				r.label = spec.label
			}
		}
	}
}

func loginRecipeFor(agent AgentKind) *loginRecipe {
	for _, r := range loginRecipes {
		if r.kind == agent {
			return r
		}
	}
	return nil
}

// readClaudeLoginStatus reads `claude auth status`: the loggedIn field and
// the exit code. The JSON also holds the user's email; no other field is
// decoded.
func readClaudeLoginStatus(exit int, stdout, _ []byte) string {
	var st struct {
		LoggedIn *bool `json:"loggedIn"`
	}
	if json.Unmarshal(bytes.TrimSpace(stdout), &st) != nil || st.LoggedIn == nil {
		return loginUnknown
	}
	switch {
	case *st.LoggedIn && exit == 0:
		return loginLoggedIn
	case !*st.LoggedIn && exit == 1:
		return loginNotLoggedIn
	}
	return loginUnknown
}

// readCodexLoginStatus reads `codex login status`.
func readCodexLoginStatus(exit int, stdout, stderr []byte) string {
	switch {
	case exit == 0:
		return loginLoggedIn
	case exit == 1 && (bytes.Contains(stdout, []byte("Not logged in")) || bytes.Contains(stderr, []byte("Not logged in"))):
		return loginNotLoggedIn
	}
	return loginUnknown
}

// readAgyLoginStatus reads `agy models`, the Antigravity CLI's own "not
// logged in" answer: 1.5.20 has no status command.
func readAgyLoginStatus(exit int, stdout, stderr []byte) string {
	switch {
	case exit == 0:
		return loginLoggedIn
	case exit == 1 && (bytes.Contains(stdout, []byte("Please sign in")) || bytes.Contains(stderr, []byte("Please sign in"))):
		return loginNotLoggedIn
	}
	return loginUnknown
}

// agentLoginTimings holds every bound of the feature, one field per
// operation, so tests shorten them. No field bounds a second operation.
type agentLoginTimings struct {
	// startPoll and livePoll are the pane read intervals, while starting and
	// afterwards. One read is one `tmux capture-pane` (single-digit ms).
	startPoll time.Duration
	livePoll  time.Duration
	// urlTimeout bounds the CLI printing its sign-in URL after the pane
	// starts. Measured through the daemon on 2026-12-21, real CLIs, fresh
	// HOME: Claude Code 519 ms, Codex 518 ms, Antigravity CLI 1025 ms
	// (menu, Enter, URL). 30 s clears the slowest by 29x.
	urlTimeout time.Duration
	// lifetime bounds one whole attempt, the person's time on the vendor's
	// page included. Codex prints 15 minutes for its device code.
	lifetime time.Duration
	// verifyWindow bounds the status command turning to logged in, counted
	// from the code's paste or from the CLI's exit 0. The only measured
	// point is a refusal: Claude Code's server answered a wrong code in
	// 1.2 s. No real success was timed (no login was completed), so the
	// value is a guess with room: 60 s.
	verifyWindow time.Duration
	// statusTimeout bounds one status command. Measured on 2026-12-21, five
	// runs each, logged out: `claude auth status` 154 to 163 ms, `codex
	// login status` 27 to 30 ms, `agy models` 238 to 277 ms; logged in,
	// `agy models` asks the service and took 775 ms (models.go). 4 s clears
	// the slowest by 5x.
	statusTimeout time.Duration
	// statusEvery spaces the status commands while verifying, awaitStatus
	// while the person signs in.
	statusEvery time.Duration
	awaitStatus time.Duration
	// signedInAfter is how long a menu CLI may show no login screen before
	// its status command is asked whether it is logged in already. The
	// Antigravity CLI's menu was on screen 1 s after its start.
	signedInAfter time.Duration
	// keepTerminal is how long a finished attempt stays readable.
	keepTerminal time.Duration
	// probeTTL is the status cache's life.
	probeTTL time.Duration
	// rateMax starts per agent in rateWindow.
	rateWindow time.Duration
	rateMax    int
	// startWait bounds POST attempt's wait for the attempt to leave
	// starting; the caller polls from there. It stays at half the api
	// proxy's 60 s header timeout (workspaceProxyHeaderTimeout), and the
	// real CLIs leave starting in about a second.
	startWait time.Duration
	// reapGrace is what the pane's processes get to end on tmux's hangup
	// before their group is killed.
	reapGrace time.Duration
}

const (
	// loginStatusTimeout bounds one status command; see statusTimeout.
	loginStatusTimeout = 4 * time.Second
	// loginStatusWaitDelay bounds the wait for a killed status command's
	// pipes to close, so a child that kept them open cannot stall a probe.
	loginStatusWaitDelay = 500 * time.Millisecond
)

func defaultAgentLoginTimings() agentLoginTimings {
	return agentLoginTimings{
		startPoll:     500 * time.Millisecond,
		livePoll:      time.Second,
		urlTimeout:    30 * time.Second,
		lifetime:      15 * time.Minute,
		verifyWindow:  60 * time.Second,
		statusTimeout: loginStatusTimeout,
		statusEvery:   2 * time.Second,
		awaitStatus:   5 * time.Second,
		signedInAfter: 8 * time.Second,
		keepTerminal:  10 * time.Minute,
		probeTTL:      30 * time.Second,
		rateWindow:    10 * time.Minute,
		rateMax:       6,
		startWait:     30 * time.Second,
		reapGrace:     2 * time.Second,
	}
}

// loginOverride marks an agent as not logged in because a turn of it ended
// on its CLI's login error. It beats the status command, which can read
// logged in for a revoked token on the login share (I-283). It ends when a
// login from Workspace succeeds, when a later turn of the agent answers, or
// when the status command, having read not_logged_in since the mark was set,
// reads logged_in: that is a login done elsewhere (over SSH, or on another
// machine of the same user), and nothing here would see it otherwise. A
// status command that read logged_in the whole time proves nothing, and the
// mark stays.
type loginOverride struct {
	since        time.Time // the first failing turn
	at           time.Time // the latest failing turn
	sawLoggedOut bool      // the status command read not_logged_in since `since`
}

type loginProbeState struct {
	state  string
	at     time.Time
	flight chan struct{}
}

// agentLoginManager owns login state and login attempts for the daemon's own
// machine.
type agentLoginManager struct {
	log     *slog.Logger
	broker  *EventBroker
	machine string
	tmux    *loginTmux
	env     []string
	home    string
	t       agentLoginTimings

	lookPath  func(string) (string, error)
	now       func() time.Time
	runStatus func(ctx context.Context, bin string, args []string) (exit int, stdout, stderr []byte, err error)
	// onLoggedIn runs after an attempt ends done: the server refreshes the
	// model list and drops that agent's idle long-lived processes.
	onLoggedIn func(AgentKind)

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	// paneMu serialises what touches an agent's tmux session by name: an
	// attempt's start, its end, and the typing of a code. The session name is
	// shared by an agent's attempts over time, so without it a late kill of
	// one attempt, or a code posted for it, could hit the next one's pane.
	// Lock order: paneMu, then mu. Never taken while mu is held.
	paneMu map[AgentKind]*sync.Mutex

	mu        sync.Mutex
	closed    bool
	usedTmux  bool
	attempts  map[AgentKind]*loginAttempt
	starts    map[AgentKind][]time.Time
	overrides map[AgentKind]*loginOverride
	probes    map[AgentKind]*loginProbeState
}

type agentLoginConfig struct {
	log     *slog.Logger
	broker  *EventBroker
	machine string
	home    string
	// tmuxSocket names the private tmux server. The caller resolves it
	// (ResolveAgentLoginTmuxSocket); with no name the manager runs no tmux.
	tmuxSocket string
	env        []string
	// tmuxInTests lets a test run tmux through this manager.
	tmuxInTests bool
}

func newAgentLoginManager(cfg agentLoginConfig) *agentLoginManager {
	if cfg.log == nil {
		cfg.log = slog.New(slog.DiscardHandler)
	}
	if cfg.env == nil {
		cfg.env = withWorkspaceEnv(os.Environ())
	}
	if cfg.home == "" {
		cfg.home, _ = os.UserHomeDir()
	}
	// A daemon started from inside tmux (a dev run) carries TMUX and
	// TMUX_PANE. They name the default server, which this feature never
	// touches, so the login panes and status commands do not see them.
	env := make([]string, 0, len(cfg.env)+1)
	for _, kv := range cfg.env {
		if strings.HasPrefix(kv, "TMUX=") || strings.HasPrefix(kv, "TMUX_PANE=") {
			continue
		}
		env = append(env, kv)
	}
	env = replaceOrAppendEnv(env, "HOME", cfg.home)
	ctx, cancel := context.WithCancel(context.Background())
	m := &agentLoginManager{
		log:       cfg.log,
		broker:    cfg.broker,
		machine:   cfg.machine,
		tmux:      &loginTmux{socket: cfg.tmuxSocket, env: env, home: cfg.home, testOK: cfg.tmuxInTests},
		env:       env,
		home:      cfg.home,
		t:         defaultAgentLoginTimings(),
		now:       time.Now,
		ctx:       ctx,
		cancel:    cancel,
		attempts:  make(map[AgentKind]*loginAttempt),
		starts:    make(map[AgentKind][]time.Time),
		overrides: make(map[AgentKind]*loginOverride),
		probes:    make(map[AgentKind]*loginProbeState),
		paneMu:    make(map[AgentKind]*sync.Mutex),
	}
	for _, r := range loginRecipes {
		m.paneMu[r.kind] = &sync.Mutex{}
	}
	m.lookPath = func(bin string) (string, error) { return lookPathIn(bin, env) }
	m.runStatus = m.runStatusCommand
	return m
}

// lookPathIn resolves bin on the PATH of env, the PATH the pane and the
// status command run with.
func lookPathIn(bin string, env []string) (string, error) {
	path := ""
	for _, kv := range env {
		if strings.HasPrefix(kv, "PATH=") {
			path = kv[len("PATH="):]
		}
	}
	for _, dir := range filepath.SplitList(path) {
		if !filepath.IsAbs(dir) {
			continue
		}
		cand := filepath.Join(dir, bin)
		if st, err := os.Stat(cand); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return cand, nil
		}
	}
	return "", exec.ErrNotFound
}

// runStatusCommand runs one status command with no TTY, the turn's PATH and
// environment, in $HOME, and kills its process group at the bound.
func (m *agentLoginManager) runStatusCommand(ctx context.Context, bin string, args []string) (int, []byte, []byte, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = m.env
	cmd.Dir = m.home
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = loginStatusWaitDelay
	stdout := &limitedBuffer{max: maxLoginStatusOutputBytes}
	stderr := &limitedBuffer{max: maxLoginStatusOutputBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := cmd.Run()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return 0, stdout.buf.Bytes(), stderr.buf.Bytes(), nil
	case ctx.Err() != nil:
		return -1, nil, nil, ctx.Err()
	case errors.As(err, &exitErr) && exitErr.ExitCode() >= 0:
		return exitErr.ExitCode(), stdout.buf.Bytes(), stderr.buf.Bytes(), nil
	}
	return -1, nil, nil, errLoginStatus
}

// errLoginStatus stands for any failure to run a status command. It carries
// no output.
var errLoginStatus = errors.New("agent login: status command failed")

// probe returns the agent's login state from its status command, cached for
// probeTTL and coalesced. force skips the cache. A timeout or an answer the
// recipe does not know is unknown.
func (m *agentLoginManager) probe(ctx context.Context, r *loginRecipe, force bool) (string, time.Time) {
	for {
		m.mu.Lock()
		ps := m.probes[r.kind]
		if ps == nil {
			ps = &loginProbeState{}
			m.probes[r.kind] = ps
		}
		if !force && ps.state != "" && m.now().Sub(ps.at) < m.t.probeTTL {
			state, at := ps.state, ps.at
			m.mu.Unlock()
			return state, at
		}
		if ps.flight != nil {
			flight := ps.flight
			m.mu.Unlock()
			select {
			case <-flight:
				force = false
				continue
			case <-ctx.Done():
				return loginUnknown, m.now()
			}
		}
		flight := make(chan struct{})
		ps.flight = flight
		started := m.now()
		m.mu.Unlock()

		state := m.runProbe(r)

		m.mu.Lock()
		changed := ps.state != "" && ps.state != state
		ps.state, ps.at, ps.flight = state, m.now(), nil
		at := ps.at
		// Only an answer asked for after the mark was set says anything about it.
		if ov := m.overrides[r.kind]; ov != nil && !started.Before(ov.since) {
			switch {
			case state == loginNotLoggedIn:
				ov.sawLoggedOut = true
			case state == loginLoggedIn && ov.sawLoggedOut:
				delete(m.overrides, r.kind)
				changed = true
			}
		}
		m.mu.Unlock()
		close(flight)
		if changed {
			m.publish(r.kind)
		}
		return state, at
	}
}

func (m *agentLoginManager) runProbe(r *loginRecipe) string {
	bin, err := m.lookPath(r.bin)
	if err != nil {
		return loginUnknown
	}
	ctx, cancel := context.WithTimeout(m.ctx, m.t.statusTimeout)
	defer cancel()
	exit, stdout, stderr, err := m.runStatus(ctx, bin, r.statusArgv)
	if err != nil {
		return loginUnknown
	}
	return r.readStatus(exit, stdout, stderr)
}

// forgetProbe drops the cached status so the next read asks the CLI again.
func (m *agentLoginManager) forgetProbe(agent AgentKind) {
	m.mu.Lock()
	if ps := m.probes[agent]; ps != nil {
		ps.at = time.Time{}
	}
	m.mu.Unlock()
}

// loginState is the agent's state for the connect screen. A turn that ended
// on a login error beats the status command (loginOverride). The status
// command still runs while the mark is set: its answers are what can end it.
func (m *agentLoginManager) loginState(ctx context.Context, r *loginRecipe, installed bool) (state, source string, at time.Time) {
	if r.flow == loginFlowSecret || !installed {
		return loginUnknown, "", time.Time{}
	}
	state, at = m.probe(ctx, r, false)
	m.mu.Lock()
	ov := m.overrides[r.kind]
	var overrideAt time.Time
	if ov != nil {
		overrideAt = ov.at
	}
	m.mu.Unlock()
	if ov != nil {
		return loginNotLoggedIn, loginSourceTurn, overrideAt
	}
	return state, loginSourceStatus, at
}

// cachedLoginState is loginState without running a status command.
func (m *agentLoginManager) cachedLoginState(agent AgentKind) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, overridden := m.overrides[agent]; overridden {
		return loginNotLoggedIn
	}
	if ps := m.probes[agent]; ps != nil && ps.state != "" {
		return ps.state
	}
	return loginUnknown
}

func (m *agentLoginManager) entry(ctx context.Context, r *loginRecipe, full bool) AgentLoginEntry {
	_, lookErr := m.lookPath(r.bin)
	e := AgentLoginEntry{
		Agent:     r.kind,
		Label:     r.label,
		Installed: lookErr == nil,
		Flow:      r.flow,
	}
	if r.flow == loginFlowSecret {
		names := append([]string{}, r.secretNames...)
		e.SecretNames = &names
	} else {
		e.Methods = append([]string{}, r.methods...)
	}
	state, source, at := m.loginState(ctx, r, e.Installed)
	e.Login, e.LoginSource = state, source
	if !at.IsZero() {
		e.CheckedAt = at.UTC().Format(time.RFC3339)
	}
	e.Attempt = m.attemptView(r.kind, full)
	return e
}

// List returns every agent's entry. Status commands run side by side.
func (m *agentLoginManager) List(ctx context.Context) []AgentLoginEntry {
	out := make([]AgentLoginEntry, len(loginRecipes))
	var wg sync.WaitGroup
	for i, r := range loginRecipes {
		wg.Add(1)
		go func(i int, r *loginRecipe) {
			defer wg.Done()
			out[i] = m.entry(ctx, r, false)
		}(i, r)
	}
	wg.Wait()
	return out
}

// publish sends agent_login.updated for one agent.
func (m *agentLoginManager) publish(agent AgentKind) {
	if m.broker == nil {
		return
	}
	payload := agentLoginEventPayload{Agent: agent, Login: m.cachedLoginState(agent)}
	m.mu.Lock()
	if a := m.keptAttemptLocked(agent); a != nil {
		payload.AttemptState = a.state
	}
	m.mu.Unlock()
	m.broker.Publish(WorkspaceEvent{Type: agentLoginEventType, Machine: m.machine, Payload: payload})
}

// NoteTurnNotLoggedIn records that a turn of agent ended on a login error.
// The agent reads as not logged in until an attempt ends done or a later
// turn of that agent succeeds. The override lives in memory only.
func (m *agentLoginManager) NoteTurnNotLoggedIn(agent AgentKind) {
	if m == nil || loginRecipeFor(agent) == nil {
		return
	}
	m.mu.Lock()
	now := m.now()
	ov, had := m.overrides[agent]
	if had {
		ov.at = now
	} else {
		m.overrides[agent] = &loginOverride{since: now, at: now}
	}
	if ps := m.probes[agent]; ps != nil {
		ps.at = time.Time{}
	}
	m.mu.Unlock()
	if !had {
		m.publish(agent)
	}
}

// NoteTurnOK clears the override: a turn of agent just answered.
func (m *agentLoginManager) NoteTurnOK(agent AgentKind) {
	if m == nil {
		return
	}
	m.mu.Lock()
	_, had := m.overrides[agent]
	delete(m.overrides, agent)
	m.mu.Unlock()
	if had {
		m.forgetProbe(agent)
		m.publish(agent)
	}
}

// LiveAttempts counts attempts that a hot-swap drain or an idle exit would
// cut short.
func (m *agentLoginManager) LiveAttempts() int {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, a := range m.attempts {
		if isLiveAttemptState(a.state) {
			n++
		}
	}
	return n
}

// Reconcile ends every login pane a previous daemon left behind. No attempt
// survives a restart; login state is rebuilt from the status commands.
func (m *agentLoginManager) Reconcile() {
	if m == nil {
		return
	}
	if _, err := m.lookPath("tmux"); err != nil {
		return
	}
	m.tmux.killServer()
}

// Close ends every live attempt and the private tmux server, if this manager
// ever started a pane on it.
func (m *agentLoginManager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	used := m.usedTmux
	var live []*loginAttempt
	for _, a := range m.attempts {
		if isLiveAttemptState(a.state) {
			live = append(live, a)
		}
	}
	m.mu.Unlock()
	for _, a := range live {
		m.finish(a, attemptCancelled, "")
	}
	m.cancel()
	m.wg.Wait()
	if used {
		m.tmux.killServer()
	}
}
