package workspace

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	// codexAppServerIdleTimeout bounds how long an idle `codex app-server`
	// subprocess stays warm with zero active turns before being reaped.
	codexAppServerIdleTimeout = 5 * time.Minute
	// codexAppServerInitTimeout bounds the initial JSON-RPC `initialize`
	// handshake on `codex app-server --stdio`.
	codexAppServerInitTimeout = 12 * time.Second
	// codexAppServerRPCTimeout bounds single control RPCs (`thread/start`,
	// `thread/resume`, `thread/fork`, `turn/start`, `turn/interrupt`).
	codexAppServerRPCTimeout = 30 * time.Second
)

// errCodexAppServerUnsupported signals that the installed `codex` binary does
// not speak `app-server --stdio` (for example a unit-test stub or older CLI),
// so the caller seamlessly falls back to `codex exec --json`.
var errCodexAppServerUnsupported = errors.New("codex app-server unsupported")

type codexRPCMessage struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *acpRPCError    `json:"error,omitempty"`
}

type codexTurnSink struct {
	ctx           context.Context
	runner        *ThreadRunner
	machine       string
	threadID      string
	codexThreadID string
	workDir       string
	homeDir       string
	access        AccessMode
	compacting    bool // the prompt of this turn is /compact

	mu                sync.Mutex
	turnID            string
	stepsByID         map[string]ToolStep
	stepTurnID        map[string]string
	emittedDelta      map[string]bool
	hadBackgroundWork bool
	contextTokens     int64
	outputTokens      int64
	compactTurnID     string // Workspace turn a compaction runs on, "" when none does
	codexTurnID       string // codex's own turn, from turn/started
	limited           bool   // the last error was the plan's limit
	spendLimited      bool   // that limit is a spend limit
	lastErr           string // last `error` without a retry; the turn/completed after it decides
	errMsg            string
	cancelled         bool
	doneCh            chan struct{}
	doneOnce          sync.Once
}

func (s *codexTurnSink) currentTurnID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.turnID
}

func (s *codexTurnSink) recordStepTurnLocked(stepID string) {
	if stepID == "" || s.turnID == "" {
		return
	}
	if s.stepTurnID == nil {
		s.stepTurnID = make(map[string]string)
	}
	if s.stepTurnID[stepID] == "" {
		s.stepTurnID[stepID] = s.turnID
	}
}

func (s *codexTurnSink) stepOwnerTurnLocked(stepID string) string {
	if s.stepTurnID != nil {
		if tid := s.stepTurnID[stepID]; tid != "" {
			return tid
		}
	}
	return s.turnID
}

func (s *codexTurnSink) switchTurn(nextTurnID string) {
	s.mu.Lock()
	s.turnID = nextTurnID
	s.mu.Unlock()
}

func (s *codexTurnSink) runningSubagentsLocked() int {
	n := 0
	for _, st := range s.stepsByID {
		if st.Kind == "subagent" && st.Status == "running" {
			n++
		}
	}
	return n
}

// awaitCodexTurnID returns the turn to interrupt. thread/compact/start does
// not answer with one, so it may still be on its way in turn/started.
func (s *codexTurnSink) awaitCodexTurnID(known string, wait time.Duration) string {
	for deadline := time.Now().Add(wait); known == ""; time.Sleep(20 * time.Millisecond) {
		s.mu.Lock()
		known = s.codexTurnID
		s.mu.Unlock()
		select {
		case <-s.doneCh:
			return known
		default:
		}
		if time.Now().After(deadline) {
			break
		}
	}
	return known
}

func (s *codexTurnSink) finish(errMsg string, cancelled bool) {
	s.mu.Lock()
	if errMsg != "" && s.errMsg == "" {
		s.errMsg = errMsg
	}
	if cancelled {
		s.cancelled = true
	}
	s.mu.Unlock()
	s.doneOnce.Do(func() {
		close(s.doneCh)
	})
}

type codexAppServerProcess struct {
	cmd     *exec.Cmd
	pid     int
	stdin   io.WriteCloser
	writeMu sync.Mutex
	stderr  *cliStderrBuffer

	nextID atomic.Int64

	mu         sync.Mutex
	closed     bool
	pending    map[string]chan codexRPCMessage
	sinks      map[string]*codexTurnSink // key: codex threadId
	deadCh     chan struct{}
	closeErr   error
	rateLimits codexRateLimits // guarded by mu
}

// codexAppServerManager owns at most one shared `codex app-server --stdio`
// process per ThreadRunner. It starts lazily on the first Codex turn,
// multiplexes concurrent threads over JSON-RPC 2.0, handles live interactive
// tool/file approval requests, and reaps the process after idleTimeout.
type codexAppServerManager struct {
	runner      *ThreadRunner
	homeDir     string
	idleTimeout time.Duration

	mu          sync.Mutex
	closed      bool
	proc        *codexAppServerProcess
	activeTurns int
	idleTimer   *time.Timer
	retired     []*codexAppServerProcess // from before a login; ends with the last turn
	sessLocks   map[string]*sync.Mutex
}

func newCodexAppServerManager(r *ThreadRunner, homeDir string) *codexAppServerManager {
	return &codexAppServerManager{
		runner:      r,
		homeDir:     homeDir,
		idleTimeout: codexAppServerIdleTimeout,
		sessLocks:   make(map[string]*sync.Mutex),
	}
}

func (m *codexAppServerManager) sessionMutex(key string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	if lk, ok := m.sessLocks[key]; ok {
		return lk
	}
	lk := &sync.Mutex{}
	m.sessLocks[key] = lk
	return lk
}

// ForgetThread cleans up the per-thread lock entry when a thread is deleted or pruned.
func (m *codexAppServerManager) ForgetThread(key string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	delete(m.sessLocks, key)
	m.mu.Unlock()
}

func (m *codexAppServerManager) ActiveTurns() int {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.activeTurns
}

func (m *codexAppServerManager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.closed = true
	if m.idleTimer != nil {
		m.idleTimer.Stop()
		m.idleTimer = nil
	}
	procs := m.retired
	if m.proc != nil {
		procs = append(procs, m.proc)
	}
	m.proc, m.retired = nil, nil
	m.mu.Unlock()
	for _, proc := range procs {
		proc.shutdown()
	}
}

