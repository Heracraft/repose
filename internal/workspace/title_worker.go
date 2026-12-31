package workspace

import (
	"bufio"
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
	// titleSystemPrompt replaces the heavy default coding-agent system prompt
	// for agents that support --system-prompt (Claude, Pi), cutting input tokens
	// from ~15k to ~100 and keeping warm-worker prompt cache hot across calls.
	titleSystemPrompt = `You generate concise Workspace thread titles so the user can recognize a thread weeks later.
Return ONLY a raw JSON object with keys "title" (string) and "needsRefinement" (boolean). Do not wrap in markdown code fences.
Read-only: never call tools, run commands, or edit files.
Rules:
- 3 to 7 words (under 60 chars), compact noun phrase or clear action phrase.
- Name the durable subject and desired outcome; discard meta-instructions (models, subagents, tools, output formats, branches, PRs).
- Do not claim the work is complete or copy-truncate the user prompt.
- Avoid project names, PR numbers, quotes, labels, filler, and trailing punctuation.
- Set needsRefinement=true only when the opening message has no discernible subject (e.g. "fix this", bare link, unexplained attachment); always false on regeneration.`

	titleWorkerIdleTimeout    = 3 * time.Minute
	titleWorkerInitTimeout    = 8 * time.Second
	maxClaudeTitleWorkerTurns = 8
	maxAgyTitleWorkerTurns    = 24
	maxTitleOutputBytes       = 64 << 10
	maxTitleStderrBytes       = 8 << 10
)

var (
	errTitleWorkerUnsupported = errors.New("warm title worker unsupported for agent")
	errTitleWorkerBusy        = errors.New("warm title worker busy")
	errTitleWorkerClosed      = errors.New("title worker pool closed")
)

// titleScratchDir returns a clean empty directory outside the user's repository
// so title-generation CLIs never scan git status, CLAUDE.md, AGENTS.md, or
// project hooks/MCP configs.
func titleScratchDir() string {
	dir := filepath.Join(os.TempDir(), "repose-workspace-title-cwd")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return os.TempDir()
	}
	return dir
}

// buildTitleCommand builds a stripped, zero-MCP, zero-hook, minimal-effort
// one-shot CLI invocation for thread title generation.
func buildTitleCommand(spec asideRunSpec) asideInvocation {
	return buildStrippedCommand(spec, titleSystemPrompt)
}

// buildStrippedCommand is buildTitleCommand with the caller's system prompt.
// Only Claude and Pi take one; the others read the rules in spec.Prompt.
func buildStrippedCommand(spec asideRunSpec, systemPrompt string) asideInvocation {
	agent := normalizeAsideAgent(spec.Agent)
	if agent == "" {
		agent = AgentClaude
	}
	model := strings.TrimSpace(spec.Model)

	switch agent {
	case AgentClaude:
		args := []string{
			"-p",
			"--tools", "",
			"--no-session-persistence",
			"--strict-mcp-config",
			"--disable-slash-commands",
			"--setting-sources", "",
			"--no-chrome",
			"--effort", "low",
			"--system-prompt", systemPrompt,
			"--output-format", "json",
		}
		if isSafeModelArg(model) {
			args = append(args, "--model", model)
		}
		args = append(args, "--", spec.Prompt)
		return asideInvocation{Bin: "claude", Args: args, Protocol: "claude"}

	case AgentCodex:
		args := []string{
			"exec",
			"--ephemeral",
			"--json",
			"-s", "read-only",
			"--skip-git-repo-check",
			"--ignore-user-config",
			"--ignore-rules",
			"-c", "model_reasoning_effort=low",
		}
		if isSafeModelArg(model) {
			args = append(args, "-m", model)
		}
		args = append(args, "--", spec.Prompt)
		return asideInvocation{Bin: "codex", Args: args, Protocol: "codex"}

	case AgentAgy:
		args := []string{
			"--disable-slash-commands",
			"--effort", "low",
			"--output-format", "text",
		}
		if isSafeModelArg(model) {
			args = append(args, "--model", model)
		}
		args = append(args, "-p="+spec.Prompt)
		return asideInvocation{Bin: "agy", Args: args, Protocol: "agy"}

	case AgentGemini:
		args := []string{
			"--approval-mode", "plan",
			"-o", "json",
		}
		if isSafeModelArg(model) {
			args = append(args, "-m", model)
		}
		args = append(args, "-p="+spec.Prompt)
		return asideInvocation{Bin: "gemini", Args: args, Protocol: "gemini"}

	case AgentOpenCode:
		args := []string{
			"run",
			"--standalone",
			"--archived",
			"--agent", "plan",
			"--format", "json",
		}
		if isSafeModelArg(model) {
			args = append(args, "-m", model)
		}
		args = append(args, "--", spec.Prompt)
		return asideInvocation{Bin: "opencode", Args: args, Protocol: "opencode"}

	case AgentPi:
		args := []string{
			"-p",
			"--no-session",
			"--no-tools",
			"--no-extensions",
			"--no-skills",
			"--no-prompt-templates",
			"--no-mcp",
			"--thinking", "off",
			"--mode", "text",
			"--system-prompt", systemPrompt,
		}
		if isSafeModelArg(model) {
			if prov, mod, ok := strings.Cut(model, "/"); ok {
				if isSafeModelArg(prov) && isSafeModelArg(mod) {
					args = append(args, "--provider", prov, "--model", mod)
				}
			} else {
				args = append(args, "--model", model)
			}
		}
		args = append(args, "--", spec.Prompt)
		return asideInvocation{Bin: "pi", Args: args, Protocol: "pi"}

	default:
		return buildAsideCommand(spec)
	}
}

