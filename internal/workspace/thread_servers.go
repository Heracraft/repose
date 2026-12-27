package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	// serverSliceName is the dedicated user systemd slice for agent-started dev
	// servers, completely separate from repose-workspace.service and
	// repose-agents.slice (DECISIONS I-2755).
	serverSliceName = "repose-services.slice"

	// serverScopePrefix prefixes every per-thread transient server scope:
	// repose-srv-<encodedThreadID>-<rootPID>.scope.
	serverScopePrefix = "repose-srv-"

	// serverOOMScoreAdj places dev servers ahead of builds/tests (0) and
	// agents/Workspace/tmux (-800) so the kernel reclaims servers first under
	// real memory pressure without idle timers (I-200, I-2755).
	serverOOMScoreAdj = 300

	// serverScopeTimeoutStopUSec caps shutdown wait at 10 s so a server that
	// ignores SIGTERM never stalls machine shutdown for systemd's 90 s default.
	serverScopeTimeoutStopUSec = 10_000_000
)

var (
	ssUnixPeerRe = regexp.MustCompile(`\*\s+(\d+)\s+\*\s+(\d+)\s+users:\(\((.+?)\)\)`)
	ssUsersPIDRe = regexp.MustCompile(`pid=(\d+)`)
)

// serverScopeController abstracts systemd --user scope operations so unit tests
// and non-systemd hosts (e.g. macOS Desktop local mode) work without D-Bus.
type serverScopeController interface {
	Available() bool
	MovePIDsToScope(ctx context.Context, scopeName string, pids []int) error
	StopScope(ctx context.Context, scopeName string) error
	ListScopesForPrefix(ctx context.Context, prefix string) ([]string, error)
}

type systemdServerScopeController struct{}

func systemdUserEnv() []string {
	env := os.Environ()
	uid := strconv.Itoa(os.Getuid())
	rt := "/run/user/" + uid
	if !hasEnv(env, "XDG_RUNTIME_DIR") {
		env = append(env, "XDG_RUNTIME_DIR="+rt)
	}
	if !hasEnv(env, "DBUS_SESSION_BUS_ADDRESS") {
		env = append(env, "DBUS_SESSION_BUS_ADDRESS=unix:path="+rt+"/bus")
	}
	return env
}

func (systemdServerScopeController) Available() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	busPath := fmt.Sprintf("/run/user/%d/bus", os.Getuid())
	if _, err := os.Stat(busPath); err != nil {
		return false
	}
	if _, err := exec.LookPath("busctl"); err != nil {
		return false
	}
	if _, err := exec.LookPath("systemctl"); err != nil {
		return false
	}
	return true
}

func (systemdServerScopeController) MovePIDsToScope(ctx context.Context, scopeName string, pids []int) error {
	if len(pids) == 0 {
		return nil
	}
	callCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	// StartTransientUnit(name, mode, properties, aux)
	// Properties: PIDs (au), Slice (s), OOMPolicy (s), CollectMode (s),
	// TimeoutStopUSec (t), Description (s).
	args := []string{
		"--user", "call",
		"org.freedesktop.systemd1",
		"/org/freedesktop/systemd1",
		"org.freedesktop.systemd1.Manager",
		"StartTransientUnit",
		"ssa(sv)a(sa(sv))",
		scopeName,
		"fail",
		"6",
		"PIDs", "au", strconv.Itoa(len(pids)),
	}
	for _, pid := range pids {
		args = append(args, strconv.Itoa(pid))
	}
	args = append(args,
		"Slice", "s", serverSliceName,
		"OOMPolicy", "s", "continue",
		"CollectMode", "s", "inactive-or-failed",
		"TimeoutStopUSec", "t", strconv.FormatUint(serverScopeTimeoutStopUSec, 10),
		"Description", "s", "repose server",
		"0",
	)
	cmd := exec.CommandContext(callCtx, "busctl", args...)
	cmd.Env = systemdUserEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		// Unit may already exist if a concurrent scan evacuated the same root.
		if strings.Contains(string(out), "UnitExists") || strings.Contains(string(out), "already exists") {
			return nil
		}
		return fmt.Errorf("StartTransientUnit %s: %w (%s)", scopeName, err, strings.TrimSpace(string(out)))
	}

	// StartTransientUnit queues an async systemd job; wait briefly until the
	// first live PID appears in repose-services.slice so callers about to kill
	// the agent process see the updated cgroup immediately.
	deadline := time.Now().Add(800 * time.Millisecond)
	for time.Now().Before(deadline) {
		if pidInServerScope(pids[0], scopeName) || !pidAlive(pids[0]) {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return nil
}

func (systemdServerScopeController) StopScope(ctx context.Context, scopeName string) error {
	stopCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	cmd := exec.CommandContext(stopCtx, "systemctl", "--user", "stop", scopeName)
	cmd.Env = systemdUserEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if strings.Contains(msg, "not loaded") || strings.Contains(msg, "not found") {
			return nil
		}
		return fmt.Errorf("systemctl --user stop %s: %w (%s)", scopeName, err, msg)
	}
	return nil
}

func (systemdServerScopeController) ListScopesForPrefix(ctx context.Context, prefix string) ([]string, error) {
	listCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(listCtx, "systemctl", "--user", "list-units",
		"--type=scope", "--all", "--plain", "--no-legend", "--no-pager", prefix+"*.scope")
	cmd.Env = systemdUserEnv()
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var scopes []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		unit := fields[0]
		if strings.HasPrefix(unit, prefix) && strings.HasSuffix(unit, ".scope") {
			scopes = append(scopes, unit)
		}
	}
	return scopes, nil
}

type noopServerScopeController struct{}

func (noopServerScopeController) Available() bool                                       { return false }
func (noopServerScopeController) MovePIDsToScope(context.Context, string, []int) error  { return nil }
func (noopServerScopeController) StopScope(context.Context, string) error               { return nil }
func (noopServerScopeController) ListScopesForPrefix(context.Context, string) ([]string, error) {
	return nil, nil
}

// encodeThreadScopeToken encodes threadID into a reversible, systemd-safe
// alphanumeric+underscore token containing no hyphens so `<token>-<pid>` parses
// unambiguously.
func encodeThreadScopeToken(threadID string) string {
	var b strings.Builder
	b.Grow(len(threadID) + 8)
	for i := 0; i < len(threadID); i++ {
		c := threadID[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "_%02x", c)
		}
	}
	return b.String()
}

