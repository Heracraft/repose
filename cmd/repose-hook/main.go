// Command repose-hook is what an agent's hook configuration calls. It reads
// the agent's own hook payload, maps it to {agent, kind, summary}, and POSTs
// it to guestd's hook socket.
//
// It always exits 0. A hook that fails must never block an agent, because a
// blocked agent is a silently wasted night (docs/features/agents.md).
//
// Run as repose-notify or repose-ask (or `repose-hook notify|ask`) it is
// instead the command an agent calls to message the user or ask them
// something (ask.go, DECISIONS I-244); those exit non-zero on failure.
// Run as repose-presence (or `repose-hook presence`) it prints whether
// the owner is at the machine (presence.go, DECISIONS I-1098).
// Run as repose-mcp (or `repose-hook mcp`) it is the guest's MCP registry
// command (mcp.go, DECISIONS I-555).
//
// Workstream: docs/workstreams/04-guestd.md.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"syscall"
	"time"

	"github.com/heracraft/repose/internal/guestd/hooks"
	"github.com/heracraft/repose/internal/multiplexer"
)

var version = "dev" // set by -ldflags at release

// DefaultSocket is the hook socket of docs/interfaces/guest-conventions.md.
const DefaultSocket = "/run/repose/hooks.sock"

// Timeout bounds the POST. The agent is waiting on this process.
const Timeout = 3 * time.Second

func main() {
	if args, ok := isBrowserProxy(os.Args); ok {
		os.Exit(runBrowserProxy(args, os.Stderr))
	}
	if args, ok := isMCP(os.Args); ok {
		os.Exit(runMCP(args, os.Stdin, os.Stdout, os.Stderr))
	}
	if name, args := isSub(os.Args); name != "" {
		os.Exit(runSub(name, args))
	}
	// Whatever happens below, the exit code is zero.
	if msg := run(); msg != "" {
		fmt.Fprintln(os.Stderr, "repose-hook:", msg)
	}
}

func run() string {
	fs := flag.NewFlagSet("repose-hook", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var (
		agent   = fs.String("agent", agentDefault(), "which agent is reporting")
		socket  = fs.String("socket", socketDefault(), "guestd hook socket")
		window  = fs.String("window", windowDefault(), "tmux window name, if the wrapper knows it")
		showVer = fs.Bool("version", false, "print the version and exit")
	)
	if err := fs.Parse(os.Args[1:]); err != nil {
		return err.Error()
	}
	if *showVer {
		fmt.Println("repose-hook", version)
		return ""
	}
	payload, err := readPayload(fs.Args())
	if err != nil {
		return err.Error()
	}
	if len(bytes.TrimSpace(payload)) == 0 {
		return "empty payload"
	}
	if *agent == "" {
		// An agent run outside the wrappers, as an app's own copy over
		// SSH is (Claude Desktop's, I-1608): the payload names it.
		*agent = hooks.Detect(payload)
	}
	if *agent == "" {
		return "no agent given; pass --agent or set REPOSE_HOOK_AGENT"
	}
	// Before the mapping: every payload carries the id, also those that
	// are no event (I-636).
	recordSession(*agent, payload)

	p, err := hooks.Map(*agent, payload)
	if err != nil {
		if errors.Is(err, hooks.ErrNoEvent) {
			return ""
		}
		return err.Error()
	}
	if *window != "" {
		p.Window = *window
	}
	// What the agent registry keeps of the session (DECISIONS I-1676):
	// the agent's own conversation id, and Claude Code's per-session
	// socket path from this process's own environment. Never its token.
	p.SessionID = sessionIDOf(*agent, payload)
	if *agent == "claude" {
		p.Inbox = os.Getenv("CLAUDE_CODE_MESSAGING_SOCKET")
	}

	// A failed post prints nothing: an agent shows a hook's stderr to its
	// user (Gemini as "Hook system message"), and a guestd that is
	// restarting is not theirs to read about. A socket that is missing or
	// refuses is tried again for RestartWait, a guestd restart's window;
	// after that the event is dropped, as a hook may never block the agent.
	deadline := time.Now().Add(RestartWait)
	for {
		err := post(*socket, p)
		if err == nil || !guestdDown(err) || time.Now().After(deadline) {
			return ""
		}
		time.Sleep(RestartStep)
	}
}

// RestartWait is how long a hook waits for a guestd that is not
// listening (a restart), and RestartStep how often it tries.
const (
	RestartWait = 2 * time.Second
	RestartStep = 200 * time.Millisecond
)

// guestdDown reports whether a post failed because nothing listens on the
// hook socket: it is missing, or refuses.
func guestdDown(err error) bool {
	return errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED)
}

// agentDefault reads the variable the agent wrappers export.
// docs/interfaces/guest-conventions.md names it REPOSE_HOOK_AGENT, and
// nix/overlay/agents/wrap.nix exports that; REPOSE_AGENT is the name this
// binary shipped with and stays accepted for one release (DECISIONS I-58).
func agentDefault() string {
	if a := os.Getenv("REPOSE_HOOK_AGENT"); a != "" {
		return a
	}
	return os.Getenv("REPOSE_AGENT")
}

// windowDefault is REPOSE_AGENT_WINDOW, else in a herdr pane (HERDR_ENV=1
// and no $TMUX_PANE) "herdr:" and herdr's pane id, which guestd resolves
// to the agent's key (DECISIONS I-506), else "": guestd then looks up the
// caller's $TMUX_PANE itself. This process reads its own environment, so
// guestd reads no variable beyond TMUX_PANE.
func windowDefault() string {
	if w := os.Getenv("REPOSE_AGENT_WINDOW"); w != "" {
		return w
	}
	if os.Getenv("TMUX_PANE") == "" && os.Getenv("HERDR_ENV") == "1" {
		if id := os.Getenv("HERDR_PANE_ID"); id != "" {
			return multiplexer.HerdrWindowPrefix + id
		}
	}
	return ""
}

// socketDefault reads REPOSE_HOOK_SOCKET, or REPOSE_HOOKS_SOCKET, which is
// the name the shell implementation in nix/overlay/agents used; both point at
// the same socket and the default path is the same either way.
func socketDefault() string {
	if s := os.Getenv("REPOSE_HOOK_SOCKET"); s != "" {
		return s
	}
	if s := os.Getenv("REPOSE_HOOKS_SOCKET"); s != "" {
		return s
	}
	return DefaultSocket
}

// readPayload takes the JSON from the first argument when there is one (Codex
// CLI's notify passes it that way) and from stdin otherwise (Claude Code's
// hooks do).
func readPayload(args []string) ([]byte, error) {
	if len(args) > 0 && args[0] != "" && args[0] != "-" {
		return []byte(args[0]), nil
	}
	b, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read the hook payload: %w", err)
	}
	return b, nil
}

func post(socket string, p hooks.Payload) error {
	body, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("encode the event: %w", err)
	}
	client := &http.Client{
		Timeout: Timeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", socket)
			},
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://guestd/", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build the request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("post to the hook socket: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck // response is drained below
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("the hook socket answered %d", resp.StatusCode)
	}
	return nil
}