// execTitleCLI executes a stripped one-shot CLI call for title generation inside
// titleScratchDir() so the agent never loads repository files, hooks, or MCP servers.
func execTitleCLI(ctx context.Context, spec asideRunSpec, lookPath func(string) (string, error)) (asideExecResult, error) {
	return execStrippedCLI(ctx, spec, titleSystemPrompt, lookPath)
}

func execStrippedCLI(ctx context.Context, spec asideRunSpec, systemPrompt string, lookPath func(string) (string, error)) (asideExecResult, error) {
	inv := buildStrippedCommand(spec, systemPrompt)
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	binPath, err := lookPath(inv.Bin)
	if err != nil {
		return asideExecResult{}, fmt.Errorf("%s is not installed on this machine", inv.Bin)
	}

	cmd := exec.Command(binPath, inv.Args...)
	cmd.Dir = titleScratchDir()
	env := replaceOrAppendEnv(withWorkspaceEnv(os.Environ()), "REPOSE_WORKSPACE_TITLE_GEN", "1")
	if spec.HomeDir != "" {
		env = replaceOrAppendEnv(env, "HOME", spec.HomeDir)
	}
	if inv.Protocol == "opencode" {
		gate, gated, err := newOpenCodeGate(env, openCodeNoTools)
		if err != nil {
			return asideExecResult{}, err
		}
		defer gate.remove()
		env = gated
	}
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdoutBuf := &limitedBuffer{max: maxTitleOutputBytes}
	stderrBuf := &cliStderrBuffer{max: maxTitleStderrBytes}
	cmd.Stdout = stdoutBuf
	cmd.Stderr = stderrBuf

	if err := startAgent(cmd); err != nil {
		return asideExecResult{}, fmt.Errorf("failed to start %s: %w", inv.Bin, err)
	}

	pid := 0
	if cmd.Process != nil {
		pid = cmd.Process.Pid
	}

	var procMu sync.Mutex
	procExited := false
	waitDone := make(chan struct{})
	waitCh := make(chan error, 1)

	go func() {
		werr := cmd.Wait()
		procMu.Lock()
		procExited = true
		procMu.Unlock()
		close(waitDone)
		waitCh <- werr
	}()

	go func() {
		select {
		case <-ctx.Done():
			procMu.Lock()
			if !procExited && pid > 0 {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
			procMu.Unlock()
		case <-waitDone:
		}
	}()

	waitErr := <-waitCh
	if ctx.Err() != nil {
		return asideExecResult{}, ctx.Err()
	}

	rawStdout := stdoutBuf.buf.String()
	answer, usedModel, parseErrMsg := parseAsideOutput(inv.Protocol, rawStdout)
	if parseErrMsg != "" && answer == "" {
		return asideExecResult{}, errors.New(parseErrMsg)
	}
	if waitErr != nil && answer == "" {
		msg := strings.TrimSpace(stderrBuf.String())
		if msg == "" {
			msg = waitErr.Error()
		}
		return asideExecResult{}, fmt.Errorf("%s failed: %s", inv.Bin, truncateUTF8(msg, 240))
	}
	return asideExecResult{
		AnswerMD:      answer,
		ExecutedModel: usedModel,
	}, nil
}

type warmTitleWorker interface {
	Prompt(ctx context.Context, model, prompt string) (asideExecResult, error)
	Alive() bool
	PID() int
	Close()
}

// titleWorkerPool keeps at most one warm lightweight worker process (Claude
// stream-json or Antigravity ACP) for fast thread title generation. Idle workers
// are reaped automatically, recycled after a bounded number of turns, and never
// block concurrent title requests (which fall back to stripped one-shot CLI).
// The thread finder has a pool of its own, with its own system prompt.
type titleWorkerPool struct {
	idleTimeout    time.Duration
	systemPrompt   string
	maxClaudeTurns int
	lookPath       func(string) (string, error)

	mu        sync.Mutex
	closed    bool
	busy      bool
	agent     AgentKind
	model     string
	homeDir   string
	turns     int
	maxTurns  int
	worker    warmTitleWorker
	idleTimer *time.Timer
}

func newTitleWorkerPool() *titleWorkerPool {
	return &titleWorkerPool{
		idleTimeout:    titleWorkerIdleTimeout,
		systemPrompt:   titleSystemPrompt,
		maxClaudeTurns: maxClaudeTitleWorkerTurns,
		lookPath:       exec.LookPath,
	}
}

func (p *titleWorkerPool) PIDs() []int {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.worker == nil {
		return nil
	}
	if pid := p.worker.PID(); pid > 1 {
		return []int{pid}
	}
	return nil
}

func (p *titleWorkerPool) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.closed = true
	if p.idleTimer != nil {
		p.idleTimer.Stop()
		p.idleTimer = nil
	}
	w := p.worker
	p.worker = nil
	p.agent = ""
	p.model = ""
	p.homeDir = ""
	p.turns = 0
	p.mu.Unlock()
	if w != nil {
		w.Close()
	}
}