func decodeThreadScopeToken(tok string) (string, bool) {
	if tok == "" {
		return "", false
	}
	var b strings.Builder
	b.Grow(len(tok))
	for i := 0; i < len(tok); i++ {
		if tok[i] == '_' {
			if i+2 >= len(tok) {
				return "", false
			}
			v, err := strconv.ParseUint(tok[i+1:i+3], 16, 8)
			if err != nil {
				return "", false
			}
			b.WriteByte(byte(v))
			i += 2
			continue
		}
		b.WriteByte(tok[i])
	}
	return b.String(), true
}

func serverScopePrefixForThread(threadID string) string {
	return serverScopePrefix + encodeThreadScopeToken(threadID) + "-"
}

func serverScopeNameForThread(threadID string, rootPID int) string {
	return fmt.Sprintf("%s%d.scope", serverScopePrefixForThread(threadID), rootPID)
}

func parseServerScopeName(scope string) (threadID string, rootPID int, ok bool) {
	if !strings.HasPrefix(scope, serverScopePrefix) || !strings.HasSuffix(scope, ".scope") {
		return "", 0, false
	}
	body := strings.TrimSuffix(strings.TrimPrefix(scope, serverScopePrefix), ".scope")
	dash := strings.LastIndexByte(body, '-')
	if dash <= 0 || dash+1 >= len(body) {
		return "", 0, false
	}
	pid, err := strconv.Atoi(body[dash+1:])
	if err != nil || pid <= 0 {
		return "", 0, false
	}
	tid, ok := decodeThreadScopeToken(body[:dash])
	if !ok || tid == "" {
		return "", 0, false
	}
	return tid, pid, true
}

func extractUnitFromCgroup(cgroup string) string {
	for _, line := range strings.Split(cgroup, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// cgroup v2 line looks like: 0::/user.slice/.../repose-srv-xxx-123.scope
		idx := strings.LastIndexByte(line, '/')
		if idx >= 0 && idx+1 < len(line) {
			return line[idx+1:]
		}
	}
	return ""
}

func readProcCgroupUnit(pid int) string {
	if pid <= 0 || runtime.GOOS != "linux" {
		return ""
	}
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		return ""
	}
	return extractUnitFromCgroup(string(b))
}

