package relay

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/heracraft/repose/internal/agentproc"
	"github.com/heracraft/repose/internal/guestd/sample"
	"github.com/heracraft/repose/internal/relaymcp"
)

// The sender (I-1786 "The sender"): the hook socket's peer credentials
// give the pid of `repose-mcp relay`, which its agent started. The
// relay walks that process's ancestors in /proc (the kernel's record; a
// process cannot reparent itself) to the first one that is an agent the
// watcher lists, by its "pid:starttime". TMUX_PANE is never read: any
// process can set it.
//
// An agent process the watcher does not list is a process that serves
// several sessions: Codex's shared app-server daemon (I-547) or
// opencode's background service (I-1562). It names a sender only when
// one window of that agent runs; otherwise the send is refused, as is a
// caller under no agent at all. Reads stat, comm and the exe link only.

// walkDepth bounds the walk, as the hook socket's does.
const walkDepth = 40

// stopAt are processes above which no agent is: a login, a multiplexer,
// a service manager (the hook socket's list).
var stopAt = map[string]bool{
	"sshd": true, "sshd-session": true, "systemd": true, "init": true, "(sd-pam)": true, "login": true,
	"su": true, "sudo": true, "runuser": true, "tmux: server": true, "tmux": true, "herdr": true,
	"guestd": true, "cron": true, "crond": true,
}

// agentNames are the agents a process may be (agentproc.Binaries).
var agentNames = []string{"claude", "codex", "opencode", "gemini", "pi", "agy"}

const noneAbove = "only an agent on this machine can use the agent relay, and repose found none above this process"

// callerAgent resolves the caller against the agents of the machine, and
// returns both. A process of the Workspace unit that no thread owns is not
// taken at its word: guestd's thread list can be older than the thread (it
// starts empty with guestd, and a sync can be lost), so the daemon is asked for
// the list once and the caller is resolved again (I-2736). What identifies a
// thread stays senderOfCaller's: this only makes the list current.
func (r *Relay) callerAgent(ctx context.Context, caller Caller) (*sample.RelayAgent, []sample.RelayAgent, error) {
	return r.callerAgentMode(ctx, caller, false)
}

func (r *Relay) callerAgentStrong(ctx context.Context, caller Caller) (*sample.RelayAgent, []sample.RelayAgent, error) {
	return r.callerAgentMode(ctx, caller, true)
}

func (r *Relay) callerAgentMode(ctx context.Context, caller Caller, requireStrongAuth bool) (*sample.RelayAgent, []sample.RelayAgent, error) {
	all := r.allAgents()
	a, err := r.senderOfCallerMode(caller, all, requireStrongAuth)
	var ref *Refusal
	if err != nil {
		ref = AsRefusal(err)
	}
	unknown := ref != nil && ref.Code == CodeNoSender && !strings.HasPrefix(ref.Message, "nested ")
	noThread := err == nil && a.ThreadID == "" && a.Terminal == "none" && !a.Trigger
	if (!unknown && !noThread) || !r.inWorkspaceUnit(caller.PID) {
		return a, all, err
	}
	r.mu.Lock()
	pid, at := r.wsPID, r.wsSyncedAt
	r.mu.Unlock()
	if !r.recoverWorkspaceBridge(ctx, pid, at) {
		if unknown && ref.Message == noneAbove {
			err = refuseHint(CodeNoSender, "try again in a few seconds",
				"repose does not know yet which Workspace thread this agent runs")
		}
		return a, all, err
	}
	all = r.allAgents()
	a, err = r.senderOfCallerMode(caller, all, requireStrongAuth)
	return a, all, err
}

// askForThreads fetches the thread list of a Workspace daemon that already runs
// when guestd starts. It starts none.
func (r *Relay) askForThreads(ctx context.Context) {
	if r.cfg.WorkspaceMainPID == nil || strings.TrimSpace(r.cfg.WorkspaceActivateSocket) == "" {
		return
	}
	if _, err := os.Stat(r.cfg.WorkspaceActivateSocket); err != nil {
		return
	}
	askCtx, cancel := context.WithTimeout(ctx, wsMainTimeout)
	pid, err := r.cfg.WorkspaceMainPID(askCtx)
	cancel()
	if err != nil || pid <= 1 {
		return
	}
	r.recoverWorkspaceBridge(ctx, 0, time.Time{})
}

// inWorkspaceUnit reports whether a process runs in the Workspace daemon's
// unit, as each Workspace agent does. A tmux pane and an ssh session have
// scopes of their own.
func (r *Relay) inWorkspaceUnit(pid int) bool {
	b, err := os.ReadFile(filepath.Join(r.cfg.ProcRoot, strconv.Itoa(pid), "cgroup"))
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		for _, part := range strings.Split(line, "/") {
			if part == workspaceUnit {
				return true
			}
		}
	}
	return false
}

