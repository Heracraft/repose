package relay

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/heracraft/repose/internal/agentproc"
	"github.com/heracraft/repose/internal/guestd/sample"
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

func (r *Relay) senderOf(pid int, all []sample.RelayAgent) (*sample.RelayAgent, error) {
	byProc := map[string]int{}
	for i, a := range all {
		if a.Proc != "" {
			byProc[a.Proc] = i
		}
	}
	sharedBy := "" // the agent whose shared process the walk passed
	var found *sample.RelayAgent
	// The walk goes on past the first agent to the top: a trigger run
	// anywhere above the caller makes the trigger run the sender, so an
	// agent or a daemon it starts cannot send for it (ENG-284).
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
		} else if found == nil && sharedBy == "" {
			if ag := agentOf(comm, exeName(r.cfg.ProcRoot, pid)); shared[ag] && servesMany(r.cfg.ProcRoot, pid, ag) {
				sharedBy = ag
			}
		}
		pid = ppid
	}
	if sharedBy == "" {
		if found != nil {
			return found, nil
		}
		return nil, refuse(CodeNoSender, "only an agent on this machine can use the agent relay, and repose found none above this process")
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

func exeName(root string, pid int) string {
	l, err := os.Readlink(filepath.Join(root, strconv.Itoa(pid), "exe"))
	if err != nil {
		return ""
	}
	return filepath.Base(l)
}