func readProcCgroupRaw(pid int) string {
	if pid <= 0 || runtime.GOOS != "linux" {
		return ""
	}
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func pidInServerScope(pid int, scopeName string) bool {
	raw := readProcCgroupRaw(pid)
	return strings.Contains(raw, "/"+serverSliceName+"/"+scopeName)
}

func pidAlive(pid int) bool {
	if pid <= 1 {
		return false
	}
	return syscall.Kill(pid, 0) == nil
}

type scopeTurnHint struct {
	threadID string
	workDir  string
	at       time.Time
}

type trackedThreadServer struct {
	threadID  string
	rootPID   int
	startTick string
	pgid      int
	scope     string
	pids      map[int]string // pid -> startTick
}

type procSnapshotEntry struct {
	pid       int
	ppid      int
	pgid      int
	sid       int
	startTick string
	comm      string
	cgroup    string
	unit      string
	oomAdj    int
	hasOOMAdj bool
	cwd       string
}

// threadServerManager owns zero-token live evacuation of agent-started dev
// servers into per-thread systemd user scopes under repose-services.slice,
// FD-tether detection for idle agent reaping, and Done/Delete cleanup
// (DECISIONS I-2755).
type threadServerManager struct {
	runner *ThreadRunner
	ctrl   serverScopeController

	mu           sync.Mutex
	turnHints    map[string]scopeTurnHint         // agentScope -> most recent turn
	turnHintPIDs map[int]scopeTurnHint            // agentPID -> most recent turn
	shellOwners  map[int]string                   // !cmd root PID -> threadID
	tracked      map[string][]*trackedThreadServer // threadID -> servers (also used on non-systemd hosts)
	evacuated    map[int]string                   // pid -> startTick
	evacPGIDs    map[int]map[int]string           // pgid -> pid -> startTick
}

func newThreadServerManager(r *ThreadRunner) *threadServerManager {
	var ctrl serverScopeController = noopServerScopeController{}
	if !testing.Testing() {
		sysCtrl := systemdServerScopeController{}
		if sysCtrl.Available() {
			ctrl = sysCtrl
		}
	}
	return &threadServerManager{
		runner:       r,
		ctrl:         ctrl,
		turnHints:    make(map[string]scopeTurnHint),
		turnHintPIDs: make(map[int]scopeTurnHint),
		shellOwners:  make(map[int]string),
		tracked:      make(map[string][]*trackedThreadServer),
		evacuated:    make(map[int]string),
		evacPGIDs:    make(map[int]map[int]string),
	}
}

// RecordTurnHint remembers which thread most recently ran inside an agent
// process/scope so servers that finish binding a couple seconds after turn end
// still attribute to that thread.
func (m *threadServerManager) RecordTurnHint(agentPID int, threadID, workDir string) {
	if m == nil || agentPID <= 1 || threadID == "" {
		return
	}
	hint := scopeTurnHint{
		threadID: threadID,
		workDir:  canonicalRepoPath(workDir),
		at:       time.Now(),
	}
	unit := readProcCgroupUnit(agentPID)
	now := hint.at
	m.mu.Lock()
	if len(m.turnHintPIDs) > 128 {
		for pid, h := range m.turnHintPIDs {
			if now.Sub(h.at) > 24*time.Hour || !pidAlive(pid) {
				delete(m.turnHintPIDs, pid)
			}
		}
	}
	if len(m.turnHints) > 128 {
		for scope, h := range m.turnHints {
			if now.Sub(h.at) > 24*time.Hour {
				delete(m.turnHints, scope)
			}
		}
	}
	m.turnHintPIDs[agentPID] = hint
	if strings.HasPrefix(unit, "repose-agent-") && strings.HasSuffix(unit, ".scope") {
		m.turnHints[unit] = hint
	}
	m.mu.Unlock()
}

// RecordShellOwner associates an inline `!cmd` child PID with its thread.
func (m *threadServerManager) RecordShellOwner(pid int, threadID string) {
	if m == nil || pid <= 1 || threadID == "" {
		return
	}
	m.mu.Lock()
	m.shellOwners[pid] = threadID
	m.mu.Unlock()
}

func (m *threadServerManager) ForgetShellOwner(pid int) {
	if m == nil || pid <= 1 {
		return
	}
	m.mu.Lock()
	delete(m.shellOwners, pid)
	m.mu.Unlock()
}

// LookupPortOwner resolves the owning threadID and systemd scope for a
// listening PID, checking both its cgroup unit name (survives daemon restarts)
// and in-memory tracked state.
func (m *threadServerManager) LookupPortOwner(pid int) (threadID, scope string) {
	if m == nil || pid <= 1 {
		return "", ""
	}
	unit := readProcCgroupUnit(pid)
	if tid, _, ok := parseServerScopeName(unit); ok {
		return tid, unit
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for tid, list := range m.tracked {
		for _, srv := range list {
			if st, ok := srv.pids[pid]; ok && sameProcessStart(pid, st) {
				return tid, srv.scope
			}
		}
	}
	return "", ""
}

// EvacuateForTurn scans listening ports belonging to agentPID's scope/tree and
// evacuates any newly started dev servers into repose-srv-<threadID>-<root>.scope.
func (m *threadServerManager) EvacuateForTurn(ctx context.Context, threadID string, agentPID int, workDir string) int {
	if m == nil || threadID == "" || agentPID <= 1 {
		return 0
	}
	m.RecordTurnHint(agentPID, threadID, workDir)
	return m.evacuate(ctx, agentPID, threadID, workDir)
}

// EvacuateForAgent evacuates any listening dev servers still inside agentPID's
// scope/tree right before an idle reap or shutdown.
func (m *threadServerManager) EvacuateForAgent(ctx context.Context, agentPID int, fallbackThreadID string) int {
	if m == nil || agentPID <= 1 {
		return 0
	}
	return m.evacuate(ctx, agentPID, fallbackThreadID, "")
}

// EvacuateAll scans all local user-facing listening ports and evacuates any
// server still trapped inside a Workspace agent scope or inline shell.
func (m *threadServerManager) EvacuateAll(ctx context.Context) int {
	if m == nil {
		return 0
	}
	return m.evacuate(ctx, 0, "", "")
}

func (m *threadServerManager) evacuate(ctx context.Context, filterAgentPID int, hintThreadID, hintWorkDir string) int {
	if runtime.GOOS != "linux" {
		return 0
	}
	listeners := scanUserListeningPIDs(ctx, m.runner)
	if len(listeners) == 0 {
		return 0
	}
	procs := snapshotUserProcs()
	if len(procs) == 0 {
		return 0
	}

	var filterUnit string
	if filterAgentPID > 1 {
		if p, ok := procs[filterAgentPID]; ok {
			filterUnit = p.unit
		}
	}

	myUnit := readProcCgroupUnit(os.Getpid())
	agentPIDSet := m.collectKnownAgentPIDs(procs)
	evacuatedRoots := make(map[int]bool)
	count := 0

	for _, l := range listeners {
		p, ok := procs[l.pid]
		if !ok {
			continue
		}
		// Already in repose-services.slice: ensure OOM score is raised and record it.
		if tid, rootPID, inSrv := parseServerScopeName(p.unit); inSrv {
			raiseOOMScoreAdj(p.pid, serverOOMScoreAdj)
			m.recordTracked(tid, rootPID, p.unit, []int{p.pid}, procs)
			continue
		}

		// Only evacuate servers inside a dedicated Workspace agent scope (never
		// the daemon's own unit unless matched via explicit agent/shell tree),
		// a filtered agent tree (for noScope tests), or a tracked Workspace !cmd
		// shell tree.
		inAgentScope := p.unit != "" && p.unit != myUnit &&
			strings.HasPrefix(p.unit, "repose-agent-") && strings.HasSuffix(p.unit, ".scope")
		inFilterTree := filterAgentPID > 1 && (p.pgid == filterAgentPID || isDescendantOf(p.pid, filterAgentPID, procs) ||
			(filterUnit != "" && filterUnit != myUnit && p.unit == filterUnit))
		shellTID := m.shellOwnerForPID(p.pid, procs)

		if filterAgentPID > 1 && !inFilterTree {
			continue
		}
		if !inAgentScope && !inFilterTree && shellTID == "" {
			continue
		}

		// Never evacuate an agent process, holder, MCP server, or protected daemon.
		if isAgentInfraProc(p, agentPIDSet, procs) {
			continue
		}

		rootPID := findServerRootPID(p.pid, p.unit, agentPIDSet, procs)
		if rootPID <= 1 || evacuatedRoots[rootPID] {
			continue
		}
		if rp, ok := procs[rootPID]; !ok || isAgentInfraProc(rp, agentPIDSet, procs) {
			continue
		}

		threadID := shellTID
		if threadID == "" {
			threadID = m.resolveOwnerThread(p, filterAgentPID, hintThreadID, hintWorkDir, procs)
		}
		if threadID == "" {
			continue
		}

		subtree := collectServerSubtree(rootPID, p.unit, agentPIDSet, procs)
		if len(subtree) == 0 {
			continue
		}
		evacuatedRoots[rootPID] = true

		scopeName := ""
		if m.ctrl != nil && m.ctrl.Available() {
			scopeName = serverScopeNameForThread(threadID, rootPID)
			if err := m.ctrl.MovePIDsToScope(ctx, scopeName, subtree); err != nil {
				scopeName = ""
			}
		}
		for _, spid := range subtree {
			raiseOOMScoreAdj(spid, serverOOMScoreAdj)
		}
		m.recordTracked(threadID, rootPID, scopeName, subtree, procs)
		count++
	}
	return count
}

func (m *threadServerManager) recordTracked(threadID string, rootPID int, scope string, pids []int, procs map[int]*procSnapshotEntry) {
	m.mu.Lock()
	defer m.mu.Unlock()

	pidMap := make(map[int]string, len(pids))
	var rootStart string
	var rootPGID int
	if rp, ok := procs[rootPID]; ok {
		rootStart = rp.startTick
		rootPGID = rp.pgid
	} else {
		rootStart = processStart(rootPID)
	}
	for _, pid := range pids {
		st := ""
		pgid := 0
		if p, ok := procs[pid]; ok {
			st = p.startTick
			pgid = p.pgid
		} else {
			st = processStart(pid)
		}
		if st == "" {
			continue
		}
		pidMap[pid] = st
		m.evacuated[pid] = st
		if pgid > 1 {
			if m.evacPGIDs[pgid] == nil {
				m.evacPGIDs[pgid] = make(map[int]string)
			}
			m.evacPGIDs[pgid][pid] = st
		}
	}
	if len(pidMap) == 0 {
		return
	}
	list := m.tracked[threadID]
	for _, existing := range list {
		if existing.rootPID == rootPID && existing.startTick == rootStart {
			if scope != "" {
				existing.scope = scope
			}
			for pid, st := range pidMap {
				existing.pids[pid] = st
			}
			return
		}
	}
	m.tracked[threadID] = append(list, &trackedThreadServer{
		threadID:  threadID,
		rootPID:   rootPID,
		startTick: rootStart,
		pgid:      rootPGID,
		scope:     scope,
		pids:      pidMap,
	})
}

func (m *threadServerManager) shellOwnerForPID(pid int, procs map[int]*procSnapshotEntry) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.shellOwners) == 0 {
		return ""
	}
	if p := procs[pid]; p != nil && p.pgid > 1 {
		if tid, ok := m.shellOwners[p.pgid]; ok {
			return tid
		}
	}
	cur := pid
	for hops := 0; hops < 16 && cur > 1; hops++ {
		if tid, ok := m.shellOwners[cur]; ok {
			return tid
		}
		p := procs[cur]
		if p == nil || p.ppid <= 1 || p.ppid == cur {
			break
		}
		cur = p.ppid
	}
	return ""
}

