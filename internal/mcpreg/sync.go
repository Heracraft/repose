package mcpreg

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"time"
)

// syncLockWait bounds the wait for another sync (agents start in parallel,
// and hold syncs too).
var syncLockWait = 10 * time.Second

// KnownAgent reports whether sync renders for agent.
func KnownAgent(agent string) bool {
	for _, a := range Agents {
		if a == agent {
			return true
		}
	}
	return false
}

// Sync renders the registry into each agent's config, under
// ~/.repose/mcp/.lock. Problems are lines on stderr; nothing here fails the
// caller, since agent-setup runs it before every agent start.
//
// The lock is held only while files are read and written, so a sync that
// meets another one waits milliseconds. opencode's service restart runs
// after the release: it starts the opencode on PATH, the agent wrapper,
// which runs a sync of its own first, and under the lock that sync waited
// out syncLockWait and printed the lock warning, as did every agent that
// started in those seconds (DECISIONS I-1868).
func Sync(p Paths, agents []string, stderr io.Writer) {
	warn := func(s string) { _, _ = fmt.Fprintln(stderr, "repose-mcp:", s) }
	if syncLocked(p, agents, warn) {
		restartOpencode(warn)
	}
}

// withSyncLock acquires ~/.repose/mcp/.lock, runs fn, releases the lock, and
// restarts opencode's background service if fn reports opencode's config changed.
func withSyncLock(p Paths, warn func(string), fn func() (opencodeChanged bool, err error)) error {
	if err := os.MkdirAll(p.Dir(), 0o700); err != nil {
		return fmt.Errorf("cannot make ~/.repose/mcp: %w", err)
	}
	unlock, err := flockFile(p.Dir()+"/.lock", syncLockWait)
	if err != nil {
		return fmt.Errorf("another repose-mcp sync held ~/.repose/mcp/.lock; try again")
	}
	opencodeChanged, fnErr := fn()
	unlock()
	if fnErr != nil {
		return fnErr
	}
	if opencodeChanged {
		restartOpencode(warn)
	}
	return nil
}

// syncLocked is Sync's work under the lock. It reports whether opencode's
// config changed, so that the caller restarts its service.
func syncLocked(p Paths, agents []string, warn func(string)) (opencodeChanged bool) {
	if err := os.MkdirAll(p.Dir(), 0o700); err != nil {
		warn("cannot make ~/.repose/mcp: " + err.Error())
		return false
	}
	unlock, err := flockFile(p.Dir()+"/.lock", syncLockWait)
	if err != nil {
		warn("another repose-mcp sync held ~/.repose/mcp/.lock; MCP servers not updated")
		return false
	}
	defer unlock()
	return syncHoldingLock(p, agents, warn)
}

// syncHoldingLock renders and writes every requested agent's config while the
// caller already holds ~/.repose/mcp/.lock.
func syncHoldingLock(p Paths, agents []string, warn func(string)) (opencodeChanged bool) {

	reg := Load(p)
	for _, pr := range reg.Problems {
		warn(pr)
	}
	rendered, rerr := readRendered(p)
	if rerr != "" {
		warn(rerr)
	}
	for _, agent := range agents {
		if !KnownAgent(agent) {
			warn("unknown agent " + agent)
			continue
		}
		want := reg.Render(agent)
		prev := rendered.Agents[agent]
		if prev == nil {
			prev = &agentRecord{}
		}
		var rec *agentRecord
		switch agent {
		case "claude":
			rec = applyClaude(p, want, prev, warn)
		case "codex":
			rec = applyCodex(p, want, prev, warn)
		case "gemini":
			rec = applyGemini(p, want, prev, warn)
		case "agy":
			rec = applyAgy(p, want, prev, warn)
		case "opencode":
			before, _, _ := readFile(opencodeConfig(p.Home))
			rec = applyOpencode(p, want, prev, warn)
			if after, _, _ := readFile(opencodeConfig(p.Home)); !bytes.Equal(before, after) {
				opencodeChanged = true
			}
		case "pi":
			rec = applyPi(p, want, prev, warn)
		}
		rendered.Agents[agent] = rec
		view := map[string]any{"mcpServers": want.User}
		if len(want.Projects) > 0 {
			view["projects"] = want.Projects
		}
		if len(want.Skipped) > 0 {
			view["skipped"] = want.Skipped
		}
		if err := writeJSONFile(p.agentFile(agent), view); err != nil {
			warn("cannot write ~/.repose/mcp/agents/" + agent + ".json: " + err.Error())
		}
	}
	if err := writeJSONFile(p.renderedFile(), rendered); err != nil {
		warn("cannot write ~/.repose/mcp/rendered.json: " + err.Error())
	}
	return opencodeChanged
}