func (m *codexAppServerManager) beginTurn() {
	m.mu.Lock()
	m.activeTurns++
	if m.idleTimer != nil {
		m.idleTimer.Stop()
		m.idleTimer = nil
	}
	m.mu.Unlock()
}

func (m *codexAppServerManager) endTurn() {
	m.mu.Lock()
	if m.activeTurns > 0 {
		m.activeTurns--
	}
	if m.activeTurns == 0 {
		for _, old := range m.retired {
			go old.shutdown()
		}
		m.retired = nil
	}
	if m.activeTurns == 0 && !m.closed && m.proc != nil && m.idleTimeout > 0 {
		if m.idleTimer != nil {
			m.idleTimer.Stop()
		}
		timeout := m.idleTimeout
		m.idleTimer = time.AfterFunc(timeout, func() {
			m.reapIfIdle()
		})
	}
	m.mu.Unlock()
}

func (m *codexAppServerManager) reapIfIdle() {
	m.mu.Lock()
	if m.activeTurns > 0 || m.proc == nil {
		m.mu.Unlock()
		return
	}
	proc := m.proc
	m.proc = nil
	if m.idleTimer != nil {
		m.idleTimer.Stop()
		m.idleTimer = nil
	}
	m.mu.Unlock()
	proc.shutdown()
}

// retire has the next turn start a new process, which reads the login just
// made. Turns that run now finish on the old one.
func (m *codexAppServerManager) retire() {
	m.mu.Lock()
	if m.activeTurns > 0 && m.proc != nil {
		m.retired = append(m.retired, m.proc)
		m.proc = nil
	}
	m.mu.Unlock()
	m.reapIfIdle()
}

func (m *codexAppServerManager) dropProcess(proc *codexAppServerProcess) {
	m.mu.Lock()
	if m.proc == proc {
		m.proc = nil
	}
	m.mu.Unlock()
}

func (m *codexAppServerManager) ensureProcess(ctx context.Context, binPath string) (*codexAppServerProcess, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, context.Canceled
	}
	if m.proc != nil && m.proc.isAlive() {
		proc := m.proc
		m.mu.Unlock()
		return proc, nil
	}
	m.proc = nil
	m.mu.Unlock()

	proc, err := startCodexAppServerProcess(ctx, binPath, m.homeDir)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		proc.shutdown()
		return nil, context.Canceled
	}
	if m.proc != nil && m.proc.isAlive() {
		existing := m.proc
		m.mu.Unlock()
		proc.shutdown()
		return existing, nil
	}
	m.proc = proc
	m.mu.Unlock()
	if m.runner != nil {
		m.runner.triggerRelaySync()
	}
	return proc, nil
}

// PIDs returns the live process ID of the shared codex app-server daemon so
// guestd deduplicates it from raw windowless agents (I-2340).
func (m *codexAppServerManager) PIDs() []int {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.proc != nil && m.proc.isAlive() && m.proc.pid > 1 {
		return []int{m.proc.pid}
	}
	return nil
}

func startCodexAppServerProcess(ctx context.Context, binPath, homeDir string) (*codexAppServerProcess, error) {
	cmd := exec.Command(binPath, "app-server", "--stdio")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	env := withWorkspaceEnv(os.Environ())
	if homeDir != "" {
		env = replaceOrAppendEnv(env, "HOME", homeDir)
	}
	cmd.Env = env

	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("open codex app-server stdout: %w", err)
	}
	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		return nil, fmt.Errorf("open codex app-server stdin: %w", err)
	}
	stderrBuf := &cliStderrBuffer{max: 8192}
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrBuf

	if err := cmd.Start(); err != nil {
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		_ = stdinPipe.Close()
		return nil, fmt.Errorf("start codex app-server: %w", err)
	}
	_ = stdoutW.Close()

	pid := 0
	if cmd.Process != nil {
		pid = cmd.Process.Pid
	}
	p := &codexAppServerProcess{
		cmd:     cmd,
		pid:     pid,
		stdin:   stdinPipe,
		stderr:  stderrBuf,
		pending: make(map[string]chan codexRPCMessage),
		sinks:   make(map[string]*codexTurnSink),
		deadCh:  make(chan struct{}),
	}

	go p.readLoop(stdoutR)
	go p.waitLoop()

	initCtx, cancel := context.WithTimeout(ctx, codexAppServerInitTimeout)
	defer cancel()

	if err := p.call(initCtx, "initialize", map[string]any{
		"clientInfo": map[string]any{
			"name":    "repose-workspace",
			"version": "1.0",
		},
	}, nil); err != nil {
		p.shutdown()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: %v", errCodexAppServerUnsupported, err)
	}
	if err := p.notify("initialized", map[string]any{}); err != nil {
		p.shutdown()
		return nil, fmt.Errorf("%w: %v", errCodexAppServerUnsupported, err)
	}
	return p, nil
}

func (p *codexAppServerProcess) isAlive() bool {
	select {
	case <-p.deadCh:
		return false
	default:
		return true
	}
}

func (p *codexAppServerProcess) waitLoop() {
	err := p.cmd.Wait()
	p.markDead(err)
}

func (p *codexAppServerProcess) markDead(err error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	p.closeErr = err
	pending := p.pending
	p.pending = make(map[string]chan codexRPCMessage)
	sinks := p.sinks
	p.sinks = make(map[string]*codexTurnSink)
	close(p.deadCh)
	p.mu.Unlock()

	for _, ch := range pending {
		close(ch)
	}
	errTxt := conciseCLIError(p.stderr.String(), "", err)
	for _, s := range sinks {
		if s != nil {
			s.finish(errTxt, false)
		}
	}
}

func (p *codexAppServerProcess) shutdown() {
	// Signal child process group BEFORE locking writeMu to close stdin so a
	// blocked >64 KiB write(2) on a stalled child wakes with EPIPE immediately.
	if p.pid > 0 {
		_ = syscall.Kill(-p.pid, syscall.SIGTERM)
		select {
		case <-p.deadCh:
		case <-time.After(1500 * time.Millisecond):
			_ = syscall.Kill(-p.pid, syscall.SIGKILL)
			select {
			case <-p.deadCh:
			case <-time.After(500 * time.Millisecond):
			}
		}
	}
	p.markDead(io.EOF)
	p.writeMu.Lock()
	if p.stdin != nil {
		_ = p.stdin.Close()
	}
	p.writeMu.Unlock()
}