func (m *threadServerManager) resolveOwnerThread(srvProc *procSnapshotEntry, filterAgentPID int, hintThreadID, hintWorkDir string, procs map[int]*procSnapshotEntry) string {
	// 1. Exact per-thread provider match (claude, opencode, pi).
	if m.runner != nil {
		if tid := m.runner.threadIDForAgentProcess(srvProc, procs); tid != "" {
			return tid
		}
	}
	// 2. Explicit turn hint passed by the caller (e.g., at turn end or pi exit).
	if hintThreadID != "" {
		if hintWorkDir == "" || srvProc.cwd == "" || pathWithinOrEqual(srvProc.cwd, hintWorkDir) {
			return hintThreadID
		}
	}
	// 3. Match against currently active turns (prefers matching cwd/worktree).
	if m.runner != nil {
		if tid := m.runner.activeTurnThreadForDir(srvProc.cwd); tid != "" {
			return tid
		}
	}
	// 4. Recorded turn hint for this agent scope or agent PID.
	m.mu.Lock()
	var bestHint scopeTurnHint
	if srvProc.unit != "" {
		if h, ok := m.turnHints[srvProc.unit]; ok {
			bestHint = h
		}
	}
	if bestHint.threadID == "" && filterAgentPID > 1 {
		if h, ok := m.turnHintPIDs[filterAgentPID]; ok {
			bestHint = h
		}
	}
	if bestHint.threadID == "" {
		// Walk ancestors to see if any ancestor PID has a turn hint.
		cur := srvProc.ppid
		for hops := 0; hops < 10 && cur > 1; hops++ {
			if h, ok := m.turnHintPIDs[cur]; ok {
				bestHint = h
				break
			}
			p := procs[cur]
			if p == nil || p.ppid <= 1 || p.ppid == cur {
				break
			}
			cur = p.ppid
		}
	}
	m.mu.Unlock()
	if bestHint.threadID != "" {
		return bestHint.threadID
	}
	return hintThreadID
}

// IsAgentTethered reports whether agentPID (or any non-evacuated child in its
// scope, such as an agy --worker) currently holds an open PTY master, pipe, or
// Unix socketpair peer connected to stdout/stderr/stdin of a live listening
// dev server. Killing a tethered agent would immediately kill the server via
// SIGHUP / EIO / EPIPE on its next log write (DECISIONS I-2755).
func (m *threadServerManager) IsAgentTethered(ctx context.Context, agentPID int) bool {
	if m == nil || agentPID <= 1 || runtime.GOOS != "linux" {
		return false
	}
	tethered := m.findTetheredAgentPIDs(ctx, []int{agentPID})
	return len(tethered[agentPID]) > 0
}

// TetheredAgyThreads returns thread IDs whose live listening dev servers are
// FD-tethered to any `--worker` child of agyFrontPID. Used to keep those
// specific sessions out of LRU eviction while still evicting untethered ones.
func (m *threadServerManager) TetheredAgyThreads(ctx context.Context, agyFrontPID int) map[string]bool {
	if m == nil || agyFrontPID <= 1 || runtime.GOOS != "linux" {
		return nil
	}
	tethered := m.findTetheredAgentPIDs(ctx, []int{agyFrontPID})
	tids := tethered[agyFrontPID]
	if len(tids) == 0 {
		return nil
	}
	return tids
}

// HasAnyTetheredAgent reports whether any currently tracked Workspace agent
// holds an open FD tether to a live listening dev server.
func (m *threadServerManager) HasAnyTetheredAgent(ctx context.Context) bool {
	if m == nil || m.runner == nil || runtime.GOOS != "linux" {
		return false
	}
	pids := m.runner.allManagedAgentPIDs()
	if len(pids) == 0 {
		return false
	}
	tethered := m.findTetheredAgentPIDs(ctx, pids)
	for _, set := range tethered {
		if len(set) > 0 {
			return true
		}
	}
	return false
}

