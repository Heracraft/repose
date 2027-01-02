package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/heracraft/repose/internal/workspace"
)

// `repose-workspace here` is how an agent reads where the person is and what
// they have open beside its thread. `desk add` puts a file, port, commit or
// thread there, and `handoff` writes the one line a tab shows for the thread
// (docs/interfaces/workspace-attention.md). Like `goal`, they talk to the
// daemon's socket, print one line on success, and the reason on stderr with
// exit 1 otherwise.

const deskUsage = `usage: repose-workspace desk [--socket PATH | --addr HOST:PORT] [COMMAND] [--thread ID]

  (no command)  the same as repose-workspace here
  add TARGET    [--note TEXT] put a file, port, commit or thread beside this thread.
                It waits there until the person opens it.
                TARGET: path, path:88, path:88-120, :4310, :4310/api/summary,
                a commit id, a thread id
  remove ID     take one of your items off the desk
`

const hereUsage = `usage: repose-workspace here [--socket PATH | --addr HOST:PORT] [--thread ID] [--json]

  Prints where the person is, what they have open beside this thread, what is
  staged there for them, a request of yours that waits, and each worker's line.
`

const handoffUsage = `usage: repose-workspace handoff [--needs answer|review|nothing] "ONE LINE"
       repose-workspace handoff --clear

  Writes the one line the person reads on this thread's tab: where the work
  stands and what you need from them. It replaces the line before it.
`

const (
	deskNoDaemon    = "Workspace does not answer on this machine: try again in a moment."
	deskTooOld      = "Workspace on this machine is too old for the desk."
	handoffTooOld   = "Workspace on this machine is too old for a handoff line."
	deskOwnThread   = "A thread writes to its own desk only: leave --thread out."
	deskUnreadable  = "Workspace returned a desk this command cannot read."
	hereLabelWidth  = 9
	hereIdleAfterS  = 60
	hereLineMaxRune = 200
)

// foreignThread reports whether --thread names another thread than the one
// this command runs in. An agent reads any thread of its machine and writes
// to its own.
func foreignThread(threadID string) bool {
	own := strings.TrimSpace(os.Getenv("REPOSE_THREAD_ID"))
	return own != "" && threadID != own
}

var (
	deskLinesSuffixRe = regexp.MustCompile(`^(.+):([1-9][0-9]*(?:-[1-9][0-9]*)?)$`)
	deskCommitRe      = regexp.MustCompile(`^[0-9a-fA-F]{7,40}$`)
	deskThreadRe      = regexp.MustCompile(`^thr-[A-Za-z0-9_-]+$`)
	deskPortRe        = regexp.MustCompile(`^[0-9]{1,5}$`)
)

// parseDeskTarget reads what the agent named. A file that exists wins over
// every other reading, so a file called 4310 or deadbeef stays a file.
//
// reason is a sentence for the agent when the target cannot be read.
func parseDeskTarget(target, cwd string, exists func(string) bool) (req workspace.DeskAddRequest, reason string) {
	target = strings.TrimSpace(target)
	if target == "" {
		return workspace.DeskAddRequest{}, "Name a file, a port, a commit or a thread."
	}
	abs := func(p string) string {
		if strings.HasPrefix(p, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				p = filepath.Join(home, p[2:])
			}
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(cwd, p)
		}
		return filepath.Clean(p)
	}
	if rest, ok := strings.CutPrefix(target, ":"); ok {
		portText, urlPath, _ := strings.Cut(rest, "/")
		port, err := strconv.Atoi(portText)
		if err != nil || port < 1 || port > 65535 {
			return workspace.DeskAddRequest{}, "Name a port from 1 to 65535, as :4310 or :4310/path."
		}
		req = workspace.DeskAddRequest{Kind: "port", Port: port}
		if strings.Contains(rest, "/") {
			req.URLPath = "/" + urlPath
		}
		return req, ""
	}
	if exists(abs(target)) {
		return workspace.DeskAddRequest{Kind: "file", Path: abs(target)}, ""
	}
	if m := deskLinesSuffixRe.FindStringSubmatch(target); m != nil && exists(abs(m[1])) {
		return workspace.DeskAddRequest{Kind: "file", Path: abs(m[1]), Lines: m[2]}, ""
	}
	if deskPortRe.MatchString(target) {
		if port, _ := strconv.Atoi(target); port >= 1 && port <= 65535 {
			return workspace.DeskAddRequest{Kind: "port", Port: port}, ""
		}
	}
	if deskCommitRe.MatchString(target) {
		return workspace.DeskAddRequest{Kind: "commit", SHA: strings.ToLower(target)}, ""
	}
	if deskThreadRe.MatchString(target) {
		return workspace.DeskAddRequest{Kind: "thread", ThreadID: target}, ""
	}
	// Nothing else fits: it is a path, and the daemon says what is wrong with it.
	if m := deskLinesSuffixRe.FindStringSubmatch(target); m != nil {
		return workspace.DeskAddRequest{Kind: "file", Path: abs(m[1]), Lines: m[2]}, ""
	}
	return workspace.DeskAddRequest{Kind: "file", Path: abs(target)}, ""
}