func (p *codexAppServerProcess) sendJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if !p.isAlive() {
		return io.ErrClosedPipe
	}
	_, err = p.stdin.Write(b)
	return err
}

func (p *codexAppServerProcess) notify(method string, params any) error {
	return p.sendJSON(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	})
}

func (p *codexAppServerProcess) call(ctx context.Context, method string, params any, out any) error {
	idNum := p.nextID.Add(1)
	idKey := fmt.Sprintf("%d", idNum)
	ch := make(chan codexRPCMessage, 1)

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return io.ErrClosedPipe
	}
	p.pending[idKey] = ch
	p.mu.Unlock()

	cleanup := func() {
		p.mu.Lock()
		delete(p.pending, idKey)
		p.mu.Unlock()
	}

	if err := p.sendJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      idNum,
		"method":  method,
		"params":  params,
	}); err != nil {
		cleanup()
		return err
	}

	select {
	case msg, ok := <-ch:
		if !ok {
			stderrTxt := strings.TrimSpace(p.stderr.String())
			if stderrTxt != "" {
				return fmt.Errorf("codex app-server exited: %s", conciseCLIError(stderrTxt, "", p.closeErr))
			}
			return io.EOF
		}
		if msg.Error != nil {
			return msg.Error
		}
		if out != nil && len(msg.Result) > 0 {
			if err := json.Unmarshal(msg.Result, out); err != nil {
				return fmt.Errorf("decode %s result: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		cleanup()
		return ctx.Err()
	case <-p.deadCh:
		cleanup()
		stderrTxt := strings.TrimSpace(p.stderr.String())
		if stderrTxt != "" {
			return fmt.Errorf("codex app-server exited: %s", conciseCLIError(stderrTxt, "", p.closeErr))
		}
		return io.EOF
	}
}

func (p *codexAppServerProcess) readLoop(stdout io.ReadCloser) {
	defer func() { _ = stdout.Close() }()
	br := bufio.NewReaderSize(stdout, 256<<10)
	for {
		rawLine, truncated, readErr := readJSONLine(br)
		line := bytes.TrimSpace(rawLine)
		if !truncated && len(line) > 0 && line[0] == '{' {
			var msg codexRPCMessage
			if json.Unmarshal(line, &msg) == nil {
				p.dispatchMessage(msg)
			}
		}
		if readErr != nil {
			p.markDead(readErr)
			return
		}
	}
}

func (p *codexAppServerProcess) dispatchMessage(msg codexRPCMessage) {
	// 1. Response to outgoing RPC call.
	if len(msg.ID) > 0 && msg.Method == "" {
		key := normalizeRPCIDKey(msg.ID)
		p.mu.Lock()
		ch, ok := p.pending[key]
		if ok {
			delete(p.pending, key)
		}
		p.mu.Unlock()
		if ok {
			ch <- msg
		}
		return
	}

	// 2. Server -> Client RPC request (approvals). Handle asynchronously so stdout never blocks.
	if len(msg.ID) > 0 && msg.Method != "" {
		go p.handleServerRequest(msg)
		return
	}

	// 3. Server -> Client notifications.
	if msg.Method == "account/rateLimits/updated" {
		// It names no thread: the account is every thread's.
		p.mu.Lock()
		changed := p.rateLimits.merge(msg.Params)
		windows, extra := p.rateLimits.windows(), p.rateLimits.credits()
		sinks := make([]*codexTurnSink, 0, len(p.sinks))
		for _, s := range p.sinks {
			sinks = append(sinks, s)
		}
		p.mu.Unlock()
		for _, s := range sinks {
			if changed && s != nil {
				s.runner.reportUsage(s.machine, s.threadID, AgentCodex, windows, extra)
			}
		}
		return
	}
	if msg.Method != "" && len(msg.Params) > 0 {
		var head struct {
			ThreadID string `json:"threadId"`
		}
		if json.Unmarshal(msg.Params, &head) != nil || head.ThreadID == "" {
			return
		}
		p.mu.Lock()
		sink := p.sinks[head.ThreadID]
		p.mu.Unlock()
		if sink != nil {
			sink.handleNotification(msg.Method, msg.Params)
		}
	}
}

func (p *codexAppServerProcess) handleServerRequest(msg codexRPCMessage) {
	var head struct {
		ThreadID string `json:"threadId"`
		Command  string `json:"command"`
		Reason   string `json:"reason"`
		ItemID   string `json:"itemId"`
	}
	_ = json.Unmarshal(msg.Params, &head)

	p.mu.Lock()
	sink := p.sinks[head.ThreadID]
	p.mu.Unlock()

	if sink == nil {
		_ = p.sendJSON(map[string]any{
			"jsonrpc": "2.0",
			"id":      msg.ID,
			"result":  map[string]any{"decision": "cancel"},
		})
		return
	}

	result := sink.handleApprovalRequest(normalizeRPCIDKey(msg.ID), msg.Method, msg.Params)
	_ = p.sendJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      msg.ID,
		"result":  result,
	})
}