func (r *Relay) senderOfCaller(caller Caller, all []sample.RelayAgent) (*sample.RelayAgent, error) {
	return r.senderOfCallerMode(caller, all, false)
}

func (r *Relay) senderOfCallerMode(caller Caller, all []sample.RelayAgent, requireStrongAuth bool) (*sample.RelayAgent, error) {
	byProc := map[string]int{}
	byPane := map[int]int{}
	byWSThread := map[string]int{}
	byWSPID := map[int]int{}
	for i, a := range all {
		if a.Proc != "" {
			byProc[a.Proc] = i
		}
		if a.PanePID > 0 {
			byPane[a.PanePID] = i
		}
		if a.ThreadID != "" {
			byWSThread[a.ThreadID] = i
			for _, p := range a.PIDs {
				if p > 1 {
					byWSPID[p] = i
				}
			}
		}
	}

	r.mu.Lock()
	wsDaemonPIDs := make(map[int]string, len(r.wsDaemonPIDs))
	for pid, ag := range r.wsDaemonPIDs {
		wsDaemonPIDs[pid] = ag
	}
	r.mu.Unlock()

	sharedBy := ""    // the agent whose shared tmux/standalone daemon the walk passed
	wsDaemonAg := ""  // the agent whose shared Workspace daemon the walk passed
	nestedAgent := "" // a separate CLI subcommand (e.g. claude -p in Bash) below a Workspace thread (I-2644)
	var found *sample.RelayAgent
	var wsFound *sample.RelayAgent
	sawTmuxPane := false

	// The walk goes on past the first agent to the top: a trigger run
	// anywhere above the caller makes the trigger run the sender, so an
	// agent or a daemon it starts cannot send for it (ENG-284).
	pid := caller.PID
	for i := 0; i < walkDepth && pid > 1; i++ {
		comm, ppid, start, ok := procStat(r.cfg.ProcRoot, pid)
		if !ok || stopAt[comm] {
			break
		}
		if j, ok := byProc[strconv.Itoa(pid)+":"+start]; ok {
			if a := all[j]; a.Trigger {
				return &a, nil
			} else if found == nil {
				found = &a
			}
		} else if j, ok := byWSPID[pid]; ok && wsFound == nil {
			a := all[j]
			wsFound = &a
		} else if ag, ok := wsDaemonPIDs[pid]; ok && wsDaemonAg == "" {
			wsDaemonAg = ag
		} else if found == nil && sharedBy == "" && wsFound == nil && wsDaemonAg == "" {
			if ag := agentOf(comm, exeName(r.cfg.ProcRoot, pid)); ag != "" {
				if shared[ag] && servesMany(r.cfg.ProcRoot, pid, ag) {
					sharedBy = ag
				} else if pid != caller.PID && nestedAgent == "" {
					nestedAgent = ag
				}
			}
		}
		if j, ok := byPane[pid]; ok {
			if a := all[j]; a.Trigger {
				return &a, nil
			}
			sawTmuxPane = true
		}
		pid = ppid
	}

	// Anti-spoofing invariant (DECISIONS I-2340, I-2644):
	//  1. A caller running inside a tmux/herdr window or matched via a non-Workspace
	//     registry process can NEVER spoof a Workspace thread by passing a token.
	//  2. A per-turn Workspace subprocess matched via /proc (`wsFound != nil`)
	//     cannot impersonate another Workspace thread even if it presents another
	//     thread's token.
	//  3. A nested CLI subcommand spawned via Bash under a Workspace thread
	//     (`nestedAgent != ""` strictly below `wsFound`) cannot hijack its parent
	//     thread's relay identity, mailbox, or hop budget.
	//  4. A token presented without `wsFound` is ONLY accepted when the caller
	//     descends from a registered shared Workspace daemon (`wsDaemonAg != ""`)
	//     whose agent matches the token's thread. An SSH shell, empty tmux window,
	//     herdr pane, or unrelated process presenting a token is refused.
	if !sawTmuxPane && found == nil {
		if wsFound != nil {
			if nestedAgent != "" {
				return nil, refuseHint(
					CodeNoSender,
					"use "+relaymcp.ToolDelegate+" instead of shelling out to "+nestedAgent+" in bash",
					"nested %s subprocess cannot use the parent Workspace thread's relay identity", nestedAgent,
				)
			}
			if caller.Token != "" {
				r.mu.Lock()
				peer, ok := r.lookupWorkspaceTokenLocked(caller.Token)
				r.mu.Unlock()
				if !ok || peer.ThreadID != wsFound.ThreadID {
					return nil, refuse(CodeNoSender, "relay capability token does not match the calling Workspace thread")
				}
			}
			return wsFound, nil
		}
		if wsDaemonAg != "" && caller.Token != "" {
			r.mu.Lock()
			peer, ok := r.lookupWorkspaceTokenLocked(caller.Token)
			r.mu.Unlock()
			if ok && peer.Agent == wsDaemonAg {
				if j, exists := byWSThread[peer.ThreadID]; exists {
					a := all[j]
					return &a, nil
				}
			}
			return nil, refuse(CodeNoSender, "relay capability token does not match a %s Workspace thread", wsDaemonAg)
		}
	}

	// Shared Workspace daemon (e.g. global plugin on agy ACP or codex app-server)
	// without a per-session token: only resolve when exactly one Workspace thread
	// of that agent is currently working; otherwise fail closed. Privileged
	// actions like manage_subagent require strong per-thread auth (PID or token)
	// so a paused/plan child sharing codex app-server can never spoof its parent (I-3050).
	if wsDaemonAg != "" && !sawTmuxPane && found == nil {
		if requireStrongAuth {
			return nil, refuse(CodeForbidden, "cannot verify calling %s thread without a per-thread relay token; shared %s daemon cannot call manage_subagent", wsDaemonAg, wsDaemonAg)
		}
		var active []sample.RelayAgent
		for _, a := range all {
			if a.ThreadID != "" && a.Agent == wsDaemonAg && a.State == sample.StateWorking {
				active = append(active, a)
			}
		}
		if len(active) == 1 {
			return &active[0], nil
		}
		return nil, refuse(CodeNoSender, "repose cannot tell which %s Workspace thread is asking without its session token", wsDaemonAg)
	}

	if sharedBy == "" {
		if found != nil {
			return found, nil
		}
		return nil, refuse(CodeNoSender, noneAbove)
	}
	// Under a process that serves several sessions, even when a window's
	// agent is further up (a daemon its first TUI started): named only
	// when one window of that agent runs.
	var only []sample.RelayAgent
	for _, a := range all {
		if a.Agent == sharedBy && a.Window != "" {
			only = append(only, a)
		}
	}
	if len(only) == 1 {
		return &only[0], nil
	}
	return nil, refuse(CodeNoSender, "repose cannot tell which %s session is asking, since one process serves them all; a %s started on its own can send", sharedBy, sharedBy)
}

