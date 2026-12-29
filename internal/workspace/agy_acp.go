package workspace

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	defaultAgyACPIdleTimeout = 5 * time.Minute
	agyACPInitTimeout        = 12 * time.Second
	agyACPRPCTimeout         = 30 * time.Second
)

// errACPUnsupported signals that the installed `agy` binary does not speak ACP
// (for example, an older release or a minimal unit-test stub), so the caller
// should seamlessly fall back to `agy --output-format stream-json`.
var errACPUnsupported = errors.New("agy acp unsupported")

type acpRPCMessage struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *acpRPCError    `json:"error,omitempty"`
}

type acpRPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *acpRPCError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return fmt.Sprintf("acp error (%d): %s", e.Code, e.Message)
	}
	return fmt.Sprintf("acp error (%d)", e.Code)
}

type acpConfigOption struct {
	ID           string `json:"id"`
	CurrentValue string `json:"currentValue"`
	Options      []struct {
		Value string `json:"value"`
		Name  string `json:"name"`
	} `json:"options"`
}

type acpSessionResult struct {
	SessionID     string            `json:"sessionId"`
	ConfigOptions []acpConfigOption `json:"configOptions"`
}

type acpSetConfigResult struct {
	ConfigOptions []acpConfigOption `json:"configOptions"`
}

type acpPromptResult struct {
	StopReason string `json:"stopReason"`
	Usage      *struct {
		InputTokens       int64 `json:"inputTokens"`
		OutputTokens      int64 `json:"outputTokens"`
		CachedReadTokens  int64 `json:"cachedReadTokens"`
		CachedWriteTokens int64 `json:"cachedWriteTokens"`
		ThoughtTokens     int64 `json:"thoughtTokens"`
		TotalTokens       int64 `json:"totalTokens"`
	} `json:"usage"`
}

type acpUpdateParams struct {
	SessionID string          `json:"sessionId"`
	Update    json.RawMessage `json:"update"`
}

type acpPermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

type acpPermissionParams struct {
	SessionID string                `json:"sessionId"`
	ToolCall  acpToolUpdate         `json:"toolCall"`
	Options   []acpPermissionOption `json:"options"`
}

