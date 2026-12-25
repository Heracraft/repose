package sample

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// Agents outlive dev servers under memory pressure (DECISIONS I-200).
// oom_score_adj is inherited on fork, so a value set once on an agent
// would also protect every dev server the agent starts; and the `dev`
// user can raise its own value and never go below what root gave it. So guestd (root) owns
// it and re-applies it on every refresh: OOMProtected for the tmux server,
// the keystroke path (I-576: dev's sshd-session, the tmux and herdr
// clients), each agent window's agent process and the Workspace daemon with
// its agents, OOMUserManager for dev's user manager, and 0 for any other process of dev's that inherited a
// negative value, so a vite an agent started, or a command run over SSH,
// is back to the kernel's ordinary choice within one refresh. Nothing is
// killed or stopped on this path; the kernel's OOM killer decides, and
// the existing `oom` warning names what it killed. The one exception is
// a stray browser (stray.go, DECISIONS I-1124, which amends I-200): a
// headless browser whose launcher has exited, that nobody is connected
// to, on a machine that has been quiet for ten minutes.
//
// Only process names, stat fields, the uid and the exe link's basename are
// read, never a command line (DECISIONS R5-3).

// OOMProtected is the value agents and the tmux server run with: strongly
// preferred to survive, but not -1000 (never killable), so a runaway agent
// can still be stopped by the kernel rather than hang the guest.
const OOMProtected = -800

// OOMUserManager is dev's user manager's value, the one its unit sets
// (nix/guest/base/keystroke-path.nix): when the kernel kills it, systemd
// stops user@1000.service and with it the tmux server and every pane
// (kanali, 2026-10-05, at upstream's 100). guestd writes it too, so a
// manager started before the base that sets it is protected without a
// restart.
const OOMUserManager = -900

// tmuxServerComm is the name tmux's server process gives itself.
const tmuxServerComm = "tmux: server"

// keystrokeComms are the processes between the laptop's keyboard and the
// tmux or herdr server (I-576): the session half of sshd that runs as dev
// (sshd hands its unit's -800 to the session on fork, and its children
// inherit it), the tmux client a `tmux attach` runs, and herdr's client
// and server (one binary).
var keystrokeComms = map[string]bool{
	"sshd-session":  true,
	"tmux: client":  true,
	herdrServerComm: true,
}

// agentPIDs returns, for each agent window's pane, the agent's own
// process: the shallowest process on each branch of the pane's tree whose
// name or executable is one of the agent's binaries. The agent's children
// are not in it, even when they share its name (a `node` dev server under
// Gemini CLI, which is itself `node`).
func (r *procReader) agentPIDs(children map[int][]int, panes map[int]string) map[int]bool {
	out := map[int]bool{}
	for root, agent := range panes {
		wants := binaries[agent]
		stack := []int{root}
		seen := map[int]bool{}
		for len(stack) > 0 {
			pid := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if seen[pid] {
				continue
			}
			seen[pid] = true
			comm, _, _, ok := r.readStat(strconv.Itoa(pid))
			if ok && (matchesBinary(wants, comm) || matchesBinary(wants, r.readExeBase(pid))) {
				out[pid] = true
				for _, again := range r.startedAgain(pid, children) {
					out[again] = true
				}
				continue // its descendants are its work, not the agent
			}
			stack = append(stack, children[pid]...)
		}
	}
	return out
}

// startedAgain returns the child in which an agent runs itself a second time.
// Gemini CLI starts as a small node that waits for the real one, and OpenCode
// keeps its server in a child. What an agent starts for its work is a child of
// a shell, or another program; an MCP server can be a node too, so for a node
// the child must also have its parent's own stdin.
func (r *procReader) startedAgain(pid int, children map[int][]int) []int {
	exe := r.readExeBase(pid)
	if exe == "" {
		return nil
	}
	var out []int
	for _, child := range children[pid] {
		if r.readExeBase(child) != exe {
			continue
		}
		if stdin := r.readStdin(pid); exe != "node" || stdin != "" && r.readStdin(child) == stdin {
			out = append(out, child)
		}
	}
	return out
}

func (r *procReader) readStdin(pid int) string {
	target, err := os.Readlink(filepath.Join(r.paths.ProcPID(strconv.Itoa(pid)), "fd", "0"))
	if err != nil || target == "/dev/null" {
		return ""
	}
	return target
}

// oomChange is one write applyOOM made, for tests and the debug log.
type oomChange struct {
	PID  int
	Comm string
	From int
	To   int
}