func (s *codexTurnSink) handleApprovalRequest(reqID, method string, params json.RawMessage) map[string]any {
	// Always read the thread's live AccessMode so switching modes mid-turn
	// takes effect immediately in both directions (Ask first <-> YOLO <-> Plan).
	liveAccess := s.access
	if s.runner != nil {
		liveAccess = s.runner.currentAccessMode(s.machine, s.threadID, s.access)
	}

	switch method {
	case "item/commandExecution/requestApproval", "execCommandApproval":
		if liveAccess == AccessFull {
			// Accept once (not acceptForSession) so switching YOLO -> Ask first
			// mid-turn re-engages approval prompts on the next command.
			return map[string]any{"decision": "accept"}
		}
		if liveAccess == AccessPlan {
			return map[string]any{"decision": "decline"}
		}
		var req struct {
			Command string `json:"command"`
			Reason  string `json:"reason"`
			CWD     string `json:"cwd"`
		}
		_ = json.Unmarshal(params, &req)
		rawIn, _ := json.Marshal(map[string]any{"command": req.Command, "cwd": req.CWD})
		desc := strings.TrimSpace(req.Reason)
		if desc == "" {
			desc = "Run command"
		}
		dec, cancelled := s.runner.requestToolExecApproval(
			s.ctx, s.machine, s.threadID, s.currentTurnID(),
			fmt.Sprintf("codex-%s-%s", shortRandHex(3), reqID),
			"bash", rawIn, desc,
		)
		if cancelled {
			return map[string]any{"decision": "cancel"}
		}
		if !dec.Allow {
			return map[string]any{"decision": "decline"}
		}
		if dec.AllowSession {
			return map[string]any{"decision": "acceptForSession"}
		}
		return map[string]any{"decision": "accept"}

	case "item/fileChange/requestApproval", "applyPatchApproval":
		if liveAccess == AccessFull {
			return map[string]any{"decision": "accept"}
		}
		if liveAccess == AccessPlan {
			return map[string]any{"decision": "decline"}
		}
		var req struct {
			GrantRoot string `json:"grantRoot"`
			Reason    string `json:"reason"`
		}
		_ = json.Unmarshal(params, &req)
		rawIn, _ := json.Marshal(map[string]any{"path": req.GrantRoot})
		desc := strings.TrimSpace(req.Reason)
		if desc == "" {
			desc = "Modify workspace files"
		}
		dec, cancelled := s.runner.requestToolExecApproval(
			s.ctx, s.machine, s.threadID, s.currentTurnID(),
			fmt.Sprintf("codex-%s-%s", shortRandHex(3), reqID),
			"edit", rawIn, desc,
		)
		if cancelled {
			return map[string]any{"decision": "cancel"}
		}
		if !dec.Allow {
			return map[string]any{"decision": "decline"}
		}
		if dec.AllowSession {
			return map[string]any{"decision": "acceptForSession"}
		}
		return map[string]any{"decision": "accept"}

	case "item/permissions/requestApproval":
		var req struct {
			Permissions map[string]any `json:"permissions"`
			Reason      string         `json:"reason"`
		}
		_ = json.Unmarshal(params, &req)
		if liveAccess == AccessFull {
			return map[string]any{"permissions": req.Permissions, "scope": "turn"}
		}
		if liveAccess == AccessPlan {
			return map[string]any{"permissions": map[string]any{}, "scope": "turn"}
		}
		rawIn, _ := json.Marshal(req.Permissions)
		desc := fallbackStr(strings.TrimSpace(req.Reason), "Grant additional tool permissions")
		dec, cancelled := s.runner.requestToolExecApproval(
			s.ctx, s.machine, s.threadID, s.currentTurnID(),
			fmt.Sprintf("codex-perm-%s-%s", shortRandHex(3), reqID),
			"permissions", rawIn, desc,
		)
		if cancelled || !dec.Allow {
			return map[string]any{"permissions": map[string]any{}, "scope": "turn"}
		}
		scope := "turn"
		if dec.AllowSession {
			scope = "session"
		}
		return map[string]any{"permissions": req.Permissions, "scope": scope}

	case "item/tool/requestUserInput":
		parsed, err := parseCodexUserInputRequest(params)
		if err != nil || len(parsed.Questions) == 0 || s.runner == nil {
			return map[string]any{"answers": map[string]any{}}
		}
		reason := parsed.Questions[0].Question
		if len(parsed.Questions) > 1 {
			reason = fmt.Sprintf("Codex has %d questions.", len(parsed.Questions))
		}
		dec, cancelled := s.runner.requestQuestionnaire(
			s.ctx,
			s.machine,
			s.threadID,
			s.currentTurnID(),
			fmt.Sprintf("codex-%s-%s", shortRandHex(3), reqID),
			AgentCodex,
			reason,
			parsed.Questions,
		)
		return buildCodexUserInputResponse(parsed.Questions, dec.Answers, cancelled || !dec.Allow)

	default:
		return map[string]any{"decision": "decline"}
	}
}