type acpToolUpdate struct {
	SessionUpdate string         `json:"sessionUpdate"`
	ToolCallID    string         `json:"toolCallId"`
	Name          string         `json:"name"`
	Args          map[string]any `json:"args"`
	RawInput      map[string]any `json:"rawInput"`
	Status        string         `json:"status"`
	Kind          string         `json:"kind"`
	Title         string         `json:"title"`
	Locations     []struct {
		Path string `json:"path"`
	} `json:"locations"`
	RawOutput json.RawMessage `json:"rawOutput"`
	Content   []struct {
		Type    string `json:"type"`
		Path    string `json:"path"`
		OldText string `json:"oldText"`
		NewText string `json:"newText"`
		Content *struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"content"`
}

type acpTurnSink struct {
	ctx        context.Context
	procName   string // of the process, for the ids of its cards
	mgr        *agyACPManager
	runner     *ThreadRunner
	machine    string
	threadID   string
	workDir    string
	homeDir    string
	access     AccessMode
	compacting bool // the prompt of this turn is /compact

	mu                  sync.Mutex
	turnID              string
	stepsByID           map[string]ToolStep
	stepTurnID          map[string]string
	hydrator            *agyTranscriptHydrator
	lastSubagentRefresh time.Time
	lastParentActivity  time.Time
	waitingBG           bool
	hadBackgroundWork   bool
	subagentStartOffset int
	subagentOrdinal     map[string]int
	activeThinkID       string
	thinkCounter        int
	emittedText         bool
	contextTokens       int64
	compactTurnID       string // Workspace turn a compaction runs on, "" when none does
	compactDone         bool   // the agent said a compaction worked
	compactErr          string // what the agent said when one did not
	compactLimit        *UsageLimit
	compactReply        string            // text the agent sent instead of compacting
	heldError           string            // agy's message that a request failed, until its usage_update proves it a reply
	compactAnswered     bool              // a model call wrote compactReply
	stepToolName        map[string]string // toolCallId -> original tool name from initial tool_call (OpenCode omits name on tool_call_update)
	opencodeChildSteps  map[string]string // childSessionID -> step key in stepsByID
	opencodeChildParent map[string]string // childSessionID -> parentSessionID (for depth > 1)
	opencodeChildText   map[string]string // childSessionID -> accumulated child assistant text
}

type openCodeChildUpdateParams struct {
	RootSessionID   string          `json:"rootSessionId"`
	ChildSessionID  string          `json:"childSessionId"`
	ParentSessionID string          `json:"parentSessionId"`
	Depth           int             `json:"depth"`
	Title           string          `json:"title"`
	Type            string          `json:"type"`   // "status" | "update"
	Status          string          `json:"status"` // "created" | "running" | "completed" | "interrupted" | "failed"
	Error           json.RawMessage `json:"error"`
	Update          json.RawMessage `json:"update"`
}

func (s *acpTurnSink) currentTurnID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.turnID
}

func (s *acpTurnSink) recordStepTurnLocked(stepID string) {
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

func (s *acpTurnSink) stepOwnerTurnLocked(stepID string) string {
	if s.stepTurnID != nil {
		if tid := s.stepTurnID[stepID]; tid != "" {
			return tid
		}
	}
	return s.turnID
}

func (s *acpTurnSink) switchTurn(nextTurnID string) string {
	s.closeActiveThink()
	s.mu.Lock()
	prev := s.turnID
	s.turnID = nextTurnID
	s.waitingBG = false
	s.lastParentActivity = time.Now()
	s.mu.Unlock()
	return prev
}

func (s *acpTurnSink) runningCountsLocked() (runningSubagents, runningForeground int) {
	for _, st := range s.stepsByID {
		if st.Status != "running" {
			continue
		}
		if st.Kind == "subagent" {
			runningSubagents++
		} else if st.Kind != "think" {
			runningForeground++
		}
	}
	return runningSubagents, runningForeground
}

func (s *acpTurnSink) tickBackgroundWait() {
	s.mu.Lock()
	runningSub, _ := s.runningCountsLocked()
	s.mu.Unlock()
	if runningSub == 0 {
		return
	}
	s.refreshRunningSubagents()

	var (
		notifyWaiting bool
		targetTurnID  string
		bgCount       int
	)
	s.mu.Lock()
	runningSub, runningFG := s.runningCountsLocked()
	if runningSub > 0 && runningFG == 0 && !s.waitingBG && !s.lastParentActivity.IsZero() && time.Since(s.lastParentActivity) >= 900*time.Millisecond {
		s.waitingBG = true
		notifyWaiting = true
		targetTurnID = s.turnID
		bgCount = runningSub
	}
	s.mu.Unlock()
	if notifyWaiting && s.runner != nil {
		s.runner.setActiveWaitingBackground(s.machine, s.threadID, targetTurnID, true, bgCount)
	}
}

type agyACPProcess struct {
	agent   AgentKind
	runner  *ThreadRunner
	io      *agentIO
	key     string   // opencode only: the thread it is for
	askArgs []string // gemini only: the policy it was started with
	folders []string // gemini only: the folders that policy is for
	pid     int
	stdin   io.WriteCloser
	writeMu sync.Mutex
	stderr  *cliStderrBuffer

	nextID atomic.Int64

	mu                sync.Mutex
	closed            bool
	pending           map[string]chan acpRPCMessage
	sinks             map[string]*acpTurnSink
	loaded            map[string]bool              // sessionIDs already created/loaded on this process
	lastUsed          map[string]time.Time         // last turn activity per loaded sessionID (for LRU eviction)
	closing           map[string]chan struct{}     // in-flight session/close notifications so resume waits for close
	configOpts        map[string][]acpConfigOption // cached config options per loaded sessionID
	supervised        bool                         // agy only: non-bypass ACP process for Ask first turns
	processPerSession bool                         // agy --process-per-session isolated worker mode (I-2588)
	canResume         bool                         // server advertised sessionCapabilities.resume
	canFork           bool                         // server advertised sessionCapabilities.fork
	canClose          bool                         // server advertised sessionCapabilities.close
	canSteer          bool                         // server advertised _meta.steering.supported (e.g. opencode v2.4+, I-2649)
	gate              *openCodeGate                // opencode only: holds its tools to the thread's access mode
	canChildUpdates   bool                         // server advertised agentCapabilities._meta["opencode/child-session-updates"] (I-2649)
	deadCh            chan struct{}
	closeErr          error
}

func (p *agyACPProcess) binLabel() string {
	if p != nil && p.agent != "" {
		return string(p.agent)
	}
	return "acp"
}

// agyACPManager owns ACP stdio server process(es) per agent on a ThreadRunner
// (`agy`, `gemini`, `opencode`). It starts lazily on the first turn, isolates
// per-thread MCP relay identity (`agy --process-per-session`, per-thread
// `opencode acp`, per-session `gemini --acp`), bounds idle worker memory with
// LRU eviction, respawns transparently if the server exits, and reaps processes
// after idleTimeout with zero active turns (protecting 1 GB microVMs).
type agyACPManager struct {
	runner              *ThreadRunner
	agent               AgentKind
	homeDir             string
	idleTimeout         time.Duration
	folders             []string      // gemini only: where its turns worked, guarded by mu like askArgs
	askArgs             []string      // gemini only: the policy that makes the process ask
	gateWait            time.Duration // opencode only: how long its access gate may take to load
	maxWarmIdleSessions int           // overridable in tests; <= 0 uses defaultMaxWarmIdleSessions()

	mu                  sync.Mutex
	closed              bool
	proc                *agyACPProcess
	supervisedProc      *agyACPProcess            // agy only: non-bypass ACP process for Ask first turns
	noProcessPerSession bool                      // agy fallback when older binary rejects --process-per-session
	threadProcs         map[string]*agyACPProcess // opencode only: isolated process per Workspace thread (I-2588)
	threadLastUsed      map[string]time.Time
	threadActive        map[string]int
	activeTurns         int
	idleTimer           *time.Timer
	sessLocks           map[string]*sync.Mutex
	availCmds           []SlashCommandOption
}

func newAgyACPManager(r *ThreadRunner, homeDir string) *agyACPManager {
	return newAgentACPManager(r, AgentAgy, homeDir)
}

func newAgentACPManager(r *ThreadRunner, agent AgentKind, homeDir string) *agyACPManager {
	if agent == "" {
		agent = AgentAgy
	}
	return &agyACPManager{
		runner:         r,
		agent:          agent,
		homeDir:        homeDir,
		idleTimeout:    defaultAgyACPIdleTimeout,
		gateWait:       agyACPRPCTimeout,
		threadProcs:    make(map[string]*agyACPProcess),
		threadLastUsed: make(map[string]time.Time),
		threadActive:   make(map[string]int),
		sessLocks:      make(map[string]*sync.Mutex),
	}
}

func (m *agyACPManager) warmIdleLimit() int {
	if m != nil && m.maxWarmIdleSessions > 0 {
		return m.maxWarmIdleSessions
	}
	return defaultMaxWarmIdleSessions()
}

// defaultMaxWarmIdleSessions caps warm idle isolated workers according to VM
// memory so tiny/small microVMs never stack multiple idle ~450 MB workers while
// larger machines keep recent threads warm (DECISIONS I-2588).
func defaultMaxWarmIdleSessions() int {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 2
	}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "MemTotal:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			break
		}
		kb, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || kb <= 0 {
			break
		}
		switch {
		case kb <= 3*1024*1024:
			return 1
		case kb <= 8*1024*1024:
			return 2
		default:
			return 3
		}
	}
	return 2
}

func (m *agyACPManager) binName() string {
	switch m.agent {
	case AgentGemini:
		return "gemini"
	case AgentOpenCode:
		return "opencode"
	default:
		return "agy"
	}
}

func (m *agyACPManager) acpArgs(supervised, processPerSession bool) []string {
	switch m.agent {
	case AgentGemini:
		return []string{"--acp"}
	case AgentOpenCode:
		return []string{"acp"}
	default:
		// agy YOLO/Plan runs with true --dangerously-skip-permissions;
		// Ask first runs without the flag so session/request_permission fires.
		// --process-per-session isolates each thread's MCP client manager so
		// per-thread repose-agents capability tokens never collide or leak
		// across concurrent sessions (DECISIONS I-2588).
		args := []string{"acp", "--stdio"}
		if !supervised {
			args = append(args, "--dangerously-skip-permissions")
		}
		if processPerSession {
			args = append(args, "--process-per-session")
		}
		return args
	}
}

func isUnsupportedProcessPerSessionErr(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "process-per-session") ||
		strings.Contains(low, "flag provided but not defined") ||
		strings.Contains(low, "unknown flag") ||
		strings.Contains(low, "unrecognized option")
}

func (m *agyACPManager) AvailableCommands() []SlashCommandOption {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.availCmds) == 0 {
		return nil
	}
	out := make([]SlashCommandOption, len(m.availCmds))
	copy(out, m.availCmds)
	return out
}

func (m *agyACPManager) setAvailableCommands(cmds []SlashCommandOption) {
	if m == nil || len(cmds) == 0 {
		return
	}
	m.mu.Lock()
	m.availCmds = cmds
	m.mu.Unlock()
}

func (m *agyACPManager) sessionMutex(key string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	if lk, ok := m.sessLocks[key]; ok {
		return lk
	}
	lk := &sync.Mutex{}
	m.sessLocks[key] = lk
	return lk
}

// ForgetThread cleans up per-thread lock entries and closes any loaded ACP
// session (or per-thread opencode ACP process) so deleted or pruned threads do
// not leak memory over long runs.
func (m *agyACPManager) ForgetThread(key, sessionID string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	delete(m.sessLocks, key)
	delete(m.threadLastUsed, key)
	delete(m.threadActive, key)
	threadProc := m.threadProcs[key]
	delete(m.threadProcs, key)
	procs := []*agyACPProcess{m.proc, m.supervisedProc}
	m.mu.Unlock()
	if threadProc != nil {
		threadProc.shutdown()
	}
	if sessionID == "" {
		return
	}
	for _, p := range procs {
		if p != nil {
			p.evictSession(sessionID)
		}
	}
}

func (p *agyACPProcess) touchSession(sessionID string) {
	if p == nil || sessionID == "" {
		return
	}
	p.mu.Lock()
	if p.loaded[sessionID] {
		if p.lastUsed == nil {
			p.lastUsed = make(map[string]time.Time)
		}
		p.lastUsed[sessionID] = time.Now()
	}
	p.mu.Unlock()
}

func (p *agyACPProcess) waitSessionClosed(ctx context.Context, sessionID string) {
	if p == nil || sessionID == "" {
		return
	}
	p.mu.Lock()
	ch := p.closing[sessionID]
	p.mu.Unlock()
	if ch == nil {
		return
	}
	select {
	case <-ch:
	case <-p.deadCh:
	case <-ctx.Done():
	}
}

func (p *agyACPProcess) evictSession(sessionID string) {
	if p == nil || sessionID == "" {
		return
	}
	p.mu.Lock()
	wasLoaded := p.loaded[sessionID]
	delete(p.loaded, sessionID)
	delete(p.lastUsed, sessionID)
	delete(p.configOpts, sessionID)
	canClose := p.canClose
	alive := !p.closed
	var doneCh chan struct{}
	if wasLoaded && canClose && alive {
		if p.closing == nil {
			p.closing = make(map[string]chan struct{})
		}
		doneCh = make(chan struct{})
		p.closing[sessionID] = doneCh
	}
	p.mu.Unlock()
	p.keepPin()
	if doneCh != nil {
		go func() {
			defer func() {
				p.mu.Lock()
				if p.closing[sessionID] == doneCh {
					delete(p.closing, sessionID)
				}
				p.mu.Unlock()
				close(doneCh)
			}()
			cCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = p.call(cCtx, "session/close", map[string]any{"sessionId": sessionID}, nil)
		}()
	}
}

// evictIdleSessions closes least-recently-used idle sessions on an isolated
// --process-per-session worker manager so idle worker memory stays bounded
// (DECISIONS I-2588).
func (p *agyACPProcess) evictIdleSessions(ctx context.Context, keepMax int, excludeSID string, synchronous bool) {
	if p == nil || keepMax < 0 {
		return
	}
	type idleEntry struct {
		sid  string
		used time.Time
	}
	type closingEntry struct {
		sid string
		ch  chan struct{}
	}
	var tetheredSIDs map[string]bool
	if p.agent == AgentAgy && p.runner != nil && p.runner.servers != nil && p.pid > 1 {
		tetheredSIDs = p.runner.tetheredAgySessionIDs(ctx, p.pid)
	}
	p.mu.Lock()
	if p.closed || !p.canClose {
		p.mu.Unlock()
		return
	}
	var idle []idleEntry
	for sid := range p.loaded {
		if sid == excludeSID || p.sinks[sid] != nil || tetheredSIDs[sid] {
			continue
		}
		idle = append(idle, idleEntry{sid: sid, used: p.lastUsed[sid]})
	}
	if len(idle) <= keepMax {
		p.mu.Unlock()
		return
	}
	sort.Slice(idle, func(i, j int) bool {
		if !idle[i].used.Equal(idle[j].used) {
			return idle[i].used.Before(idle[j].used)
		}
		return idle[i].sid < idle[j].sid
	})
	toEvict := idle[:len(idle)-keepMax]
	if p.closing == nil {
		p.closing = make(map[string]chan struct{})
	}
	entries := make([]closingEntry, 0, len(toEvict))
	for _, e := range toEvict {
		delete(p.loaded, e.sid)
		delete(p.lastUsed, e.sid)
		delete(p.configOpts, e.sid)
		ch := make(chan struct{})
		p.closing[e.sid] = ch
		entries = append(entries, closingEntry{sid: e.sid, ch: ch})
	}
	p.mu.Unlock()
	p.keepPin()

	closeAll := func() {
		for _, ent := range entries {
			cCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			_ = p.call(cCtx, "session/close", map[string]any{"sessionId": ent.sid}, nil)
			cancel()
			p.mu.Lock()
			if p.closing[ent.sid] == ent.ch {
				delete(p.closing, ent.sid)
			}
			p.mu.Unlock()
			close(ent.ch)
		}
	}
	if synchronous {
		closeAll()
	} else {
		go closeAll()
	}
}

func (m *agyACPManager) evictIdleThreadProcs(keepMax int, excludeKey string) {
	if m == nil || m.agent != AgentOpenCode || keepMax < 0 {
		return
	}
	type idleProc struct {
		key  string
		used time.Time
		proc *agyACPProcess
	}
	m.mu.Lock()
	var cands []idleProc
	for k, p := range m.threadProcs {
		if k == excludeKey || m.threadActive[k] > 0 {
			continue
		}
		cands = append(cands, idleProc{key: k, used: m.threadLastUsed[k], proc: p})
	}
	m.mu.Unlock()
	if len(cands) <= keepMax {
		return
	}
	ctx := context.Background()
	var idle []idleProc
	for _, c := range cands {
		if c.proc != nil && m.runner != nil && m.runner.servers != nil {
			fallbackTID := ""
			if _, tid, ok := splitThreadKey(c.key); ok {
				fallbackTID = tid
			}
			m.runner.servers.EvacuateForAgent(ctx, c.proc.pid, fallbackTID)
			if m.runner.servers.IsAgentTethered(ctx, c.proc.pid) {
				continue
			}
		}
		idle = append(idle, c)
	}
	if len(idle) <= keepMax {
		return
	}
	sort.Slice(idle, func(i, j int) bool {
		if !idle[i].used.Equal(idle[j].used) {
			return idle[i].used.Before(idle[j].used)
		}
		return idle[i].key < idle[j].key
	})
	toEvict := idle[:len(idle)-keepMax]
	procs := make([]*agyACPProcess, 0, len(toEvict))
	m.mu.Lock()
	for _, e := range toEvict {
		if m.threadActive[e.key] == 0 && m.threadProcs[e.key] == e.proc {
			delete(m.threadProcs, e.key)
			delete(m.threadLastUsed, e.key)
			procs = append(procs, e.proc)
		}
	}
	m.mu.Unlock()
	for _, p := range procs {
		if p != nil {
			p.shutdownPreservingServers(m.runner)
		}
	}
}

func (m *agyACPManager) Close() {
	m.mu.Lock()
	m.closed = true
	if m.idleTimer != nil {
		m.idleTimer.Stop()
		m.idleTimer = nil
	}
	proc := m.proc
	m.proc = nil
	supProc := m.supervisedProc
	m.supervisedProc = nil
	threadProcs := make([]*agyACPProcess, 0, len(m.threadProcs))
	for k, p := range m.threadProcs {
		if p != nil {
			threadProcs = append(threadProcs, p)
		}
		delete(m.threadProcs, k)
	}
	clear(m.threadLastUsed)
	clear(m.threadActive)
	m.mu.Unlock()
	if proc != nil {
		proc.shutdownPreservingServers(m.runner)
	}
	if supProc != nil {
		supProc.shutdownPreservingServers(m.runner)
	}
	for _, p := range threadProcs {
		p.shutdownPreservingServers(m.runner)
	}
}

func (m *agyACPManager) ThreadForPID(pid int) string {
	if m == nil || pid <= 1 {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, p := range m.threadProcs {
		if p != nil && p.pid == pid {
			if _, tid, ok := splitThreadKey(k); ok {
				return tid
			}
			return k
		}
	}
	return ""
}

func (m *agyACPManager) reapIdleUntethered(ctx context.Context) {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.activeTurns > 0 {
		m.mu.Unlock()
		return
	}
	proc := m.proc
	supProc := m.supervisedProc
	tpSnap := make(map[string]*agyACPProcess, len(m.threadProcs))
	for k, p := range m.threadProcs {
		if p != nil && m.threadActive[k] == 0 {
			tpSnap[k] = p
		}
	}
	m.mu.Unlock()

	canReap := func(p *agyACPProcess, threadKeyStr string) bool {
		if p == nil || !p.isAlive() {
			return true
		}
		if m.runner == nil || m.runner.servers == nil {
			return true
		}
		fallbackTID := ""
		if _, tid, ok := splitThreadKey(threadKeyStr); ok {
			fallbackTID = tid
		}
		m.runner.servers.EvacuateForAgent(ctx, p.pid, fallbackTID)
		return !m.runner.servers.IsAgentTethered(ctx, p.pid)
	}

	var toShutdown []*agyACPProcess
	if proc != nil && canReap(proc, "") {
		m.mu.Lock()
		if m.activeTurns == 0 && m.proc == proc {
			m.proc = nil
			toShutdown = append(toShutdown, proc)
		}
		m.mu.Unlock()
	}
	if supProc != nil && canReap(supProc, "") {
		m.mu.Lock()
		if m.activeTurns == 0 && m.supervisedProc == supProc {
			m.supervisedProc = nil
			toShutdown = append(toShutdown, supProc)
		}
		m.mu.Unlock()
	}
	for k, p := range tpSnap {
		if canReap(p, k) {
			m.mu.Lock()
			if m.threadActive[k] == 0 && m.threadProcs[k] == p {
				delete(m.threadProcs, k)
				delete(m.threadLastUsed, k)
				toShutdown = append(toShutdown, p)
			}
			m.mu.Unlock()
		}
	}
	for _, p := range toShutdown {
		p.shutdownPreservingServers(m.runner)
	}
}

func (m *agyACPManager) ActiveTurns() int {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.activeTurns
}

// PIDs returns the live process IDs of the ACP daemon(s) owned by this
// manager so guestd can deduplicate them from raw windowless agents (I-2340).
func (m *agyACPManager) PIDs() []int {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []int
	if m.proc != nil && m.proc.isAlive() && m.proc.pid > 1 {
		out = append(out, m.proc.pid)
	}
	if m.supervisedProc != nil && m.supervisedProc.isAlive() && m.supervisedProc.pid > 1 {
		out = append(out, m.supervisedProc.pid)
	}
	for _, p := range m.threadProcs {
		if p != nil && p.isAlive() && p.pid > 1 {
			out = append(out, p.pid)
		}
	}
	sort.Ints(out)
	return out
}

// acpRelayMCPServers builds the per-session ACP mcpServers entry that binds
// `repose-agents` (`repose-mcp relay`) to this exact Workspace thread's
// ephemeral capability token (DECISIONS I-2340).
func acpRelayMCPServers(relayToken string) []any {
	tok := strings.TrimSpace(relayToken)
	if tok == "" {
		return []any{}
	}
	mcpBin, err := exec.LookPath("repose-mcp")
	if err != nil {
		return []any{}
	}
	return []any{
		map[string]any{
			"name":    "repose-agents",
			"command": mcpBin,
			"args":    []string{"relay"},
			"env": []map[string]string{
				{"name": "REPOSE_RELAY_TOKEN", "value": tok},
			},
		},
	}
}

func (m *agyACPManager) beginTurn() {
	m.mu.Lock()
	m.activeTurns++
	if m.idleTimer != nil {
		m.idleTimer.Stop()
		m.idleTimer = nil
	}
	m.mu.Unlock()
}

func (m *agyACPManager) endTurn() {
	m.mu.Lock()
	if m.activeTurns > 0 {
		m.activeTurns--
	}
	hasLiveProc := m.proc != nil || m.supervisedProc != nil || len(m.threadProcs) > 0
	if m.activeTurns == 0 && !m.closed && hasLiveProc && m.idleTimeout > 0 {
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

func (m *agyACPManager) reapIfIdle() {
	m.reapIdleUntethered(context.Background())
	m.mu.Lock()
	hasLiveProc := m.proc != nil || m.supervisedProc != nil || len(m.threadProcs) > 0
	if m.activeTurns == 0 && !m.closed && hasLiveProc && m.idleTimeout > 0 {
		if m.idleTimer != nil {
			m.idleTimer.Stop()
		}
		timeout := m.idleTimeout
		m.idleTimer = time.AfterFunc(timeout, func() {
			m.reapIfIdle()
		})
	} else if m.idleTimer != nil {
		m.idleTimer.Stop()
		m.idleTimer = nil
	}
	m.mu.Unlock()
}

func (m *agyACPManager) ensureProcess(ctx context.Context, binPath string, supervised bool) (*agyACPProcess, error) {
	return m.ensureProcessForThread(ctx, "", binPath, supervised)
}

func (m *agyACPManager) ensureProcessForThread(ctx context.Context, tKey, binPath string, supervised bool) (*agyACPProcess, error) {
	// OpenCode ACP overwrites its global "repose-agents" MCP server on every
	// session/new, so each OpenCode Workspace thread runs in its own isolated
	// opencode acp process (~84 MB PSS, LRU-bounded) (DECISIONS I-2588).
	if m.agent == AgentOpenCode && tKey != "" {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return nil, context.Canceled
		}
		if cur := m.threadProcs[tKey]; cur != nil && cur.isAlive() {
			m.mu.Unlock()
			return cur, nil
		}
		delete(m.threadProcs, tKey)
		m.mu.Unlock()

		m.evictIdleThreadProcs(max(0, m.warmIdleLimit()-1), tKey)
		proc, err := startACPProcess(ctx, m.runner, m.agent, binPath, m.acpArgs(false, false), m.homeDir)
		if err != nil {
			return nil, err
		}
		proc.key = tKey
		proc.keepPin()

		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			proc.shutdown()
			return nil, context.Canceled
		}
		if existing := m.threadProcs[tKey]; existing != nil && existing.isAlive() {
			m.mu.Unlock()
			proc.shutdown()
			return existing, nil
		}
		m.threadProcs[tKey] = proc
		m.threadLastUsed[tKey] = time.Now()
		m.mu.Unlock()
		if m.runner != nil {
			m.runner.syncRelayNow(ctx)
		}
		return proc, nil
	}

	useSupervisedSlot := supervised && m.agent == AgentAgy

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, context.Canceled
	}
	var current *agyACPProcess
	if useSupervisedSlot {
		current = m.supervisedProc
	} else {
		current = m.proc
	}
	if current != nil && current.isAlive() {
		m.mu.Unlock()
		return current, nil
	}
	if useSupervisedSlot {
		m.supervisedProc = nil
	} else {
		m.proc = nil
	}
	wantProcessPerSession := m.agent == AgentAgy && !m.noProcessPerSession
	askArgs, folders := m.askArgs, slices.Clone(m.folders)
	m.mu.Unlock()

	proc, err := startACPProcess(ctx, m.runner, m.agent, binPath, append(m.acpArgs(useSupervisedSlot, wantProcessPerSession), askArgs...), m.homeDir)
	if err != nil && wantProcessPerSession && errors.Is(err, errACPUnsupported) && isUnsupportedProcessPerSessionErr(err) {
		m.mu.Lock()
		m.noProcessPerSession = true
		m.mu.Unlock()
		wantProcessPerSession = false
		proc, err = startACPProcess(ctx, m.runner, m.agent, binPath, m.acpArgs(useSupervisedSlot, false), m.homeDir)
	}
	if err != nil {
		return nil, err
	}
	proc.supervised = useSupervisedSlot
	proc.processPerSession = wantProcessPerSession
	proc.askArgs, proc.folders = askArgs, folders
	proc.keepPin()

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		proc.shutdown()
		return nil, context.Canceled
	}
	if useSupervisedSlot {
		if m.supervisedProc != nil && m.supervisedProc.isAlive() {
			existing := m.supervisedProc
			m.mu.Unlock()
			proc.shutdown()
			return existing, nil
		}
		m.supervisedProc = proc
	} else {
		if m.proc != nil && m.proc.isAlive() {
			existing := m.proc
			m.mu.Unlock()
			proc.shutdown()
			return existing, nil
		}
		m.proc = proc
	}
	m.mu.Unlock()
	if m.runner != nil {
		m.runner.syncRelayNow(ctx)
	}
	return proc, nil
}

func (m *agyACPManager) dropProcess(proc *agyACPProcess) {
	m.mu.Lock()
	if m.proc == proc {
		m.proc = nil
	}
	if m.supervisedProc == proc {
		m.supervisedProc = nil
	}
	for k, p := range m.threadProcs {
		if p == proc {
			delete(m.threadProcs, k)
		}
	}
	m.mu.Unlock()
}

func newACPProcess(agent AgentKind, io *agentIO, stderr *cliStderrBuffer, gate *openCodeGate) *agyACPProcess {
	p := &agyACPProcess{
		agent:      agent,
		io:         io,
		pid:        io.pid,
		stdin:      io.in,
		stderr:     stderr,
		pending:    make(map[string]chan acpRPCMessage),
		sinks:      make(map[string]*acpTurnSink),
		loaded:     make(map[string]bool),
		lastUsed:   make(map[string]time.Time),
		closing:    make(map[string]chan struct{}),
		configOpts: make(map[string][]acpConfigOption),
		deadCh:     make(chan struct{}),
		gate:       gate,
	}
	p.nextID.Store(firstRPCID(io))
	return p
}

func startACPProcess(ctx context.Context, r *ThreadRunner, agent AgentKind, binPath string, args []string, homeDir string) (*agyACPProcess, error) {
	cmd := exec.Command(binPath, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	env := withWorkspaceEnv(os.Environ())
	if homeDir != "" {
		env = replaceOrAppendEnv(env, "HOME", homeDir)
	}
	var gate *openCodeGate
	if agent == AgentOpenCode {
		var err error
		if gate, env, err = newOpenCodeGate(env, AccessSupervised); err != nil {
			return nil, err
		}
	}
	cmd.Env = env

	stderrBuf := &cliStderrBuffer{max: 8192}
	child, err := r.startAgentIO(agent, cmd, stderrBuf)
	if err != nil {
		return nil, fmt.Errorf("start %s acp: %w", filepath.Base(binPath), err)
	}
	p := newACPProcess(agent, child, stderrBuf, gate)
	p.runner = r

	go p.readLoop(child.out)
	go p.waitLoop()

	initCtx, cancel := context.WithTimeout(ctx, agyACPInitTimeout)
	defer cancel()

	var initResp struct {
		ProtocolVersion   int `json:"protocolVersion"`
		AgentCapabilities struct {
			SessionCapabilities    map[string]any `json:"sessionCapabilities"`
			SessionCapabilitiesSnk map[string]any `json:"session_capabilities"`
			Meta                   map[string]any `json:"_meta"`
		} `json:"agentCapabilities"`
		Meta struct {
			Steering *struct {
				Supported bool `json:"supported"`
			} `json:"steering"`
		} `json:"_meta"`
	}
	clientCaps := map[string]any{
		"elicitation": map[string]any{
			"form": map[string]any{},
		},
	}
	if agent == AgentOpenCode {
		// Opt into OpenCode v2.4+'s dedicated child-session notification channel
		// so native subagent text and tools never interleave into parent markdown
		// and instead render as structured subagent substeps (DECISIONS I-2649).
		clientCaps["_meta"] = map[string]any{
			"opencode/child-session-updates": true,
		}
		// opencode then reports each compaction with its summary.
		clientCaps["session"] = map[string]any{"compaction": map[string]any{}}
	}
	if err := p.call(initCtx, "initialize", map[string]any{
		"protocolVersion":    1,
		"clientCapabilities": clientCaps,
		"clientInfo": map[string]any{
			"name":    "repose-workspace",
			"version": "1.0",
		},
	}, &initResp); err != nil {
		p.shutdown()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: %v", errACPUnsupported, err)
	}
	sessCaps := initResp.AgentCapabilities.SessionCapabilities
	if len(sessCaps) == 0 {
		sessCaps = initResp.AgentCapabilities.SessionCapabilitiesSnk
	}
	if _, ok := sessCaps["resume"]; ok {
		p.canResume = true
	}
	if _, ok := sessCaps["fork"]; ok {
		p.canFork = true
	}
	if _, ok := sessCaps["close"]; ok {
		p.canClose = true
	}
	if initResp.Meta.Steering != nil && initResp.Meta.Steering.Supported {
		p.canSteer = true
	}
	if v, ok := initResp.AgentCapabilities.Meta["opencode/child-session-updates"].(bool); ok && v {
		p.canChildUpdates = true
	}
	return p, nil
}

func replaceOrAppendEnv(env []string, key, val string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	replaced := false
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			if !replaced {
				out = append(out, prefix+val)
				replaced = true
			}
			continue
		}
		out = append(out, kv)
	}
	if !replaced {
		out = append(out, prefix+val)
	}
	return out
}

func (p *agyACPProcess) isAlive() bool {
	select {
	case <-p.deadCh:
		return false
	default:
		return true
	}
}

func (p *agyACPProcess) waitLoop() {
	err := p.io.wait()
	p.markDead(err)
	if p.gate != nil {
		p.gate.remove()
	}
}

func (p *agyACPProcess) markDead(err error) {
	if err == nil || errors.Is(err, io.EOF) {
		err = errAgentGone
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	p.closeErr = err
	pending := p.pending
	p.pending = make(map[string]chan acpRPCMessage)
	close(p.deadCh)
	p.mu.Unlock()

	for _, ch := range pending {
		close(ch)
	}
}

func (p *agyACPProcess) shutdownPreservingServers(r *ThreadRunner) {
	if r == nil {
		r = p.runner
	}
	if r == nil || r.servers == nil || p.pid <= 1 {
		p.shutdown()
		return
	}
	fallbackTID := ""
	if _, tid, ok := splitThreadKey(p.key); ok {
		fallbackTID = tid
	}
	r.servers.EvacuateForAgent(context.Background(), p.pid, fallbackTID)
	if !r.servers.HasEvacuatedServerInPGID(p.pid) && (fallbackTID == "" || !r.servers.HasEvacuatedServerForThread(context.Background(), fallbackTID)) {
		p.shutdown()
		return
	}
	r.servers.KillAgentPreservingServers(p.pid, false)
	select {
	case <-p.deadCh:
	case <-time.After(1500 * time.Millisecond):
	}
	p.markDead(io.EOF)
	if p.gate != nil {
		p.gate.remove()
	}
	p.writeMu.Lock()
	if p.stdin != nil {
		_ = p.stdin.Close()
	}
	p.writeMu.Unlock()
}

func (p *agyACPProcess) shutdown() {
	// Signal the child process group BEFORE locking writeMu to close stdin so a
	// blocked >64 KiB write(2) on a stalled child wakes with EPIPE immediately
	// instead of deadlocking shutdown.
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
	if p.gate != nil {
		p.gate.remove()
	}
	p.writeMu.Lock()
	if p.stdin != nil {
		_ = p.stdin.Close()
	}
	p.writeMu.Unlock()
}

func (p *agyACPProcess) sendJSON(v any) error { return p.sendNoted(v, nil) }

func (p *agyACPProcess) sendNoted(v any, note *heldNote) error {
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
	return p.io.writeNoted(note, b)
}

func (p *agyACPProcess) notify(method string, params any) error {
	return p.sendJSON(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	})
}

func (p *agyACPProcess) call(ctx context.Context, method string, params any, out any) error {
	return p.callNoted(ctx, method, params, out, nil, nil)
}

// callNoted makes a request that a note goes with; sent runs when it is out.
func (p *agyACPProcess) callNoted(ctx context.Context, method string, params any, out any, note *heldNote, sent func()) error {
	idNum := p.nextID.Add(1)
	if note != nil {
		note.RPC = idNum
	}
	idKey := fmt.Sprintf("%d", idNum)
	ch := make(chan acpRPCMessage, 1)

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

	if err := p.sendNoted(map[string]any{
		"jsonrpc": "2.0",
		"id":      idNum,
		"method":  method,
		"params":  params,
	}, note); err != nil {
		cleanup()
		return err
	}
	if sent != nil {
		sent()
	}

	select {
	case msg, ok := <-ch:
		if !ok {
			stderrTxt := strings.TrimSpace(p.stderr.String())
			if stderrTxt != "" {
				return fmt.Errorf("%s acp exited: %s", p.binLabel(), conciseCLIError(stderrTxt, "", p.closeErr))
			}
			return errAgentGone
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
			return fmt.Errorf("agy acp exited: %s", conciseCLIError(stderrTxt, "", p.closeErr))
		}
		return errAgentGone
	}
}

func (p *agyACPProcess) readLoop(stdout io.ReadCloser) {
	defer func() { _ = stdout.Close() }()
	br := bufio.NewReaderSize(stdout, 256<<10)
	for {
		rawLine, truncated, readErr := readJSONLine(br)
		line := bytes.TrimSpace(rawLine)
		if !truncated && len(line) > 0 && line[0] == '{' {
			var msg acpRPCMessage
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

func normalizeRPCIDKey(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		var unquoted string
		if json.Unmarshal(raw, &unquoted) == nil {
			return unquoted
		}
	}
	return s
}

func (p *agyACPProcess) dispatchMessage(msg acpRPCMessage) {
	// 1. Response to one of our outgoing RPC calls (has ID, no Method).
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

	// 2. Server -> Client RPC request (has both ID and Method, e.g. session/request_permission).
	// Always dispatch asynchronously so we never block the stdout reader while awaiting human approval.
	if len(msg.ID) > 0 && msg.Method != "" {
		go p.handleServerRequest(msg)
		return
	}

	// 3. Server -> Client notification (no ID, e.g. session/update, opencode/session/child_update).
	if msg.Method == "session/update" && len(msg.Params) > 0 {
		var up acpUpdateParams
		if json.Unmarshal(msg.Params, &up) != nil || up.SessionID == "" {
			return
		}
		p.mu.Lock()
		sink := p.sinks[up.SessionID]
		p.mu.Unlock()
		if sink != nil {
			sink.handleUpdate(up.Update)
		}
		return
	}
	if msg.Method == "opencode/session/child_update" && len(msg.Params) > 0 {
		var cu openCodeChildUpdateParams
		if json.Unmarshal(msg.Params, &cu) != nil || cu.RootSessionID == "" || cu.ChildSessionID == "" {
			return
		}
		p.mu.Lock()
		sink := p.sinks[cu.RootSessionID]
		p.mu.Unlock()
		if sink != nil {
			sink.handleOpenCodeChildUpdate(cu)
		}
	}
}

func (p *agyACPProcess) handleServerRequest(msg acpRPCMessage) {
	switch msg.Method {
	case "session/request_permission":
		var req acpPermissionParams
		if err := json.Unmarshal(msg.Params, &req); err != nil {
			_ = p.sendJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result":  map[string]any{"outcome": map[string]any{"outcome": "cancelled"}},
			})
			return
		}

		p.mu.Lock()
		sink := p.sinks[req.SessionID]
		p.mu.Unlock()

		if sink == nil {
			_ = p.sendJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result":  map[string]any{"outcome": map[string]any{"outcome": "cancelled"}},
			})
			return
		}

		replyOutcome := sink.handlePermissionRequest(normalizeRPCIDKey(msg.ID), req)
		_ = p.sendJSON(map[string]any{
			"jsonrpc": "2.0",
			"id":      msg.ID,
			"result":  map[string]any{"outcome": replyOutcome},
		})
		return

	case "elicitation/create":
		p.handleElicitationRequest(msg)
		return

	default:
		_ = p.sendJSON(map[string]any{
			"jsonrpc": "2.0",
			"id":      msg.ID,
			"error": map[string]any{
				"code":    -32601,
				"message": "unsupported method: " + msg.Method,
			},
		})
		return
	}
}

func (p *agyACPProcess) handleElicitationRequest(msg acpRPCMessage) {
	parsed, err := parseACPElicitationRequest(msg.Params)
	if err != nil {
		// Non-form modes (e.g. url) or unparseable schemas decline cleanly so the agent can fall back.
		action := "decline"
		if parsed.Mode == "" || parsed.Mode == "form" {
			action = "cancel"
		}
		_ = p.sendJSON(map[string]any{
			"jsonrpc": "2.0",
			"id":      msg.ID,
			"result":  map[string]any{"action": action},
		})
		return
	}

	p.mu.Lock()
	sink := p.sinks[parsed.SessionID]
	if sink == nil && len(p.sinks) == 1 {
		for _, only := range p.sinks {
			sink = only
		}
	}
	p.mu.Unlock()

	if sink == nil {
		_ = p.sendJSON(map[string]any{
			"jsonrpc": "2.0",
			"id":      msg.ID,
			"result":  map[string]any{"action": "cancel"},
		})
		return
	}

	result := sink.handleElicitationRequest(normalizeRPCIDKey(msg.ID), parsed)
	_ = p.sendJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      msg.ID,
		"result":  result,
	})
}

func (s *acpTurnSink) handleElicitationRequest(reqID string, parsed acpElicitationParsed) map[string]any {
	if s.runner == nil || len(parsed.Questions) == 0 {
		return map[string]any{"action": "cancel"}
	}
	agent := AgentAgy
	if s.mgr != nil && s.mgr.agent != "" {
		agent = s.mgr.agent
	}
	suffix := fmt.Sprintf("acp-%s-%s", s.procName, reqID)
	dec, cancelled := s.runner.requestQuestionnaire(
		s.ctx,
		s.machine,
		s.threadID,
		s.currentTurnID(),
		suffix,
		agent,
		parsed.Message,
		parsed.Questions,
	)
	return buildACPElicitationResult(parsed, dec.Answers, cancelled || !dec.Allow)
}

func pickACPPermissionOption(opts []acpPermissionOption, allow bool) string {
	if allow {
		for _, o := range opts {
			if o.Kind == "allow_once" && o.OptionID != "" {
				return o.OptionID
			}
		}
		for _, o := range opts {
			if strings.HasPrefix(o.Kind, "allow") && o.OptionID != "" {
				return o.OptionID
			}
		}
		return "allow"
	}
	for _, o := range opts {
		if o.Kind == "reject_once" && o.OptionID != "" {
			return o.OptionID
		}
	}
	for _, o := range opts {
		if strings.HasPrefix(o.Kind, "reject") && o.OptionID != "" {
			return o.OptionID
		}
	}
	return "deny"
}

func (s *acpTurnSink) handlePermissionRequest(reqID string, req acpPermissionParams) map[string]any {
	// Always read the thread's live AccessMode so switching modes in the
	// composer mid-turn immediately takes effect on the running session.
	liveAccess := s.access
	if s.runner != nil {
		liveAccess = s.runner.currentAccessMode(s.machine, s.threadID, s.access)
	}
	// AccessFull (YOLO) auto-approves immediately without prompting the user.
	// Use allow_once (not allow_always) so switching YOLO -> Ask first mid-turn
	// re-engages approval prompts on the next tool call.
	if liveAccess == AccessFull {
		return map[string]any{
			"outcome":  "selected",
			"optionId": pickACPPermissionOption(req.Options, true),
		}
	}
	// AccessPlan rejects mutating permission prompts immediately.
	if liveAccess == AccessPlan {
		return map[string]any{
			"outcome":  "selected",
			"optionId": pickACPPermissionOption(req.Options, false),
		}
	}

	toolName := firstNonEmpty(req.ToolCall.Name, req.ToolCall.Title, "tool")
	args := req.ToolCall.Args
	if len(args) == 0 {
		args = req.ToolCall.RawInput
	}
	rawInput, _ := json.Marshal(normalizeAgyArgs(args))
	desc := strings.TrimSpace(req.ToolCall.Title)
	if name, _, ok := strings.Cut(req.ToolCall.ToolCallID, "__"); ok && req.ToolCall.Name == "" && len(args) == 0 && s.mgr != nil && s.mgr.agent == AgentGemini {
		// Gemini CLI names the tool only in the call's id, and what it does only
		// in the title. "Allow for this session" is about the tool.
		toolName = name
		rawInput, _ = json.Marshal(map[string]any{toolPreviewKey: desc})
	}
	if desc == "" || strings.EqualFold(desc, toolName) {
		desc = "Allow " + toolName
	}

	suffix := fmt.Sprintf("acp-%s-%s", s.procName, reqID)
	dec, cancelled := s.runner.requestToolExecApproval(
		s.ctx,
		s.machine,
		s.threadID,
		s.currentTurnID(),
		suffix,
		toolName,
		rawInput,
		desc,
	)
	if cancelled {
		return map[string]any{"outcome": "cancelled"}
	}
	// Always for this call alone. The runner remembers "for this session" and
	// forgets it on a switch out of YOLO; OpenCode would keep it for the
	// project, in terminals too, and Gemini CLI for each thread of its process.
	return map[string]any{
		"outcome":  "selected",
		"optionId": pickACPPermissionOption(req.Options, dec.Allow),
	}
}

// acpNotSignedInMessage is the turn error for an ACP server that answers
// "authentication required", "not authenticated" or "sign in". A turn of the
// Antigravity CLI that ends on it is not_logged_in (agent_login_turn.go).
const acpNotSignedInMessage = "Antigravity CLI is not signed in. Run `agy` in a terminal to sign in."

func formatACPError(stderr string, err error) string {
	return formatACPErrorForAgent(AgentAgy, stderr, err)
}

func formatACPErrorForAgent(agent AgentKind, stderr string, err error) string {
	var rpcErr *acpRPCError
	if errors.As(err, &rpcErr) {
		low := strings.ToLower(rpcErr.Message)
		if strings.Contains(low, "authentication required") || strings.Contains(low, "not authenticated") || strings.Contains(low, "sign in") {
			switch agent {
			case AgentOpenCode:
				return "OpenCode provider authentication failed. Check your provider API key or run `opencode auth login` in a terminal."
			case AgentGemini:
				return "Gemini CLI is not signed in. Set GEMINI_API_KEY or run `gemini` in a terminal to sign in."
			default:
				return acpNotSignedInMessage
			}
		}
	}
	return conciseCLIError(stderr, "", err)
}

func (s *acpTurnSink) handleUpdate(raw json.RawMessage) {
	var head struct {
		SessionUpdate string                     `json:"sessionUpdate"`
		Used          int64                      `json:"used"`
		Size          int64                      `json:"size"`
		Content       json.RawMessage            `json:"content"`
		Meta          map[string]json.RawMessage `json:"_meta"`
	}
	if json.Unmarshal(raw, &head) != nil {
		return
	}
	// Defensive guard: if a child-session update ever arrives over session/update
	// (e.g. older server without opencode/session/child_update), route it to the
	// child subagent handler so child tokens never interleave into parent markdown.
	if rawChild, ok := head.Meta["opencode/child-session"]; ok && len(rawChild) > 0 {
		var metaChild struct {
			ID       string `json:"id"`
			ParentID string `json:"parentID"`
			Depth    int    `json:"depth"`
			Title    string `json:"title"`
		}
		if json.Unmarshal(rawChild, &metaChild) == nil && metaChild.ID != "" {
			s.handleOpenCodeChildUpdate(openCodeChildUpdateParams{
				ChildSessionID:  metaChild.ID,
				ParentSessionID: metaChild.ParentID,
				Depth:           metaChild.Depth,
				Title:           metaChild.Title,
				Type:            "update",
				Update:          raw,
			})
			return
		}
	}

	switch head.SessionUpdate {
	case "agent_message_chunk":
		var chunk struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if len(head.Content) > 0 && json.Unmarshal(head.Content, &chunk) == nil && chunk.Text != "" {
			s.closeActiveThink()
			s.mu.Lock()
			if s.compacting {
				// A compaction has no reply. Text here is the agent's error, or
				// an agent that read /compact as a message.
				s.compactReply = truncateUTF8(s.compactReply+chunk.Text, 4*maxCompactionErrorBytes)
				s.compactAnswered = false
				s.mu.Unlock()
				return
			}
			s.emittedText = true
			s.lastParentActivity = time.Now()
			activeTID := s.turnID
			wasWaiting := s.waitingBG
			s.waitingBG = false
			bgCount, _ := s.runningCountsLocked()
			text := s.heldError + chunk.Text
			s.heldError = ""
			if s.hydrator != nil && strings.HasPrefix(strings.TrimSpace(chunk.Text), agyExecutorError) {
				s.heldError, text = text, ""
			}
			s.mu.Unlock()
			if wasWaiting && s.runner != nil {
				s.runner.setActiveWaitingBackground(s.machine, s.threadID, activeTID, false, bgCount)
			}
			if text != "" {
				s.runner.emitDelta(s.machine, s.threadID, activeTID, text)
			}
			s.refreshRunningSubagents()
		}

	case "agent_thought_chunk":
		var chunk struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if len(head.Content) > 0 && json.Unmarshal(head.Content, &chunk) == nil && chunk.Text != "" {
			s.mu.Lock()
			s.lastParentActivity = time.Now()
			activeTID := s.turnID
			wasWaiting := s.waitingBG
			s.waitingBG = false
			bgCount, _ := s.runningCountsLocked()
			if s.activeThinkID == "" {
				s.thinkCounter++
				id := fmt.Sprintf("step-agy-think-%d", s.thinkCounter)
				s.activeThinkID = id
				st := ToolStep{
					ID:     id,
					Kind:   "think",
					Label:  "Thinking",
					Output: truncateUTF8(chunk.Text, maxToolOutputLen),
					Status: "running",
				}
				s.stepsByID[id] = st
				s.recordStepTurnLocked(id)
				s.mu.Unlock()
				if wasWaiting && s.runner != nil {
					s.runner.setActiveWaitingBackground(s.machine, s.threadID, activeTID, false, bgCount)
				}
				s.runner.emitStep(s.machine, s.threadID, activeTID, st)
			} else {
				id := s.activeThinkID
				st := s.stepsByID[id]
				st.Output = truncateUTF8(st.Output+chunk.Text, maxToolOutputLen)
				s.stepsByID[id] = st
				ownerTID := s.stepOwnerTurnLocked(id)
				s.mu.Unlock()
				if wasWaiting && s.runner != nil {
					s.runner.setActiveWaitingBackground(s.machine, s.threadID, activeTID, false, bgCount)
				}
				s.runner.emitStepDelta(s.machine, s.threadID, ownerTID, id, chunk.Text)
			}
		}

	case "tool_call", "tool_call_update":
		var tu acpToolUpdate
		if json.Unmarshal(raw, &tu) != nil {
			return
		}
		s.closeActiveThink()
		s.applyToolUpdate(tu)

	case "usage_update":
		compacted := s.noteTranscriptCompactions()
		s.mu.Lock()
		used := head.Used
		if compacted || s.compacting || s.compactTurnID != "" {
			used = 0 // agy counts the request for the summary, not the thread
		}
		if used > 0 {
			s.contextTokens = used
		}
		reply := s.heldError
		s.heldError = ""
		s.compactAnswered = s.compactReply != ""
		activeTID := s.turnID
		s.mu.Unlock()
		if reply != "" {
			s.runner.emitDelta(s.machine, s.threadID, activeTID, reply)
		}
		s.runner.reportContext(s.machine, s.threadID, activeTID, contextReport{Tokens: used, Window: head.Size})

	case "compaction_update":
		// opencode, which streams it to a client that asked in initialize.
		var up struct {
			Status  string           `json:"status"`
			Summary *json.RawMessage `json:"summary"` // content blocks, or null
			Error   string           `json:"error"`
		}
		if json.Unmarshal(raw, &up) == nil {
			summary := ""
			if up.Summary != nil {
				summary = extractToolResultText(*up.Summary)
			}
			s.noteCompaction(up.Status, summary, up.Error)
		}

	case "session_info_update":
		// opencode's older form of the same news, without the summary.
		var up struct {
			Meta struct {
				Compaction *struct {
					Status string `json:"status"`
					Error  struct {
						Type    string `json:"type"`
						Message string `json:"message"`
					} `json:"error"`
				} `json:"opencode/compaction"`
				Retry *struct {
					Attempt int `json:"attempt"`
					Error   struct {
						Type   string `json:"type"`
						Status int    `json:"status"`
					} `json:"error"`
				} `json:"opencode/retry"`
			} `json:"_meta"`
		}
		if json.Unmarshal(raw, &up) != nil {
			return
		}
		if s.runner != nil {
			if r := up.Meta.Retry; r != nil && (r.Error.Type == "provider.rate-limit" || isBusyStatus(r.Error.Status)) {
				s.runner.showAgentRetry(s.machine, s.threadID, s.currentTurnID())
			} else if r != nil && r.Attempt > 0 {
				s.runner.setActiveStatusLine(s.machine, s.threadID, s.currentTurnID(), fmt.Sprintf("Retrying (attempt %d)…", r.Attempt))
			} else if raw, ok := head.Meta["opencode/retry"]; ok && bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
				s.runner.setActiveStatusLine(s.machine, s.threadID, s.currentTurnID(), "Responding") // the retry is over
			}
		}
		if up.Meta.Compaction != nil {
			c := up.Meta.Compaction
			if window := opencodeLimits[c.Error.Type]; window != "" {
				s.mu.Lock()
				s.compactLimit = &UsageLimit{Agent: s.mgr.agent, Window: window}
				s.mu.Unlock()
			}
			s.noteCompaction(c.Status, "", c.Error.Message)
		}

	case "available_commands_update":
		var ac struct {
			AvailableCommands []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
			} `json:"availableCommands"`
		}
		if json.Unmarshal(raw, &ac) == nil && len(ac.AvailableCommands) > 0 && s.mgr != nil {
			cmds := make([]SlashCommandOption, 0, len(ac.AvailableCommands))
			for _, c := range ac.AvailableCommands {
				if n := strings.TrimSpace(c.Name); n != "" {
					cmds = append(cmds, SlashCommandOption{
						Name:        n,
						Description: strings.TrimSpace(c.Description),
					})
				}
			}
			s.mgr.setAvailableCommands(cmds)
		}
	}
}

// noteCompaction follows a compaction the agent reports.
func (s *acpTurnSink) noteCompaction(status, summary, errText string) {
	s.mu.Lock()
	tid := s.compactTurnID
	if tid == "" {
		tid = s.turnID
	}
	switch status {
	case "started", "in_progress":
		s.compactTurnID = tid
	case "completed":
		s.compactTurnID = ""
		s.compactDone = true
		s.contextTokens = 0 // unknown until the next model call
	case "failed", "cancelled":
		s.compactTurnID = ""
	default:
		s.mu.Unlock()
		return
	}
	if status == "failed" {
		s.compactErr = compactionErrorText(s.mgr.agent, errText)
		errText = s.compactErr
	}
	s.mu.Unlock()

	s.closeActiveThink()
	switch status {
	case "started", "in_progress":
		s.runner.startCompaction(s.machine, s.threadID, tid, compactionTrigger(s.compacting), "")
	case "completed":
		s.runner.finishCompaction(s.machine, s.threadID, tid, compactionResult{Summary: summary})
	case "failed":
		s.runner.failCompaction(s.machine, s.threadID, tid, errText)
	case "cancelled":
		s.runner.stopCompaction(s.machine, s.threadID, tid)
	}
}

// noteTranscriptCompactions reports the compactions agy wrote to its
// transcript. It says nothing about them over ACP.
func (s *acpTurnSink) noteTranscriptCompactions() bool {
	if s.hydrator == nil {
		return false
	}
	s.mu.Lock()
	s.hydrator.refresh()
	found := s.hydrator.takeCheckpoints()
	tid := s.turnID
	if len(found) > 0 {
		s.compactDone = true
		s.contextTokens = 0
	}
	s.mu.Unlock()
	for _, cp := range found {
		s.runner.startCompaction(s.machine, s.threadID, tid, compactionTrigger(s.compacting), "")
		s.runner.finishCompaction(s.machine, s.threadID, tid, compactionResult{Summary: cp.summary, DurationMs: cp.durationMs})
	}
	return len(found) > 0
}

// awaitTranscriptCompaction gives agy time to write down the /compact it has
// answered, for the summary. agy ends one that worked without a word, and one
// that did not with a message, so the row is not needed to tell them apart.
func (s *acpTurnSink) awaitTranscriptCompaction(wait time.Duration) {
	for deadline := time.Now().Add(wait); ; time.Sleep(50 * time.Millisecond) {
		s.mu.Lock()
		reply := strings.TrimSpace(s.compactReply)
		if reply == "" && time.Now().After(deadline) {
			s.compactDone = true
		}
		done := s.compactDone
		if reply != "" && !done && strings.HasPrefix(reply, agyExecutorError) {
			s.compactErr = compactionErrorText(AgentAgy, reply)
		}
		s.mu.Unlock()
		if done || reply != "" {
			return
		}
		s.noteTranscriptCompactions()
	}
}

func (s *acpTurnSink) closeActiveThink() {
	s.mu.Lock()
	id := s.activeThinkID
	if id == "" {
		s.mu.Unlock()
		return
	}
	st, ok := s.stepsByID[id]
	s.activeThinkID = ""
	if ok && st.Status == "running" {
		st.Label = "Thought"
		st.Status = "ok"
		s.stepsByID[id] = st
		ownerTID := s.stepOwnerTurnLocked(id)
		s.mu.Unlock()
		s.runner.emitStep(s.machine, s.threadID, ownerTID, st)
		return
	}
	s.mu.Unlock()
}

func (s *acpTurnSink) applyToolUpdate(tu acpToolUpdate) {
	key := fallbackStr(tu.ToolCallID, fmt.Sprintf("acp-tool-%s", shortRandHex(4)))
	args := tu.Args
	if len(args) == 0 {
		args = tu.RawInput
	}
	normArgs := normalizeAgyArgs(args)

	status := "running"
	switch strings.ToLower(strings.TrimSpace(tu.Status)) {
	case "completed", "done", "ok", "success":
		status = "ok"
	case "failed", "error", "cancelled", "denied":
		status = "error"
	}

	s.mu.Lock()
	if tu.Name != "" {
		if s.stepToolName == nil {
			s.stepToolName = make(map[string]string)
		}
		s.stepToolName[key] = tu.Name
	}
	recordedToolName := ""
	if s.stepToolName != nil {
		recordedToolName = s.stepToolName[key]
	}
	st, exists := s.stepsByID[key]
	if !exists {
		effectiveTool := firstNonEmpty(tu.Name, recordedToolName, tu.Kind, "tool")
		st = buildSemanticToolStep(key, effectiveTool, normArgs, "", s.workDir, s.homeDir, status == "running")
	} else if len(normArgs) > 0 && st.FilePath == "" && st.Command == "" && st.Detail == "" {
		effectiveTool := firstNonEmpty(tu.Name, recordedToolName, tu.Kind, st.Label)
		rebuilt := buildSemanticToolStep(key, effectiveTool, normArgs, "", s.workDir, s.homeDir, status == "running")
		rebuilt.ID = st.ID
		rebuilt.Output = st.Output
		rebuilt.DurationMs = st.DurationMs
		rebuilt.Substeps = st.Substeps
		rebuilt.SubagentID = st.SubagentID
		if rebuilt.SubagentRole == "" || rebuilt.SubagentRole == "subagent" {
			if st.SubagentRole != "" {
				rebuilt.SubagentRole = st.SubagentRole
			}
		}
		st = rebuilt
	}

	if st.FilePath == "" && len(tu.Locations) > 0 && strings.TrimSpace(tu.Locations[0].Path) != "" {
		st.FilePath = relativizeToolPath(tu.Locations[0].Path, s.workDir, s.homeDir)
	}

	// Apply structured diff blocks when ACP supplies them.
	var contentTextParts []string
	for _, c := range tu.Content {
		if c.Type == "diff" {
			if c.Path != "" && st.FilePath == "" {
				st.FilePath = relativizeToolPath(c.Path, s.workDir, s.homeDir)
			}
			if c.OldText != "" && st.OldString == "" {
				st.OldString = captureToolOutput(c.OldText, maxToolOutputLen)
			}
			if c.NewText != "" && st.NewString == "" {
				st.NewString = captureToolOutput(c.NewText, maxToolOutputLen)
			}
		} else if c.Content != nil && c.Content.Text != "" {
			contentTextParts = append(contentTextParts, c.Content.Text)
		}
	}

	rawOutStr, rawExit, rawErr := extractACPRawOutput(tu.RawOutput)
	if rawOutStr == "" && len(contentTextParts) > 0 {
		rawOutStr = strings.Join(contentTextParts, "\n")
	}

	if st.Kind == "subagent" {
		if ocChildID := extractOpenCodeChildSessionID(tu.RawOutput); ocChildID != "" && st.SubagentID == "" {
			st.SubagentID = ocChildID
		}
		if s.hydrator != nil {
			if st.SubagentID == "" && rawOutStr != "" {
				if m := agySubagentConvIDRe.FindStringSubmatch(rawOutStr); len(m) == 2 {
					st.SubagentID = m[1]
				}
			}
			// invoke_subagent returns immediately upon spawning the background child.
			// Keep status running until transcript.jsonl delivers the child's reply.
			if status == "ok" && rawErr == "" {
				status = "running"
			}
		} else {
			// OpenCode (and other non-hydrator ACP agents): bind childSessionID to
			// this subagent step, merge any substeps already collected on a synthetic
			// oc-child-<id> step, and populate final output cleanly on completion.
			if st.SubagentID != "" {
				if s.opencodeChildSteps == nil {
					s.opencodeChildSteps = make(map[string]string)
				}
				if prevKey := s.opencodeChildSteps[st.SubagentID]; prevKey != "" && prevKey != key {
					if synth, ok := s.stepsByID[prevKey]; ok {
						// If this parent tool step hasn't been emitted yet, adopt the
						// synthetic step's ID so the existing UI row updates in place
						// instead of leaving a duplicate ghost row.
						if !exists && synth.ID != "" {
							st.ID = synth.ID
						}
						for _, sub := range synth.Substeps {
							appendSubstepCapped(&st, sub)
						}
						if st.Output == "" && synth.Output != "" {
							st.Output = synth.Output
						}
						delete(s.stepsByID, prevKey)
					}
				}
				s.opencodeChildSteps[st.SubagentID] = key
			}
			finalOut := rawOutStr
			if finalOut == "" && st.SubagentID != "" {
				finalOut = strings.TrimSpace(s.opencodeChildText[st.SubagentID])
			}
			if finalOut != "" {
				st.Output = captureToolOutput(finalOut, maxToolOutputLen)
			}
		}
	} else if rawOutStr != "" {
		switch st.Kind {
		case "bash":
			cleaned, parsedExit := parseBashOutputAndExitCode(rawOutStr)
			st.Output = captureToolOutput(cleaned, maxToolOutputLen)
			exitCode := rawExit
			if exitCode == nil {
				exitCode = parsedExit
			}
			if exitCode != nil {
				st.ExitCode = exitCode
				if *exitCode != 0 {
					status = "error"
				}
			}
		case "read":
			if status != "error" {
				st.Output = captureToolOutput(stripAgyReadHeader(stripAgyTimestamps(rawOutStr)), maxToolOutputLen)
			} else {
				st.Output = captureToolOutput(stripAgyTimestamps(rawOutStr), maxToolOutputLen)
			}
		case "write", "edit":
			if status == "error" {
				st.Output = captureToolOutput(stripAgyTimestamps(rawOutStr), maxToolOutputLen)
			}
		default:
			st.Output = captureToolOutput(stripAgyTimestamps(rawOutStr), maxToolOutputLen)
		}
	}

	if rawErr != "" {
		st.ErrorMsg = captureToolOutput(rawErr, 240)
		if st.Output == "" {
			st.Output = captureToolOutput(rawErr, maxToolOutputLen)
		}
		status = "error"
	}

	st.Status = status
	if st.Kind == "subagent" {
		st.SubagentStatus = status
		ord, hasOrd := s.subagentOrdinal[key]
		if !hasOrd {
			ord = len(s.subagentOrdinal)
			s.subagentOrdinal[key] = ord
		}
		if s.hydrator != nil {
			s.hydrator.refresh()
			if st.SubagentID == "" {
				idx := s.subagentStartOffset + ord
				if idx < len(s.hydrator.subagentConvIDs) {
					st.SubagentID = s.hydrator.subagentConvIDs[idx]
				}
			}
			s.hydrator.hydrateSubagentStep(&st, s.workDir, s.homeDir)
		}
	}

	s.stepsByID[key] = st
	if !exists {
		s.recordStepTurnLocked(key)
	} else {
		s.recordStepTurnLocked(key)
	}
	ownerTID := s.stepOwnerTurnLocked(key)
	activeTID := s.turnID
	s.lastParentActivity = time.Now()
	wasWaiting := s.waitingBG
	if st.Kind != "subagent" {
		s.waitingBG = false
	}
	runningSub, _ := s.runningCountsLocked()
	hasBG := runningSub > 0
	bgChanged := hasBG != s.hadBackgroundWork || hasBG
	s.hadBackgroundWork = hasBG
	if !hasBG {
		s.waitingBG = false
	}
	s.mu.Unlock()
	if wasWaiting && st.Kind != "subagent" && s.runner != nil {
		s.runner.setActiveWaitingBackground(s.machine, s.threadID, activeTID, false, runningSub)
	}
	if bgChanged && s.runner != nil {
		s.runner.setActiveBackgroundWork(s.machine, s.threadID, activeTID, hasBG, runningSub)
	}
	s.runner.emitStep(s.machine, s.threadID, ownerTID, st)
}

func (s *acpTurnSink) refreshRunningSubagents() {
	s.mu.Lock()
	if !s.lastSubagentRefresh.IsZero() && time.Since(s.lastSubagentRefresh) < 250*time.Millisecond {
		s.mu.Unlock()
		return
	}
	var runningKeys []string
	for k, st := range s.stepsByID {
		if st.Kind == "subagent" && st.Status == "running" {
			runningKeys = append(runningKeys, k)
		}
	}
	if len(runningKeys) == 0 || s.hydrator == nil {
		s.mu.Unlock()
		return
	}
	s.lastSubagentRefresh = time.Now()
	s.hydrator.refresh()
	type stepEmit struct {
		turnID string
		step   ToolStep
	}
	var updated []stepEmit
	for _, k := range runningKeys {
		st := s.stepsByID[k]
		if st.SubagentID == "" {
			if ord, ok := s.subagentOrdinal[k]; ok {
				idx := s.subagentStartOffset + ord
				if idx < len(s.hydrator.subagentConvIDs) {
					st.SubagentID = s.hydrator.subagentConvIDs[idx]
				}
			}
		}
		if s.hydrator.hydrateSubagentStep(&st, s.workDir, s.homeDir) {
			s.stepsByID[k] = st
			updated = append(updated, stepEmit{turnID: s.stepOwnerTurnLocked(k), step: st})
		}
	}
	runningSub, _ := s.runningCountsLocked()
	hasBG := runningSub > 0
	bgChanged := hasBG != s.hadBackgroundWork
	s.hadBackgroundWork = hasBG
	if !hasBG {
		s.waitingBG = false
	}
	activeTID := s.turnID
	s.mu.Unlock()
	for _, u := range updated {
		s.runner.emitStep(s.machine, s.threadID, u.turnID, u.step)
	}
	if bgChanged && s.runner != nil {
		s.runner.setActiveBackgroundWork(s.machine, s.threadID, activeTID, hasBG, runningSub)
	}
}

func extractOpenCodeChildSessionID(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return ""
	}
	var obj struct {
		SessionID      string `json:"sessionId"`
		SessionIDUpper string `json:"sessionID"`
		ChildSessionID string `json:"childSessionId"`
		Metadata       struct {
			SessionID      string `json:"sessionId"`
			SessionIDUpper string `json:"sessionID"`
			ChildSessionID string `json:"childSessionId"`
			ChildUpper     string `json:"childSessionID"`
		} `json:"metadata"`
	}
	if json.Unmarshal(trimmed, &obj) != nil {
		return ""
	}
	return firstNonEmpty(
		obj.Metadata.ChildSessionID,
		obj.Metadata.ChildUpper,
		obj.Metadata.SessionID,
		obj.Metadata.SessionIDUpper,
		obj.ChildSessionID,
		obj.SessionID,
		obj.SessionIDUpper,
	)
}

func extractOpenCodeChildError(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return strings.TrimSpace(s)
		}
	}
	if trimmed[0] == '{' {
		var obj struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		}
		if json.Unmarshal(trimmed, &obj) == nil {
			return firstNonEmpty(strings.TrimSpace(obj.Message), strings.TrimSpace(obj.Type))
		}
	}
	return ""
}

// resolveOpenCodeChildStepLocked finds or creates the parent ToolStep that owns
// updates for an OpenCode child subagent session (DECISIONS I-2649).
// Nested depth > 1 children fold into their depth-1 ancestor step.
func (s *acpTurnSink) resolveOpenCodeChildStepLocked(cu openCodeChildUpdateParams) (string, ToolStep) {
	if s.opencodeChildSteps == nil {
		s.opencodeChildSteps = make(map[string]string)
	}
	if s.opencodeChildParent == nil {
		s.opencodeChildParent = make(map[string]string)
	}
	if cu.ParentSessionID != "" && cu.ParentSessionID != cu.RootSessionID {
		s.opencodeChildParent[cu.ChildSessionID] = cu.ParentSessionID
	}

	// Walk up depth > 1 nested children to their depth-1 ancestor if mapped.
	effectiveChildID := cu.ChildSessionID
	if cu.Depth > 1 {
		seen := 0
		cur := cu.ParentSessionID
		for cur != "" && cur != cu.RootSessionID && seen < 8 {
			if mappedKey := s.opencodeChildSteps[cur]; mappedKey != "" {
				if st, ok := s.stepsByID[mappedKey]; ok {
					s.opencodeChildSteps[cu.ChildSessionID] = mappedKey
					return mappedKey, st
				}
			}
			cur = s.opencodeChildParent[cur]
			seen++
		}
	}

	if mappedKey := s.opencodeChildSteps[effectiveChildID]; mappedKey != "" {
		if st, ok := s.stepsByID[mappedKey]; ok {
			return mappedKey, st
		}
	}

	// Prefer an existing unmapped subagent tool step whose SubagentID matches,
	// or a single running unmapped subagent tool step (matching title when multiple).
	mappedValues := make(map[string]bool, len(s.opencodeChildSteps))
	for _, k := range s.opencodeChildSteps {
		mappedValues[k] = true
	}
	var fallbackKey string
	var titleMatchKey string
	unmappedRunning := 0
	cuTitleLow := strings.ToLower(strings.TrimSpace(cu.Title))
	for k, st := range s.stepsByID {
		if st.Kind != "subagent" || mappedValues[k] {
			continue
		}
		if st.SubagentID == effectiveChildID {
			s.opencodeChildSteps[effectiveChildID] = k
			return k, st
		}
		if st.SubagentID == "" && st.Status == "running" {
			unmappedRunning++
			fallbackKey = k
			if cuTitleLow != "" && strings.Contains(strings.ToLower(st.Label), cuTitleLow) {
				titleMatchKey = k
			}
		}
	}
	chosen := ""
	if titleMatchKey != "" {
		chosen = titleMatchKey
	} else if unmappedRunning == 1 {
		chosen = fallbackKey
	}
	if chosen != "" {
		st := s.stepsByID[chosen]
		st.SubagentID = effectiveChildID
		s.stepsByID[chosen] = st
		s.opencodeChildSteps[effectiveChildID] = chosen
		return chosen, st
	}

	// No parent tool step yet: synthesize a clean subagent step for this child.
	synthKey := "oc-child-" + effectiveChildID
	label := strings.TrimSpace(cu.Title)
	if label == "" {
		label = "Run subagent"
	}
	st := ToolStep{
		ID:             "step-" + synthKey,
		Kind:           "subagent",
		Label:          truncateUTF8(label, 72),
		Status:         "running",
		SubagentID:     effectiveChildID,
		SubagentRole:   "subagent",
		SubagentStatus: "running",
	}
	s.stepsByID[synthKey] = st
	s.recordStepTurnLocked(synthKey)
	s.opencodeChildSteps[effectiveChildID] = synthKey
	return synthKey, st
}

// handleOpenCodeChildUpdate maps OpenCode v2.4+'s `opencode/session/child_update`
// notifications into structured Substeps and subagent status updates without
// leaking child markdown into the parent thread reply (DECISIONS I-2649).
func (s *acpTurnSink) handleOpenCodeChildUpdate(cu openCodeChildUpdateParams) {
	if cu.ChildSessionID == "" {
		return
	}

	switch cu.Type {
	case "status":
		var emitStep *ToolStep
		var ownerTID string
		var activeTID string
		var runningSub int
		var bgChanged bool
		var hasBG bool

		s.mu.Lock()
		parentKey, parent := s.resolveOpenCodeChildStepLocked(cu)
		isNested := cu.Depth > 1 && parent.SubagentID != cu.ChildSessionID
		if !isNested {
			if title := strings.TrimSpace(cu.Title); title != "" && (parent.Label == "" || parent.Label == "Run subagent" || parent.Label == "Run subagent subagent" || strings.EqualFold(parent.Label, "Subagent")) {
				parent.Label = truncateUTF8(title, 72)
			}
			switch strings.ToLower(strings.TrimSpace(cu.Status)) {
			case "created", "running":
				parent.Status = "running"
				parent.SubagentStatus = "running"
			case "completed":
				parent.Status = "ok"
				parent.SubagentStatus = "ok"
				if parent.Output == "" && s.opencodeChildText != nil {
					if txt := strings.TrimSpace(s.opencodeChildText[cu.ChildSessionID]); txt != "" {
						parent.Output = truncateUTF8(txt, maxToolOutputLen)
					}
				}
				for i := range parent.Substeps {
					if parent.Substeps[i].Status == "running" {
						parent.Substeps[i].Status = "ok"
					}
				}
			case "interrupted", "failed":
				parent.Status = "error"
				parent.SubagentStatus = "error"
				if em := extractOpenCodeChildError(cu.Error); em != "" {
					parent.ErrorMsg = truncateUTF8(em, 240)
				} else if parent.ErrorMsg == "" {
					parent.ErrorMsg = "Subagent " + strings.ToLower(strings.TrimSpace(cu.Status))
				}
				for i := range parent.Substeps {
					if parent.Substeps[i].Status == "running" {
						parent.Substeps[i].Status = "error"
					}
				}
			}
			s.stepsByID[parentKey] = parent
			ownerTID = s.stepOwnerTurnLocked(parentKey)
			cp := parent
			emitStep = &cp
		}
		activeTID = s.turnID
		runningSub, _ = s.runningCountsLocked()
		hasBG = runningSub > 0
		bgChanged = hasBG != s.hadBackgroundWork
		s.hadBackgroundWork = hasBG
		if !hasBG {
			s.waitingBG = false
		}
		s.mu.Unlock()

		if emitStep != nil && s.runner != nil {
			s.runner.emitStep(s.machine, s.threadID, ownerTID, *emitStep)
		}
		if bgChanged && s.runner != nil {
			s.runner.setActiveBackgroundWork(s.machine, s.threadID, activeTID, hasBG, runningSub)
		}

	case "update":
		if len(cu.Update) == 0 {
			return
		}
		var head struct {
			SessionUpdate string          `json:"sessionUpdate"`
			Content       json.RawMessage `json:"content"`
		}
		if json.Unmarshal(cu.Update, &head) != nil {
			return
		}
		switch head.SessionUpdate {
		case "agent_message_chunk":
			var chunk struct {
				Text string `json:"text"`
			}
			if len(head.Content) > 0 && json.Unmarshal(head.Content, &chunk) == nil && chunk.Text != "" {
				s.mu.Lock()
				if s.opencodeChildText == nil {
					s.opencodeChildText = make(map[string]string)
				}
				cur := s.opencodeChildText[cu.ChildSessionID]
				if len(cur) < maxToolOutputLen {
					s.opencodeChildText[cu.ChildSessionID] = truncateUTF8(cur+chunk.Text, maxToolOutputLen)
				}
				s.mu.Unlock()
			}
		case "tool_call", "tool_call_update":
			var tu acpToolUpdate
			if json.Unmarshal(cu.Update, &tu) != nil {
				return
			}
			callKey := fallbackStr(tu.ToolCallID, fmt.Sprintf("oc-sub-%s", shortRandHex(4)))
			args := tu.Args
			if len(args) == 0 {
				args = tu.RawInput
			}
			normArgs := normalizeAgyArgs(args)
			status := "running"
			switch strings.ToLower(strings.TrimSpace(tu.Status)) {
			case "completed", "done", "ok", "success":
				status = "ok"
			case "failed", "error", "cancelled", "denied":
				status = "error"
			}
			rawOutStr, rawExit, rawErr := extractACPRawOutput(tu.RawOutput)
			if rawOutStr == "" {
				var parts []string
				for _, c := range tu.Content {
					if c.Content != nil && c.Content.Text != "" {
						parts = append(parts, c.Content.Text)
					}
				}
				if len(parts) > 0 {
					rawOutStr = strings.Join(parts, "\n")
				}
			}

			var emitParentID string
			var emitChild ToolStep
			var ownerTID string
			shouldEmit := false

			s.mu.Lock()
			if tu.Name != "" {
				if s.stepToolName == nil {
					s.stepToolName = make(map[string]string)
				}
				s.stepToolName[callKey] = tu.Name
			}
			recordedChildTool := ""
			if s.stepToolName != nil {
				recordedChildTool = s.stepToolName[callKey]
			}
			parentKey, parent := s.resolveOpenCodeChildStepLocked(cu)
			stepID := "step-" + callKey
			var existing *ToolStep
			for i := range parent.Substeps {
				if parent.Substeps[i].ID == stepID {
					cp := parent.Substeps[i]
					existing = &cp
					break
				}
			}
			var child ToolStep
			if existing == nil {
				effectiveTool := firstNonEmpty(tu.Name, recordedChildTool, tu.Kind, "tool")
				child = buildSemanticToolStep(callKey, effectiveTool, normArgs, "", s.workDir, s.homeDir, status == "running")
			} else {
				child = *existing
				if len(normArgs) > 0 && child.FilePath == "" && child.Command == "" && child.Detail == "" {
					rebuilt := buildSemanticToolStep(callKey, firstNonEmpty(tu.Name, recordedChildTool, tu.Kind, child.Label), normArgs, "", s.workDir, s.homeDir, status == "running")
					rebuilt.Output = child.Output
					child = rebuilt
				}
			}
			if child.FilePath == "" && len(tu.Locations) > 0 && strings.TrimSpace(tu.Locations[0].Path) != "" {
				child.FilePath = relativizeToolPath(tu.Locations[0].Path, s.workDir, s.homeDir)
			}
			if rawOutStr != "" {
				if child.Kind == "bash" {
					cleaned, parsedExit := parseBashOutputAndExitCode(rawOutStr)
					child.Output = captureToolOutput(cleaned, maxToolOutputLen)
					exitCode := rawExit
					if exitCode == nil {
						exitCode = parsedExit
					}
					if exitCode != nil {
						child.ExitCode = exitCode
						if *exitCode != 0 {
							status = "error"
						}
					}
				} else {
					child.Output = captureToolOutput(rawOutStr, maxToolOutputLen)
				}
			}
			if rawErr != "" {
				child.ErrorMsg = captureToolOutput(rawErr, 240)
				status = "error"
			}
			child.Status = status
			if _, ok := appendSubstepCapped(&parent, child); ok {
				s.stepsByID[parentKey] = parent
				emitParentID = parent.ID
				emitChild = child
				ownerTID = s.stepOwnerTurnLocked(parentKey)
				shouldEmit = true
			}
			s.mu.Unlock()

			if shouldEmit && s.runner != nil {
				s.runner.emitSubstep(s.machine, s.threadID, ownerTID, emitParentID, emitChild)
			}
		}
	}
}

func extractACPRawOutput(raw json.RawMessage) (text string, exitCode *int, errMsg string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", nil, ""
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return s, nil, ""
		}
	}
	if trimmed[0] == '{' {
		var obj struct {
			Output   string `json:"output"`
			Text     string `json:"text"`
			Stdout   string `json:"stdout"`
			Stderr   string `json:"stderr"`
			Error    string `json:"error"`
			Message  string `json:"message"`
			ExitCode *int   `json:"exit_code"`
		}
		if json.Unmarshal(trimmed, &obj) == nil {
			out := firstNonEmpty(obj.Output, obj.Text, obj.Stdout)
			if obj.Stderr != "" {
				if out != "" {
					out += "\n" + obj.Stderr
				} else {
					out = obj.Stderr
				}
			}
			em := strings.TrimSpace(obj.Error)
			if em == "" && obj.ExitCode != nil && *obj.ExitCode != 0 && obj.Message != "" {
				em = strings.TrimSpace(obj.Message)
			}
			return out, obj.ExitCode, em
		}
	}
	return "", nil, ""
}

// resolveAgyACPConfig maps a Workspace model ID + effort + access mode into
// `agy acp` session/set_config_option values.
func resolveAgyACPConfig(modelID string, effort EffortLevel, access AccessMode) (acpModel, acpThought, acpMode string) {
	m := strings.TrimSpace(modelID)
	eff := normalizeEffort(effort)

	if isAgyOrchestratorModel(m) {
		acpModel = m
		acpThought = "" // Orchestrators reject thought_level!
	} else if base, embeddedEff, ok := parseAgyEffortVariant(m); ok {
		acpModel = base
		if eff == "" {
			eff = embeddedEff
		}
		if eff == EffortMax || eff == EffortXHigh {
			acpThought = "xhigh"
		} else {
			acpThought = string(eff)
		}
	} else if m != "" {
		acpModel = m
		if eff == EffortMax || eff == EffortXHigh {
			acpThought = "xhigh"
		} else if eff != "" {
			acpThought = string(eff)
		}
	}

	switch access {
	case AccessPlan:
		acpMode = "plan"
	case AccessFull:
		acpMode = "auto"
	default:
		acpMode = "default"
	}
	return acpModel, acpThought, acpMode
}

func buildACPPromptBlocks(prompt string, mentions []string, atts []AttachmentRef) []map[string]any {
	imageAtts, fileAtts := splitAttachments(atts)
	effectivePrompt := formatPromptWithAttachments(prompt, mentions, fileAtts, false)
	if strings.TrimSpace(effectivePrompt) == "" && len(imageAtts) > 0 {
		effectivePrompt = "Please inspect the attached image."
	}

	blocks := make([]map[string]any, 0, 1+len(imageAtts))
	var fallbackPaths []string
	for _, img := range imageAtts {
		p := strings.TrimSpace(img.Path)
		if p == "" {
			continue
		}
		st, err := os.Stat(p)
		if err != nil || st.IsDir() || st.Size() == 0 || st.Size() > maxInlineImageBytes {
			fallbackPaths = append(fallbackPaths, p)
			continue
		}
		raw, err := os.ReadFile(p)
		if err != nil || len(raw) == 0 {
			fallbackPaths = append(fallbackPaths, p)
			continue
		}
		mime := strings.TrimSpace(img.MIME)
		if mime == "" || !strings.HasPrefix(strings.ToLower(mime), "image/") {
			mime = detectImageMIME(p, raw)
		}
		blocks = append(blocks, map[string]any{
			"type":     "image",
			"mimeType": mime,
			"data":     base64.StdEncoding.EncodeToString(raw),
		})
	}

	if len(fallbackPaths) > 0 {
		effectivePrompt = fmt.Sprintf("Attached files:\n- %s\n\n%s", strings.Join(fallbackPaths, "\n- "), effectivePrompt)
	}
	blocks = append([]map[string]any{{"type": "text", "text": effectivePrompt}}, blocks...)
	return blocks
}

func hasACPConfigOption(opts []acpConfigOption, configID, value string) bool {
	for _, opt := range opts {
		if opt.ID != configID {
			continue
		}
		if value == "" {
			return true
		}
		for _, choice := range opt.Options {
			if choice.Value == value {
				return true
			}
		}
	}
	return false
}

func currentACPConfigValue(opts []acpConfigOption, configID string) string {
	for _, opt := range opts {
		if opt.ID == configID {
			return opt.CurrentValue
		}
	}
	return ""
}

func resolveGeminiACPMode(access AccessMode) string {
	switch access {
	case AccessPlan:
		return "plan"
	case AccessSupervised:
		return "default"
	default:
		return "yolo"
	}
}

func resolveOpenCodeACPMode(access AccessMode) string {
	if access == AccessPlan {
		return "plan"
	}
	return "build"
}

// holdCommandShell asks about the shell commands inside a slash command, which
// OpenCode runs as soon as it gets the prompt.
func (m *agyACPManager) holdCommandShell(s *acpTurnSink, workDir, prompt string) (errMsg string, cancelled bool) {
	access := m.runner.currentAccessMode(s.machine, s.threadID, s.access)
	if access == AccessFull {
		return "", false
	}
	commands := openCodeCommandShell(workDir, s.homeDir, prompt)
	if len(commands) == 0 {
		return "", false
	}
	if access == AccessPlan {
		return "This command runs shell commands, which Plan only does not allow.", false
	}
	input, _ := json.Marshal(map[string]any{"command": strings.Join(commands, "\n")})
	dec, cancelled := m.runner.requestToolExecApproval(s.ctx, s.machine, s.threadID, s.currentTurnID(),
		"slash-"+shortRandHex(6), "shell", input, "Run "+strings.Fields(prompt)[0])
	if !cancelled && !dec.Allow {
		errMsg = "You denied the command's shell commands, so it did not run."
	}
	return errMsg, cancelled
}

func (m *agyACPManager) applyModeLive(proc *agyACPProcess, machine, threadID, sessionID string, next AccessMode) {
	if proc == nil || !proc.isAlive() || sessionID == "" {
		return
	}
	// Bound each live mode-switch RPC independently from the turn lifecycle.
	callCtx, cancel := context.WithTimeout(context.Background(), agyACPRPCTimeout)
	defer cancel()

	switch m.agent {
	case AgentGemini:
		_ = proc.call(callCtx, "session/set_mode", map[string]any{
			"sessionId": sessionID,
			"modeId":    resolveGeminiACPMode(next),
		}, nil)
	case AgentOpenCode:
		if proc.gate.set(next) != nil || (next != AccessFull && !proc.gate.ready()) {
			// Nothing would hold the turn to its new mode, so it ends.
			_ = proc.notify("session/cancel", map[string]any{"sessionId": sessionID})
			return
		}
		if live := m.runner.currentAccessMode(machine, threadID, next); live != next {
			// Two quick switches can get here in the wrong order.
			m.applyModeLive(proc, machine, threadID, sessionID, live)
			return
		}
		_ = proc.call(callCtx, "session/set_mode", map[string]any{
			"sessionId": sessionID,
			"modeId":    resolveOpenCodeACPMode(next),
		}, nil)
	default:
		_, _, acpMode := resolveAgyACPConfig("", "", next)
		_ = proc.call(callCtx, "session/set_config_option", map[string]any{
			"sessionId": sessionID,
			"configId":  "mode",
			"value":     acpMode,
		}, nil)
	}
}

// RunTurn executes a single ACP turn over the shared stdio server for this
// manager's agent (`agy`, `gemini`, or `opencode`). Returns (result,
// errACPUnsupported) if the installed binary does not speak ACP so the caller
// falls back to structured CLI streaming.
func (m *agyACPManager) RunTurn(ctx context.Context, machine, threadID, turnID string, spec cliRunSpec) (cliRunResult, error) {
	var res cliRunResult
	binName := m.binName()
	binPath, err := exec.LookPath(binName)
	if err != nil {
		return cliRunResult{ErrMsg: fmt.Sprintf("%s is not installed on %s", binName, machine)}, nil
	}

	m.beginTurn()
	defer m.endTurn()

	// Serialize turns targeting the same Workspace thread so a steer/cancel
	// finishes cleanly before the next turn touches the same ACP sessionId.
	tKey := threadKey(machine, threadID)
	sessMu := m.sessionMutex(tKey)
	sessMu.Lock()
	defer sessMu.Unlock()

	if m.agent == AgentOpenCode {
		m.mu.Lock()
		m.threadActive[tKey]++
		m.mu.Unlock()
		defer func() {
			m.mu.Lock()
			if m.threadActive[tKey] > 0 {
				m.threadActive[tKey]--
			}
			m.threadLastUsed[tKey] = time.Now()
			m.mu.Unlock()
			m.evictIdleThreadProcs(m.warmIdleLimit(), "")
		}()
	}

	if m.agent == AgentGemini && spec.run.resumed() == nil {
		if err := m.askInFolder(spec.WorkDir); err != nil {
			res.ErrMsg = err.Error()
			return res, nil
		}
	}
	useSupervisedProc := m.agent == AgentAgy && spec.AccessMode == AccessSupervised
	resume := spec.run.resumed()
	var proc *agyACPProcess
	if resume != nil {
		var ok bool
		proc, ok = resume.host.(*agyACPProcess)
		if !ok || proc == nil {
			res.ErrMsg = errHeldLost
			return res, nil
		}
		spec.SessionID, spec.ForkSession = "", false // its session is open
	} else {
		proc, err = m.ensureProcessForThread(ctx, tKey, binPath, useSupervisedProc)
	}
	if err != nil {
		if errors.Is(err, errACPUnsupported) {
			return res, errACPUnsupported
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

	sessionID := ""
	var configOpts []acpConfigOption
	promptText := spec.Prompt
	compacting := false
	if m.agent != AgentGemini { // to gemini /compact is a message
		_, compacting = compactCommand(spec.Prompt)
	}
	if resume != nil {
		sessionID = resume.note.Session
		res.SurfaceHintSent = resume.note.Hint
	}
	if compacting && resume == nil && !isSafeSessionID(spec.SessionID) {
		res.ErrMsg = errTooLittleToCompact
		return res, nil
	}

	// When agy switches between YOLO/Plan (m.proc) and Ask first (m.supervisedProc),
	// evict spec.SessionID from the OTHER process so switching back later reloads
	// fresh disk state instead of running against stale in-memory history.
	if m.agent == AgentAgy && isSafeSessionID(spec.SessionID) {
		m.mu.Lock()
		var otherProc *agyACPProcess
		if useSupervisedProc {
			otherProc = m.proc
		} else {
			otherProc = m.supervisedProc
		}
		m.mu.Unlock()
		if otherProc != nil && otherProc != proc {
			otherProc.evictSession(spec.SessionID)
		}
	}

	// 1. Resume/fork existing session (preferring fast session/resume or native
	//    session/fork when advertised) or create a fresh session via session/new.
	if isSafeSessionID(spec.SessionID) {
		proc.waitSessionClosed(ctx, spec.SessionID)
	}
	sessionInvalidFallback := false
	if isSafeSessionID(spec.SessionID) && !spec.ForkSession {
		proc.mu.Lock()
		alreadyLoaded := proc.loaded[spec.SessionID]
		if alreadyLoaded {
			configOpts = proc.configOpts[spec.SessionID]
		}
		proc.mu.Unlock()

		if alreadyLoaded {
			sessionID = spec.SessionID
			proc.touchSession(sessionID)
		} else {
			if proc.processPerSession && proc.canClose {
				proc.evictIdleSessions(ctx, max(0, m.warmIdleLimit()-1), spec.SessionID, true)
			}
			loadOnce := func(p *agyACPProcess) (acpSessionResult, error) {
				params := map[string]any{
					"sessionId":  spec.SessionID,
					"cwd":        workDir,
					"mcpServers": acpRelayMCPServers(spec.RelayToken),
				}
				if p.canResume {
					resCtx, cancelRes := context.WithTimeout(ctx, agyACPRPCTimeout)
					var rRes acpSessionResult
					rErr := p.call(resCtx, "session/resume", params, &rRes)
					cancelRes()
					if rErr == nil {
						return rRes, nil
					}
					if ctx.Err() != nil || !p.isAlive() {
						return rRes, rErr
					}
					// If session/resume explicitly failed with a stale/missing session,
					// still try session/load once if the server suggested it (agy's
					// "retry, or load it with session/load"), or when method unsupported.
				}
				loadCtx, cancelLoad := context.WithTimeout(ctx, agyACPRPCTimeout)
				defer cancelLoad()
				var loadRes acpSessionResult
				loadErr := p.call(loadCtx, "session/load", params, &loadRes)
				return loadRes, loadErr
			}

			loadRes, loadErr := loadOnce(proc)
			if loadErr != nil && ctx.Err() == nil && !proc.isAlive() {
				// Process died before or mid-load; respawn once and retry.
				m.dropProcess(proc)
				proc, err = m.ensureProcessForThread(ctx, tKey, binPath, useSupervisedProc)
				if err != nil {
					if errors.Is(err, errACPUnsupported) {
						return res, errACPUnsupported
					}
					res.ErrMsg = err.Error()
					return res, nil
				}
				loadRes, loadErr = loadOnce(proc)
			}

			if loadErr == nil {
				sessionID = firstNonEmpty(loadRes.SessionID, spec.SessionID)
				configOpts = loadRes.ConfigOptions
				proc.mu.Lock()
				proc.loaded[sessionID] = true
				proc.lastUsed[sessionID] = time.Now()
				if len(configOpts) > 0 {
					proc.configOpts[sessionID] = configOpts
				}
				proc.mu.Unlock()
			} else if ctx.Err() != nil {
				res.Cancelled = true
				return res, nil
			} else if !isStaleSessionError(loadErr.Error()) && !strings.Contains(strings.ToLower(loadErr.Error()), "not found") && !strings.Contains(strings.ToLower(loadErr.Error()), "failed to read session") {
				// Transient timeout/auth/RPC failure: preserve the healthy native
				// session rather than silently discarding it into a cold session.
				res.ErrMsg = acpErrorText(m.agent, proc.stderr.String(), loadErr)
				return res, nil
			} else {
				// Stale or unknown sessionId: fall back to session/new
				// with prior-turns context so the customer never hits a dead-end error.
				sessionInvalidFallback = true
				if prior := spec.resolvePriorContext(); prior != "" {
					promptText, spec.Skills = spec.applyPriorContext(promptText, prior)
				}
			}
		}
	} else if spec.ForkSession {
		if proc.processPerSession && proc.canClose {
			proc.evictIdleSessions(ctx, max(0, m.warmIdleLimit()-1), spec.SessionID, true)
		}
		if isSafeSessionID(spec.SessionID) && proc.canFork {
			forkCtx, cancelFork := context.WithTimeout(ctx, agyACPRPCTimeout)
			var forkRes acpSessionResult
			forkErr := proc.call(forkCtx, "session/fork", map[string]any{
				"sessionId":  spec.SessionID,
				"cwd":        workDir,
				"mcpServers": acpRelayMCPServers(spec.RelayToken),
			}, &forkRes)
			cancelFork()
			if forkErr == nil && forkRes.SessionID != "" {
				sessionID = forkRes.SessionID
				configOpts = forkRes.ConfigOptions
				proc.mu.Lock()
				proc.loaded[sessionID] = true
				proc.lastUsed[sessionID] = time.Now()
				if len(configOpts) > 0 {
					proc.configOpts[sessionID] = configOpts
				}
				proc.mu.Unlock()
			} else if ctx.Err() != nil {
				res.Cancelled = true
				return res, nil
			}
		}
		if sessionID == "" {
			// Server does not implement native session/fork (or fork declined,
			// e.g. empty parent session): fall back to session/new with prior context.
			if prior := spec.resolvePriorContext(); prior != "" {
				promptText, spec.Skills = spec.applyPriorContext(promptText, prior)
			}
		}
	}

	if compacting && sessionID == "" {
		// The session is gone, or cannot be branched. A fresh one has nothing
		// to compact.
		res.ErrMsg = compactionErrorText(m.agent, "")
		res.SessionInvalid = sessionInvalidFallback
		return res, nil
	}
	createdFreshSession := false
	if sessionID == "" {
		if proc.processPerSession && proc.canClose {
			proc.evictIdleSessions(ctx, max(0, m.warmIdleLimit()-1), "", true)
		}
		newCtx, cancelNew := context.WithTimeout(ctx, agyACPRPCTimeout)
		var newRes acpSessionResult
		newErr := proc.call(newCtx, "session/new", map[string]any{
			"cwd":        workDir,
			"mcpServers": acpRelayMCPServers(spec.RelayToken),
		}, &newRes)
		cancelNew()
		if newErr != nil {
			if !proc.isAlive() {
				m.dropProcess(proc)
			}
			if ctx.Err() != nil {
				res.Cancelled = true
				return res, nil
			}
			res.ErrMsg = acpErrorText(m.agent, proc.stderr.String(), newErr)
			if sessionInvalidFallback {
				res.SessionInvalid = true
			}
			return res, nil
		}
		sessionID = newRes.SessionID
		createdFreshSession = true
		configOpts = newRes.ConfigOptions
		proc.mu.Lock()
		proc.loaded[sessionID] = true
		proc.lastUsed[sessionID] = time.Now()
		if len(configOpts) > 0 {
			proc.configOpts[sessionID] = configOpts
		}
		proc.mu.Unlock()
	}
	res.SessionID = sessionID
	spec.notifySessionID(sessionID)

	// 2. Apply model, effort/thought_level, and mode before starting the turn.
	setOpt := func(configID, value string) {
		if value == "" {
			return
		}
		if len(configOpts) > 0 && currentACPConfigValue(configOpts, configID) == value {
			return
		}
		if len(configOpts) > 0 && !hasACPConfigOption(configOpts, configID, value) {
			return
		}
		optCtx, cancelOpt := context.WithTimeout(ctx, agyACPRPCTimeout)
		var optRes acpSetConfigResult
		err := proc.call(optCtx, "session/set_config_option", map[string]any{
			"sessionId": sessionID,
			"configId":  configID,
			"value":     value,
		}, &optRes)
		cancelOpt()
		if err == nil && len(optRes.ConfigOptions) > 0 {
			configOpts = optRes.ConfigOptions
			proc.mu.Lock()
			proc.configOpts[sessionID] = configOpts
			proc.mu.Unlock()
		}
	}

	switch {
	case resume != nil: // set before the message went
	case m.agent == AgentGemini:
		if model := strings.TrimSpace(spec.Model); model != "" {
			mCtx, cancelM := context.WithTimeout(ctx, agyACPRPCTimeout)
			_ = proc.call(mCtx, "session/set_model", map[string]any{
				"sessionId": sessionID,
				"modelId":   model,
			}, nil)
			cancelM()
		}
		modeCtx, cancelMode := context.WithTimeout(ctx, agyACPRPCTimeout)
		_ = proc.call(modeCtx, "session/set_mode", map[string]any{
			"sessionId": sessionID,
			"modeId":    resolveGeminiACPMode(spec.AccessMode),
		}, nil)
		cancelMode()

	case m.agent == AgentOpenCode:
		if proc.gate.set(spec.AccessMode) != nil || (spec.AccessMode != AccessFull && !proc.gate.waitReady(ctx, m.gateWait)) {
			if ctx.Err() != nil {
				res.Cancelled = true
				return res, nil
			}
			res.ErrMsg = errCannotAsk
			return res, nil
		}
		setOpt("model", strings.TrimSpace(spec.Model))
		if eff := normalizeEffort(spec.Effort); eff != "" {
			setOpt("effort", string(eff))
		}
		modeCtx, cancelMode := context.WithTimeout(ctx, agyACPRPCTimeout)
		_ = proc.call(modeCtx, "session/set_mode", map[string]any{
			"sessionId": sessionID,
			"modeId":    resolveOpenCodeACPMode(spec.AccessMode),
		}, nil)
		cancelMode()

	default:
		acpModel, acpThought, acpMode := resolveAgyACPConfig(spec.Model, spec.Effort, spec.AccessMode)
		setOpt("model", acpModel)
		setOpt("thought_level", acpThought)
		setOpt("mode", acpMode)
	}

	// 3. Attach live turn sink ONLY after session/load & config setup finish so
	//    replayed historical turns are never duplicated into the current turn.
	var hydrator *agyTranscriptHydrator
	subagentStartOffset := 0
	if m.agent == AgentAgy {
		hydrator = newAgyTranscriptHydrator(spec.HomeDir)
		hydrator.setConversation(sessionID)
		// Seek to EOF in O(1) instead of re-reading multi-megabyte prior turns
		// into memory on every resumed turn.
		hydrator.fastForwardToEOF()
		hydrator.lastExecutedModel = ""
		subagentStartOffset = len(hydrator.subagentConvIDs)
	}

	spec.run.uses(proc.io)
	proc.keepPin()
	sink := &acpTurnSink{
		ctx:                 ctx,
		procName:            proc.io.name(),
		mgr:                 m,
		runner:              m.runner,
		machine:             machine,
		threadID:            threadID,
		turnID:              turnID,
		workDir:             workDir,
		homeDir:             spec.HomeDir,
		access:              spec.AccessMode,
		compacting:          compacting,
		stepsByID:           make(map[string]ToolStep),
		stepTurnID:          make(map[string]string),
		hydrator:            hydrator,
		subagentStartOffset: subagentStartOffset,
		subagentOrdinal:     make(map[string]int),
	}

	attach := func() {
		proc.mu.Lock()
		proc.sinks[sessionID] = sink
		proc.mu.Unlock()
	}
	if resume == nil { // else where the turn begins in the journal
		attach()
	}
	if m.runner != nil {
		m.runner.setActiveModeHook(machine, threadID, turnID, func(next AccessMode) {
			m.applyModeLive(proc, machine, threadID, sessionID, next)
		})
		// A switch made while the session was opening had no hook to call.
		if live := m.runner.currentAccessMode(machine, threadID, spec.AccessMode); resume == nil && live != spec.AccessMode {
			m.applyModeLive(proc, machine, threadID, sessionID, live)
		}
	}
	defer func() {
		if m.runner != nil {
			m.runner.setActiveModeHook(machine, threadID, sink.currentTurnID(), nil)
			m.runner.setActiveLiveInjector(machine, threadID, sink.currentTurnID(), nil)
		}
		proc.mu.Lock()
		if proc.sinks[sessionID] == sink {
			delete(proc.sinks, sessionID)
		}
		if proc.loaded[sessionID] {
			proc.lastUsed[sessionID] = time.Now()
		}
		proc.mu.Unlock()
		if proc.processPerSession && proc.canClose {
			proc.evictIdleSessions(context.Background(), m.warmIdleLimit(), "", false)
		}
	}()

	// 4. Send session/prompt; support non-destructive live prompt injection on
	//    agy ACP (which resolves the waiting prompt cleanly without cancelling
	//    running background subagents) and cancel via session/cancel on ctx.Done().
	if (spec.InlineSurfaceHint || createdFreshSession) && !compacting && spec.SurfaceHint != "" && !strings.HasPrefix(strings.TrimSpace(spec.RawPrompt), "/") {
		if injected, ok := prependInlineSurfaceHint(promptText, spec.SurfaceHint); ok {
			promptText = injected
			res.SurfaceHintSent = true
		}
	}
	type acpPromptOutcome struct {
		gen int
		res acpPromptResult
		err error
	}
	if m.agent == AgentOpenCode && resume == nil && !compacting {
		if msg, cancelled := m.holdCommandShell(sink, workDir, promptText); cancelled || msg != "" {
			res.Cancelled, res.ErrMsg = cancelled, msg
			return res, nil
		}
	}
	promptBlocks := buildACPPromptBlocks(promptText, spec.Mentions, spec.Attachments)
	promptResultCh := make(chan acpPromptOutcome, 8)
	var promptRes acpPromptResult
	var promptErr error

	// Use a detached context for the RPC call itself so when ctx cancels we can
	// send session/cancel and briefly await the server's clean "cancelled" ack
	// without leaving the session mid-flight for the next steer turn.
	rpcCtx, cancelRPC := context.WithCancel(context.Background())
	defer cancelRPC()

	var promptMu sync.Mutex
	promptGen := 1
	promptClosed := false
	launchPrompt := func(gen int, blocks []map[string]any, note *heldNote) {
		go func() {
			var pr acpPromptResult
			perr := proc.callNoted(rpcCtx, "session/prompt", map[string]any{
				"sessionId": sessionID,
				"prompt":    blocks,
			}, &pr, note, spec.run.sent)
			promptResultCh <- acpPromptOutcome{gen: gen, res: pr, err: perr}
		}()
	}

	if m.runner != nil && m.agent == AgentAgy && !compacting {
		m.runner.setActiveLiveInjector(machine, threadID, turnID, func(in liveMessageInput) error {
			promptMu.Lock()
			if promptClosed || !proc.isAlive() {
				promptMu.Unlock()
				return errors.New("agy acp prompt already closed")
			}
			promptGen++
			nextGen := promptGen
			promptMu.Unlock()

			sink.switchTurn(in.TurnID)
			blocks := buildACPPromptBlocks(in.Text, in.Mentions, in.Attachments)
			launchPrompt(nextGen, blocks, spec.run.steerNote(in.TurnID, sessionID, 0))
			return nil
		})
	} else if m.runner != nil && m.agent == AgentOpenCode && proc.canSteer && !compacting {
		// OpenCode v2.4+ native mid-turn steering (`_session/steering`): injects
		// into the currently running session/prompt turn at the next step boundary
		// without aborting tools. Switch sink.turnID BEFORE the RPC so immediate
		// post-steer chunks on stdout land on in.TurnID with zero scheduling race,
		// and revert to prevTurnID if steering is declined ("promptRequired") or
		// fails so runner.go rolls back cleanly to normal dispatch (I-2649).
		m.runner.setActiveLiveInjector(machine, threadID, turnID, func(in liveMessageInput) error {
			promptMu.Lock()
			closed := promptClosed || !proc.isAlive()
			promptMu.Unlock()
			if closed {
				return errors.New("opencode acp prompt already closed")
			}
			blocks := buildACPPromptBlocks(in.Text, in.Mentions, in.Attachments)
			prevTurnID := sink.switchTurn(in.TurnID)
			steerCtx, cancelSteer := context.WithTimeout(rpcCtx, 10*time.Second)
			defer cancelSteer()
			var steerRes struct {
				Outcome string `json:"outcome"`
				Reason  string `json:"reason"`
			}
			if err := proc.callNoted(steerCtx, "_session/steering", map[string]any{
				"sessionId": sessionID,
				"prompt":    blocks,
			}, &steerRes, spec.run.steerNote(in.TurnID, sessionID, 0), nil); err != nil {
				sink.switchTurn(prevTurnID)
				return err
			}
			if steerRes.Outcome != "injected" {
				sink.switchTurn(prevTurnID)
				return fmt.Errorf("opencode steering declined: %s (%s)", steerRes.Outcome, steerRes.Reason)
			}
			return nil
		})
	}

	if resume != nil {
		awaitRPCAnswer := func(gen int, rpcID int64) {
			if rpcID <= 0 {
				promptResultCh <- acpPromptOutcome{gen: gen, err: errAgentGone}
				return
			}
			answer := make(chan acpRPCMessage, 1)
			proc.mu.Lock()
			proc.pending[strconv.FormatInt(rpcID, 10)] = answer
			proc.mu.Unlock()
			go func() {
				out := acpPromptOutcome{gen: gen}
				select {
				case msg, ok := <-answer:
					if !ok {
						out.err = errAgentGone
					} else if msg.Error != nil {
						out.err = msg.Error
					} else {
						_ = json.Unmarshal(msg.Result, &out.res)
					}
				case <-rpcCtx.Done():
					return
				}
				promptResultCh <- out
			}()
		}
		resume.await(heldHooks{
			start: func() {
				attach()
				awaitRPCAnswer(1, resume.note.RPC)
			},
			steer: func(n *heldNote) {
				if m.agent == AgentAgy && n.RPC > 0 {
					promptMu.Lock()
					promptGen++
					nextGen := promptGen
					promptMu.Unlock()
					awaitRPCAnswer(nextGen, n.RPC)
				}
				sink.switchTurn(n.Turn)
			},
			mode: func(mode AccessMode) { m.applyModeLive(proc, machine, threadID, sessionID, mode) },
		})
	} else {
		note := spec.run.note(sessionID, 0)
		if note != nil {
			note.Hint = res.SurfaceHintSent
		}
		launchPrompt(1, promptBlocks, note)
	}

	bgTicker := time.NewTicker(600 * time.Millisecond)
	defer bgTicker.Stop()

promptLoop:
	for {
		select {
		case out := <-promptResultCh:
			promptMu.Lock()
			curGen := promptGen
			if out.gen == curGen {
				promptClosed = true
			}
			promptMu.Unlock()
			if out.gen < curGen {
				// Earlier prompt resolved cleanly after a live follow-up prompt took over.
				continue
			}
			promptRes = out.res
			promptErr = out.err
			break promptLoop
		case <-bgTicker.C:
			sink.tickBackgroundWait()
		case <-ctx.Done():
			promptMu.Lock()
			promptClosed = true
			targetGen := promptGen
			promptMu.Unlock()
			// Detach sink immediately so no late chunks leak into the stopped turn.
			proc.mu.Lock()
			if proc.sinks[sessionID] == sink {
				delete(proc.sinks, sessionID)
			}
			proc.mu.Unlock()
			_ = proc.notify("session/cancel", map[string]any{"sessionId": sessionID})
			cancelDeadline := time.NewTimer(5 * time.Second)
		waitCancelAck:
			for {
				select {
				case out := <-promptResultCh:
					if out.gen >= targetGen {
						break waitCancelAck
					}
				case <-cancelDeadline.C:
					cancelRPC()
					// Server did not acknowledge cancel in time: evict the session from
					// loaded state (and send session/close if supported) so the next
					// turn reloads cleanly instead of colliding with an in-flight RPC.
					proc.evictSession(sessionID)
					break waitCancelAck
				}
			}
			cancelDeadline.Stop()
			res.Cancelled = true
			return res, nil
		}
	}

	if m.runner != nil {
		m.runner.setActiveLiveInjector(machine, threadID, sink.currentTurnID(), nil)
		m.runner.setActiveBackgroundWork(machine, threadID, sink.currentTurnID(), false, 0)
	}
	sink.closeActiveThink()

	// Final companion transcript.jsonl pass for routed Orchestrator model + subagent replies (agy only).
	if hydrator != nil {
		sink.noteTranscriptCompactions()
		if compacting && promptErr == nil && promptRes.StopReason != "cancelled" {
			sink.awaitTranscriptCompaction(2 * time.Second)
		}
		if hydrator.lastExecutedModel != "" {
			res.ExecutedModel = hydrator.lastExecutedModel
		}
	}
	type finalEmit struct {
		turnID string
		step   ToolStep
	}
	var finalHydrated []finalEmit
	sink.mu.Lock()
	if hydrator != nil {
		for k, st := range sink.stepsByID {
			if st.Kind == "subagent" {
				if st.SubagentID == "" {
					if ord, ok := sink.subagentOrdinal[k]; ok {
						idx := sink.subagentStartOffset + ord
						if idx < len(hydrator.subagentConvIDs) {
							st.SubagentID = hydrator.subagentConvIDs[idx]
						}
					}
				}
				if hydrator.hydrateSubagentStep(&st, workDir, spec.HomeDir) {
					sink.stepsByID[k] = st
					finalHydrated = append(finalHydrated, finalEmit{turnID: sink.stepOwnerTurnLocked(k), step: st})
				}
			}
		}
	}
	res.ContextTokens = sink.contextTokens
	stepsSnapshot := sink.stepsByID
	stepTurnSnapshot := make(map[string]string, len(sink.stepTurnID))
	for k, v := range sink.stepTurnID {
		stepTurnSnapshot[k] = v
	}
	finalTurnID := sink.turnID
	compactDone, compactErr, compactLimit := sink.compactDone, sink.compactErr, sink.compactLimit
	heldError := sink.heldError
	sink.heldError = ""
	failure := heldError
	if !sink.compactAnswered {
		failure = firstNonEmpty(heldError, sink.compactReply)
	}
	sink.mu.Unlock()
	if promptErr == nil && hydrator != nil {
		if res.Limit = agyUsageLimit(failure); res.Limit != nil {
			res.ErrMsg, heldError = agyErrorSentence(failure), ""
		}
	}
	if heldError != "" {
		m.runner.emitDelta(machine, threadID, finalTurnID, heldError)
	}
	for _, fh := range finalHydrated {
		m.runner.emitStep(machine, threadID, fh.turnID, fh.step)
	}

	if promptErr != nil {
		if !proc.isAlive() {
			m.dropProcess(proc)
		}
		if ctx.Err() != nil {
			res.Cancelled = true
			return res, nil
		}
		res.ErrMsg = acpErrorText(m.agent, proc.stderr.String(), promptErr)
		res.Limit = acpUsageLimit(m.agent, promptErr)
		if isStaleSessionError(res.ErrMsg) || isStaleSessionError(promptErr.Error()) {
			proc.evictSession(sessionID)
			res.SessionInvalid = true
		}
		var rpcErr *acpRPCError
		if compactErr != "" && (compacting || (errors.As(promptErr, &rpcErr) && strings.Contains(string(rpcErr.Data), "compaction.failed"))) {
			res.ErrMsg = compactErr
		}
	} else {
		if promptRes.StopReason == "cancelled" && ctx.Err() != nil {
			res.Cancelled = true
			return res, nil
		}
		// Otherwise the agent stopped by itself, as OpenCode does when a person
		// denies a tool. The runner finishes that turn like any other.
		// A failed /compact ends the turn as cleanly as one that worked, and
		// so does an answer to it.
		if compacting && !compactDone {
			res.ErrMsg = firstNonEmpty(compactErr, compactionErrorText(m.agent, ""))
			if res.Limit == nil {
				res.Limit = compactLimit
			}
		}
		if u := promptRes.Usage; u != nil {
			if res.ContextTokens == 0 && !compacting && !compactDone {
				res.ContextTokens = u.InputTokens
				if m.agent != AgentGemini { // gemini's inputTokens holds the cached part
					res.ContextTokens += u.CachedReadTokens + u.CachedWriteTokens
				}
			}
			res.OutputTokens = u.OutputTokens
			if m.agent != AgentAgy { // agy's outputTokens holds the thinking
				res.OutputTokens += u.ThoughtTokens
			}
		}
	}

	finalizeRunningStepsByTurn(m.runner, machine, threadID, finalTurnID, stepsSnapshot, stepTurnSnapshot, res.ErrMsg != "")
	return res, nil
}