// applyOOM sets oom_score_adj on dev's processes: OOMUserManager for
// dev's user manager (`systemd` whose parent is pid 1), OOMProtected for
// the tmux server, the herdr servers, the keystroke path and the agents,
// 0 for any other that has a negative value.
// A positive value the user chose (choom) is left alone. It writes only
// what differs.
func (r *procReader) applyOOM(devUID int, agents, herdrServers map[int]bool) []oomChange {
	entries, err := os.ReadDir(r.paths.Proc())
	if err != nil {
		return nil
	}
	var changes []oomChange
	for _, e := range entries {
		if !isPID(e.Name()) {
			continue
		}
		dir := r.paths.ProcPID(e.Name())
		if procUID(filepath.Join(dir, "status")) != devUID {
			continue
		}
		comm, ppid, ok := r.commAndParent(e.Name())
		if !ok {
			continue
		}
		pid, _ := strconv.Atoi(e.Name())
		adjPath := filepath.Join(dir, "oom_score_adj")
		b, err := os.ReadFile(adjPath)
		if err != nil {
			continue
		}
		cur, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil {
			continue
		}
		want := cur
		switch {
		case comm == "systemd" && ppid == 1:
			want = OOMUserManager
		case agents[pid] || herdrServers[pid] || comm == tmuxServerComm || keystrokeComms[comm]:
			want = OOMProtected
		case cur < 0:
			want = 0
		}
		if want == cur {
			continue
		}
		if err := os.WriteFile(adjPath, []byte(strconv.Itoa(want)), 0o644); err != nil {
			continue // exited, or not ours to change; the next refresh tries again
		}
		changes = append(changes, oomChange{PID: pid, Comm: comm, From: cur, To: want})
	}
	return changes
}

// herdrServerComm is the herdr server's process name.
const herdrServerComm = "herdr"

// HerdrServerNice is the nice value of every herdr server thread
// (DECISIONS I-505): keystrokes and screen updates get the CPU before a
// build in a pane, which shares the server's cgroup.
const HerdrServerNice = -5

// herdrServers finds dev's herdr servers: a process named herdr whose
// parent is dev's `systemd --user` (repose-herdr-server.service execs it
// there; a client runs under sshd or a shell instead).
func (r *procReader) herdrServers(devUID int) map[int]bool {
	out := map[int]bool{}
	entries, err := os.ReadDir(r.paths.Proc())
	if err != nil {
		return out
	}
	for _, e := range entries {
		if !isPID(e.Name()) {
			continue
		}
		comm, ppid, ok := r.commAndParent(e.Name())
		if !ok || comm != herdrServerComm {
			continue
		}
		if procUID(filepath.Join(r.paths.ProcPID(e.Name()), "status")) != devUID {
			continue
		}
		pcomm, _, ok := r.commAndParent(strconv.Itoa(ppid))
		if !ok || pcomm != "systemd" || procUID(filepath.Join(r.paths.ProcPID(strconv.Itoa(ppid)), "status")) != devUID {
			continue
		}
		pid, _ := strconv.Atoi(e.Name())
		out[pid] = true
	}
	return out
}

// treeAgentWants is every agent's binary but node: under herdr guestd has
// no pane-to-agent map (it never asks herdr for pane pids, which come with
// argv and cwd), and a `node` dev server in a shell pane looks the same as
// Gemini CLI, so Gemini under herdr is protected only through a binary
// named gemini.
func treeAgentWants() []string {
	var out []string
	for _, a := range Agents {
		for _, b := range binaries[a] {
			if b != "node" {
				out = append(out, b)
			}
		}
	}
	return out
}

// treeAgentPIDs walks the tree of each root, a herdr server or the
// Workspace daemon, and returns, per branch, the shallowest process whose
// name or executable is an agent's binary.
func (r *procReader) treeAgentPIDs(children map[int][]int, roots map[int]bool) map[int]bool {
	out := map[int]bool{}
	wants := treeAgentWants()
	for root := range roots {
		stack := append([]int(nil), children[root]...)
		seen := map[int]bool{root: true}
		for len(stack) > 0 {
			pid := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if seen[pid] {
				continue
			}
			seen[pid] = true
			comm, _, _, ok := r.readStat(strconv.Itoa(pid))
			if ok && (matchesBinary(wants, comm) || matchesBinary(wants, r.readExeBase(pid))) {
				out[pid] = true
				for _, again := range r.startedAgain(pid, children) {
					out[again] = true
				}
				continue
			}
			stack = append(stack, children[pid]...)
		}
	}
	return out
}

// workspaceComm is the Workspace daemon's process name: repose-workspace,
// cut to the 15 bytes the kernel keeps. holderComm is a process that keeps one
// agent for it across the daemon's updates.
const (
	workspaceComm = "repose-workspac"
	holderComm    = "repose-hold"
)

