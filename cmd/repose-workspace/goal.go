package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/workspace"
)

// `repose-workspace goal` is how the thread that leads a goal reports on it
// (docs/interfaces/workspace-goals.md). It talks to the daemon's socket, so
// every agent with a shell can use it. It prints one line on success, and the
// reason on stderr with exit 1 otherwise.

const goalUsage = `usage: repose-workspace goal [--socket PATH | --addr HOST:PORT] COMMAND --thread ID

  show    print the goal as JSON
  steps   replace the steps with the JSON on standard input:
          {"name": "...", "now": "...", "steps": [{"title": "...", "state": "todo|doing|done|blocked",
           "thread_id": "...", "proof": "...", "note": "..."}],
           "links": [{"label": "...", "url": "..."}]}
  decide  --what TEXT --why TEXT   record a choice you made without asking
  finish  --now TEXT [--tested TEXT] [--left-out TEXT]
          say the goal is done; every step must be done
`

// goalDaemon is where the daemon listens: a Unix socket, or a TCP address.
type goalDaemon struct{ socket, addr string }

func (d goalDaemon) client() *http.Client {
	tr := &http.Transport{}
	if d.socket != "" {
		tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", d.socket)
		}
	}
	return &http.Client{Transport: tr, Timeout: 30 * time.Second}
}

func (d goalDaemon) base() string {
	if d.socket != "" {
		return "http://workspace"
	}
	return "http://" + d.addr
}

func runGoal(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	top := flag.NewFlagSet("goal", flag.ContinueOnError)
	top.SetOutput(io.Discard)
	socket := top.String("socket", os.Getenv("REPOSE_WORKSPACE_SOCKET"), "")
	addr := top.String("addr", os.Getenv("REPOSE_WORKSPACE_ADDR"), "")
	if err := top.Parse(args); err != nil || top.NArg() == 0 {
		_, _ = fmt.Fprint(stderr, goalUsage)
		return 1
	}
	verb := top.Arg(0)
	fs := flag.NewFlagSet("goal "+verb, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	thread := fs.String("thread", "", "")
	what := fs.String("what", "", "")
	why := fs.String("why", "", "")
	now := fs.String("now", "", "")
	tested := fs.String("tested", "", "")
	leftOut := fs.String("left-out", "", "")
	if err := fs.Parse(top.Args()[1:]); err != nil || fs.NArg() > 0 {
		_, _ = fmt.Fprint(stderr, goalUsage)
		return 1
	}
	if strings.TrimSpace(*thread) == "" {
		_, _ = fmt.Fprintln(stderr, "Name the thread that leads the goal with --thread ID.")
		return 1
	}
	d := goalDaemon{socket: strings.TrimSpace(*socket), addr: strings.TrimSpace(*addr)}
	if d.socket == "" && d.addr == "" {
		d.socket = workspace.MachineWorkspaceSocketPath
	}
	// A reason is a sentence for the agent: the daemon's own, or one of ours.
	fail := func(reason string) int {
		_, _ = fmt.Fprintln(stderr, reason)
		return 1
	}
	machine, reason := d.localMachine()
	if reason != "" {
		return fail(reason)
	}
	path := "/api/v1/machines/" + url.PathEscape(machine) + "/goals/" + url.PathEscape(strings.TrimSpace(*thread))
	var goal goalView
	switch verb {
	case "show":
		raw, reason := d.call(http.MethodGet, path, nil, &goal)
		if reason != "" {
			return fail(reason)
		}
		_, _ = fmt.Fprintln(stdout, string(raw))
		return 0
	case "steps":
		body, err := io.ReadAll(io.LimitReader(stdin, 256<<10))
		if err != nil || len(bytes.TrimSpace(body)) == 0 {
			return fail("Send the steps as JSON on standard input: {\"name\", \"now\", \"steps\": [{\"title\", \"state\"}]}.")
		}
		if _, reason := d.call(http.MethodPut, path+"/steps", body, &goal); reason != "" {
			return fail(reason)
		}
		_, _ = fmt.Fprintf(stdout, "Steps saved: %d of %d done.\n", goal.done(), len(goal.Steps))
	case "decide":
		body, _ := json.Marshal(map[string]string{"what": *what, "why": *why})
		if _, reason := d.call(http.MethodPost, path+"/decisions", body, &goal); reason != "" {
			return fail(reason)
		}
		_, _ = fmt.Fprintf(stdout, "Decision recorded: %d in all.\n", len(goal.Decisions))
	case "finish":
		body, _ := json.Marshal(workspace.FinishGoalRequest{Now: *now, Tested: *tested, LeftOut: *leftOut})
		if _, reason := d.call(http.MethodPost, path+"/finish", body, &goal); reason != "" {
			return fail(reason)
		}
		_, _ = fmt.Fprintln(stdout, "Goal finished.")
	default:
		_, _ = fmt.Fprint(stderr, goalUsage)
		return 1
	}
	return 0
}

type goalView struct {
	Steps []struct {
		State string `json:"state"`
	} `json:"steps"`
	Decisions []json.RawMessage `json:"decisions"`
}

func (g goalView) done() int {
	n := 0
	for _, s := range g.Steps {
		if s.State == "done" {
			n++
		}
	}
	return n
}

const goalNoDaemon = "Workspace does not answer on this machine, so the goal was not changed: try again in a moment."

// localMachine returns the machine's name as the daemon says it, or the
// reason it could not.
func (d goalDaemon) localMachine() (machine, reason string) {
	var health struct {
		LocalMachine string `json:"local_machine"`
	}
	req, err := http.NewRequest(http.MethodGet, d.base()+"/api/v1/health", nil)
	if err != nil {
		return "", goalNoDaemon
	}
	resp, err := d.client().Do(req)
	if err != nil {
		return "", goalNoDaemon
	}
	defer func() { _ = resp.Body.Close() }()
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&health) != nil || health.LocalMachine == "" {
		return "", "Workspace on this machine is too old for goals."
	}
	return health.LocalMachine, ""
}

