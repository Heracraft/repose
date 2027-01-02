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

const goalUsage = `usage: repose-workspace goal [--socket PATH | --addr HOST:PORT] COMMAND [--thread ID]

  show          [--pretty] print the goal (JSON by default, scannable summary with --pretty)
  steps         replace the steps with the JSON on standard input:
                {"name": "...", "now": "...", "steps": [{"title": "...", "state": "todo|doing|done|blocked",
                 "thread_id": "...", "proof": "...", "note": "..."}],
                 "links": [{"label": "...", "url": "..."}]}
  step          [ID|TITLE] [--id ID] [--title TITLE] [--state todo|doing|done|blocked]
                [--thread-id ID] [--proof PROOF] [--note NOTE] [--now TEXT]
                update one step or add a new step without wiping other steps
  now           [--now TEXT | TEXT] update the one-line status
  wave          --wait-for ID1,ID2 [--label TEXT] [--wake-on all_done|any_done]
                register a wave barrier to wake the lead once after parallel workers finish
  check         --name NAME --cmd COMMAND [--worktree PATH]
                run a daemon-verified check command and record pass/fail on the goal
  handoff       [--note TEXT] [--wake]
                rotate the lead's context using a fresh Blackboard snapshot
  settle-worker [--worker ID | ID] settle a finished idle worker of this goal
  roster        [--json] print live healthy worker harnesses, models, and effort tiers
  decide        --what TEXT --why TEXT   record a choice you made without asking
  finish        --now TEXT [--tested TEXT] [--left-out TEXT]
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

var goalValueFlags = map[string]bool{
	"socket":    true,
	"addr":      true,
	"thread":    true,
	"what":      true,
	"why":       true,
	"now":       true,
	"tested":    true,
	"left-out":  true,
	"id":        true,
	"title":     true,
	"state":     true,
	"thread-id": true,
	"proof":     true,
	"note":      true,
	"needs":     true,
	"worker":    true,
	"worker-id": true,
	"wait-for":  true,
	"label":     true,
	"wake-on":   true,
	"name":      true,
	"cmd":       true,
	"command":   true,
	"worktree":  true,
}

// reorderGoalFlags moves flags ahead of positional arguments so callers can
// pass flags like --socket, --addr, --thread, or --state anywhere after the verb.
func reorderGoalFlags(args []string) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			flags = append(flags, arg)
			name := strings.TrimLeft(arg, "-")
			if !strings.Contains(name, "=") && goalValueFlags[name] && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		pos = append(pos, arg)
	}
	return append(flags, pos...)
}

func defaultGoalThreadID() string {
	if id := strings.TrimSpace(os.Getenv("REPOSE_GOAL_LEAD")); id != "" {
		return id
	}
	return strings.TrimSpace(os.Getenv("REPOSE_THREAD_ID"))
}

func runGoal(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	top := flag.NewFlagSet("goal", flag.ContinueOnError)
	top.SetOutput(io.Discard)
	topSocket := top.String("socket", os.Getenv("REPOSE_WORKSPACE_SOCKET"), "")
	topAddr := top.String("addr", os.Getenv("REPOSE_WORKSPACE_ADDR"), "")
	if err := top.Parse(args); err != nil || top.NArg() == 0 {
		_, _ = fmt.Fprint(stderr, goalUsage)
		return 1
	}
	verb := top.Arg(0)
	fs := flag.NewFlagSet("goal "+verb, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	socket := fs.String("socket", *topSocket, "")
	addr := fs.String("addr", *topAddr, "")
	thread := fs.String("thread", defaultGoalThreadID(), "")
	pretty := fs.Bool("pretty", false, "")
	jsonOut := fs.Bool("json", false, "")
	what := fs.String("what", "", "")
	why := fs.String("why", "", "")
	now := fs.String("now", "", "")
	tested := fs.String("tested", "", "")
	leftOut := fs.String("left-out", "", "")
	stepID := fs.String("id", "", "")
	stepTitle := fs.String("title", "", "")
	stepState := fs.String("state", "", "")
	stepThreadID := fs.String("thread-id", "", "")
	stepProof := fs.String("proof", "", "")
	stepNote := fs.String("note", "", "")
	worker := fs.String("worker", "", "")
	workerID := fs.String("worker-id", "", "")
	waitFor := fs.String("wait-for", "", "")
	waveLabel := fs.String("label", "", "")
	wakeOn := fs.String("wake-on", "", "")
	checkName := fs.String("name", "", "")
	checkCmd := fs.String("cmd", "", "")
	checkCommand := fs.String("command", "", "")
	checkWorktree := fs.String("worktree", "", "")
	handoffWake := fs.Bool("wake", false, "")

	if err := fs.Parse(reorderGoalFlags(top.Args()[1:])); err != nil {
		_, _ = fmt.Fprint(stderr, goalUsage)
		return 1
	}
	setFlags := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { setFlags[f.Name] = true })

	allowPos := verb == "now" || verb == "step" || verb == "settle-worker"
	if !allowPos && fs.NArg() > 0 {
		_, _ = fmt.Fprint(stderr, goalUsage)
		return 1
	}
	switch verb {
	case "show", "steps", "step", "now", "wave", "check", "handoff", "settle-worker", "roster", "decide", "finish":
	default:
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
		if *pretty {
			live, reason := d.callLive(path + "?live=1")
			if reason != "" {
				return fail(reason)
			}
			_, _ = fmt.Fprint(stdout, formatPrettyGoal(live))
			return 0
		}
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
	case "step":
		req := workspace.PatchGoalStepRequest{
			ID:    strings.TrimSpace(*stepID),
			Title: strings.TrimSpace(*stepTitle),
			State: strings.TrimSpace(*stepState),
		}
		if fs.NArg() > 1 {
			_, _ = fmt.Fprint(stderr, goalUsage)
			return 1
		}
		if fs.NArg() == 1 {
			pos := strings.TrimSpace(fs.Arg(0))
			switch {
			case req.ID == "" && strings.HasPrefix(pos, "st-"):
				req.ID = pos
			case req.Title == "":
				req.Title = pos
			default:
				_, _ = fmt.Fprint(stderr, goalUsage)
				return 1
			}
		}
		if setFlags["thread-id"] {
			v := *stepThreadID
			req.ThreadID = &v
		}
		if setFlags["proof"] {
			v := *stepProof
			req.Proof = &v
		}
		if setFlags["note"] {
			v := *stepNote
			req.Note = &v
		}
		if setFlags["now"] {
			v := *now
			req.Now = &v
		}
		body, _ := json.Marshal(req)
		if _, reason := d.call(http.MethodPatch, path+"/step", body, &goal); reason != "" {
			return fail(reason)
		}
		_, _ = fmt.Fprintf(stdout, "Step saved: %d of %d done.\n", goal.done(), len(goal.Steps))
	case "now":
		nowText := strings.TrimSpace(*now)
		if nowText == "" && fs.NArg() > 0 {
			nowText = strings.TrimSpace(strings.Join(fs.Args(), " "))
		}
		body, _ := json.Marshal(map[string]string{"now": nowText})
		if _, reason := d.call(http.MethodPatch, path+"/now", body, &goal); reason != "" {
			return fail(reason)
		}
		_, _ = fmt.Fprintln(stdout, "Status updated.")
	case "wave":
		var ids []string
		for _, part := range strings.Split(*waitFor, ",") {
			if p := strings.TrimSpace(part); p != "" {
				ids = append(ids, p)
			}
		}
		body, _ := json.Marshal(workspace.SetGoalWaveRequest{
			WaitFor: ids,
			Label:   strings.TrimSpace(*waveLabel),
			WakeOn:  strings.TrimSpace(*wakeOn),
		})
		if _, reason := d.call(http.MethodPost, path+"/wave", body, &goal); reason != "" {
			return fail(reason)
		}
		if len(ids) == 0 {
			_, _ = fmt.Fprintln(stdout, "Wave barrier cleared.")
		} else {
			_, _ = fmt.Fprintf(stdout, "Wave barrier armed for %d worker(s).\n", len(ids))
		}
	case "check":
		cmdLine := strings.TrimSpace(*checkCmd)
		if cmdLine == "" {
			cmdLine = strings.TrimSpace(*checkCommand)
		}
		body, _ := json.Marshal(workspace.RunGoalCheckRequest{
			Name:     strings.TrimSpace(*checkName),
			Command:  cmdLine,
			Worktree: strings.TrimSpace(*checkWorktree),
		})
		chk, reason := d.callCheck(path+"/checks/run", body)
		if reason != "" {
			return fail(reason)
		}
		_, _ = fmt.Fprintf(stdout, "Check %q: %s (exit %d, %dms).\n", chk.Name, chk.Status, chk.ExitCode, chk.DurationMs)
	case "handoff":
		body, _ := json.Marshal(workspace.RotateGoalConductorRequest{
			Note: strings.TrimSpace(*stepNote),
			Wake: *handoffWake,
		})
		if _, reason := d.call(http.MethodPost, path+"/rotate", body, &goal); reason != "" {
			return fail(reason)
		}
		_, _ = fmt.Fprintln(stdout, "Lead context rotated with Blackboard snapshot.")
	case "settle-worker":
		target := strings.TrimSpace(*worker)
		if target == "" {
			target = strings.TrimSpace(*workerID)
		}
		if target == "" && fs.NArg() == 1 {
			target = strings.TrimSpace(fs.Arg(0))
		} else if fs.NArg() > 1 {
			_, _ = fmt.Fprint(stderr, goalUsage)
			return 1
		}
		body, _ := json.Marshal(map[string]string{"thread_id": target})
		if _, reason := d.call(http.MethodPost, path+"/settle-worker", body, &goal); reason != "" {
			return fail(reason)
		}
		_, _ = fmt.Fprintln(stdout, "Worker settled.")
	case "roster":
		req, err := http.NewRequest(http.MethodGet, d.base()+path+"/roster", nil)
		if err != nil {
			return fail(goalNoDaemon)
		}
		resp, err := d.client().Do(req)
		if err != nil {
			return fail(goalNoDaemon)
		}
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if resp.StatusCode >= 300 {
			var e struct {
				Error string `json:"error"`
			}
			_ = json.Unmarshal(raw, &e)
			if e.Error == "" {
				e.Error = fmt.Sprintf("Workspace answered %d.", resp.StatusCode)
			}
			return fail(e.Error)
		}
		if *jsonOut {
			_, _ = fmt.Fprintln(stdout, string(bytes.TrimSpace(raw)))
			return 0
		}
		var out workspace.GoalRoster
		if err := json.Unmarshal(raw, &out); err != nil {
			return fail("Workspace returned an invalid roster.")
		}
		_, _ = fmt.Fprint(stdout, strings.TrimLeft(out.Text, "\n"))
		return 0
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
	}
	return 0
}

type goalLiveResponse struct {
	Goal        workspace.Goal             `json:"goal"`
	WorkersLive []workspace.GoalWorkerLive `json:"workers_live"`
	BaseBranch  string                     `json:"base_branch"`
	BaseCommit  string                     `json:"base_commit"`
	Error       string                     `json:"error"`
}

func (d goalDaemon) callLive(path string) (goalLiveResponse, string) {
	req, err := http.NewRequest(http.MethodGet, d.base()+path, nil)
	if err != nil {
		return goalLiveResponse{}, goalNoDaemon
	}
	resp, err := d.client().Do(req)
	if err != nil {
		return goalLiveResponse{}, goalNoDaemon
	}
	defer func() { _ = resp.Body.Close() }()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	var out goalLiveResponse
	_ = json.Unmarshal(answer, &out)
	if resp.StatusCode >= 300 {
		if out.Error == "" {
			out.Error = fmt.Sprintf("Workspace answered %d.", resp.StatusCode)
		}
		return goalLiveResponse{}, out.Error
	}
	return out, ""
}

func formatPrettyGoal(resp goalLiveResponse) string {
	g := resp.Goal
	var b strings.Builder
	name := g.Name
	if name == "" {
		name = "(unnamed)"
	}
	state := "active"
	if g.Runtime != nil && g.Runtime.Phase != "" {
		state = string(g.Runtime.Phase)
	} else if g.FinishedAt != "" {
		state = "finished"
	} else if g.PausedAt != "" {
		state = "paused"
	}
	fmt.Fprintf(&b, "Goal: %s (%s) [%s]\n", name, g.LeadThreadID, state)
	if g.Policy != nil && !g.Policy.IsEmpty() {
		var rules []string
		if g.Policy.BlockBrowserBridge {
			rules = append(rules, "no-browser-bridge")
		}
		if g.Policy.BlockGitPush {
			rules = append(rules, "no-git-push")
		}
		if g.Policy.WorktreesOnly {
			rules = append(rules, "worktrees-only")
		}
		if g.Policy.BaseBranch != "" {
			rules = append(rules, "base="+g.Policy.BaseBranch)
		}
		fmt.Fprintf(&b, "Policy: %s\n", strings.Join(rules, ", "))
	}
	if g.Runtime != nil && g.Runtime.Wave != nil && len(g.Runtime.Wave.WaitFor) > 0 {
		w := g.Runtime.Wave
		lbl := w.Label
		if lbl == "" {
			lbl = w.ID
		}
		fmt.Fprintf(&b, "Wave: %s (%d/%d done)\n", lbl, len(w.DoneIDs), len(w.WaitFor))
	}
	if resp.BaseBranch != "" || resp.BaseCommit != "" {
		base := resp.BaseBranch
		if base == "" {
			base = "(detached)"
		}
		if len(resp.BaseCommit) > 7 {
			base += " @ " + resp.BaseCommit[:7]
		} else if resp.BaseCommit != "" {
			base += " @ " + resp.BaseCommit
		}
		fmt.Fprintf(&b, "Base: %s\n", base)
	}
	if g.Workers != nil {
		mode := "default"
		if g.Workers.Strict {
			mode = "strict"
		}
		desc := string(g.Workers.Agent)
		if g.Workers.Model != "" {
			desc += "/" + g.Workers.Model
		}
		if g.Workers.Effort != "" {
			desc += " (" + string(g.Workers.Effort) + " effort)"
		}
		fmt.Fprintf(&b, "Worker policy: %s [%s]\n", desc, mode)
	}
	if g.Text != "" {
		fmt.Fprintf(&b, "Prompt: %s\n", g.Text)
	}
	if g.Now != "" {
		fmt.Fprintf(&b, "Now: %s\n", g.Now)
	}

	var personDecisions, leadDecisions []workspace.GoalDecision
	for _, d := range g.Decisions {
		if d.By == "you" {
			personDecisions = append(personDecisions, d)
		} else {
			leadDecisions = append(leadDecisions, d)
		}
	}
	if len(personDecisions) > 0 {
		fmt.Fprintf(&b, "\nDecisions by you (%d):\n", len(personDecisions))
		for _, d := range personDecisions {
			fmt.Fprintf(&b, "  - %s (question: %s)\n", d.What, d.Why)
		}
	}

	workersByID := make(map[string]workspace.GoalWorkerLive, len(resp.WorkersLive))
	for _, w := range resp.WorkersLive {
		workersByID[w.ThreadID] = w
	}
	assigned := make(map[string]bool)
	doneCount := 0
	for _, s := range g.Steps {
		if s.State == "done" {
			doneCount++
		}
		if s.ThreadID != "" {
			assigned[s.ThreadID] = true
		}
	}
	fmt.Fprintf(&b, "\nSteps (%d/%d done):\n", doneCount, len(g.Steps))
	if len(g.Steps) == 0 {
		b.WriteString("  (none published yet)\n")
	}
	for _, s := range g.Steps {
		fmt.Fprintf(&b, "  [%s] %s  %s\n", s.State, s.ID, s.Title)
		if s.ThreadID != "" {
			if w, ok := workersByID[s.ThreadID]; ok {
				fmt.Fprintf(&b, "      worker: %s\n", formatWorkerLiveLine(w))
			} else {
				fmt.Fprintf(&b, "      worker: %s\n", s.ThreadID)
			}
		}
		if s.Proof != "" {
			fmt.Fprintf(&b, "      proof: %s\n", s.Proof)
		}
		if s.Note != "" {
			fmt.Fprintf(&b, "      note: %s\n", s.Note)
		}
	}

	var unassigned []workspace.GoalWorkerLive
	for _, w := range resp.WorkersLive {
		if !w.IsLead && !assigned[w.ThreadID] {
			unassigned = append(unassigned, w)
		}
	}
	if len(unassigned) > 0 {
		fmt.Fprintf(&b, "\nUnassigned workers (%d):\n", len(unassigned))
		for _, w := range unassigned {
			fmt.Fprintf(&b, "  - %s\n", formatWorkerLiveLine(w))
		}
	}

	if len(leadDecisions) > 0 {
		limit := min(len(leadDecisions), 10)
		fmt.Fprintf(&b, "\nLead decisions (%d):\n", len(leadDecisions))
		for _, d := range leadDecisions[:limit] {
			fmt.Fprintf(&b, "  - %s (why: %s)\n", d.What, d.Why)
		}
		if len(leadDecisions) > limit {
			fmt.Fprintf(&b, "  ... and %d more\n", len(leadDecisions)-limit)
		}
	}
	if len(g.Checks) > 0 {
		b.WriteString("\nChecks:\n")
		for _, c := range g.Checks {
			fmt.Fprintf(&b, "  [%s] %s (exit %d): %s\n", c.Status, c.Name, c.ExitCode, c.Summary)
		}
	}
	if len(g.Links) > 0 {
		b.WriteString("\nLinks:\n")
		for _, l := range g.Links {
			fmt.Fprintf(&b, "  - %s: %s\n", l.Label, l.URL)
		}
	}
	if g.Tested != "" {
		fmt.Fprintf(&b, "\nTested: %s\n", g.Tested)
	}
	if g.LeftOut != "" {
		fmt.Fprintf(&b, "Left out: %s\n", g.LeftOut)
	}
	return b.String()
}

func formatWorkerLiveLine(w workspace.GoalWorkerLive) string {
	var parts []string
	head := w.ThreadID
	if w.Title != "" {
		head += " (" + w.Title + ")"
	}
	parts = append(parts, head)
	if w.Status != "" {
		st := w.Status
		if w.Settled {
			st += ", settled"
		}
		parts = append(parts, "status="+st)
	} else if w.Settled {
		parts = append(parts, "settled")
	}
	if w.Agent != "" {
		ag := w.Agent
		if w.Model != "" {
			ag += "/" + w.Model
		}
		parts = append(parts, ag)
	}
	if w.Branch != "" {
		parts = append(parts, "branch="+w.Branch)
	}
	if w.GoalHold != "" {
		parts = append(parts, "hold="+w.GoalHold)
	}
	if w.PendingApprovals > 0 {
		parts = append(parts, fmt.Sprintf("approvals=%d", w.PendingApprovals))
	}
	if w.LastError != "" {
		parts = append(parts, "error="+w.LastError)
	}
	return strings.Join(parts, " | ")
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

func (d goalDaemon) callCheck(path string, body []byte) (workspace.GoalCheck, string) {
	client := d.client()
	client.Timeout = 135 * time.Second
	req, err := http.NewRequest(http.MethodPost, d.base()+path, bytes.NewReader(body))
	if err != nil {
		return workspace.GoalCheck{}, goalNoDaemon
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return workspace.GoalCheck{}, goalNoDaemon
	}
	defer func() { _ = resp.Body.Close() }()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	var out struct {
		Check workspace.GoalCheck `json:"check"`
		Error string              `json:"error"`
	}
	_ = json.Unmarshal(answer, &out)
	if resp.StatusCode >= 300 {
		if out.Error == "" {
			out.Error = fmt.Sprintf("Workspace answered %d.", resp.StatusCode)
		}
		return workspace.GoalCheck{}, out.Error
	}
	return out.Check, ""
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