func (s *codexTurnSink) handleNotification(method string, params json.RawMessage) {
	switch method {
	case "item/agentMessage/delta":
		var ev struct {
			ItemID string `json:"itemId"`
			Delta  string `json:"delta"`
		}
		if json.Unmarshal(params, &ev) == nil && ev.Delta != "" {
			s.mu.Lock()
			if ev.ItemID != "" {
				s.emittedDelta[ev.ItemID] = true
			}
			activeTID := s.turnID
			s.mu.Unlock()
			s.runner.emitDelta(s.machine, s.threadID, activeTID, ev.Delta)
		}

	case "item/reasoning/summaryTextDelta", "item/reasoning/textDelta":
		var ev struct {
			ItemID string `json:"itemId"`
			Delta  string `json:"delta"`
		}
		if json.Unmarshal(params, &ev) == nil && ev.Delta != "" {
			id := fallbackStr(ev.ItemID, "codex-think")
			s.mu.Lock()
			st, exists := s.stepsByID[id]
			if !exists {
				st = ToolStep{
					ID:     id,
					Kind:   "think",
					Label:  "Thinking",
					Output: truncateUTF8(ev.Delta, maxToolOutputLen),
					Status: "running",
				}
				s.stepsByID[id] = st
				s.recordStepTurnLocked(id)
				activeTID := s.turnID
				s.mu.Unlock()
				s.runner.emitStep(s.machine, s.threadID, activeTID, st)
			} else {
				st.Output = truncateUTF8(st.Output+ev.Delta, maxToolOutputLen)
				s.stepsByID[id] = st
				ownerTID := s.stepOwnerTurnLocked(id)
				s.mu.Unlock()
				s.runner.emitStepDelta(s.machine, s.threadID, ownerTID, id, ev.Delta)
			}
		}

	case "item/commandExecution/outputDelta", "item/fileChange/outputDelta":
		var ev struct {
			ItemID string `json:"itemId"`
			Delta  string `json:"delta"`
		}
		if json.Unmarshal(params, &ev) == nil && ev.ItemID != "" && ev.Delta != "" {
			s.mu.Lock()
			if st, ok := s.stepsByID[ev.ItemID]; ok {
				st.Output = truncateUTF8(st.Output+ev.Delta, maxToolOutputLen)
				s.stepsByID[ev.ItemID] = st
				ownerTID := s.stepOwnerTurnLocked(ev.ItemID)
				s.mu.Unlock()
				s.runner.emitStepDelta(s.machine, s.threadID, ownerTID, ev.ItemID, ev.Delta)
				return
			}
			s.mu.Unlock()
		}

	case "item/started", "item/completed":
		completed := method == "item/completed"
		var ev struct {
			Item struct {
				ID               string `json:"id"`
				Type             string `json:"type"`
				Text             string `json:"text"`
				Prompt           string `json:"prompt"`
				Command          string `json:"command"`
				AggregatedOutput string `json:"aggregatedOutput"`
				ExitCode         *int   `json:"exitCode"`
				Status           string `json:"status"`
				Query            string `json:"query"`
				Tool             string `json:"tool"`
				Server           string `json:"server"`
				Changes          []struct {
					Path string `json:"path"`
					Kind string `json:"kind"`
				} `json:"changes"`
			} `json:"item"`
		}
		if json.Unmarshal(params, &ev) != nil || ev.Item.ID == "" {
			return
		}
		it := ev.Item
		switch it.Type {
		case "contextCompaction":
			s.noteCompaction(completed)
		case "agentMessage":
			if completed && strings.TrimSpace(it.Text) != "" {
				s.mu.Lock()
				already := s.emittedDelta[it.ID]
				activeTID := s.turnID
				s.mu.Unlock()
				if !already {
					s.runner.emitDelta(s.machine, s.threadID, activeTID, it.Text)
				}
			}
		case "reasoning":
			if completed {
				s.mu.Lock()
				if st, ok := s.stepsByID[it.ID]; ok {
					st.Label = "Thought"
					st.Status = "ok"
					s.stepsByID[it.ID] = st
					ownerTID := s.stepOwnerTurnLocked(it.ID)
					s.mu.Unlock()
					s.runner.emitStep(s.machine, s.threadID, ownerTID, st)
					return
				}
				s.mu.Unlock()
			}
		case "commandExecution":
			status := "running"
			if completed {
				status = "ok"
				if strings.EqualFold(it.Status, "failed") || strings.EqualFold(it.Status, "declined") || (it.ExitCode != nil && *it.ExitCode != 0) {
					status = "error"
				}
			}
			st := ToolStep{
				ID:       it.ID,
				Kind:     "bash",
				Label:    "Run command",
				Command:  strings.TrimSpace(it.Command),
				Output:   truncateUTF8(strings.TrimSpace(it.AggregatedOutput), maxToolOutputLen),
				ExitCode: it.ExitCode,
				Status:   status,
			}
			s.mu.Lock()
			if prev, ok := s.stepsByID[it.ID]; ok && st.Output == "" {
				st.Output = prev.Output
			}
			s.recordStepTurnLocked(it.ID)
			ownerTID := s.stepOwnerTurnLocked(it.ID)
			s.stepsByID[it.ID] = st
			s.mu.Unlock()
			s.runner.emitStep(s.machine, s.threadID, ownerTID, st)

		case "fileChange":
			status := "running"
			if completed {
				status = "ok"
				if strings.EqualFold(it.Status, "failed") || strings.EqualFold(it.Status, "declined") {
					status = "error"
				}
			}
			fp := ""
			if len(it.Changes) > 0 {
				fp = relativizeToolPath(it.Changes[0].Path, s.workDir, s.homeDir)
			}
			st := ToolStep{
				ID:       it.ID,
				Kind:     "edit",
				Label:    "Edit file",
				FilePath: fp,
				Status:   status,
			}
			s.mu.Lock()
			if prev, ok := s.stepsByID[it.ID]; ok && st.Output == "" {
				st.Output = prev.Output
			}
			s.recordStepTurnLocked(it.ID)
			ownerTID := s.stepOwnerTurnLocked(it.ID)
			s.stepsByID[it.ID] = st
			s.mu.Unlock()
			s.runner.emitStep(s.machine, s.threadID, ownerTID, st)

		case "webSearch":
			status := "running"
			if completed {
				status = "ok"
			}
			st := ToolStep{
				ID:     it.ID,
				Kind:   "search",
				Label:  "Web search",
				Detail: strings.TrimSpace(it.Query),
				Status: status,
			}
			s.mu.Lock()
			s.recordStepTurnLocked(it.ID)
			ownerTID := s.stepOwnerTurnLocked(it.ID)
			s.stepsByID[it.ID] = st
			s.mu.Unlock()
			s.runner.emitStep(s.machine, s.threadID, ownerTID, st)

		case "collabAgentToolCall":
			status := "running"
			if completed {
				status = "ok"
				if strings.EqualFold(it.Status, "failed") || strings.EqualFold(it.Status, "error") || strings.EqualFold(it.Status, "cancelled") {
					status = "error"
				}
			}
			role := strings.ToLower(strings.TrimSpace(fallbackStr(it.Tool, "subagent")))
			label := "Run subagent"
			if p := strings.TrimSpace(it.Prompt); p != "" {
				label = truncateUTF8(p, 120)
			}
			st := ToolStep{
				ID:             it.ID,
				Kind:           "subagent",
				Label:          label,
				Detail:         truncateUTF8(strings.TrimSpace(it.Prompt), maxToolOutputLen),
				SubagentRole:   role,
				SubagentStatus: status,
				Status:         status,
			}
			s.mu.Lock()
			s.recordStepTurnLocked(it.ID)
			ownerTID := s.stepOwnerTurnLocked(it.ID)
			activeTID := s.turnID
			s.stepsByID[it.ID] = st
			runningSub := s.runningSubagentsLocked()
			hasBG := runningSub > 0
			bgChanged := hasBG != s.hadBackgroundWork || hasBG
			s.hadBackgroundWork = hasBG
			s.mu.Unlock()
			if bgChanged && s.runner != nil {
				s.runner.setActiveBackgroundWork(s.machine, s.threadID, activeTID, hasBG, runningSub)
			}
			s.runner.emitStep(s.machine, s.threadID, ownerTID, st)

		case "mcpToolCall", "dynamicToolCall":
			status := "running"
			if completed {
				status = "ok"
				if strings.EqualFold(it.Status, "failed") {
					status = "error"
				}
			}
			label := fallbackStr(it.Tool, "Tool call")
			if it.Server != "" && it.Tool != "" {
				label = it.Server + ":" + it.Tool
			}
			st := ToolStep{
				ID:     it.ID,
				Kind:   "other",
				Label:  label,
				Status: status,
			}
			s.mu.Lock()
			s.recordStepTurnLocked(it.ID)
			ownerTID := s.stepOwnerTurnLocked(it.ID)
			s.stepsByID[it.ID] = st
			s.mu.Unlock()
			s.runner.emitStep(s.machine, s.threadID, ownerTID, st)
		}

	case "thread/tokenUsage/updated":
		type usage struct {
			TotalTokens  int64 `json:"totalTokens"`
			InputTokens  int64 `json:"inputTokens"`
			OutputTokens int64 `json:"outputTokens"`
		}
		var ev struct {
			TokenUsage struct {
				Total  usage `json:"total"`
				Last   usage `json:"last"`
				Window int64 `json:"modelContextWindow"`
			} `json:"tokenUsage"`
		}
		if json.Unmarshal(params, &ev) != nil {
			return
		}
		// inputTokens holds the cached part and outputTokens the reasoning, so
		// totalTokens is the size of the context after this model call.
		u := ev.TokenUsage
		size := u.Last.TotalTokens
		if u.Last.InputTokens == 0 {
			// No model call. After a compaction codex sends its own estimate,
			// which leaves the tools out. When the context is full it sets the
			// total to the window.
			size = 0
			if u.Window > 0 && u.Total.TotalTokens == u.Window {
				size = u.Window
			}
		}
		s.mu.Lock()
		if s.compactTurnID != "" {
			size = 0 // the request for the summary, not the thread
		}
		if size > 0 {
			s.contextTokens = size
		}
		if u.Last.OutputTokens > 0 {
			s.outputTokens = u.Last.OutputTokens
		}
		activeTID := s.turnID
		s.mu.Unlock()
		s.runner.reportContext(s.machine, s.threadID, activeTID, contextReport{Tokens: size, Window: u.Window})

	case "turn/started":
		var ev struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		if json.Unmarshal(params, &ev) == nil && ev.Turn.ID != "" {
			s.mu.Lock()
			s.codexTurnID = ev.Turn.ID
			s.mu.Unlock()
		}

	case "turn/completed":
		var ev struct {
			Turn struct {
				ID     string `json:"id"`
				Status string `json:"status"`
				Error  *struct {
					Message string          `json:"message"`
					Info    json.RawMessage `json:"codexErrorInfo"`
				} `json:"error"`
			} `json:"turn"`
		}
		_ = json.Unmarshal(params, &ev)
		s.mu.Lock()
		stale := ev.Turn.ID != "" && s.codexTurnID != "" && ev.Turn.ID != s.codexTurnID
		errMsg := s.lastErr
		s.mu.Unlock()
		if stale {
			return // an earlier turn on this thread that was interrupted
		}
		completed := strings.EqualFold(ev.Turn.Status, "completed")
		if ev.Turn.Error != nil && strings.TrimSpace(ev.Turn.Error.Message) != "" {
			errMsg = strings.TrimSpace(ev.Turn.Error.Message)
			kind, _ := codexErrorKind(ev.Turn.Error.Info)
			s.mu.Lock()
			s.limited, s.spendLimited = codexLimitKind(kind)
			s.mu.Unlock()
		}
		if completed {
			errMsg = ""
		}
		s.finish(errMsg, strings.EqualFold(ev.Turn.Status, "interrupted"))

	case "error":
		var ev struct {
			Error struct {
				Message string          `json:"message"`
				Info    json.RawMessage `json:"codexErrorInfo"`
			} `json:"error"`
			WillRetry bool `json:"willRetry"`
		}
		if json.Unmarshal(params, &ev) != nil {
			return
		}
		kind, status := codexErrorKind(ev.Error.Info)
		if ev.WillRetry {
			if isBusyStatus(status) || kind == "serverOverloaded" || kind == "rateLimitExceeded" {
				s.runner.showAgentRetry(s.machine, s.threadID, s.currentTurnID())
			}
			return
		}
		// Only turn/completed ends the turn: codex also reports errors that do
		// not, such as a message it could not steer.
		if msg := strings.TrimSpace(ev.Error.Message); msg != "" {
			s.mu.Lock()
			s.lastErr = msg
			s.limited, s.spendLimited = codexLimitKind(kind)
			s.mu.Unlock()
		}
	}
}

