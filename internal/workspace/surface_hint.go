package workspace

import (
	"strconv"
	"strings"
)

const (
	// workspaceEnvVar marks child agent processes launched by repose-workspace
	// so tools and hooks can distinguish Workspace sessions from tmux/SSH.
	workspaceEnvVar = "REPOSE_WORKSPACE"

	// workspaceSurfaceHintTag wraps the inline Workspace surface hint for
	// harnesses that lack a native system-prompt append channel. Transcript
	// readers strip this tag so it never appears in user bubbles or titles.
	workspaceSurfaceHintTag = "repose-workspace-context"

	// workspaceSurfaceHint tells agents running inside a Repose Workspace
	// thread what the browser/mobile Workspace UI renders. Injected strictly by
	// repose-workspace (never in global guest AGENTS.md) so terminal/tmux
	// sessions stay unaffected (DECISIONS I-2350).
	workspaceSurfaceHint = "You are responding inside Repose Workspace (a browser and mobile UI), not a plain terminal.\n" +
		"- Diagrams: Workspace renders fenced `mermaid` and `pele` blocks (flowchart, sequenceDiagram, stateDiagram-v2, erDiagram, classDiagram, pie, xychart-beta, timeline, gantt, gitGraph, mindmap, journey) as interactive pan/zoom SVG with lightbox, both inline in chat and in `.md`/`.mmd` files. Prefer Mermaid over ASCII art for visual explanations unless the user asks for another format.\n" +
		"- Rich Markdown & files: Workspace renders GFM tables, GitHub alerts (`[!NOTE]`..`[!CAUTION]`), `carousel` slide blocks, `<details>`, local guest images, and clickable `file:///abs/path#L10-L20` links that open in its split File Viewer (Markdown preview, CSV tables, JSON trees, SVG, and sandboxed HTML).\n" +
		"- Subagents & delegation: Use your native subagent tool for quick same-provider subtasks. For parallel, isolated-worktree, or cross-agent (`claude`, `codex`, `agy`, `opencode`, `pi`) subagents, call `delegate_task` on `repose-agents` (tucks under this thread, survives turn steer/interrupt, bubbles approvals here, and wakes you once on completion; use `effort: \"low\"` for read/review tasks and end your turn instead of polling `agent_wait`). Avoid shelling out to `claude -p` or `codex exec` in bash when `delegate_task` fits."
)

// withWorkspaceEnv ensures child agent processes spawned by repose-workspace
// carry REPOSE_WORKSPACE=1 in their environment.
func withWorkspaceEnv(env []string) []string {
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
