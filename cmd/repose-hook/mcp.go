package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/heracraft/repose/internal/connectors"
	"github.com/heracraft/repose/internal/mcpreg"
	"github.com/heracraft/repose/internal/mcpshim"
	"github.com/heracraft/repose/internal/relaymcp"
)

// Run as repose-mcp (or `repose-hook mcp`), this binary is the guest's MCP
// registry command (DECISIONS I-555, I-2333, docs/interfaces/guest-conventions.md
// "MCP registry").
const mcpUsage = `usage: repose-mcp sync [AGENT...]
       repose-mcp add NAME (--url URL [--transport http|sse] [--header K=V]... | --command CMD [--arg A]... [--env K=V]...) [--disabled]
       repose-mcp remove NAME
       repose-mcp enable NAME
       repose-mcp disable NAME
       repose-mcp run NAME [CHECKOUT]
       repose-mcp status --json
       repose-mcp hold [--wait|--remove] NAME...
       repose-mcp relay
       repose-mcp connector NAME
       repose-mcp git-credential CONNECTOR get
       repose-mcp NAME

sync renders ~/.repose/mcp into each AGENT's config (all six by default)
and always exits 0. add, remove, enable and disable manage user MCP servers in
~/.repose/mcp/user.json and sync all six agents immediately; credentials must
use ${SECRET_NAME} references, never raw values. run starts the user or carried
stdio server NAME with its ${NAME} references filled from the machine's secrets,
and refuses when one is missing; with CHECKOUT, that checkout's server NAME
comes first. status prints what each agent has as JSON. hold and NAME
are the two ends of repose mcp forward: hold serves the laptop's servers on /run/repose/mcp/NAME.sock for
as long as its stdin lasts, and NAME is the stdio server agents start.
hold --wait takes NAME only while no other hold serves it (an attach's
forward); hold --remove takes NAME off every agent. relay is the platform
server repose-agents: the agent relay's tools over stdio. connector NAME is
the stdio server agents start for the connector NAME: it answers from a
cache, and passes calls on while the machine has a grant. git-credential is
git's credential helper for a connector's repositories: it answers
with the connector's token for a repository the connector lists, and
with nothing for any other, so git asks its next helper.
`

// isMCP reports whether this binary runs as repose-mcp, from its name or
// its first argument, and returns the arguments that follow.
func isMCP(argv []string) ([]string, bool) {
	if filepath.Base(argv[0]) == "repose-mcp" {
		return argv[1:], true
	}
	if len(argv) > 1 && argv[1] == "mcp" {
		return argv[2:], true
	}
	return nil, false
}

func runMCP(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, mcpUsage)
		return 2
	}
	switch args[0] {
	case "-h", "--help", "help":
		_, _ = fmt.Fprint(stdout, mcpUsage)
		return 0
	case "sync":
		home, err := os.UserHomeDir()
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "repose-mcp: no home directory; MCP servers not updated")
			return 0
		}
		agents := args[1:]
		if len(agents) == 0 {
			agents = mcpreg.Agents
		}
		mcpreg.Sync(mcpreg.DefaultPaths(home), agents, stderr)
		return 0
	case "add":
		return runMCPAdd(args[1:], stderr)
	case "remove":
		if len(args) != 2 {
			_, _ = fmt.Fprint(stderr, mcpUsage)
			return 2
		}
		home, err := os.UserHomeDir()
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "repose-mcp: no home directory")
			return 1
		}
		if err := mcpreg.RemoveUserServer(mcpreg.DefaultPaths(home), args[1], stderr); err != nil {
			_, _ = fmt.Fprintln(stderr, "repose-mcp:", err)
			return 1
		}
		return 0
	case "enable", "disable":
		if len(args) != 2 {
			_, _ = fmt.Fprint(stderr, mcpUsage)
			return 2
		}
		home, err := os.UserHomeDir()
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "repose-mcp: no home directory")
			return 1
		}
		if err := mcpreg.SetUserServerEnabled(mcpreg.DefaultPaths(home), args[1], args[0] == "enable", stderr); err != nil {
			_, _ = fmt.Fprintln(stderr, "repose-mcp:", err)
			return 1
		}
		return 0
	case "run":
		if len(args) != 2 && len(args) != 3 {
			_, _ = fmt.Fprint(stderr, mcpUsage)
			return 2
		}
		home, err := os.UserHomeDir()
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "repose-mcp: no home directory")
			return 1
		}
		checkout := ""
		if len(args) == 3 {
			checkout = args[2]
		}
		path, argv, env, err := mcpreg.PrepareIn(mcpreg.DefaultPaths(home), args[1], checkout)
		var le *mcpreg.LaunchError
		if errors.As(err, &le) {
			_, _ = fmt.Fprintln(stderr, le.Msg)
			return le.Code
		}
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "repose-mcp:", err)
			return 1
		}
		err = execve(path, argv, env)
		_, _ = fmt.Fprintf(stderr, "repose-mcp: %s did not start: %v\n", args[1], err)
		return 126
	case "status":
		if len(args) != 2 || args[1] != "--json" {
			_, _ = fmt.Fprint(stderr, mcpUsage)
			return 2
		}
		home, err := os.UserHomeDir()
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "repose-mcp: no home directory")
			return 1
		}
		st, err := mcpreg.ReadStatus(mcpreg.DefaultPaths(home))
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "repose-mcp:", err)
			return 1
		}
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(st); err != nil {
			return 1
		}
		return 0
	case "hold":
		return mcpshim.Hold(args[1:], stdin, stdout, stderr)
	case "connector":
		if len(args) != 2 || !connectors.ValidName(args[1]) {
			_, _ = fmt.Fprint(stderr, mcpUsage)
			return 2
		}
		return mcpshim.ServeConnector(args[1], stdin, stdout, stderr)
	case "git-credential":
		return gitCredential(args[1:], stdin, stdout, stderr)
	case "relay":
		// The agent relay's tools (DECISIONS I-1786, I-2340), for the agent
		// that started this process. Read any per-thread Workspace capability
		// token once and clear it from the process environment immediately.
		tok := strings.TrimSpace(os.Getenv(relaymcp.TokenEnvVar))
		if tok != "" {
			_ = os.Unsetenv(relaymcp.TokenEnvVar)
		}
		srv := &relaymcp.Server{Socket: socketDefault(), Version: "1", Token: tok}
		if err := srv.Serve(stdin, stdout); err != nil {
			_, _ = fmt.Fprintln(stderr, "repose-mcp relay: stdin ended with an error")
			return 1
		}
		return 0
	}
	if mcpreg.ValidName(args[0]) && len(args) == 1 {
		return mcpshim.Serve(args[0], stdin, stdout, stderr)
	}
	_, _ = fmt.Fprint(stderr, mcpUsage)
	return 2
}