// verifyHookCaller reports whether the process at pid (from the hook socket's
// SO_PEERCRED) is allowed to report a relay hook (hop reset, turn_ended, error,
// needs_input) for target (ENG-318). It walks the kernel's /proc parent chain,
// never trusting the payload's window name or the spoofable TMUX_PANE env var.
//
// Binding rules:
//   - Direct agent match: the nearest agent ancestor in /proc is target itself
//     (works for Claude, standalone Codex, Gemini's relaunched child node, Agy,
//     standalone OpenCode, Pi, and windowless agents).
//   - Shared daemon match: a hook fired from Codex's `app-server` or OpenCode's
//     `--service` daemon is accepted for tmux windows of that same agent type
//     only when /proc/<cur>/exe (never prctl-spoofable comm or a dev-writable
//     /tmp binary) matches target's live executable inode or resolves to a
//     root-owned non-group/world-writable installed system binary under
//     /opt/repose/, /nix/store/, or /usr/, and no trigger run, different-agent
//     process, or foreign pane sits above it.
//     Trade-off: when two windows of the same shared-daemon agent run together,
//     /proc cannot distinguish which of those two windows originated a hook
//     from the shared daemon (in that mode canSend is already false for both
//     windows, so neither can initiate relay sends).
//   - Same-window tool shell trade-off: an agent running a shell command inside
//     its own turn shares the same process ancestry as its own hooks under UID
//     dev, so caller binding enforces cross-window and outside-tmux isolation
//     rather than separating an agent from its own child shells.
//   - Pre-scan fallback: if the watcher has not yet resolved target.Proc
//     (briefly after window creation), accept a caller under target.PanePID
//     provided no other agent, trigger run, or other pane sits in its ancestry.
func (r *Relay) verifyHookCaller(pid int, target sample.RelayAgent, all []sample.RelayAgent) bool {
	if pid <= 1 {
		return false
	}
	byProc := make(map[string]int, len(all))
	byPane := make(map[int]int, len(all))
	for i, a := range all {
		if a.Proc != "" {
			byProc[a.Proc] = i
		}
		if a.PanePID > 0 {
			byPane[a.PanePID] = i
		}
	}
	tk := key(target)
	sharedBy := ""
	sharedPID := 0
	sharedExe := ""
	var firstAgent *sample.RelayAgent
	sawTrigger := false
	triggerKey := ""
	matchedTargetPane := false
	otherPane := false
	var otherPaneAgents []string

	cur := pid
	for i := 0; i < walkDepth && cur > 1; i++ {
		comm, ppid, start, ok := procStat(r.cfg.ProcRoot, cur)
		if !ok || stopAt[comm] {
			break
		}
		if j, ok := byProc[strconv.Itoa(cur)+":"+start]; ok {
			a := all[j]
			if a.Trigger {
				sawTrigger = true
				triggerKey = key(a)
			}
			if firstAgent == nil {
				firstAgent = &a
			}
		} else if firstAgent == nil && sharedBy == "" {
			if exe := exePath(r.cfg.ProcRoot, cur); exe != "" && !strings.HasSuffix(exe, " (deleted)") {
				if ag := agentOf("", filepath.Base(exe)); shared[ag] && servesMany(r.cfg.ProcRoot, cur, ag) {
					sharedBy = ag
					sharedPID = cur
					sharedExe = exe
				}
			}
		}
		if j, ok := byPane[cur]; ok {
			a := all[j]
			if a.Trigger {
				sawTrigger = true
				triggerKey = key(a)
			}
			if key(a) == tk {
				matchedTargetPane = true
			} else {
				otherPane = true
				otherPaneAgents = append(otherPaneAgents, a.Agent)
			}
		}
		cur = ppid
	}

	if sawTrigger && triggerKey != tk {
		return false
	}
	if sharedBy != "" {
		if target.Window == "" || target.Agent != sharedBy {
			return false
		}
		if firstAgent != nil && firstAgent.Agent != sharedBy {
			return false
		}
		// Reject a shared-daemon caller running inside a foreign pane (any pane
		// of a different agent, or another window's pane shell when not spawned
		// by a live agent of sharedBy).
		if otherPane {
			if firstAgent == nil {
				return false
			}
			for _, ag := range otherPaneAgents {
				if ag != sharedBy {
					return false
				}
			}
		}
		return r.trustedSharedDaemonExe(sharedPID, target, sharedExe)
	}
	if firstAgent != nil {
		return key(*firstAgent) == tk
	}
	if target.Proc == "" && target.PanePID > 0 && matchedTargetPane && !otherPane {
		return true
	}
	return false
}