func (p *titleWorkerPool) Run(ctx context.Context, spec asideRunSpec) (asideExecResult, error) {
	if p == nil {
		return asideExecResult{}, errTitleWorkerUnsupported
	}
	agent := normalizeAsideAgent(spec.Agent)
	if agent != AgentClaude && agent != AgentAgy {
		return asideExecResult{}, errTitleWorkerUnsupported
	}
	model := strings.TrimSpace(spec.Model)
	homeDir := strings.TrimSpace(spec.HomeDir)

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return asideExecResult{}, errTitleWorkerClosed
	}
	if p.busy {
		p.mu.Unlock()
		return asideExecResult{}, errTitleWorkerBusy
	}
	if p.idleTimer != nil {
		p.idleTimer.Stop()
		p.idleTimer = nil
	}

	// Reuse existing worker when agent/homeDir match (and model matches for Claude,
	// whose model is pinned on startup; AGY sets model per ACP session).
	reuse := p.worker != nil &&
		p.worker.Alive() &&
		p.agent == agent &&
		p.homeDir == homeDir &&
		p.turns < p.maxTurns &&
		(agent == AgentAgy || p.model == model)

	var toClose warmTitleWorker
	var w warmTitleWorker
	if reuse {
		w = p.worker
	} else {
		toClose = p.worker
		p.worker = nil
		p.agent = ""
		p.model = ""
		p.homeDir = ""
		p.turns = 0
	}
	p.busy = true
	lookPath := p.lookPath
	p.mu.Unlock()

	if toClose != nil {
		toClose.Close()
	}

	var startErr error
	if w == nil {
		switch agent {
		case AgentClaude:
			w, startErr = startClaudeTitleWorker(model, homeDir, p.systemPrompt, lookPath)
		case AgentAgy:
			w, startErr = startAgyTitleWorker(ctx, homeDir, lookPath)
		}
		if startErr != nil {
			p.mu.Lock()
			p.busy = false
			p.mu.Unlock()
			return asideExecResult{}, startErr
		}
		p.mu.Lock()
		if p.closed {
			p.busy = false
			p.mu.Unlock()
			w.Close()
			return asideExecResult{}, errTitleWorkerClosed
		}
		p.worker = w
		p.agent = agent
		p.model = model
		p.homeDir = homeDir
		p.turns = 0
		if agent == AgentClaude {
			p.maxTurns = p.maxClaudeTurns
		} else {
			p.maxTurns = maxAgyTitleWorkerTurns
		}
		p.mu.Unlock()
	}

	res, err := w.Prompt(ctx, model, spec.Prompt)

	var retire warmTitleWorker
	p.mu.Lock()
	p.busy = false
	if err != nil || !w.Alive() || p.closed {
		if p.worker == w {
			retire = p.worker
			p.worker = nil
			p.agent = ""
			p.model = ""
			p.homeDir = ""
			p.turns = 0
		} else {
			retire = w
		}
	} else {
		p.turns++
		if p.turns >= p.maxTurns {
			retire = p.worker
			p.worker = nil
			p.agent = ""
			p.model = ""
			p.homeDir = ""
			p.turns = 0
		} else if p.idleTimeout > 0 {
			captured := w
			p.idleTimer = time.AfterFunc(p.idleTimeout, func() {
				p.reapIdle(captured)
			})
		}
	}
	p.mu.Unlock()

	if retire != nil {
		retire.Close()
	}
	return res, err
}

