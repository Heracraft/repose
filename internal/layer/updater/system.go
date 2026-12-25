package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/heracraft/repose/internal/handover"
)

// System is what the updater asks of the machine besides files. Every call
// has a hard limit: a way back that waits for a hung program is no way back.
type System interface {
	// Ctl runs systemctl.
	Ctl(limit time.Duration, args ...string) error
	// Show reads units; one that does not exist is inactive.
	Show(names ...string) (map[string]UnitState, error)
	// Health asks the Workspace daemon, and starts it through its socket.
	Health(limit time.Duration) (Health, error)
	// AgentPIDs lists the processes under repose-agents.slice.
	AgentPIDs() []int
	// StrayPIDs lists agent servers the daemon's agents left in the
	// daemon's own cgroup: opencode's go on with a cut turn by themselves.
	StrayPIDs() []int
	// StopAgents asks the user manager to stop that slice.
	StopAgents(limit time.Duration) error
	Signal(pid int, sig syscall.Signal) error
	// CanHandOver asks whether the guestd that runs would hand over.
	CanHandOver() bool
	// Selfcheck runs a program of a release that is not live yet.
	Selfcheck(limit time.Duration, argv ...string) error
}

// UnitState is what systemd says of a unit.
type UnitState struct {
	Active   string
	Result   string
	PID      int
	Restarts int
}

// Health is the Workspace daemon's GET /api/v1/health, the fields the
// updater reads (guest-layer.md, "Busy").
type Health struct {
	OK      bool   `json:"ok"`
	Version string `json:"version"`
	// Handover is true when the daemon can be replaced with agents at
	// work. Then BlockedBy alone says busy, for at most WaitS seconds.
	Handover  bool   `json:"handover"`
	BlockedBy string `json:"handover_blocked_by"`
	WaitS     int    `json:"handover_wait_s"`
	// What a daemon without a handover would lose.
	ActiveTurns     int  `json:"active_turns"`
	AgyActive       bool `json:"agy_acp_active"`
	PTYSessions     int  `json:"pty_sessions"`
	BrowserSessions int  `json:"browser_sessions"`
	AgentLogins     int  `json:"agent_logins"`
	Draining        bool `json:"draining"`
	DrainSignal     bool `json:"supports_drain_signal"`
}

// Working reports whether a restart of a daemon with no handover, or the
// end of its agents, would lose something.
func (h Health) Working() bool {
	return h.ActiveTurns+h.PTYSessions+h.BrowserSessions+h.AgentLogins > 0 || h.AgyActive
}

type systemd struct{ u *Updater }

const (
	workspaceSocket = "/run/repose/workspace/workspace.sock"
	agentsSlice     = "repose-agents.slice"
	daemonRunDir    = "/run/repose/workspace" // with the holders' journals (agent-holder.md)
	guestdUnit      = "guestd.service"
	daemonUnit      = "repose-workspace.service"
	daemonSocket    = "repose-workspace.socket"
)

func command(limit time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	c := exec.CommandContext(ctx, name, args...)
	c.WaitDelay = time.Second // a grandchild that holds the pipe must not hold us
	b, err := c.CombinedOutput()
	if ctx.Err() != nil {
		return "", fmt.Errorf("%s %s: no answer in %s", name, strings.Join(args, " "), limit)
	}
	if err != nil {
		return "", fmt.Errorf("%s %s: %w: %.300s", name, strings.Join(args, " "), err, b)
	}
	return string(b), nil
}

func (systemd) Ctl(limit time.Duration, args ...string) error {
	_, err := command(limit, "systemctl", args...)
	return err
}

func (systemd) Show(names ...string) (map[string]UnitState, error) {
	if len(names) == 0 {
		return nil, nil
	}
	out, err := command(5*time.Second, "systemctl", append([]string{"show", "-p", "Id,ActiveState,Result,MainPID,NRestarts"}, names...)...)
	if err != nil {
		return nil, err
	}
	o := map[string]UnitState{}
	for block := range strings.SplitSeq(out, "\n\n") {
		var id string
		var s UnitState
		for l := range strings.SplitSeq(block, "\n") {
			k, v, _ := strings.Cut(l, "=")
			switch k {
			case "Id":
				id = v
			case "ActiveState":
				s.Active = v
			case "Result":
				s.Result = v
			case "MainPID":
				s.PID, _ = strconv.Atoi(v)
			case "NRestarts":
				s.Restarts, _ = strconv.Atoi(v)
			}
		}
		if id != "" {
			o[id] = s
		}
	}
	return o, nil
}

func (systemd) Health(limit time.Duration) (Health, error) {
	var h Health
	c := http.Client{Timeout: limit, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", workspaceSocket)
		},
	}}
	r, err := c.Get("http://workspace/api/v1/health")
	if err != nil {
		return h, err
	}
	defer func() { _ = r.Body.Close() }()
	if r.StatusCode != http.StatusOK {
		return h, fmt.Errorf("health answers %d", r.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&h); err != nil {
		return h, err
	}
	if !h.OK {
		return h, errors.New("health is not ok")
	}
	return h, nil
}

func (s systemd) StrayPIDs() []int {
	var o []int
	b, _ := os.ReadFile("/sys/fs/cgroup/system.slice/" + daemonUnit + "/cgroup.procs")
	for f := range strings.FieldsSeq(string(b)) {
		cmd, _ := os.ReadFile(filepath.Join(s.u.Proc, f, "cmdline"))
		args := strings.Split(string(cmd), "\x00")
		for i, a := range args {
			if filepath.Base(a) == "opencode" && i+1 < len(args) && args[i+1] == "serve" {
				if n, err := strconv.Atoi(f); err == nil {
					o = append(o, n)
				}
			}
		}
	}
	return o
}

func (s systemd) AgentPIDs() []int {
	var o []int
	// systemd puts a slice called repose-agents under one called repose.
	const manager = "/sys/fs/cgroup/user.slice/user-1000.slice/user@1000.service/"
	for _, d := range []string{manager + "repose.slice/" + agentsSlice, manager + agentsSlice} {
		_ = filepath.WalkDir(d, func(p string, e os.DirEntry, err error) error {
			if err == nil && e.Name() == "cgroup.procs" {
				b, _ := os.ReadFile(p)
				for f := range strings.FieldsSeq(string(b)) {
					if n, err := strconv.Atoi(f); err == nil {
						o = append(o, n)
					}
				}
			}
			return nil
		})
	}
	return o
}

func (systemd) StopAgents(limit time.Duration) error {
	_, err := command(limit, "systemctl", "--user", "-M", "dev@", "stop", agentsSlice)
	return err
}

func (systemd) CanHandOver() bool { return handover.Answers(handover.GuestdSocket) }

func (systemd) Signal(pid int, sig syscall.Signal) error { return syscall.Kill(pid, sig) }

func (systemd) Selfcheck(limit time.Duration, argv ...string) error {
	_, err := command(limit, argv[0], argv[1:]...)
	return err
}