// trustedSharedDaemonExe verifies that the candidate shared daemon at
// sharedPID runs an authentic agent binary, never a dev-created fake in /tmp
// or a renamed binary via prctl(PR_SET_NAME):
//  1. When target.Proc is known, /proc/<sharedPID>/exe matches
//     /proc/<targetPID>/exe (same device + inode).
//  2. Otherwise (or additionally), /proc/<sharedPID>/exe resolves to a clean
//     absolute path under /opt/repose/, /nix/store/, /usr/, the read-only
//     base erofs mount (/run/repose/ro), or a read-only core layer version
//     subtree (/var/lib/repose/services/.layer/versions/<ver>/) backed by a
//     regular file owned by root (UID 0) that is not group- or world-writable.
func (r *Relay) trustedSharedDaemonExe(sharedPID int, target sample.RelayAgent, exe string) bool {
	sharedLink := filepath.Join(r.cfg.ProcRoot, strconv.Itoa(sharedPID), "exe")
	fiShared, err := os.Stat(sharedLink)
	if err != nil || !fiShared.Mode().IsRegular() {
		return false
	}
	if target.Proc != "" {
		if pidS, _, ok := strings.Cut(target.Proc, ":"); ok {
			if targetPID, err := strconv.Atoi(pidS); err == nil && targetPID > 1 {
				targetLink := filepath.Join(r.cfg.ProcRoot, strconv.Itoa(targetPID), "exe")
				if fiTarget, err := os.Stat(targetLink); err == nil && os.SameFile(fiShared, fiTarget) {
					return true
				}
			}
		}
	}
	return isTrustedSystemExe(exe, fiShared)
}

const (
	layerVersionsPrefix = "/var/lib/repose/services/.layer/versions/"
	baseLowerMountRoot  = "/run/repose/ro"
)