// workspacePIDs returns the Workspace daemon (repose-workspace.service, so
// its parent is pid 1), the holders, and the agents they run (DECISIONS
// I-2625). All come from /proc, so they are protected whether or not a hook or
// the relay has reported them. The daemon and a holder start each agent
// themselves: a node that is their own child is Gemini CLI, and a node deeper
// down is a dev server, unless it is Gemini CLI once more (startedAgain).
func (r *procReader) workspacePIDs(devUID int, children map[int][]int) map[int]bool {
	roots := map[int]bool{}
	for ppid, pids := range children {
		for _, pid := range pids {
			comm, _, ok := r.commAndParent(strconv.Itoa(pid))
			if !ok || procUID(filepath.Join(r.paths.ProcPID(strconv.Itoa(pid)), "status")) != devUID {
				continue
			}
			if comm == workspaceComm && ppid == 1 || comm == holderComm && agentCgroup(readCgroup(r.paths, pid)) {
				roots[pid] = true
			}
		}
	}
	out := r.treeAgentPIDs(children, roots)
	for root := range roots {
		out[root] = true
		for _, pid := range children[root] {
			if matchesBinary(binaries["gemini"], r.readExeBase(pid)) {
				out[pid] = true
				for _, again := range r.startedAgain(pid, children) {
					out[again] = true
				}
			}
		}
	}
	return out
}

// agentCgroup reports whether a cgroup path is where a holder runs: a scope of
// its own under dev's user manager, or the daemon's service when that manager
// did not answer.
func agentCgroup(path string) bool {
	last := path[strings.LastIndexByte(path, '/')+1:]
	return last == "repose-workspace.service" || strings.HasPrefix(last, "repose-agent-") && strings.HasSuffix(last, ".scope")
}

// applyNice sets HerdrServerNice on every thread of each herdr server that
// is above it, and 0 on any thread below 0 of a process in the server's
// tree: a pane forked from a reniced thread inherits -5, and a build in it
// would get the priority meant for the server. It returns how many
// threads it changed.
func (r *procReader) applyNice(children map[int][]int, servers map[int]bool) int {
	changed := 0
	for server := range servers {
		for _, tid := range r.threads(server) {
			if nice, ok := r.threadNice(server, tid); ok && nice > HerdrServerNice {
				if r.setNice(tid, HerdrServerNice) == nil {
					changed++
				}
			}
		}
		stack := append([]int(nil), children[server]...)
		seen := map[int]bool{server: true}
		for len(stack) > 0 {
			pid := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if seen[pid] {
				continue
			}
			seen[pid] = true
			for _, tid := range r.threads(pid) {
				if nice, ok := r.threadNice(pid, tid); ok && nice < 0 {
					if r.setNice(tid, 0) == nil {
						changed++
					}
				}
			}
			stack = append(stack, children[pid]...)
		}
	}
	return changed
}

// threads lists a process's thread ids; the process itself when its task
// directory cannot be read.
func (r *procReader) threads(pid int) []int {
	entries, err := os.ReadDir(filepath.Join(r.paths.ProcPID(strconv.Itoa(pid)), "task"))
	if err != nil {
		return []int{pid}
	}
	out := make([]int, 0, len(entries))
	for _, e := range entries {
		if tid, err := strconv.Atoi(e.Name()); err == nil {
			out = append(out, tid)
		}
	}
	return out
}

// threadNice reads field 19 (nice) of a thread's stat.
func (r *procReader) threadNice(pid, tid int) (int, bool) {
	dir := r.paths.ProcPID(strconv.Itoa(pid))
	b, err := os.ReadFile(filepath.Join(dir, "task", strconv.Itoa(tid), "stat"))
	if err != nil {
		if tid != pid {
			return 0, false
		}
		if b, err = os.ReadFile(filepath.Join(dir, "stat")); err != nil {
			return 0, false
		}
	}
	end := bytes.LastIndexByte(b, ')')
	if end < 0 {
		return 0, false
	}
	rest := bytes.Fields(b[end+1:])
	const niceIdx = 16 // field 19; rest[0] is field 3
	if len(rest) <= niceIdx {
		return 0, false
	}
	n, err := strconv.Atoi(string(rest[niceIdx]))
	if err != nil {
		return 0, false
	}
	return n, true
}

// commAndParent reads a process's name and parent pid from its stat.
func (r *procReader) commAndParent(pid string) (string, int, bool) {
	b, err := os.ReadFile(filepath.Join(r.paths.ProcPID(pid), "stat"))
	if err != nil {
		return "", 0, false
	}
	start, end := bytes.IndexByte(b, '('), bytes.LastIndexByte(b, ')')
	if start < 0 || end < start {
		return "", 0, false
	}
	rest := bytes.Fields(b[end+1:])
	if len(rest) < 2 {
		return "", 0, false
	}
	ppid, err := strconv.Atoi(string(rest[1]))
	if err != nil {
		return "", 0, false
	}
	return string(b[start+1 : end]), ppid, true
}

// setPriority is the real setter: nice is per thread on Linux, and
// PRIO_PROCESS with a thread id sets that thread's.
func setPriority(tid, nice int) error {
	return unix.Setpriority(unix.PRIO_PROCESS, tid, nice)
}