// noteCompaction follows codex's contextCompaction item. A failed one gets no
// item/completed: RunTurn closes it with the turn's error.
func (s *codexTurnSink) noteCompaction(completed bool) {
	s.mu.Lock()
	tid := s.compactTurnID
	if !completed {
		tid = s.turnID
		s.compactTurnID = tid
	} else {
		if tid == "" {
			tid = s.turnID
		}
		s.compactTurnID = ""
		s.contextTokens = 0 // unknown until the next model call
	}
	s.mu.Unlock()
	if completed {
		s.runner.finishCompaction(s.machine, s.threadID, tid, compactionResult{})
	} else {
		s.runner.startCompaction(s.machine, s.threadID, tid, compactionTrigger(s.compacting), "")
	}
}

func buildCodexTurnInput(prompt string, mentions []string, atts []AttachmentRef, skills ...ResolvedSkillRef) []map[string]any {
	imageAtts, fileAtts := splitAttachments(atts)
	effectivePrompt := formatPromptWithAttachments(prompt, mentions, fileAtts, false)
	if strings.TrimSpace(effectivePrompt) == "" && len(imageAtts) > 0 {
		effectivePrompt = "Please inspect the attached image."
	}
	items := []map[string]any{
		{"type": "text", "text": effectivePrompt},
	}
	for _, img := range imageAtts {
		if p := strings.TrimSpace(img.Path); p != "" {
			items = append(items, map[string]any{"type": "localImage", "path": p})
		}
	}
	for _, sk := range skills {
		if name, path := strings.TrimSpace(sk.Name), strings.TrimSpace(sk.Path); name != "" && path != "" {
			items = append(items, map[string]any{"type": "skill", "name": name, "path": path})
		}
	}
	return items
}