func hasTrustedSystemExePrefix(exe string) bool {
	if strings.HasPrefix(exe, "/opt/repose/") ||
		strings.HasPrefix(exe, "/nix/store/") ||
		strings.HasPrefix(exe, "/usr/") {
		return true
	}
	// Read-only base erofs lower mount: core layer capture symlinks base-image
	// binaries to /run/repose/ro/..., so /proc/<pid>/exe resolves there on rollback.
	if sub, ok := strings.CutPrefix(exe, baseLowerMountRoot); ok && strings.HasPrefix(sub, "/") {
		return strings.HasPrefix(sub, "/opt/repose/") || strings.HasPrefix(sub, "/usr/")
	}
	// Core layer store (/var/lib/repose/services/.layer/versions/<ver>/...):
	// bind-mounted read-only by repose-layer. Restrict strictly to version
	// subtrees under /usr/ or /opt/repose/ so .layer/edits/, .layer/blobs/,
	// and /run/repose/rw/ are never trusted.
	if rest, ok := strings.CutPrefix(exe, layerVersionsPrefix); ok {
		ver, sub, ok := strings.Cut(rest, "/")
		if !ok || ver == "" || ver == "." || ver == ".." {
			return false
		}
		sub = "/" + sub
		return strings.HasPrefix(sub, "/usr/") || strings.HasPrefix(sub, "/opt/repose/")
	}
	return false
}

func isTrustedSystemExe(exe string, fi os.FileInfo) bool {
	if !filepath.IsAbs(exe) || filepath.Clean(exe) != exe {
		return false
	}
	if !hasTrustedSystemExePrefix(exe) {
		return false
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm()&0o022 != 0 {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Uid == 0
}

// verifyQuestionCaller checks whether the SO_PEERCRED-derived agent process
// key proc recorded on an opened question matches target (ENG-318). Never
// fails open when target.Proc is empty: for pre-scan tmux windows it verifies
// proc's live pid:starttime and delegates to verifyHookCaller (which checks
// target.PanePID without otherPane); for herdr or unresolvable callers it
// fails closed.
func (r *Relay) verifyQuestionCaller(proc string, target sample.RelayAgent, all []sample.RelayAgent) bool {
	if proc == "" {
		return false
	}
	if target.Proc != "" && proc == target.Proc {
		return true
	}
	pidS, wantStart, ok := strings.Cut(proc, ":")
	if !ok {
		return false
	}
	pid, err := strconv.Atoi(pidS)
	if err != nil || pid <= 1 {
		return false
	}
	_, _, start, ok := procStat(r.cfg.ProcRoot, pid)
	if !ok || start != wantStart {
		return false
	}
	return r.verifyHookCaller(pid, target, all)
}

// servesMany reports whether an agent process is the one that serves
// several sessions: Codex's `app-server` daemon, opencode's `serve
// --service`. Its arguments are read for this test only, never kept or
// logged; an opencode `--standalone` server serves its own TUI alone.
func servesMany(root string, pid int, agent string) bool {
	b, err := os.ReadFile(filepath.Join(root, strconv.Itoa(pid), "cmdline"))
	if err != nil {
		return false
	}
	args := strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
	for _, a := range args[min(1, len(args)):] {
		switch {
		case agent == "codex" && a == "app-server":
			return true
		case agent == "opencode" && a == "--service":
			return true
		}
	}
	return false
}

// agentOf is the agent a process's comm or exe name is, or "".
func agentOf(comm, exe string) string {
	for _, a := range agentNames {
		if agentproc.IsAgentCommand(a, comm) || (exe != "" && agentproc.IsAgentCommand(a, exe)) {
			return a
		}
	}
	return ""
}

// procStat is a process's comm, parent and start time.
func procStat(root string, pid int) (comm string, ppid int, start string, ok bool) {
	b, err := os.ReadFile(filepath.Join(root, strconv.Itoa(pid), "stat"))
	if err != nil {
		return "", 0, "", false
	}
	st := string(b)
	open, end := strings.IndexByte(st, '('), strings.LastIndexByte(st, ')')
	if open < 0 || end < open {
		return "", 0, "", false
	}
	f := strings.Fields(st[end+1:])
	if len(f) < 20 {
		return "", 0, "", false
	}
	ppid, err = strconv.Atoi(f[1])
	if err != nil {
		return "", 0, "", false
	}
	return st[open+1 : end], ppid, f[19], true
}

func exePath(root string, pid int) string {
	l, err := os.Readlink(filepath.Join(root, strconv.Itoa(pid), "exe"))
	if err != nil {
		return ""
	}
	return l
}

func exeName(root string, pid int) string {
	l := exePath(root, pid)
	if l == "" {
		return ""
	}
	return filepath.Base(l)
}
