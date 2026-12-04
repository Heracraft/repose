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
  # The script is shared with the Ubuntu (erofs) base, which copies it
  # into /usr/local/libexec/repose (images/guest/Dockerfile).
  text = builtins.readFile ./remote-control.sh;
}
