# repose-remote-control: the machine's `remote-control` tmux window, in
# which `claude remote-control` offers this machine's Claude Code to the
# Claude app (phone, desktop, claude.ai/code). A function of pkgs, called
# by agents.nix (which installs it) and by nix/guest/base/tmux.nix at the
# end of the session unit; the claude wrapper (nix/overlay/agents/wrap.nix)
# and the CLI's carry call it from PATH. DECISIONS I-1132, I-1134, I-1136.
#
# Off by default: the window opens only where the laptop's config.toml
# said `remote_control = true`, which the CLI carries to
# ~/.repose/remote-control (I-1136). Claude Code's own keys win over it
# (I-196): `disableRemoteControl` or `remoteControlAtStartup: false` in
# ~/.claude/settings.json stops this before anything opens.
#
# It reconciles rather than only opening: a run that finds the switch off
# closes the window again, and only one this opened (the window option
# @repose-remote-control), so a window the user made by hand is theirs.
#
# The user's choice is the answer to Claude Code's one-time `Enable
# Remote Control? (y/n)` (DECISIONS I-1868, amending I-1132): before the
# window opens, ~/.claude.json gets `remoteDialogSeen: true`, the key
# that question writes, and the checkout's hasTrustDialogAccepted, as an
# agent window gets it (I-486). The window then serves at once instead of
# waiting at a question on a machine started from the dashboard or a
# phone. A remoteDialogSeen this wrote is removed again when the user
# turns Remote Control off (the marker
# ~/.local/state/repose/remote-dialog-seen); one Claude Code wrote stays.
#
# Idempotent, silent and exit 0 on every path: it runs beside an agent's
# start and must never block one, nor print above it.
{ pkgs }:
let
  checkout = import ./checkout.nix { inherit pkgs; };
  loginPath = import ./login-path.nix { inherit pkgs; };
