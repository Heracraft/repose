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
	"strings"

	"github.com/heracraft/repose/internal/workspace"
)

const subagentUsage = `usage: repose-workspace subagent [--socket PATH | --addr HOST:PORT] clear [--thread ID] [SUBAGENT_ID | --all]

  clear   settle one finished subagent of this thread, or all finished subagents with --all
`

func runSubagent(args []string, stdout, stderr io.Writer) int {
	top := flag.NewFlagSet("subagent", flag.ContinueOnError)
	top.SetOutput(io.Discard)
	topSocket := top.String("socket", os.Getenv("REPOSE_WORKSPACE_SOCKET"), "")
	topAddr := top.String("addr", os.Getenv("REPOSE_WORKSPACE_ADDR"), "")
	if err := top.Parse(args); err != nil || top.NArg() == 0 {
		_, _ = fmt.Fprint(stderr, subagentUsage)
		return 1
	}
	verb := top.Arg(0)
	if verb != "clear" {
		_, _ = fmt.Fprint(stderr, subagentUsage)
		return 1
	}

	fs := flag.NewFlagSet("subagent clear", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	socket := fs.String("socket", *topSocket, "")
	addr := fs.String("addr", *topAddr, "")
	thread := fs.String("thread", strings.TrimSpace(os.Getenv("REPOSE_THREAD_ID")), "")
	all := fs.Bool("all", false, "")

	if err := fs.Parse(reorderGoalFlags(top.Args()[1:])); err != nil {
		_, _ = fmt.Fprint(stderr, subagentUsage)
		return 1
	}
	parentID := strings.TrimSpace(*thread)
	if parentID == "" {
		_, _ = fmt.Fprintln(stderr, "Name the parent thread with --thread ID (or run inside a Workspace thread).")
		return 1
	}

	var targetID string
	if fs.NArg() == 1 {
		targetID = strings.TrimSpace(fs.Arg(0))
	} else if fs.NArg() > 1 {
		_, _ = fmt.Fprint(stderr, subagentUsage)
		return 1
	}
	if !*all && targetID == "" {
		_, _ = fmt.Fprint(stderr, subagentUsage)
		return 1
	}

	d := goalDaemon{socket: strings.TrimSpace(*socket), addr: strings.TrimSpace(*addr)}
	if d.socket == "" && d.addr == "" {
		d.socket = workspace.MachineWorkspaceSocketPath
	}
	machine, reason := d.localMachine()
	if reason != "" {
		_, _ = fmt.Fprintln(stderr, reason)
		return 1
	}

	body, _ := json.Marshal(workspace.SettleSubagentsRequest{
		ThreadID: targetID,
		All:      *all,
	})
	path := fmt.Sprintf("/api/v1/machines/%s/threads/%s/settle-subagents",
		url.PathEscape(machine), url.PathEscape(parentID))
	req, err := http.NewRequest(http.MethodPost, d.base()+path, bytes.NewReader(body))
	if err != nil {
		_, _ = fmt.Fprintln(stderr, goalNoDaemon)
		return 1
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := d.client().Do(req)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, goalNoDaemon)
		return 1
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
		_, _ = fmt.Fprintln(stderr, e.Error)
		return 1
	}
	var out workspace.SettleSubagentsResponse
	_ = json.Unmarshal(raw, &out)
	noun := "subagents"
	if len(out.Settled) == 1 {
		noun = "subagent"
	}
	switch {
	case len(out.Settled) == 0 && len(out.SkippedWorking) > 0:
		_, _ = fmt.Fprintf(stdout, "No finished subagents cleared (%d still working).\n", len(out.SkippedWorking))
	case len(out.Settled) == 0:
		_, _ = fmt.Fprintln(stdout, "No open subagents to clear.")
	case len(out.SkippedWorking) > 0:
		_, _ = fmt.Fprintf(stdout, "Cleared %d %s (%d still working).\n", len(out.Settled), noun, len(out.SkippedWorking))
	default:
		_, _ = fmt.Fprintf(stdout, "Cleared %d %s.\n", len(out.Settled), noun)
	}
	return 0
}