// call returns the goal in the answer, raw and decoded, or the reason the
// daemon gave for its refusal.
func (d goalDaemon) call(method, path string, body []byte, goal *goalView) (raw json.RawMessage, reason string) {
	req, err := http.NewRequest(method, d.base()+path, bytes.NewReader(body))
	if err != nil {
		return nil, goalNoDaemon
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := d.client().Do(req)
	if err != nil {
		return nil, goalNoDaemon
	}
	defer func() { _ = resp.Body.Close() }()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	var out struct {
		Goal  json.RawMessage `json:"goal"`
		Error string          `json:"error"`
	}
	_ = json.Unmarshal(answer, &out)
	if resp.StatusCode >= 300 {
		if out.Error == "" {
			out.Error = fmt.Sprintf("Workspace answered %d.", resp.StatusCode)
		}
		return nil, out.Error
	}
	_ = json.Unmarshal(out.Goal, goal)
	return out.Goal, ""
}

// goalCommandFor is the command the lead's brief prints: this binary, and the
// place this daemon listens when it is not the machine's own socket.
func goalCommandFor(machineSocket bool, socketPath, addr string) string {
	bin := "repose-workspace"
	if exe, err := os.Executable(); err == nil {
		if onPath, err := exec.LookPath(bin); err != nil || !sameFile(onPath, exe) {
			bin = exe
		}
	}
	switch {
	case machineSocket:
		return bin + " goal"
	case strings.TrimSpace(socketPath) != "":
		if abs, err := filepath.Abs(socketPath); err == nil {
			socketPath = abs
		}
		return bin + " goal --socket " + socketPath
	case strings.TrimSpace(addr) != "":
		return bin + " goal --addr " + addr
	}
	return bin + " goal"
}

func sameFile(a, b string) bool {
	sa, errA := os.Stat(a)
	sb, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(sa, sb)
}