in
pkgs.writeShellApplication {
  name = "repose-remote-control";
  runtimeInputs = [ pkgs.coreutils pkgs.jq pkgs.tmux pkgs.gnugrep pkgs.git checkout loginPath ];
  text = ''
    home=''${HOME:-/home/dev}
    settings="$home/.claude/settings.json"
    secrets=''${REPOSE_SECRETS_DIR:-/run/repose/secrets}
    userjson="$home/.claude.json"
    marker="$home/.local/state/repose/remote-dialog-seen"
    chose=on

    # with_claude_lock CMD...: CMD holding Claude Code's own lock on
    # ~/.claude.json, the directory ~/.claude.json.lock, as
    # repose-agent-setup and repose-mcp take it: a lock older than 10 s
    # is taken over, and after 5 s of waiting nothing is written.
    with_claude_lock() {
      local lock="$userjson.lock" n=0 age
      until mkdir "$lock" 2>/dev/null; do
        age=$(( $(date +%s) - $(stat -c %Y "$lock" 2>/dev/null || date +%s) ))
        if [ "$age" -gt 10 ] && rmdir "$lock" 2>/dev/null; then continue; fi
        n=$((n + 1)); [ "$n" -lt 100 ] || return 0
        sleep 0.05
      done
      "$@" || true
      rmdir "$lock" 2>/dev/null || true
    }

    # write_userjson FILTER ARGS...: ~/.claude.json through jq, by a
    # temporary file and a rename, never when it is not valid JSON.
    # shellcheck disable=SC2329 # called from accept and withdraw
    write_userjson() {
      local tmp
      tmp=$(mktemp "$userjson.XXXXXX") || return 0
      if jq "$@" "$userjson" > "$tmp" 2>/dev/null; then
        chmod 600 "$tmp" && mv -f "$tmp" "$userjson"
      else
        rm -f "$tmp"
      fi
    }

    # accept DIR: the user's yes to `Enable Remote Control?`, and the
    # folder trust for DIR, symlinks resolved. Each is written only when
    # it is not already true.
    # shellcheck disable=SC2329 # called through with_claude_lock
    accept() {
      local dir
      dir=$(cd "$1" 2>/dev/null && pwd -P) || dir=$1
      [ -s "$userjson" ] || printf '{}\n' > "$userjson"
      jq -e . "$userjson" >/dev/null 2>&1 || return 0
      if ! jq -e '.remoteDialogSeen == true' "$userjson" >/dev/null 2>&1; then
        write_userjson '.remoteDialogSeen = true'
        mkdir -p "$(dirname "$marker")" && : > "$marker"
      fi
      # shellcheck disable=SC2016 # jq's $p, not the shell's
      if ! jq -e --arg p "$dir" '.projects[$p].hasTrustDialogAccepted? == true' "$userjson" >/dev/null 2>&1; then
        # shellcheck disable=SC2016 # jq's $p, not the shell's
        write_userjson --arg p "$dir" '.projects[$p] = ((.projects[$p] // {}) + {hasTrustDialogAccepted: true})'
      fi
      chmod 600 "$userjson" 2>/dev/null || true
    }

    # withdraw: the remoteDialogSeen accept wrote, once the user turned
    # Remote Control off.
    # shellcheck disable=SC2329 # called through with_claude_lock
    withdraw() {
      if jq -e '.remoteDialogSeen == true' "$userjson" >/dev/null 2>&1; then
        write_userjson 'del(.remoteDialogSeen)'
      fi
      rm -f "$marker"
    }

    # 1. The repose switch (I-1136). Absent is off (I-1134).
    [ "$(cat "$home/.repose/remote-control" 2>/dev/null || true)" = on ] || chose=off

    # 2. Claude Code's own keys win, wherever they came from (I-196).
    if [ -s "$settings" ] && jq -e '.disableRemoteControl == true or .remoteControlAtStartup == false' "$settings" >/dev/null 2>&1; then
      chose=off
    fi
    want=$chose

    # The user turned it off: the yes this gave on their behalf goes too
    # (I-1868), on a herdr project or a stopped session as well.
    if [ "$chose" = off ] && [ -e "$marker" ]; then
      with_claude_lock withdraw
    fi

    # 3. The login share holds a login (I-278). Its size only; the file is
    # never read (R2-8).
    [ -s "$home/.claude/.credentials.json" ] || want=off

    # 4. Remote Control refuses a setup token and an API key ("Remote
    # Control requires a full-scope login token"). By the presence of the
    # secret's file, never by its value.
    for s in CLAUDE_CODE_OAUTH_TOKEN ANTHROPIC_API_KEY ANTHROPIC_AUTH_TOKEN; do
      [ ! -e "$secrets/$s" ] || want=off
    done

    # 5. The project's tmux session. A herdr project has none, and no
    # window is built for it (I-1132).
    project="$home/.repose/project.json"
    [ -s "$project" ] || exit 0
    slug=$(jq -r '.slug // empty' "$project" 2>/dev/null || true)
    [ -n "$slug" ] || exit 0
    [ "$(jq -r '.multiplexer // "tmux"' "$project" 2>/dev/null || echo tmux)" != herdr ] || exit 0
    tmux has-session -t "=$slug" 2>/dev/null || exit 0

    target="=$slug:remote-control"
    if tmux list-windows -t "=$slug" -F '#{window_name}' 2>/dev/null | grep -qx remote-control; then
      # Already there. Off takes down the one this opened, and leaves a
      # window of that name the user made themselves.
      if [ "$want" = off ] && [ "$(tmux show-options -wqv -t "$target" @repose-remote-control 2>/dev/null || true)" = 1 ]; then
        tmux kill-window -t "$target" 2>/dev/null || true
      fi
      exit 0
    fi
    [ "$want" = on ] || exit 0

    dir=$(repose-checkout)
    # `--spawn worktree` keeps a session the phone starts out of the
    # checkout an agent is already working in; its branches reach the
    # laptop with `git fetch repose` (I-272). Claude Code 2.1.283 refuses
    # that mode outside a git repository ("Worktree mode requires a git
    # repository or WorktreeCreate hooks configured"), and a machine made
    # from a plain folder has none (I-1065), so that one serves sessions
    # in the checkout instead.
    spawn=worktree
    git -C "$dir" rev-parse --git-dir >/dev/null 2>&1 || spawn=same-dir

    # The restart loop: server mode exits after about 10 minutes without
    # network, which is what a freeze and a thaw look like from inside
    # (I-822), and the window must come back by itself. A start that ends
    # within a minute is a refusal that will not pass (an organization
    # policy, a login that went), so it waits a minute instead of
    # spinning; one that lasted longer is a reconnect and waits 5 s.
    # POSIX shell only: tmux starts the window with the user's shell.
    # shellcheck disable=SC2016 # the window's shell expands these, not this one
    loop='while :; do
      s=$(date +%s)
      claude remote-control --spawn '"$spawn"' --name '"$slug"' --no-chrome || true
      if [ $(( $(date +%s) - s )) -lt 60 ]; then sleep 60; else sleep 5; fi
    done'
    # A window opened by a client that is not attached takes this
    # process's PATH, not the tmux server's, and this one has no agent on
    # it (the same reason tmux.nix reopens windows this way, I-640).
    login_path=$(repose-login-path 2>/dev/null || true)
    tmux_bin=$(command -v tmux)
    # The user asked for Remote Control (steps 1 and 2), so its question
    # is answered before the window opens (I-1868).
    with_claude_lock accept "$dir"
    if PATH="''${login_path:-$PATH}" "$tmux_bin" new-window -d -t "=$slug" -n remote-control -c "$dir" "$loop" 2>/dev/null; then
      tmux set-option -w -t "$target" @repose-remote-control 1 2>/dev/null || true
    fi
    exit 0
  '';
}