// findTetheredAgentPIDs maps each queried agentPID to the set of owning thread
// IDs (or "*" if unattributed) of live listening servers tethered to agentPID
// or its non-evacuated agent descendants (like agy --worker or gemini's 2nd
// node process).
func (m *threadServerManager) findTetheredAgentPIDs(ctx context.Context, agentPIDs []int) map[int]map[string]bool {
	result := make(map[int]map[string]bool)
	if len(agentPIDs) == 0 || runtime.GOOS != "linux" {
		return result
	}
	listeners := scanUserListeningPIDs(ctx, m.runner)
	if len(listeners) == 0 {
		return result
	}
	procs := snapshotUserProcs()

	// Collect FDs (0, 1, 2) of every live listening user server process.
	// Note: we inspect the LISTENING process itself (not an idle parent bash
	// wrapper whose child redirected stdout to a log file).
	ptsOwners := make(map[int][]string)    // pts index -> []threadID
	pipeOwners := make(map[string][]string) // "pipe:[inode]" -> []threadID
	sockInodes := make(map[string][]string) // socket inode digits -> []threadID

	myUnit := readProcCgroupUnit(os.Getpid())
	for _, l := range listeners {
		p, ok := procs[l.pid]
		if !ok {
			continue
		}
		// Only care about Workspace-originated servers (in repose-services.slice,
		// in a dedicated agent scope, or in our tracked map).
		tid, _ := m.LookupPortOwner(l.pid)
		inAgentScope := p.unit != "" && p.unit != myUnit &&
			strings.HasPrefix(p.unit, "repose-agent-") && strings.HasSuffix(p.unit, ".scope")
		if tid == "" && !inAgentScope {
			// Also check if direct descendant of any queried agentPID (noScope tests).
			desc := false
			for _, apid := range agentPIDs {
				if isDescendantOf(l.pid, apid, procs) {
					desc = true
					break
				}
			}
			if !desc {
				continue
			}
		}
		if tid == "" {
			tid = "*"
		}
		// If the thread is already settled/deleted, never hold an agent alive for it.
		if tid != "*" && m.runner != nil && m.runner.isThreadSettledOrDeleted(tid) {
			continue
		}

		for _, fd := range []string{"0", "1", "2"} {
			target, err := os.Readlink(fmt.Sprintf("/proc/%d/fd/%s", l.pid, fd))
			if err != nil || target == "" {
				continue
			}
			switch {
			case strings.HasPrefix(target, "/dev/pts/"):
				if idx, err := strconv.Atoi(strings.TrimPrefix(target, "/dev/pts/")); err == nil && idx >= 0 {
					ptsOwners[idx] = append(ptsOwners[idx], tid)
				}
			case strings.HasPrefix(target, "pipe:[") && strings.HasSuffix(target, "]"):
				pipeOwners[target] = append(pipeOwners[target], tid)
			case strings.HasPrefix(target, "socket:[") && strings.HasSuffix(target, "]"):
				ino := strings.TrimSuffix(strings.TrimPrefix(target, "socket:["), "]")
				sockInodes[ino] = append(sockInodes[ino], tid)
			}
		}
	}

	if len(ptsOwners) == 0 && len(pipeOwners) == 0 && len(sockInodes) == 0 {
		return result
	}

	// Resolve Unix socketpair peers once via `ss -xepn` if any server uses a socket stdout/stderr.
	sockPeerPIDs := make(map[int][]string) // peerPID -> []threadID
	if len(sockInodes) > 0 {
		resolveUnixSocketPeers(ctx, sockInodes, sockPeerPIDs)
	}

	addTether := func(agentPID int, tids []string) {
		if result[agentPID] == nil {
			result[agentPID] = make(map[string]bool)
		}
		for _, tid := range tids {
			result[agentPID][tid] = true
		}
	}

	for _, apid := range agentPIDs {
		if apid <= 1 || !pidAlive(apid) {
			continue
		}
		// Check apid itself and its non-evacuated agent descendants (e.g. agy --worker,
		// gemini's 2nd node process, opencode serve).
		checkPIDs := collectNonEvacuatedAgentMembers(apid, procs, m)
		for _, cpid := range checkPIDs {
			if tids, ok := sockPeerPIDs[cpid]; ok {
				addTether(apid, tids)
			}
			if len(ptsOwners) == 0 && len(pipeOwners) == 0 {
				continue
			}
			fdDir := fmt.Sprintf("/proc/%d/fd", cpid)
			entries, err := os.ReadDir(fdDir)
			if err != nil {
				continue
			}
			for _, e := range entries {
				target, err := os.Readlink(filepath.Join(fdDir, e.Name()))
				if err != nil {
					continue
				}
				if target == "/dev/ptmx" && len(ptsOwners) > 0 {
					if idx, ok := readFDInfoTTYIndex(cpid, e.Name()); ok {
						if tids, hit := ptsOwners[idx]; hit {
							addTether(apid, tids)
						}
					}
				} else if len(pipeOwners) > 0 && strings.HasPrefix(target, "pipe:[") {
					if tids, hit := pipeOwners[target]; hit {
						addTether(apid, tids)
					}
				}
			}
		}
	}

	return result
}

func resolveUnixSocketPeers(ctx context.Context, wantedInodes map[string][]string, peerPIDs map[int][]string) {
	ssCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ssCtx, "ss", "-xepn").Output()
	if err != nil {
		return
	}
	// Map local inode -> peer inode and local inode -> PIDs holding that socket.
	peerOf := make(map[string]string)
	pidsOf := make(map[string][]int)
	for _, line := range strings.Split(string(out), "\n") {
		m := ssUnixPeerRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		localIno, peerIno, users := m[1], m[2], m[3]
		peerOf[localIno] = peerIno
		for _, pm := range ssUsersPIDRe.FindAllStringSubmatch(users, -1) {
			if pid, err := strconv.Atoi(pm[1]); err == nil && pid > 1 {
				pidsOf[localIno] = append(pidsOf[localIno], pid)
			}
		}
	}
	for ino, tids := range wantedInodes {
		peerIno := peerOf[ino]
		if peerIno == "" {
			continue
		}
		for _, pid := range pidsOf[peerIno] {
			peerPIDs[pid] = append(peerPIDs[pid], tids...)
		}
	}
}

func readFDInfoTTYIndex(pid int, fdName string) (int, bool) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/fdinfo/%s", pid, fdName))
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if rest, ok := strings.CutPrefix(line, "tty-index:"); ok {
			if idx, err := strconv.Atoi(strings.TrimSpace(rest)); err == nil && idx >= 0 {
				return idx, true
			}
		}
	}
	return 0, false
}