// deskItemLabel names an item the way the agent named it.
func deskItemLabel(it workspace.DeskItem) string {
	switch it.Kind {
	case "file":
		if it.Lines != "" {
			return it.Path + " " + it.Lines
		}
		return it.Path
	case "port":
		if it.URLPath != "" {
			return strconv.Itoa(it.Port) + " " + it.URLPath
		}
		return strconv.Itoa(it.Port)
	case "commit":
		if len(it.SHA) > 7 {
			return it.SHA[:7]
		}
		return it.SHA
	case "thread":
		return it.ThreadID
	}
	return it.Kind
}

// hereAge writes a number of seconds the way a person says it.
func hereAge(s int) string {
	switch {
	case s < 120:
		return strconv.Itoa(s) + " s"
	case s < 2*3600:
		return strconv.Itoa(s/60) + " min"
	}
	return strconv.Itoa(s/3600) + " h"
}

// herePerson says where the person is in facts. A daemon from before
// presence sends the word alone.
func herePerson(d workspace.DeskResponse) string {
	p := d.Presence
	switch p.OnThread {
	case "none":
		return "no page open"
	case "this", "other":
		where := "on this thread"
		if p.OnThread == "other" {
			where = "on another thread"
		}
		if p.InputAgeS == nil {
			return where
		}
		if *p.InputAgeS > hereIdleAfterS {
			return where + ", idle " + hereAge(*p.InputAgeS)
		}
		return where + ", active " + hereAge(*p.InputAgeS) + " ago"
	}
	return d.Person
}

// formatHere prints one line for each thing there is, under a fixed label.
func formatHere(d workspace.DeskResponse) string {
	var b strings.Builder
	line := func(label, text string) { fmt.Fprintf(&b, "%-*s%s\n", hereLabelWidth, label, text) }
	line("person", herePerson(d))
	if v := d.View; v != nil {
		age := hereAge(v.AgeS) + " ago"
		var parts []string
		for _, f := range v.Files {
			part := f.Path
			if f.Lines != "" {
				part += " " + f.Lines
			}
			if f.Shown && v.Surface == "file" {
				part += " (shown, " + age + ")"
			}
			parts = append(parts, part)
		}
		if p := v.Preview; p != nil {
			part := "preview " + strconv.Itoa(p.Port)
			if p.Path != "" {
				part += " " + p.Path
			}
			if v.Surface == "preview" {
				part += " (shown, " + age + ")"
			}
			parts = append(parts, part)
		}
		if t := v.Terminal; t != nil && (t.Open || t.Running) {
			var notes []string
			if t.Running {
				notes = append(notes, "running")
			}
			if !t.Open {
				notes = append(notes, "panel closed")
			}
			part := "terminal " + t.Name
			if t.Name == "" {
				part = "terminal"
			}
			if len(notes) > 0 {
				part += " (" + strings.Join(notes, ", ") + ")"
			}
			parts = append(parts, part)
		}
		if v.SideThreadID != "" {
			parts = append(parts, "thread "+v.SideThreadID)
		}
		if len(parts) > 0 {
			line("beside", strings.Join(parts, " · "))
		}
	}
	if d.Presence.OtherWindow {
		line("window", "a second window shows this thread with something else beside it")
	}
	for i, it := range d.Items {
		label := ""
		if i == 0 {
			label = "staged"
		}
		text := deskItemLabel(it) + " · not seen"
		if it.Seen {
			text = deskItemLabel(it) + " · seen"
		}
		if it.Source == workspace.DeskSourceTurn {
			text += " · from the turn"
		}
		line(label, text)
	}
	for i, r := range d.Requests {
		label := ""
		if i == 0 {
			label = "request"
		}
		what := r.ToolName
		if what == "" {
			what = r.Kind
		}
		line(label, what+" · waits "+hereAge(r.AgeS))
	}
	for i, w := range d.Workers {
		label := ""
		if i == 0 {
			label = "worker"
		}
		state := w.Status
		switch {
		case w.Status == "needs_you":
			state = "waiting"
		case w.Status != "working" && w.Outcome == workspace.OutcomeFailed:
			state = "failed"
		}
		text := w.ThreadID + "  " + state
		if w.Handoff != nil && w.Handoff.Line != "" {
			said := []rune(w.Handoff.Line)
			if len(said) > hereLineMaxRune {
				said = said[:hereLineMaxRune]
			}
			text += "  \"" + string(said) + "\""
		}
		line(label, text)
	}
	return b.String()
}