func (p *titleWorkerPool) reapIdle(target warmTitleWorker) {
	p.mu.Lock()
	if p.busy || p.worker != target {
		p.mu.Unlock()
		return
	}
	p.worker = nil
	p.agent = ""
	p.model = ""
	p.homeDir = ""
	p.turns = 0
	p.idleTimer = nil
	p.mu.Unlock()
	target.Close()
}

// claudeTitleWorker keeps a single stripped `claude -p --input-format stream-json`
// process alive so consecutive title requests skip CLI cold start (~800ms) and
// hit the 1h prompt cache on titleSystemPrompt (~500ms total).
type claudeTitleWorker struct {
	cmd    *exec.Cmd
	pid    int
	stdin  io.WriteCloser
	stderr *cliStderrBuffer

	resultCh chan claudeTitleResult
	deadCh   chan struct{}

	mu     sync.Mutex
	closed bool
}

type claudeTitleResult struct {
	text  string
	model string
	err   error
}

func startClaudeTitleWorker(model, homeDir, systemPrompt string, lookPath func(string) (string, error)) (*claudeTitleWorker, error) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	binPath, err := lookPath("claude")
	if err != nil {
		return nil, fmt.Errorf("claude is not installed on this machine")
	}
	args := []string{
		"-p",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
		"--tools", "",
		"--no-session-persistence",
		"--strict-mcp-config",
		"--disable-slash-commands",
		"--setting-sources", "",
		"--no-chrome",
		"--effort", "low",
		"--system-prompt", systemPrompt,
	}
	if isSafeModelArg(model) {
		args = append(args, "--model", model)
	}
	cmd := exec.Command(binPath, args...)
	cmd.Dir = titleScratchDir()
	env := replaceOrAppendEnv(withWorkspaceEnv(os.Environ()), "REPOSE_WORKSPACE_TITLE_GEN", "1")
	if homeDir != "" {
		env = replaceOrAppendEnv(env, "HOME", homeDir)
	}
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	stderrBuf := &cliStderrBuffer{max: maxTitleStderrBytes}
	cmd.Stderr = stderrBuf

	if err := startAgent(cmd); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("start claude title worker: %w", err)
	}
	pid := 0
	if cmd.Process != nil {
		pid = cmd.Process.Pid
	}
	w := &claudeTitleWorker{
		cmd:      cmd,
		pid:      pid,
		stdin:    stdin,
		stderr:   stderrBuf,
		resultCh: make(chan claudeTitleResult, 4),
		deadCh:   make(chan struct{}),
	}
	go w.readLoop(stdout)
	return w, nil
}

