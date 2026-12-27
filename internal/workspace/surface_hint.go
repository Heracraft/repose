package workspace

import (
	"os"
	"runtime"
	"strconv"
	"strings"

	"github.com/heracraft/repose/internal/relaymcp"
)

const (
	// workspaceEnvVar marks child agent processes launched by repose-workspace
	// so tools and hooks can distinguish Workspace sessions from tmux/SSH.
	workspaceEnvVar = "REPOSE_WORKSPACE"

	// workspaceSurfaceHintTag wraps the inline Workspace surface hint for
	// harnesses that lack a native system-prompt append channel. Transcript
	// readers strip this tag so it never appears in user bubbles or titles.
	workspaceSurfaceHintTag = "repose-workspace-context"
)

// surfaceHint tells agents running inside a Repose Workspace thread what the
// browser/mobile Workspace UI renders, and how to start another agent here:
// startTool is the tool this machine has for that, "" for none. Injected
// strictly by repose-workspace (never in global guest AGENTS.md) so terminal
// and tmux sessions stay unaffected (DECISIONS I-2350, I-2704).
func surfaceHint(startTool string) string {
	hint := "You are responding inside Repose Workspace (a browser and mobile UI), not a plain terminal.\n" +
		"- Diagrams: Workspace renders fenced `mermaid` and `pele` blocks (flowchart, sequenceDiagram, stateDiagram-v2, erDiagram, classDiagram, pie, xychart-beta, timeline, gantt, gitGraph, mindmap, journey) as interactive pan/zoom SVG with lightbox, both inline in chat and in `.md`/`.mmd` files. Prefer Mermaid over ASCII art for visual explanations unless the user asks for another format.\n" +
		"- Rich Markdown & files: Workspace renders GFM tables, GitHub alerts (`[!NOTE]`..`[!CAUTION]`), `carousel` slide blocks, `<details>`, local guest images, and clickable `file:///abs/path#L10-L20` links that open in its split File Viewer (Markdown preview, CSV tables, JSON trees, SVG, and sandboxed HTML).\n"
	switch startTool {
	case relaymcp.ToolDelegate:
		hint += "- Subagents & delegation: Use your native subagent tool for quick same-provider subtasks. For parallel, isolated-worktree, or cross-agent (`claude`, `codex`, `agy`, `opencode`, `pi`) subagents, call `" + relaymcp.ToolDelegate + "` on `repose-agents` (tucks under this thread, survives turn steer/interrupt, bubbles approvals here, and wakes you once on completion; use `effort: \"low\"` for read/review tasks and end your turn instead of polling `" + relaymcp.ToolWait + "`). Finished subagents stay nested under this thread until you clear them (`repose-workspace subagent clear [ID|--all]`) or the user marks them done. Avoid shelling out to `claude -p` or `codex exec` in bash when `" + relaymcp.ToolDelegate + "` fits."
	case relaymcp.ToolSpawn:
		hint += "- Subagents & delegation: Use your native subagent tool for quick same-provider subtasks. For parallel, isolated-worktree, or cross-agent (`claude`, `codex`, `agy`, `opencode`, `pi`) work, call `" + relaymcp.ToolSpawn + "` on `repose-agents` (starts a thread of its own; with `notify: true` you wake when its first turn ends, so end your turn instead of polling `" + relaymcp.ToolWait + "`). Avoid shelling out to `claude -p` or `codex exec` in bash when `" + relaymcp.ToolSpawn + "` fits."
	}
	return hint
}

// withWorkspaceEnv ensures child agent processes spawned by repose-workspace
// carry REPOSE_WORKSPACE=1 in their environment.
func withWorkspaceEnv(env []string) []string {
	// Bash takes a command whose stdin is a socket, at shell level 1, for one
	// that rshd or sshd started, and then reads no BASH_ENV. Claude Code runs
	// its commands so, and a machine's current secrets come in by that file. An
	// agent in a terminal has a shell above it; the daemon has none.
	env = replaceOrAppendEnv(env, "SHLVL", "1")
	if runtime.GOOS == "linux" {
		runtimeDir := "/run/user/" + strconv.Itoa(os.Getuid())
		if !hasEnv(env, "XDG_RUNTIME_DIR") {
			if st, err := os.Stat(runtimeDir); err == nil && st.IsDir() {
				env = append(env, "XDG_RUNTIME_DIR="+runtimeDir)
			}
		}
		if !hasEnv(env, "DBUS_SESSION_BUS_ADDRESS") {
			busPath := runtimeDir + "/bus"
			if _, err := os.Stat(busPath); err == nil {
				env = append(env, "DBUS_SESSION_BUS_ADDRESS=unix:path="+busPath)
			}
		}
	}
	return replaceOrAppendEnv(env, workspaceEnvVar, "1")
}

// agentUsesNativeSurfaceHint reports whether the agent harness accepts the
// Workspace surface hint through a native system/developer instruction channel
// rather than an inline Turn-1 prompt preamble.
func agentUsesNativeSurfaceHint(agent AgentKind) bool {
	switch agent {
	case AgentClaude, AgentCodex, AgentPi:
		return true
	default:
		return false
	}
}

// shouldPrependInlineSurfaceHint guards inline fallback injection so pure slash
// commands (like /compact or /plan) and already-tagged prompts stay intact.
func shouldPrependInlineSurfaceHint(prompt string) bool {
	trimmed := strings.TrimSpace(prompt)
	if trimmed == "" || strings.HasPrefix(trimmed, "/") {
		return false
	}
	if strings.Contains(trimmed, "<"+workspaceSurfaceHintTag+">") {
		return false
	}
	return true
}

// prependInlineSurfaceHint wraps hint in a strippable XML block ahead of prompt.
func prependInlineSurfaceHint(prompt, hint string) (string, bool) {
	hint = strings.TrimSpace(hint)
	if hint == "" || !shouldPrependInlineSurfaceHint(prompt) {
		return prompt, false
	}
	return "<" + workspaceSurfaceHintTag + ">\n" + hint + "\n</" + workspaceSurfaceHintTag + ">\n\n" + prompt, true
}

// codexDeveloperInstructionsConfigArg formats developer_instructions for
// `codex exec -c developer_instructions=...` as a valid TOML basic string.
func codexDeveloperInstructionsConfigArg(hint string) string {
	return "developer_instructions=" + strconv.Quote(strings.TrimSpace(hint))
}