func runMCPAdd(args []string, stderr io.Writer) int {
	if len(args) < 2 {
		_, _ = fmt.Fprint(stderr, mcpUsage)
		return 2
	}
	spec := mcpreg.UserServerSpec{
		Name:    args[0],
		Enabled: true,
		Headers: map[string]string{},
		Env:     map[string]string{},
	}
	for i := 1; i < len(args); i++ {
		arg := args[i]
		nextVal := func() (string, bool) {
			if i+1 >= len(args) {
				return "", false
			}
			i++
			return args[i], true
		}
		switch {
		case arg == "--disabled":
			spec.Enabled = false
		case arg == "--url":
			v, ok := nextVal()
			if !ok {
				_, _ = fmt.Fprintln(stderr, "repose-mcp: --url requires a value")
				return 2
			}
			spec.URL = v
		case strings.HasPrefix(arg, "--url="):
			spec.URL = strings.TrimPrefix(arg, "--url=")
		case arg == "--transport":
			v, ok := nextVal()
			if !ok {
				_, _ = fmt.Fprintln(stderr, "repose-mcp: --transport requires a value")
				return 2
			}
			spec.Transport = v
		case strings.HasPrefix(arg, "--transport="):
			spec.Transport = strings.TrimPrefix(arg, "--transport=")
		case arg == "--header":
			v, ok := nextVal()
			if !ok {
				_, _ = fmt.Fprintln(stderr, "repose-mcp: --header requires KEY=VALUE")
				return 2
			}
			k, val, ok := strings.Cut(v, "=")
			if !ok {
				_, _ = fmt.Fprintln(stderr, "repose-mcp: --header must be KEY=VALUE")
				return 2
			}
			spec.Headers[k] = val
		case strings.HasPrefix(arg, "--header="):
			k, val, ok := strings.Cut(strings.TrimPrefix(arg, "--header="), "=")
			if !ok {
				_, _ = fmt.Fprintln(stderr, "repose-mcp: --header must be KEY=VALUE")
				return 2
			}
			spec.Headers[k] = val
		case arg == "--command":
			v, ok := nextVal()
			if !ok {
				_, _ = fmt.Fprintln(stderr, "repose-mcp: --command requires a value")
				return 2
			}
			spec.Command = v
		case strings.HasPrefix(arg, "--command="):
			spec.Command = strings.TrimPrefix(arg, "--command=")
		case arg == "--arg":
			v, ok := nextVal()
			if !ok {
				_, _ = fmt.Fprintln(stderr, "repose-mcp: --arg requires a value")
				return 2
			}
			spec.Args = append(spec.Args, v)
		case strings.HasPrefix(arg, "--arg="):
			spec.Args = append(spec.Args, strings.TrimPrefix(arg, "--arg="))
		case arg == "--env":
			v, ok := nextVal()
			if !ok {
				_, _ = fmt.Fprintln(stderr, "repose-mcp: --env requires KEY=VALUE")
				return 2
			}
			k, val, ok := strings.Cut(v, "=")
			if !ok {
				_, _ = fmt.Fprintln(stderr, "repose-mcp: --env must be KEY=VALUE")
				return 2
			}
			spec.Env[k] = val
		case strings.HasPrefix(arg, "--env="):
			k, val, ok := strings.Cut(strings.TrimPrefix(arg, "--env="), "=")
			if !ok {
				_, _ = fmt.Fprintln(stderr, "repose-mcp: --env must be KEY=VALUE")
				return 2
			}
			spec.Env[k] = val
		default:
			_, _ = fmt.Fprintf(stderr, "repose-mcp: unknown flag %q\n", arg)
			return 2
		}
	}
	if spec.Transport == "" {
		if spec.URL != "" {
			spec.Transport = "http"
		} else if spec.Command != "" {
			spec.Transport = "stdio"
		}
	}
	if len(spec.Headers) == 0 {
		spec.Headers = nil
	}
	if len(spec.Env) == 0 {
		spec.Env = nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "repose-mcp: no home directory")
		return 1
	}
	if err := mcpreg.UpsertUserServer(mcpreg.DefaultPaths(home), spec, stderr); err != nil {
		_, _ = fmt.Fprintln(stderr, "repose-mcp:", err)
		return 1
	}
	return 0
}
