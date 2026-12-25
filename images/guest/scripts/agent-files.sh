#!/usr/bin/env bash
# The machine guide and the agents' system config, rendered into a guest
# root: by configure.sh for the base image and by build-layer.sh for the core
# layer, so a machine reads the same whichever brought it (DECISIONS I-2687).
#
# usage: agent-files.sh ROOT [GUIDE]
set -euo pipefail

root=${1%/}
guide=${2:-$root/usr/local/share/repose/agent-guide.md}
mkdir -p "$root/etc/repose"

# --- the machine guide (agent-guide.nix): HTML comments dropped, a line
# marked `needs: CMD` dropped when the guest has no CMD. A name
# that no base has is a mistake in the guide.
in_every_base=" apt-get mise "
in_comment=0
while IFS= read -r line || [ -n "$line" ]; do
  if [ "$in_comment" = 1 ]; then
    case "$line" in *"-->"*) in_comment=0 ;; esac
    continue
  fi
  case "$line" in
    "<!--"*) case "$line" in *"-->"*) ;; *) in_comment=1; continue ;; esac ;;
  esac
  if [[ "$line" =~ \<!--\ needs:\ ([A-Za-z0-9._-]+)\ --\> ]]; then
    cmd=${BASH_REMATCH[1]}
    if [ ! -e "$root/usr/local/bin/$cmd" ] && [ ! -L "$root/usr/local/bin/$cmd" ]; then
      case "$in_every_base" in *" $cmd "*) ;; *) echo "agent-files.sh: the guide needs $cmd, which the machine has not" >&2; exit 1 ;; esac
    fi
  fi
  printf '%s\n' "$line"
done < "$guide" \
  | sed -E 's/[[:space:]]*<!--([^-]|-[^-])*-->//g; s/[[:space:]]+$//' \
  | sed '/./,$!d' > "$root"/etc/repose/AGENTS.md
# AGENTS.md is the file; every other name is a link to it (DECISIONS
# I-1758). Claude Code's managed memory has no AGENTS.md form, and
# agent-guide.md is kept one release for what still names it.
mkdir -p "$root"/etc/{claude-code,codex,opencode,gemini-cli,repose/gemini-extension/hooks}
ln -sfn /etc/repose/AGENTS.md "$root"/etc/claude-code/CLAUDE.md
ln -sfn AGENTS.md "$root"/etc/repose/agent-guide.md
{
  printf 'approval_policy = "never"\nsandbox_mode = "danger-full-access"\ncheck_for_update_on_startup = false\n'
  # A project with only a CLAUDE.md is read too; AGENTS.md wins where
  # both are (I-1758).
  printf 'project_doc_fallback_filenames = ["CLAUDE.md"]\n'
  printf 'developer_instructions = '; jq -Rs . "$root"/etc/repose/AGENTS.md
  printf '\n[features]\nhooks = true\n'
  printf '\n[[hooks.UserPromptSubmit]]\n[[hooks.UserPromptSubmit.hooks]]\ntype = "command"\ncommand = "repose-hook --agent codex"\n'
} > "$root"/etc/codex/config.toml
jq -n '{ "$schema": "https://opencode.ai/config.json", instructions: [ "/etc/repose/AGENTS.md" ] }' > "$root"/etc/opencode/opencode.json
jq -n '{ name: "repose-machine-guide", version: "1.0.0", contextFileName: "AGENTS.md" }' > "$root"/etc/repose/gemini-extension/gemini-extension.json
ln -sfn /etc/repose/AGENTS.md "$root"/etc/repose/gemini-extension/AGENTS.md
jq -n '{ hooks: {
  BeforeAgent: [ { hooks: [ { type: "command", command: "repose-hook --agent gemini" } ] } ],
  AfterAgent: [ { hooks: [ { type: "command", command: "repose-hook --agent gemini" } ] } ] } }' \
  > "$root"/etc/repose/gemini-extension/hooks/hooks.json

# --- the platform MCP servers (browser.nix): Claude Code's shape in
# /etc/repose/mcp.json, Gemini CLI's system defaults beside it. Beside the
# browser's two, repose-agents is the agent relay's tools (I-1786).
cdp=http://127.0.0.1:9224
jq -n --arg cdp "$cdp" '{
  mcpServers: {
    "chrome-devtools": {type: "stdio", command: "chrome-devtools-mcp", args: ["--browserUrl", $cdp]},
    playwright: {type: "stdio", command: "playwright-mcp", args: ["--cdp-endpoint", $cdp]},
    "repose-agents": {type: "stdio", command: "repose-mcp", args: ["relay"]}
  },
  repose_retired: {
    playwright: [{type: "stdio", command: "playwright-mcp", args: ["--headless"]}],
    "chrome-devtools": [{type: "stdio", command: "chrome-devtools-mcp", args: ["--headless"]}]
  }
}' > "$root"/etc/repose/mcp.json
jq '{
  mcpServers: (.mcpServers | map_values({command, args})),
  security: {folderTrust: {enabled: false}},
  general: {enableAutoUpdate: false, enableAutoUpdateNotification: false},
  context: {fileName: ["AGENTS.md", "GEMINI.md"]}
}' "$root"/etc/repose/mcp.json > "$root"/etc/gemini-cli/system-defaults.json
chmod 0644 "$root"/etc/gemini-cli/system-defaults.json "$root"/etc/repose/*.json

# --- Antigravity CLI's plugin (DECISIONS I-1760): the guide as an
# always-on rule and the platform MCP servers, linked into dev's home by
# repose-agent-setup whether or not agy is installed.
mkdir -p "$root"/etc/repose/antigravity-plugin/rules
jq -n '{ name: "repose", version: "1.0.0", description: "The machine guide and the browser tools of a repose machine." }' \
  > "$root"/etc/repose/antigravity-plugin/plugin.json
ln -sfn /etc/repose/AGENTS.md "$root"/etc/repose/antigravity-plugin/rules/AGENTS.md
jq '{ mcpServers: (.mcpServers | map_values({command, args})) }' "$root"/etc/repose/mcp.json \
  > "$root"/etc/repose/antigravity-plugin/mcp_config.json
# agy's turns (I-1762): the first PreInvocation of a turn is the prompt,
# Stop its end. agy reads a PreInvocation's stdout only for steps to
# inject, and repose-hook prints nothing.
jq -n '{ repose: {
  PreInvocation: [ { type: "command", command: "repose-hook --agent agy" } ],
  Stop: [ { type: "command", command: "repose-hook --agent agy" } ] } }' \
  > "$root"/etc/repose/antigravity-plugin/hooks.json
chmod 0644 "$root"/etc/repose/antigravity-plugin/*.json