// deskMachine asks the daemon for its machine's name and whether it has a desk.
func deskMachine(d goalDaemon) (machine string, features []string, reason string) {
	var health struct {
		LocalMachine string   `json:"local_machine"`
		Features     []string `json:"features"`
	}
	req, err := http.NewRequest(http.MethodGet, d.base()+"/api/v1/health", nil)
	if err != nil {
		return "", nil, deskNoDaemon
	}
	resp, err := d.client().Do(req)
	if err != nil {
		return "", nil, deskNoDaemon
	}
	defer func() { _ = resp.Body.Close() }()
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&health) != nil || health.LocalMachine == "" {
		return "", nil, deskTooOld
	}
	if !slices.Contains(health.Features, "desk") {
		return "", nil, deskTooOld
	}
	return health.LocalMachine, health.Features, ""
}

// deskCall returns the daemon's answer, or the reason it gave for its refusal.
func deskCall(d goalDaemon, method, path string, body []byte) (raw []byte, reason string) {
	req, err := http.NewRequest(method, d.base()+path, bytes.NewReader(body))
	if err != nil {
		return nil, deskNoDaemon
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := d.client().Do(req)
	if err != nil {
		return nil, deskNoDaemon
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ = io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		if e.Error == "" {
			e.Error = fmt.Sprintf("Workspace answered %d.", resp.StatusCode)
		}
		return nil, e.Error
	}
	return raw, ""
}

// deskFlags are the flags every one of these commands takes.
type deskFlags struct {
	fs      *flag.FlagSet
	socket  *string
	addr    *string
	thread  *string
	jsonOut *bool
}

func newDeskFlags(name string) deskFlags {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return deskFlags{
		fs:      fs,
		socket:  fs.String("socket", os.Getenv("REPOSE_WORKSPACE_SOCKET"), ""),
		addr:    fs.String("addr", os.Getenv("REPOSE_WORKSPACE_ADDR"), ""),
		thread:  fs.String("thread", strings.TrimSpace(os.Getenv("REPOSE_THREAD_ID")), ""),
		jsonOut: fs.Bool("json", false, ""),
	}
}

func (f deskFlags) daemon() goalDaemon {
	d := goalDaemon{socket: strings.TrimSpace(*f.socket), addr: strings.TrimSpace(*f.addr)}
	if d.socket == "" && d.addr == "" {
		d.socket = workspace.MachineWorkspaceSocketPath
	}
	return d
}

func deskPath(machine, threadID string) string {
	return "/api/v1/machines/" + url.PathEscape(machine) + "/threads/" + url.PathEscape(threadID)
}

// printHere reads the thread's desk and prints it.
func printHere(d goalDaemon, machine, threadID string, jsonOut bool, stdout io.Writer) (reason string) {
	raw, reason := deskCall(d, http.MethodGet, deskPath(machine, threadID)+"/desk", nil)
	if reason != "" {
		return reason
	}
	if jsonOut {
		_, _ = fmt.Fprintln(stdout, string(bytes.TrimSpace(raw)))
		return ""
	}
	var desk workspace.DeskResponse
	if err := json.Unmarshal(raw, &desk); err != nil || desk.Person == "" {
		return deskUnreadable
	}
	_, _ = fmt.Fprint(stdout, formatHere(desk))
	return ""
}

func runHere(args []string, stdout, stderr io.Writer) int {
	f := newDeskFlags("here")
	if err := f.fs.Parse(reorderGoalFlags(args)); err != nil || f.fs.NArg() != 0 {
		_, _ = fmt.Fprint(stderr, hereUsage)
		return 1
	}
	fail := func(reason string) int {
		_, _ = fmt.Fprintln(stderr, reason)
		return 1
	}
	threadID := strings.TrimSpace(*f.thread)
	if threadID == "" {
		return fail("Name the thread with --thread ID (or run inside a Workspace thread).")
	}
	d := f.daemon()
	machine, _, reason := deskMachine(d)
	if reason != "" {
		return fail(reason)
	}
	if reason := printHere(d, machine, threadID, *f.jsonOut, stdout); reason != "" {
		return fail(reason)
	}
	return 0
}

func runHandoff(args []string, stdout, stderr io.Writer) int {
	f := newDeskFlags("handoff")
	needs := f.fs.String("needs", "", "")
	clear := f.fs.Bool("clear", false, "")
	usage := func() int {
		_, _ = fmt.Fprint(stderr, handoffUsage)
		return 1
	}
	if err := f.fs.Parse(reorderGoalFlags(args)); err != nil {
		return usage()
	}
	rest := f.fs.Args()
	req := workspace.HandoffRequest{Needs: strings.TrimSpace(*needs), Clear: *clear}
	switch {
	case *clear && len(rest) == 0 && req.Needs == "":
	case !*clear && len(rest) == 1 && strings.TrimSpace(rest[0]) != "":
		req.Line = rest[0]
	default:
		return usage()
	}
	switch req.Needs {
	case "", "answer", "review", "nothing":
	default:
		return usage()
	}
	fail := func(reason string) int {
		_, _ = fmt.Fprintln(stderr, reason)
		return 1
	}
	threadID := strings.TrimSpace(*f.thread)
	if threadID == "" {
		return fail("Name the thread with --thread ID (or run inside a Workspace thread).")
	}
	if foreignThread(threadID) {
		return fail("A thread writes its own line only: leave --thread out.")
	}
	d := f.daemon()
	machine, features, reason := deskMachine(d)
	if reason != "" {
		return fail(reason)
	}
	if !slices.Contains(features, "handoff") {
		return fail(handoffTooOld)
	}
	body, _ := json.Marshal(req)
	raw, reason := deskCall(d, http.MethodPut, deskPath(machine, threadID)+"/handoff", body)
	if reason != "" {
		return fail(reason)
	}
	if *f.jsonOut {
		_, _ = fmt.Fprintln(stdout, string(bytes.TrimSpace(raw)))
		return 0
	}
	if *clear {
		_, _ = fmt.Fprintln(stdout, "Line cleared.")
		return 0
	}
	_, _ = fmt.Fprintln(stdout, "Line written.")
	return 0
}

func runDesk(args []string, stdout, stderr io.Writer) int {
	f := newDeskFlags("desk")
	note := f.fs.String("note", "", "")
	usage := func() int {
		_, _ = fmt.Fprint(stderr, deskUsage)
		return 1
	}
	if err := f.fs.Parse(reorderGoalFlags(args)); err != nil {
		return usage()
	}
	verb, rest := "show", f.fs.Args()
	if len(rest) > 0 {
		verb, rest = rest[0], rest[1:]
	}
	switch verb {
	case "show":
		if len(rest) != 0 {
			return usage()
		}
	case "add", "remove":
		if len(rest) != 1 || strings.TrimSpace(rest[0]) == "" {
			return usage()
		}
	default:
		return usage()
	}
	fail := func(reason string) int {
		_, _ = fmt.Fprintln(stderr, reason)
		return 1
	}
	threadID := strings.TrimSpace(*f.thread)
	if threadID == "" {
		return fail("Name the thread with --thread ID (or run inside a Workspace thread).")
	}
	if verb != "show" && foreignThread(threadID) {
		return fail(deskOwnThread)
	}
	d := f.daemon()

	var add workspace.DeskAddRequest
	if verb == "add" {
		cwd, err := os.Getwd()
		if err != nil {
			return fail("Run this from a folder of the project.")
		}
		var reason string
		add, reason = parseDeskTarget(rest[0], cwd, func(p string) bool {
			_, statErr := os.Stat(p)
			return statErr == nil
		})
		if reason != "" {
			return fail(reason)
		}
		add.Note = *note
	}

	machine, _, reason := deskMachine(d)
	if reason != "" {
		return fail(reason)
	}
	path := deskPath(machine, threadID) + "/desk"
	switch verb {
	case "show":
		if reason := printHere(d, machine, threadID, *f.jsonOut, stdout); reason != "" {
			return fail(reason)
		}
	case "add":
		body, _ := json.Marshal(add)
		raw, reason := deskCall(d, http.MethodPost, path+"/items", body)
		if reason != "" {
			return fail(reason)
		}
		var out workspace.DeskAddResponse
		if err := json.Unmarshal(raw, &out); err != nil || out.Item.ID == "" {
			return fail(deskUnreadable)
		}
		if *f.jsonOut {
			_, _ = fmt.Fprintln(stdout, string(bytes.TrimSpace(raw)))
			return 0
		}
		said := fmt.Sprintf("On the desk: %s (%s).", deskItemLabel(out.Item), out.Item.ID)
		// A full desk let something go to make room: the agent that put it there hears of it.
		for _, gone := range out.Evicted {
			seen := "not seen"
			if gone.Seen {
				seen = "seen"
			}
			said += fmt.Sprintf(" Pushed out: %s, %s.", deskItemLabel(gone), seen)
		}
		_, _ = fmt.Fprintln(stdout, said)
	case "remove":
		if _, reason := deskCall(d, http.MethodDelete, path+"/items?id="+url.QueryEscape(strings.TrimSpace(rest[0])), nil); reason != "" {
			return fail(reason)
		}
		_, _ = fmt.Fprintln(stdout, "Off the desk.")
	}
	return 0
}