func (w *claudeTitleWorker) readLoop(stdout io.Reader) {
	defer func() {
		_ = w.cmd.Wait()
		w.mu.Lock()
		w.closed = true
		w.mu.Unlock()
		close(w.deadCh)
	}()

	br := bufio.NewReaderSize(stdout, 32<<10)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := strings.TrimSpace(string(line))
			if strings.HasPrefix(trimmed, "{") {
				var ev struct {
					Type       string         `json:"type"`
					Result     string         `json:"result"`
					IsError    bool           `json:"is_error"`
					ModelUsage map[string]any `json:"modelUsage"`
				}
				if json.Unmarshal([]byte(trimmed), &ev) == nil && ev.Type == "result" {
					usedModel := ""
					for k := range ev.ModelUsage {
						if k != "" {
							usedModel = k
							break
						}
					}
					res := claudeTitleResult{
						text:  strings.TrimSpace(ev.Result),
						model: usedModel,
					}
					if ev.IsError {
						msg := strings.TrimSpace(ev.Result)
						if msg == "" {
							msg = "claude title worker returned error"
						}
						res.err = errors.New(msg)
					}
					select {
					case w.resultCh <- res:
					default:
					}
				}
			}
		}
		if err != nil {
			return
		}
	}
}

func (w *claudeTitleWorker) Prompt(ctx context.Context, _ string, prompt string) (asideExecResult, error) {
	if !w.Alive() {
		return asideExecResult{}, errors.New("claude title worker exited")
	}
	// Drain any stale buffered result before sending the new prompt.
	for {
		select {
		case <-w.resultCh:
		default:
			goto drained
		}
	}
drained:
	payload, err := json.Marshal(map[string]any{
		"type": "user",
		"message": map[string]any{
			"role":    "user",
			"content": prompt,
		},
	})
	if err != nil {
		return asideExecResult{}, err
	}
	payload = append(payload, '\n')
	if _, err := w.stdin.Write(payload); err != nil {
		return asideExecResult{}, fmt.Errorf("write claude title prompt: %w", err)
	}

	select {
	case res := <-w.resultCh:
		if res.err != nil {
			return asideExecResult{}, res.err
		}
		return asideExecResult{AnswerMD: res.text, ExecutedModel: res.model}, nil
	case <-w.deadCh:
		msg := strings.TrimSpace(w.stderr.String())
		if msg == "" {
			msg = "claude title worker exited unexpectedly"
		}
		return asideExecResult{}, errors.New(truncateUTF8(msg, 240))
	case <-ctx.Done():
		return asideExecResult{}, ctx.Err()
	}
}

func (w *claudeTitleWorker) Alive() bool {
	if w == nil {
		return false
	}
	select {
	case <-w.deadCh:
		return false
	default:
		w.mu.Lock()
		defer w.mu.Unlock()
		return !w.closed
	}
}

func (w *claudeTitleWorker) PID() int {
	if w == nil {
		return 0
	}
	return w.pid
}

func (w *claudeTitleWorker) Close() {
	if w == nil {
		return
	}
	w.mu.Lock()
	already := w.closed
	w.closed = true
	w.mu.Unlock()
	if already {
		return
	}
	_ = w.stdin.Close()
	if w.pid > 0 {
		_ = syscall.Kill(-w.pid, syscall.SIGKILL)
	}
	select {
	case <-w.deadCh:
	case <-time.After(1 * time.Second):
	}
}

// agyTitleWorker keeps a single lightweight `agy acp` process (no MCP servers,
// empty scratch cwd) and creates/closes an isolated ephemeral session per title.
type agyTitleWorker struct {
	cmd    *exec.Cmd
	pid    int
	stdin  io.WriteCloser
	stderr *cliStderrBuffer
	deadCh chan struct{}

	nextID  atomic.Int64
	writeMu sync.Mutex

	mu        sync.Mutex
	closed    bool
	pending   map[int64]chan agyTitleRPCResp
	activeSID string
	chunkBuf  strings.Builder
	canClose  bool
}

type agyTitleRPCResp struct {
	result json.RawMessage
	err    error
}

