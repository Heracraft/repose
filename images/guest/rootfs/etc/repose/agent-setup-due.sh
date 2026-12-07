# shellcheck shell=bash
# When `repose-agent-setup AGENT` is due (DECISIONS I-1892). Sourced by
# every agent wrapper before it execs the agent, and by repose-agent-setup
# itself, so both read one list of inputs.
#
# Setup runs once per boot (the repose-agent-hooks user unit for claude,
# opencode, gemini and antigravity; the first start for the others), and
# again at the next agent start after one of its inputs changed. Its record
# is in /run/user/$UID/repose-agent-setup/AGENT, a tmpfs, so a boot, and so
# a new base, starts with none:
#
#   done        setup ran to its end; without it setup is due
#   herdr       the herdr integration was checked from a herdr pane
#   <path>      one per input, '/' written as '%': for an "m" input, a
#               file with the input's mtime (absent when the input was);
#               for a "c" input, the input's first line; for an "l"
#               input, its names
#
# Builtins only: no program runs here, since a process start costs 20 to
# 180 ms in a guest (ENG-350), and the wrapper paid about 25 of them at
# every start for a setup that had nothing to change.

# _repose_setup_inputs AGENT sets the array _repose_in to AGENT's inputs:
#   "m PATH"  changed when its mtime differs from the one recorded, or it
#             appeared or went
#   "c PATH"  changed when its first line differs (a file rewritten with
#             the same word, as each carry does ~/.repose/remote-control)
#   "l DIR"   changed when the names in DIR differ (guestd renames every
#             secret in again at each push, so DIR's mtime says nothing)
#   "s PATH"  due whenever it is missing or empty; nothing recorded
# Files setup writes itself are recorded again after each write.
_repose_setup_inputs() {
  local h=${HOME:-/home/dev} co=
  # The MCP registry `repose-mcp sync` renders (guest-conventions.md "MCP
  # registry"): the carry's laptop.json, the names of the secrets a
  # remote server waits for, and the checkouts, whose .mcp.json names
  # claim a name before a connector. A forward (`repose-mcp hold`) and a
  # connectors push (guestd) run sync themselves.
  _repose_in=(
    "m $h/.repose/mcp/laptop.json"
    "l ${REPOSE_SECRETS_DIR:-/run/repose/secrets}"
    "m $h/.repose/checkout"
    "m $h/.repose/checkouts"
  )
  { IFS= read -r co <"$h/.repose/checkout"; } 2>/dev/null || :
  case $co in
    "" | .* | */*)
      # A machine from before I-368 names its checkout by the slug in
      # project.json, which guestd rewrites at every start; it is read
      # only here.
      _repose_in+=("m $h/.repose/project.json")
      ;;
    *) _repose_in+=("m $h/$co/.mcp.json") ;;
  esac
  case $1 in
    claude)
      # settings.json: the carry's merge, the user's edits, the
      # remote-control switch's disableRemoteControl. ~/.claude.json is
      # Claude Code's own and changes at every start; only its absence
      # makes setup due.
      _repose_in+=(
        "m $h/.claude/settings.json"
        "c $h/.repose/remote-control"
        "s $h/.claude.json"
      )
      ;;
    codex) _repose_in+=("m $h/.codex/config.toml") ;;
    opencode) _repose_in+=("m $h/.config/opencode/plugins/repose.js") ;;
    gemini) _repose_in+=("m $h/.gemini/extensions/repose-machine-guide") ;;
    antigravity) _repose_in+=("m $h/.gemini/config/plugins/repose") ;;
    agy)
      _repose_in+=(
        "m $h/.gemini/config/plugins/repose"
        "m $h/.gemini/antigravity-cli/settings.json"
      )
      ;;
    pi) _repose_in+=("m ${PI_CODING_AGENT_DIR:-$h/.pi/agent}/extensions/repose-machine-guide.js") ;;
  esac
}

# _repose_setup_state AGENT sets _repose_state to AGENT's record directory.
_repose_setup_state() {
  _repose_state=${XDG_RUNTIME_DIR:-/run/user/$UID}/repose-agent-setup/$1
}

# _repose_setup_names DIR sets _repose_names to the names in DIR, each
# followed by a space ("" when DIR is missing, empty or unreadable).
_repose_setup_names() {
  local f
  _repose_names=''
  for f in "$1"/*; do
    if [ -e "$f" ]; then
      _repose_names+="${f##*/} "
    fi
  done
  return 0
}

# _repose_setup_due AGENT: true when setup has not run to its end this
# boot, or an input changed since, or (in a herdr pane) herdr's
# integration was not checked yet.
_repose_setup_due() {
  local e k p s l w
  _repose_setup_state "$1"
  [ -f "$_repose_state/done" ] || return 0
  if [ "${HERDR_ENV:-}" = 1 ] && [ ! -e "$_repose_state/herdr" ]; then
    return 0
  fi
  _repose_setup_inputs "$1"
  for e in "${_repose_in[@]}"; do
    k=${e%% *} p=${e#* }
    s=$_repose_state/${p//\//%}
    case $k in
      m)
        if [ -e "$p" ]; then
          [ -e "$s" ] && ! [ "$p" -nt "$s" ] && ! [ "$p" -ot "$s" ] || return 0
        elif [ -e "$s" ]; then
          return 0
        fi
        ;;
      c)
        l='' w=''
        { IFS= read -r l <"$p"; } 2>/dev/null || :
        { IFS= read -r w <"$s"; } 2>/dev/null || :
        [ "$l" = "$w" ] || return 0
        ;;
      l)
        w=''
        _repose_setup_names "$p"
        { IFS= read -r w <"$s"; } 2>/dev/null || :
        [ "$_repose_names" = "$w" ] || return 0
        ;;
      s) [ -s "$p" ] || return 0 ;;
    esac
  done
  return 1
}