// HasEvacuatedServerInPGID reports whether any live evacuated server shares
// pgid with an agent process about to be reaped.
func (m *threadServerManager) HasEvacuatedServerInPGID(pgid int) bool {
	if m == nil || pgid <= 1 {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for pid, st := range m.evacPGIDs[pgid] {
		if sameProcessStart(pid, st) {
			return true
		}
	}
	return false
}

// HasEvacuatedServerForThread reports whether threadID currently has at least
// one live evacuated dev server.
func (m *threadServerManager) HasEvacuatedServerForThread(ctx context.Context, threadID string) bool {
	if m == nil || threadID == "" {
		return false
	}
	if m.ctrl != nil && m.ctrl.Available() {
		if scopes, err := m.ctrl.ListScopesForPrefix(ctx, serverScopePrefixForThread(threadID)); err == nil && len(scopes) > 0 {
			return true
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, srv := range m.tracked[threadID] {
		for pid, st := range srv.pids {
			if sameProcessStart(pid, st) {
				return true
			}
		}
	}
	return false
}

// KillAgentPreservingServers terminates an idle agent process and its remaining
// non-evacuated children without sending signals to any evacuated dev server
// that may share the agent's process group. When immediateSIGKILL is true
// (used for idle Claude Code processes with evacuated servers so Claude's
// SIGTERM handler cannot tear down its run_in_background tasks), it sends
// SIGKILL directly to the idle agent PIDs.
func (m *threadServerManager) KillAgentPreservingServers(agentPID int, immediateSIGKILL bool) {
	if agentPID <= 1 {
		return
	}
	if runtime.GOOS != "linux" {
		sig := syscall.SIGTERM
		if immediateSIGKILL {
			sig = syscall.SIGKILL
		}
		_ = syscall.Kill(agentPID, sig)
		return
	}
	procs := snapshotUserProcs()
	targets := collectNonEvacuatedAgentMembers(agentPID, procs, m)
	if len(targets) == 0 {
		targets = []int{agentPID}
	}
	if immediateSIGKILL {
		for _, pid := range targets {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		return
	}
	for _, pid := range targets {
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
	deadline := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if !pidAlive(agentPID) {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	for _, pid := range targets {
		if pidAlive(pid) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

// StopThreadServers stops every dev server scope and tracked server owned by
// threadID (called when the user marks a thread Done or deletes it).
func (m *threadServerManager) StopThreadServers(ctx context.Context, threadID string) int {
	if m == nil || threadID == "" {
		return 0
	}
	stopped := 0
	seenScopes := make(map[string]bool)

	// 1. Stop all systemd scopes for this thread (source of truth even across
	// daemon restarts).
	if m.ctrl != nil && m.ctrl.Available() {
		prefix := serverScopePrefixForThread(threadID)
		if scopes, err := m.ctrl.ListScopesForPrefix(ctx, prefix); err == nil {
			for _, scope := range scopes {
				seenScopes[scope] = true
				if err := m.ctrl.StopScope(ctx, scope); err == nil {
					stopped++
				}
			}
		}
	}

	// 2. Stop any tracked servers (covers non-systemd hosts and freshly started
	// servers whose scope stop wasn't in the list above).
	m.mu.Lock()
	list := m.tracked[threadID]
	delete(m.tracked, threadID)
	m.mu.Unlock()

	for _, srv := range list {
		if srv.scope != "" && !seenScopes[srv.scope] && m.ctrl != nil && m.ctrl.Available() {
			seenScopes[srv.scope] = true
			if err := m.ctrl.StopScope(ctx, srv.scope); err == nil {
				stopped++
			}
			continue
		}
		if srv.scope == "" {
			if stopTrackedPIDs(srv.pids) {
				stopped++
			}
		}
	}

	// Clean stale entries from evacuated maps.
	m.pruneDeadEvacuated()
	return stopped
}

func stopTrackedPIDs(pids map[int]string) bool {
	var live []int
	for pid, st := range pids {
		if sameProcessStart(pid, st) {
			live = append(live, pid)
			_ = syscall.Kill(pid, syscall.SIGTERM)
		}
	}
	if len(live) == 0 {
		return false
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		anyAlive := false
		for _, pid := range live {
			if sameProcessStart(pid, pids[pid]) {
				anyAlive = true
				break
			}
		}
		if !anyAlive {
			return true
		}
		time.Sleep(40 * time.Millisecond)
	}
	for _, pid := range live {
		if sameProcessStart(pid, pids[pid]) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
	return true
}

// StopPort stops the user-owned dev server listening on port. Refuses platform
// ports, Workspace's own port, lent laptop ports (sshd-session), root-owned
// processes, and internal agent binaries.
func (s *Server) StopPort(ctx context.Context, port int) error {
	if s == nil {
		return errors.New("server unavailable")
	}
	if port < 1024 || port > 65535 || s.isExcludedPort(port) {
		return fmt.Errorf("port %d cannot be stopped", port)
	}
	ports := s.scanLocalPorts(ctx)
	var target *ListeningPort
	for i := range ports {
		if ports[i].Port == port {
			p := ports[i]
			target = &p
			break
		}
	}
	if target == nil || target.PID <= 1 {
		return fmt.Errorf("no stoppable server listening on port %d", port)
	}
	if isProtectedStopProcess(target.PID, target.Process) {
		return fmt.Errorf("process on port %d is protected", port)
	}

	// Prefer stopping the entire systemd server scope if evacuated.
	if s.runner != nil && s.runner.servers != nil {
		_, scope := s.runner.servers.LookupPortOwner(target.PID)
		if scope != "" && s.runner.servers.ctrl != nil && s.runner.servers.ctrl.Available() {
			if err := s.runner.servers.ctrl.StopScope(ctx, scope); err != nil {
				return err
			}
			s.runner.servers.pruneDeadEvacuated()
			s.portsCache.Forget(s.fleet.LocalSlug())
			s.TriggerPortsScan()
			return nil
		}
	}

	// Unmanaged user process (e.g. tmux or local mode): verify UID ownership and
	// start tick before signaling.
	st := processStart(target.PID)
	if !pidOwnedByCurrentUser(target.PID) {
		return fmt.Errorf("port %d is not owned by this user", port)
	}
	pids := map[int]string{target.PID: st}
	if runtime.GOOS == "linux" {
		procs := snapshotUserProcs()
		if p, ok := procs[target.PID]; ok {
			agentSet := map[int]bool{}
			if s.runner != nil && s.runner.servers != nil {
				agentSet = s.runner.servers.collectKnownAgentPIDs(procs)
			}
			if isAgentInfraProc(p, agentSet, procs) {
				return fmt.Errorf("process on port %d is protected", port)
			}
			for _, child := range collectServerSubtree(target.PID, p.unit, agentSet, procs) {
				if cp, ok := procs[child]; ok {
					pids[child] = cp.startTick
				}
			}
		}
	}
	stopTrackedPIDs(pids)
	s.portsCache.Forget(s.fleet.LocalSlug())
	s.TriggerPortsScan()
	return nil
}

func isProtectedStopProcess(pid int, procName string) bool {
	if pid <= 1 || pid == os.Getpid() {
		return true
	}
	lower := strings.ToLower(strings.TrimSpace(procName))
	switch lower {
	case "sshd", "sshd-session", "systemd", "guestd", "repose-workspace", "repose-hold", "repose-mcp", "tmux", "herdr":
		return true
	}
	for _, internal := range internalAgentProcs {
		if lower == internal || strings.HasPrefix(lower, internal+"-") || strings.HasPrefix(lower, internal+".") {
			return true
		}
	}
	return false
}

func pidOwnedByCurrentUser(pid int) bool {
	if runtime.GOOS != "linux" {
		return true
	}
	info, err := os.Stat(fmt.Sprintf("/proc/%d", pid))
	if err != nil {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	return int(st.Uid) == os.Getuid()
}

func (m *threadServerManager) pruneDeadEvacuated() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for pid, st := range m.evacuated {
		if !sameProcessStart(pid, st) {
			delete(m.evacuated, pid)
		}
	}
	for pgid, members := range m.evacPGIDs {
		for pid, st := range members {
			if !sameProcessStart(pid, st) {
				delete(members, pid)
			}
		}
		if len(members) == 0 {
			delete(m.evacPGIDs, pgid)
		}
	}
	for tid, list := range m.tracked {
		kept := list[:0]
		for _, srv := range list {
			alive := false
			for pid, st := range srv.pids {
				if sameProcessStart(pid, st) {
					alive = true
				} else {
					delete(srv.pids, pid)
				}
			}
			if alive {
				kept = append(kept, srv)
			}
		}
		if len(kept) == 0 {
			delete(m.tracked, tid)
		} else {
			m.tracked[tid] = kept
		}
	}
}

func (m *threadServerManager) isEvacuatedPIDLocked(pid int, startTick string) bool {
	st, ok := m.evacuated[pid]
	if !ok {
		return false
	}
	if startTick != "" && st != "" {
		return st == startTick
	}
	return sameProcessStart(pid, st)
}

func (m *threadServerManager) collectKnownAgentPIDs(procs map[int]*procSnapshotEntry) map[int]bool {
	set := make(map[int]bool)
	set[os.Getpid()] = true
	if m.runner != nil {
		for _, pid := range m.runner.allManagedAgentPIDs() {
			if pid > 1 {
				set[pid] = true
			}
		}
	}
	// Also mark direct second-processes of known agent PIDs (e.g. gemini's 2nd
	// node process, agy --worker, opencode serve).
	extra := make([]int, 0, 8)
	for pid, p := range procs {
		if set[p.ppid] && isAgentChildProcess(p, p.ppid) {
			extra = append(extra, pid)
		}
	}
	for _, pid := range extra {
		set[pid] = true
	}
	return set
}

func isAgentChildProcess(p *procSnapshotEntry, parentPID int) bool {
	if p == nil {
		return false
	}
	if p.hasOOMAdj && p.oomAdj < 0 {
		return true
	}
	if isAgentBinaryComm(p.comm) {
		return true
	}
	// Same executable as the agent (e.g., Gemini CLI's second `node` process).
	childExe, err1 := os.Readlink(fmt.Sprintf("/proc/%d/exe", p.pid))
	parentExe, err2 := os.Readlink(fmt.Sprintf("/proc/%d/exe", parentPID))
	if err1 == nil && err2 == nil && childExe != "" && childExe == parentExe {
		cmd := readProcCmdlineLower(p.pid)
		for _, tok := range []string{"gemini", "claude", "codex", "opencode", "agy", "antigravity", "/pi"} {
			if strings.Contains(cmd, tok) {
				return true
			}
		}
	}
	return false
}

func isAgentBinaryComm(comm string) bool {
	l := strings.ToLower(strings.TrimSpace(comm))
	switch l {
	case "agy", "claude", ".claude-wrapped", "codex", ".codex-wrapped",
		"opencode", "opencode-pty", "gemini", "pi",
		"repose-hold", "repose-mcp", "repose-workspace":
		return true
	}
	return strings.HasPrefix(l, "repose-mcp") || strings.HasPrefix(l, "repose-hold")
}

func isAgentInfraProc(p *procSnapshotEntry, agentPIDSet map[int]bool, procs map[int]*procSnapshotEntry) bool {
	if p == nil || p.pid <= 1 {
		return true
	}
	if agentPIDSet[p.pid] {
		return true
	}
	if p.hasOOMAdj && p.oomAdj < 0 {
		return true
	}
	if isAgentBinaryComm(p.comm) {
		return true
	}
	// Never treat an ancestor of any known agent PID as a dev server.
	for apid := range agentPIDSet {
		if apid != p.pid && isDescendantOf(apid, p.pid, procs) {
			return true
		}
	}
	return false
}

// findServerRootPID walks up from listeningPID inside the same cgroup unit,
// stopping right below any agent/holder/infrastructure process.
func findServerRootPID(listeningPID int, unit string, agentPIDSet map[int]bool, procs map[int]*procSnapshotEntry) int {
	cur := listeningPID
	for hops := 0; hops < 16 && cur > 1; hops++ {
		p := procs[cur]
		if p == nil {
			break
		}
		pp := procs[p.ppid]
		if pp == nil || pp.pid <= 1 || pp.pid == cur {
			break
		}
		if unit != "" && pp.unit != unit {
			break
		}
		if isAgentInfraProc(pp, agentPIDSet, procs) {
			break
		}
		cur = pp.pid
	}
	return cur
}

// collectServerSubtree gathers rootPID and all of its non-infra descendants in
// the same cgroup unit (e.g. pnpm -> vite -> esbuild).
func collectServerSubtree(rootPID int, unit string, agentPIDSet map[int]bool, procs map[int]*procSnapshotEntry) []int {
	childrenByPPID := make(map[int][]int)
	for pid, p := range procs {
		if p.ppid > 1 {
			childrenByPPID[p.ppid] = append(childrenByPPID[p.ppid], pid)
		}
	}
	var out []int
	seen := map[int]bool{rootPID: true}
	queue := []int{rootPID}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		p := procs[cur]
		if p == nil || isAgentInfraProc(p, agentPIDSet, procs) {
			continue
		}
		if unit != "" && p.unit != unit {
			continue
		}
		out = append(out, cur)
		for _, child := range childrenByPPID[cur] {
			if !seen[child] {
				seen[child] = true
				queue = append(queue, child)
			}
		}
	}
	sort.Ints(out)
	return out
}

// collectNonEvacuatedAgentMembers returns agentPID plus all remaining
// non-evacuated processes in agentPID's dedicated scope or descendant tree.
// Never includes the daemon itself or any ancestor of the daemon.
func collectNonEvacuatedAgentMembers(agentPID int, procs map[int]*procSnapshotEntry, m *threadServerManager) []int {
	ap := procs[agentPID]
	if ap == nil {
		return []int{agentPID}
	}
	myPID := os.Getpid()
	myUnit := readProcCgroupUnit(myPID)
	m.mu.Lock()
	defer m.mu.Unlock()

	isEvac := func(p *procSnapshotEntry) bool {
		if _, _, ok := parseServerScopeName(p.unit); ok {
			return true
		}
		return m.isEvacuatedPIDLocked(p.pid, p.startTick)
	}
	isSelfOrAncestor := func(pid int) bool {
		return pid == myPID || isDescendantOf(myPID, pid, procs)
	}

	inDedicatedScope := ap.unit != "" && ap.unit != myUnit &&
		strings.HasPrefix(ap.unit, "repose-agent-") && strings.HasSuffix(ap.unit, ".scope")
	var out []int
	seen := make(map[int]bool)
	add := func(pid int) {
		if pid <= 1 || seen[pid] || isSelfOrAncestor(pid) {
			return
		}
		seen[pid] = true
		out = append(out, pid)
	}

	if inDedicatedScope {
		for pid, p := range procs {
			if p.unit != ap.unit {
				continue
			}
			// Never include repose-hold itself when signaling the agent CLI;
			// repose-hold exits on its own once the CLI exits.
			if strings.ToLower(p.comm) == "repose-hold" {
				continue
			}
			if isEvac(p) {
				continue
			}
			add(pid)
		}
		if !seen[agentPID] && !isEvac(ap) {
			add(agentPID)
		}
		return out
	}

	// Non-scope fallback: walk descendants of agentPID excluding evacuated PIDs.
	childrenByPPID := make(map[int][]int)
	for pid, p := range procs {
		if p.ppid > 1 {
			childrenByPPID[p.ppid] = append(childrenByPPID[p.ppid], pid)
		}
	}
	queue := []int{agentPID}
	add(agentPID)
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, child := range childrenByPPID[cur] {
			cp := procs[child]
			if cp == nil || isEvac(cp) {
				continue
			}
			if !seen[child] {
				add(child)
				queue = append(queue, child)
			}
		}
	}
	return out
}

func isDescendantOf(pid, ancestorPID int, procs map[int]*procSnapshotEntry) bool {
	if pid <= 1 || ancestorPID <= 1 {
		return false
	}
	cur := pid
	for hops := 0; hops < 24 && cur > 1; hops++ {
		if cur == ancestorPID {
			return true
		}
		p := procs[cur]
		if p == nil || p.ppid <= 1 || p.ppid == cur {
			return false
		}
		cur = p.ppid
	}
	return false
}

type listeningPIDEntry struct {
	port int
	pid  int
	proc string
}

func scanUserListeningPIDs(ctx context.Context, r *ThreadRunner) []listeningPIDEntry {
	ssCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ssCtx, "ss", "-Hltpn").Output()
	if err != nil {
		return nil
	}
	seen := make(map[int]bool)
	var res []listeningPIDEntry
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		host, port, ok := parseHostPort(fields[3])
		if !ok || port < 1024 || port > 65535 || !isLoopbackOrWildcardHost(host) {
			continue
		}
		if excludedPlatformPorts[port] {
			continue
		}
		m := ssPIDRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		procName := m[1]
		pid, _ := strconv.Atoi(m[2])
		if pid <= 1 || seen[pid] {
			continue
		}
		cmd := readProcCmdlineRaw(pid)
		cwd, _ := os.Readlink(fmt.Sprintf("/proc/%d/cwd", pid))
		if isInternalOrNoisePort(port, pid, procName, cmd) {
			continue
		}
		if isWorkspaceSelfPort(port, procName, cmd, cwd, "") {
			continue
		}
		if envRaw, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid)); err == nil {
			if bytes.Contains(envRaw, []byte("PUBLIC_WORKSPACE_MODE=")) {
				continue
			}
		}
		seen[pid] = true
		res = append(res, listeningPIDEntry{port: port, pid: pid, proc: procName})
	}
	return res
}

func snapshotUserProcs() map[int]*procSnapshotEntry {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	uid := uint32(os.Getuid())
	out := make(map[int]*procSnapshotEntry, len(entries)/2)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 1 {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Uid != uid {
			continue
		}
		rawStat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			continue
		}
		ppid, pgid, sid, startTick, comm := parseProcStatFull(string(rawStat))
		if startTick == "" {
			continue
		}
		cg := readProcCgroupRaw(pid)
		entry := &procSnapshotEntry{
			pid:       pid,
			ppid:      ppid,
			pgid:      pgid,
			sid:       sid,
			startTick: startTick,
			comm:      comm,
			cgroup:    cg,
			unit:      extractUnitFromCgroup(cg),
		}
		if oomRaw, err := os.ReadFile(fmt.Sprintf("/proc/%d/oom_score_adj", pid)); err == nil {
			if v, err := strconv.Atoi(strings.TrimSpace(string(oomRaw))); err == nil {
				entry.oomAdj = v
				entry.hasOOMAdj = true
			}
		}
		if cwd, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", pid)); err == nil {
			entry.cwd = cwd
		}
		out[pid] = entry
	}
	return out
}

func parseProcStatFull(stat string) (ppid, pgid, sid int, startTick, comm string) {
	openParen := strings.IndexByte(stat, '(')
	closeParen := strings.LastIndexByte(stat, ')')
	if openParen < 0 || closeParen <= openParen || closeParen+2 >= len(stat) {
		return 0, 0, 0, "", ""
	}
	comm = stat[openParen+1 : closeParen]
	fields := strings.Fields(stat[closeParen+2:])
	if len(fields) < 20 {
		return 0, 0, 0, "", ""
	}
	ppid, _ = strconv.Atoi(fields[1])
	pgid, _ = strconv.Atoi(fields[2])
	sid, _ = strconv.Atoi(fields[3])
	startTick = fields[19]
	return ppid, pgid, sid, startTick, comm
}

func readProcCmdlineRaw(pid int) string {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil || len(raw) == 0 {
		return ""
	}
	parts := bytes.Split(bytes.TrimRight(raw, "\x00"), []byte{0})
	args := make([]string, 0, len(parts))
	for _, part := range parts {
		if len(part) > 0 {
			args = append(args, string(part))
		}
	}
	return strings.Join(args, " ")
}

func readProcCmdlineLower(pid int) string {
	return strings.ToLower(readProcCmdlineRaw(pid))
}

func sameProcessStart(pid int, expectedStart string) bool {
	if pid <= 1 || !pidAlive(pid) {
		return false
	}
	if expectedStart == "" {
		return true
	}
	return processStart(pid) == expectedStart
}

func raiseOOMScoreAdj(pid, want int) {
	if pid <= 1 || want <= 0 || runtime.GOOS != "linux" {
		return
	}
	path := fmt.Sprintf("/proc/%d/oom_score_adj", pid)
	curRaw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	cur, err := strconv.Atoi(strings.TrimSpace(string(curRaw)))
	if err != nil || cur >= want {
		return
	}
	_ = os.WriteFile(path, []byte(strconv.Itoa(want)), 0o644)
}

func pathWithinOrEqual(child, parent string) bool {
	c := canonicalRepoPath(child)
	p := canonicalRepoPath(parent)
	if c == "" || p == "" {
		return false
	}
	if c == p {
		return true
	}
	return strings.HasPrefix(c, p+string(filepath.Separator))
}