func codexAppServerPolicies(access AccessMode) (sandboxMode string, sandboxPolicy map[string]any, approvalPolicy string) {
	if access == AccessPlan {
		return "read-only", map[string]any{"type": "readOnly"}, "untrusted"
	}
	// Both YOLO and Ask first run with danger-full-access (no OS sandbox
	// restrictions inside the isolated microVM) and route approval callbacks
	// through handleApprovalRequest, which checks the thread's live AccessMode:
	// YOLO immediately accepts in-memory (<0.2ms, zero prompts); Ask first
	// pauses on Workspace ApprovalCards; Plan declines mutating actions.
	return "danger-full-access", map[string]any{"type": "dangerFullAccess"}, "untrusted"
}

// RunTurn executes a single Codex turn over the shared `codex app-server --stdio`
// server. Returns (result, errCodexAppServerUnsupported) if the installed codex
// binary does not support app-server so the caller falls back to `codex exec`.
func (m *codexAppServerManager) RunTurn(ctx context.Context, machine, threadID, turnID string, spec cliRunSpec) (cliRunResult, error) {
	var res cliRunResult
	binPath, err := exec.LookPath("codex")
	if err != nil {
		return cliRunResult{ErrMsg: fmt.Sprintf("codex is not installed on %s", machine)}, nil
	}

	m.beginTurn()
	defer m.endTurn()

	sessMu := m.sessionMutex(threadKey(machine, threadID))
	sessMu.Lock()
	defer sessMu.Unlock()

	proc, err := m.ensureProcess(ctx, binPath)
	if err != nil {
		if errors.Is(err, errCodexAppServerUnsupported) {
			return res, errCodexAppServerUnsupported
		}
		if ctx.Err() != nil {
			res.Cancelled = true
			return res, nil
		}
		res.ErrMsg = err.Error()
		return res, nil
	}

	workDir := spec.WorkDir
	if workDir == "" {
		workDir, _ = os.Getwd()
	}
	if abs, absErr := filepath.Abs(workDir); absErr == nil {
		workDir = abs
	}

	sandboxMode, sandboxPolicy, approvalPolicy := codexAppServerPolicies(spec.AccessMode)
	promptText := spec.Prompt
	codexThreadID := ""
	_, compacting := compactCommand(spec.Prompt)
	if compacting && !isSafeSessionID(spec.SessionID) {
		res.ErrMsg = errTooLittleToCompact
		return res, nil
	}

	type threadResp struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}

	// 1. Resume/fork existing Codex thread or start a fresh one.
	sessionInvalidFallback := false
	if isSafeSessionID(spec.SessionID) {
		method := "thread/resume"
		if spec.ForkSession {
			method = "thread/fork"
		}
		params := map[string]any{
			"threadId":       spec.SessionID,
			"cwd":            workDir,
			"sandbox":        sandboxMode,
			"approvalPolicy": approvalPolicy,
		}
		if isSafeModelArg(spec.Model) {
			params["model"] = strings.TrimSpace(spec.Model)
		}
		if hint := strings.TrimSpace(spec.SurfaceHint); hint != "" {
			params["developerInstructions"] = hint
		}
		resumeOnce := func(p *codexAppServerProcess) (threadResp, error) {
			rpcCtx, cancelRPC := context.WithTimeout(ctx, codexAppServerRPCTimeout)
			defer cancelRPC()
			var tr threadResp
			rerr := p.call(rpcCtx, method, params, &tr)
			return tr, rerr
		}

		tr, rerr := resumeOnce(proc)
		if rerr != nil && ctx.Err() == nil && !proc.isAlive() {
			// Process died before or mid-resume; respawn once and retry.
			m.dropProcess(proc)
			proc, err = m.ensureProcess(ctx, binPath)
			if err != nil {
				if errors.Is(err, errCodexAppServerUnsupported) {
					return res, errCodexAppServerUnsupported
				}
				res.ErrMsg = err.Error()
				return res, nil
			}
			tr, rerr = resumeOnce(proc)
		}

		if rerr == nil && tr.Thread.ID != "" {
			codexThreadID = tr.Thread.ID
		} else if ctx.Err() != nil {
			res.Cancelled = true
			return res, nil
		} else if rerr != nil && !spec.ForkSession && !isStaleSessionError(rerr.Error()) && !strings.Contains(strings.ToLower(rerr.Error()), "not found") {
			// Transient error (e.g. timeout or auth): keep the healthy Codex
			// session intact instead of silently dropping to a fresh thread.
			res.ErrMsg = conciseCLIError(proc.stderr.String(), "", rerr)
			return res, nil
		} else if compacting {
			// A fresh thread has nothing to compact.
			res.ErrMsg = compactionErrorText(AgentCodex, "")
			res.SessionInvalid = !spec.ForkSession
			return res, nil
		} else {
			if rerr != nil && !spec.ForkSession {
				sessionInvalidFallback = true
			}
			if prior := spec.resolvePriorContext(); prior != "" {
				promptText, spec.Skills = spec.applyPriorContext(promptText, prior)
			}
		}
	}

	if codexThreadID == "" {
		rpcCtx, cancelRPC := context.WithTimeout(ctx, codexAppServerRPCTimeout)
		var tr threadResp
		params := map[string]any{
			"cwd":            workDir,
			"sandbox":        sandboxMode,
			"approvalPolicy": approvalPolicy,
		}
		if isSafeModelArg(spec.Model) {
			params["model"] = strings.TrimSpace(spec.Model)
		}
		if hint := strings.TrimSpace(spec.SurfaceHint); hint != "" {
			params["developerInstructions"] = hint
		}
		serr := proc.call(rpcCtx, "thread/start", params, &tr)
		cancelRPC()
		if serr != nil {
			if !proc.isAlive() {
				m.dropProcess(proc)
			}
			if ctx.Err() != nil {
				res.Cancelled = true
				return res, nil
			}
			res.ErrMsg = conciseCLIError(proc.stderr.String(), "", serr)
			if sessionInvalidFallback {
				res.SessionInvalid = true
			}
			return res, nil
		}
		codexThreadID = tr.Thread.ID
	}
	res.SessionID = codexThreadID
	spec.notifySessionID(codexThreadID)

	// 2. Attach turn sink before calling turn/start so no early notifications drop.
	sink := &codexTurnSink{
		ctx:           ctx,
		runner:        m.runner,
		machine:       machine,
		threadID:      threadID,
		turnID:        turnID,
		codexThreadID: codexThreadID,
		workDir:       workDir,
		homeDir:       spec.HomeDir,
		access:        spec.AccessMode,
		compacting:    compacting,
		stepsByID:     make(map[string]ToolStep),
		stepTurnID:    make(map[string]string),
		emittedDelta:  make(map[string]bool),
		doneCh:        make(chan struct{}),
	}

	proc.mu.Lock()
	proc.sinks[codexThreadID] = sink
	usage, extra := proc.rateLimits.windows(), proc.rateLimits.credits()
	proc.mu.Unlock()
	m.runner.reportUsage(machine, threadID, AgentCodex, usage, extra)
	defer func() {
		if m.runner != nil {
			m.runner.setActiveLiveInjector(machine, threadID, sink.currentTurnID(), nil)
		}
		proc.mu.Lock()
		if proc.sinks[codexThreadID] == sink {
			delete(proc.sinks, codexThreadID)
		}
		proc.mu.Unlock()
	}()

	// 3. Start the turn.
	turnParams := map[string]any{
		"threadId":       codexThreadID,
		"input":          buildCodexTurnInput(promptText, spec.Mentions, spec.Attachments, spec.Skills...),
		"cwd":            workDir,
		"approvalPolicy": approvalPolicy,
		"sandboxPolicy":  sandboxPolicy,
	}
	if isSafeModelArg(spec.Model) {
		turnParams["model"] = strings.TrimSpace(spec.Model)
	}
	if eff := normalizeEffort(spec.Effort); eff != "" {
		turnParams["effort"] = string(eff)
	}
	var startRes struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	startMethod := "turn/start"
	if compacting {
		// It takes no instructions, answers {} and then runs as a turn of its own.
		startMethod, turnParams = "thread/compact/start", map[string]any{"threadId": codexThreadID}
	}
	// interrupt ends the running codex turn and waits briefly for
	// turn/completed, so the next turn/start does not meet a busy thread.
	interrupt := func(codexTurnID string) {
		if tid := sink.awaitCodexTurnID(codexTurnID, 2*time.Second); tid != "" {
			intCtx, cancelInt := context.WithTimeout(context.Background(), 2*time.Second)
			_ = proc.call(intCtx, "turn/interrupt", map[string]any{
				"threadId": codexThreadID,
				"turnId":   tid,
			}, nil)
			cancelInt()
		}
		select {
		case <-sink.doneCh:
		case <-time.After(3 * time.Second):
		}
	}
	startCtx, cancelStart := context.WithTimeout(ctx, codexAppServerRPCTimeout)
	startErr := proc.call(startCtx, startMethod, turnParams, &startRes)
	cancelStart()
	if startErr != nil {
		if !proc.isAlive() {
			m.dropProcess(proc)
		}
		if ctx.Err() != nil {
			if compacting && proc.isAlive() {
				// codex can have the request already, and then it compacts.
				interrupt("")
			}
			res.Cancelled = true
			return res, nil
		}
		var rpcErr *acpRPCError
		if compacting && errors.As(startErr, &rpcErr) && rpcErr.Code == -32601 {
			res.ErrMsg = noNativeCompactionText(AgentCodex)
			return res, nil
		}
		res.ErrMsg = conciseCLIError(proc.stderr.String(), "", startErr)
		if isStaleSessionError(res.ErrMsg) || isStaleSessionError(startErr.Error()) {
			res.SessionInvalid = true
		}
		return res, nil
	}

	if m.runner != nil && startRes.Turn.ID != "" {
		activeCodexTurnID := startRes.Turn.ID
		m.runner.setActiveLiveInjector(machine, threadID, turnID, func(in liveMessageInput) error {
			select {
			case <-sink.doneCh:
				return errors.New("codex turn already completed")
			case <-ctx.Done():
				return context.Canceled
			default:
			}
			prevTID := sink.currentTurnID()
			sink.switchTurn(in.TurnID)
			steerCtx, cancelSteer := context.WithTimeout(ctx, codexAppServerRPCTimeout)
			defer cancelSteer()
			if err := proc.call(steerCtx, "turn/steer", map[string]any{
				"threadId":       codexThreadID,
				"expectedTurnId": activeCodexTurnID,
				"input":          buildCodexTurnInput(in.Text, in.Mentions, in.Attachments),
			}, nil); err != nil {
				sink.switchTurn(prevTID)
				return err
			}
			return nil
		})
	}

	// 4. Wait for turn/completed or cancellation.
	select {
	case <-sink.doneCh:
	case <-ctx.Done():
		interrupt(startRes.Turn.ID)
		res.Cancelled = true
		return res, nil
	}

	sink.mu.Lock()
	res.ContextTokens = sink.contextTokens
	res.OutputTokens = sink.outputTokens
	res.ErrMsg = sink.errMsg
	res.Cancelled = sink.cancelled
	stepsSnapshot := sink.stepsByID
	stepTurnSnapshot := make(map[string]string, len(sink.stepTurnID))
	for k, v := range sink.stepTurnID {
		stepTurnSnapshot[k] = v
	}
	finalTurnID := sink.turnID
	openCompaction := sink.compactTurnID
	limited, spend := sink.limited, sink.spendLimited
	sink.mu.Unlock()
	if limited && res.ErrMsg != "" && !res.Cancelled {
		if spend {
			res.Limit = &UsageLimit{Agent: AgentCodex, Window: "credits"}
		} else {
			proc.mu.Lock()
			res.Limit = proc.rateLimits.limit()
			proc.mu.Unlock()
		}
	}
	if res.ErrMsg != "" && !res.Cancelled {
		res.SessionInvalid = isStaleSessionError(res.ErrMsg)
		if openCompaction != "" {
			m.runner.failCompaction(machine, threadID, openCompaction, compactionErrorText(AgentCodex, res.ErrMsg))
		}
	}

	finalizeRunningStepsByTurn(m.runner, machine, threadID, finalTurnID, stepsSnapshot, stepTurnSnapshot, res.ErrMsg != "")
	return res, nil
}