func startAgyTitleWorker(ctx context.Context, homeDir string, lookPath func(string) (string, error)) (*agyTitleWorker, error) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	binPath, err := lookPath("agy")
	if err != nil {
		return nil, fmt.Errorf("agy is not installed on this machine")
	}
	cmd := exec.Command(binPath, "acp")
	cmd.Dir = titleScratchDir()
	env := replaceOrAppendEnv(withWorkspaceEnv(os.Environ()), "REPOSE_WORKSPACE_TITLE_GEN", "1")
	if homeDir != "" {
		env = replaceOrAppendEnv(env, "HOME", homeDir)
	}
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	stderrBuf := &cliStderrBuffer{max: maxTitleStderrBytes}
	cmd.Stderr = stderrBuf

	if err := startAgent(cmd); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("start agy title worker: %w", err)
	}
	pid := 0
	if cmd.Process != nil {
		pid = cmd.Process.Pid
	}
	w := &agyTitleWorker{
		cmd:     cmd,
		pid:     pid,
		stdin:   stdin,
		stderr:  stderrBuf,
		deadCh:  make(chan struct{}),
		pending: make(map[int64]chan agyTitleRPCResp),
	}
	go w.readLoop(stdout)

	initCtx, cancel := context.WithTimeout(ctx, titleWorkerInitTimeout)
	defer cancel()
	rawInit, err := w.call(initCtx, "initialize", map[string]any{
		"protocolVersion":    1,
		"clientCapabilities": map[string]any{},
	})
	if err != nil {
		w.Close()
		return nil, fmt.Errorf("agy acp title init: %w", err)
	}
	var initRes struct {
		AgentCapabilities struct {
			SessionCapabilities struct {
				Close *json.RawMessage `json:"close"`
			} `json:"sessionCapabilities"`
		} `json:"agentCapabilities"`
	}
	if json.Unmarshal(rawInit, &initRes) == nil && initRes.AgentCapabilities.SessionCapabilities.Close != nil {
		w.mu.Lock()
		w.canClose = true
		w.mu.Unlock()
	}
	return w, nil
}

func (w *agyTitleWorker) readLoop(stdout io.Reader) {
	defer func() {
		_ = w.cmd.Wait()
		w.mu.Lock()
		w.closed = true
		for id, ch := range w.pending {
			ch <- agyTitleRPCResp{err: errors.New("agy title worker exited")}
			delete(w.pending, id)
		}
		w.mu.Unlock()
		close(w.deadCh)
	}()

	br := bufio.NewReaderSize(stdout, 32<<10)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := strings.TrimSpace(string(line))
			if strings.HasPrefix(trimmed, "{") {
				w.handleLine(trimmed)
			}
		}
		if err != nil {
			return
		}
	}
}

func (w *agyTitleWorker) handleLine(line string) {
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(line), &msg) != nil {
		return
	}
	// Server-initiated request: immediately deny any tool permission request.
	if msg.Method != "" && len(msg.ID) > 0 && string(msg.ID) != "null" {
		if msg.Method == "session/request_permission" {
			_ = w.writeJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result": map[string]any{
					"outcome": map[string]any{"outcome": "cancelled"},
				},
			})
		} else {
			_ = w.writeJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"error":   map[string]any{"code": -32601, "message": "unsupported in title worker"},
			})
		}
		return
	}
	// Notification: collect agent message chunks for the active title session.
	if msg.Method == "session/update" {
		var upd struct {
			SessionID string `json:"sessionId"`
			Update    struct {
				SessionUpdate string `json:"sessionUpdate"`
				Content       struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"update"`
		}
		if json.Unmarshal(msg.Params, &upd) == nil && upd.Update.SessionUpdate == "agent_message_chunk" && upd.Update.Content.Text != "" {
			w.mu.Lock()
			if w.activeSID != "" && upd.SessionID == w.activeSID && w.chunkBuf.Len() < maxTitleOutputBytes {
				w.chunkBuf.WriteString(upd.Update.Content.Text)
			}
			w.mu.Unlock()
		}
		return
	}
	// RPC response matching one of our calls.
	if len(msg.ID) > 0 && string(msg.ID) != "null" {
		var id int64
		if json.Unmarshal(msg.ID, &id) != nil {
			return
		}
		w.mu.Lock()
		ch := w.pending[id]
		delete(w.pending, id)
		w.mu.Unlock()
		if ch != nil {
			if msg.Error != nil {
				ch <- agyTitleRPCResp{err: fmt.Errorf("acp error (%d): %s", msg.Error.Code, msg.Error.Message)}
			} else {
				ch <- agyTitleRPCResp{result: msg.Result}
			}
		}
	}
}

func (w *agyTitleWorker) writeJSON(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	_, err = w.stdin.Write(raw)
	return err
}

func (w *agyTitleWorker) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := w.nextID.Add(1)
	ch := make(chan agyTitleRPCResp, 1)
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil, errors.New("agy title worker closed")
	}
	w.pending[id] = ch
	w.mu.Unlock()

	if err := w.writeJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	}); err != nil {
		w.mu.Lock()
		delete(w.pending, id)
		w.mu.Unlock()
		return nil, err
	}

	select {
	case resp := <-ch:
		return resp.result, resp.err
	case <-w.deadCh:
		return nil, errors.New("agy title worker exited")
	case <-ctx.Done():
		w.mu.Lock()
		delete(w.pending, id)
		w.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (w *agyTitleWorker) Prompt(ctx context.Context, model, prompt string) (asideExecResult, error) {
	if !w.Alive() {
		return asideExecResult{}, errors.New("agy title worker exited")
	}
	newRaw, err := w.call(ctx, "session/new", map[string]any{
		"cwd":        titleScratchDir(),
		"mcpServers": []any{},
	})
	if err != nil {
		return asideExecResult{}, err
	}
	var sess struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(newRaw, &sess); err != nil || sess.SessionID == "" {
		return asideExecResult{}, errors.New("agy acp session/new returned no sessionId")
	}
	sid := sess.SessionID

	defer func() {
		w.mu.Lock()
		canClose := w.canClose
		if w.activeSID == sid {
			w.activeSID = ""
			w.chunkBuf.Reset()
		}
		w.mu.Unlock()
		if canClose && w.Alive() {
			closeCtx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
			defer cancel()
			_, _ = w.call(closeCtx, "session/close", map[string]any{"sessionId": sid})
		}
	}()

	if isSafeModelArg(model) {
		_, _ = w.call(ctx, "session/set_config_option", map[string]any{
			"sessionId": sid,
			"configId":  "model",
			"value":     model,
		})
	}
	_, _ = w.call(ctx, "session/set_config_option", map[string]any{
		"sessionId": sid,
		"configId":  "mode",
		"value":     "plan",
	})

	w.mu.Lock()
	w.activeSID = sid
	w.chunkBuf.Reset()
	w.mu.Unlock()

	if _, err := w.call(ctx, "session/prompt", map[string]any{
		"sessionId": sid,
		"prompt": []map[string]any{
			{"type": "text", "text": prompt},
		},
	}); err != nil {
		return asideExecResult{}, err
	}

	w.mu.Lock()
	out := strings.TrimSpace(w.chunkBuf.String())
	w.mu.Unlock()
	if out == "" {
		return asideExecResult{}, errors.New("agy title worker returned empty answer")
	}
	return asideExecResult{AnswerMD: out, ExecutedModel: model}, nil
}

func (w *agyTitleWorker) Alive() bool {
	if w == nil {
		return false
	}
	select {
	case <-w.deadCh:
		return false
	default:
		w.mu.Lock()
		defer w.mu.Unlock()
		return !w.closed
	}
}

func (w *agyTitleWorker) PID() int {
	if w == nil {
		return 0
	}
	return w.pid
}

func (w *agyTitleWorker) Close() {
	if w == nil {
		return
	}
	w.mu.Lock()
	already := w.closed
	w.closed = true
	w.mu.Unlock()
	if already {
		return
	}
	_ = w.stdin.Close()
	if w.pid > 0 {
		_ = syscall.Kill(-w.pid, syscall.SIGKILL)
	}
	select {
	case <-w.deadCh:
	case <-time.After(1 * time.Second):
	}
}
