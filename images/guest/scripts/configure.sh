#!/usr/bin/env bash
# The last step of the guest image build (images/guest/Dockerfile): stamps
# the base version, renders the machine guide and the agents' system
# config, and enables and masks units. Everything it writes is what
# nix/guest/base writes on a NixOS guest (guest-conventions.md).
#
# usage: configure.sh <base version> <git sha>
set -euo pipefail

version=$1
sha=$2

mkdir -p /etc/repose
printf '%s\n' "$version" > /etc/repose/base-version
printf '%s\n' "$sha" > /etc/repose/git-sha
echo repose-guest > /etc/hostname

# --- the machine guide and the agents' system config, which the core layer
# carries too (DECISIONS I-2687).
bash /tmp/agent-files.sh /

# --- environment, shell and sshd.
grep -v '^#' /etc/repose/session.env > /etc/environment
grep -q /etc/repose/bashrc.sh /etc/bash.bashrc || \
  printf '\n# repose (images/guest)\n[ -r /etc/repose/bashrc.sh ] && . /etc/repose/bashrc.sh\n' >> /etc/bash.bashrc
# No host keys in the image: every guest would share them. The real key
# and certificate arrive from hostd (ssh.nix, DECISIONS I-35).
rm -f /etc/ssh/ssh_host_*
ln -s /run/repose/ssh_host_ed25519_key /etc/ssh/ssh_host_ed25519_key
ln -s /run/repose/ssh_host_ed25519_key-cert.pub /etc/ssh/ssh_host_ed25519_key-cert.pub
ln -s /run/repose/user_ca.pub /etc/ssh/user_ca.pub
chmod 0755 /usr/local/libexec/repose/* /usr/local/bin/*
# What COPY brought keeps the build machine's modes; a umask of 002 there
# made /etc and /etc/ssh group-writable, which sshd refuses (bad ownership
# or modes for directory /etc/ssh). Nothing the platform adds is group- or
# world-writable.
find /etc /usr/local /opt/repose -xdev \( -type d -o -type f \) -perm /022 -exec chmod go-w {} +

# --- units. ssh.socket is Ubuntu's default; the guest runs sshd as a
# service that guestd reloads (ssh.nix).
systemctl disable ssh.socket 2>/dev/null || true
systemctl mask ssh.socket
systemctl enable ssh.service
systemctl enable \
  guestd.service \
  repose-claude-auth.service \
  repose-zram-swap.service \
  repose-trim-on-stop.service \
  repose-tmp-purge.timer \
  repose-tmp-purge.path \
  repose-tmux-save.timer \
  repose-browser.socket \
  repose-novnc.socket \
  repose-workspace.socket \
  repose-desktop-idle-check.timer \
  repose-playwright-seed.service \
  fstrim.timer \
  repose-docker-start.service docker.socket \
  systemd-networkd.service systemd-resolved.service systemd-network-generator.service
systemctl disable docker.service containerd.service
systemctl --global enable repose-agent-hooks.service repose-npm-registry.service
# Nothing a guest needs at boot, or anything that waits for a network the
# guest has from its first instruction (network.nix, boot.nix I-231).
systemctl mask \
  systemd-networkd-wait-online.service \
  apt-daily.timer apt-daily-upgrade.timer motd-news.timer dpkg-db-backup.timer \
  e2scrub_all.timer e2scrub_reap.service \
  sys-kernel-debug.mount sys-kernel-tracing.mount sys-kernel-config.mount \
  sys-fs-fuse-connections.mount dev-hugepages.mount \
  systemd-timesyncd.service \
  getty@tty1.service \
  systemd-machine-id-commit.service \
  ldconfig.service systemd-update-done.service 2>/dev/null || true
systemctl set-default multi-user.target
# The serial console's login prompt stays (serial-getty@ttyS0/ttyAMA0
# come from the console= argument).

# /run/current-system/sw/bin (the system profile a NixOS guest's tools,
# guestd included, name): every command in /usr/local/bin, /usr/bin and
# /usr/sbin, as links (tmpfiles.d/repose.conf links the directory).
sw=/usr/local/lib/repose/sw
mkdir -p "$sw/bin"
for d in /usr/sbin /usr/bin /usr/local/bin; do
  for f in "$d"/*; do
    [ -e "$sw/bin/${f##*/}" ] || ln -s "$f" "$sw/bin/${f##*/}"
  done
done
ln -sfn /usr/share "$sw/share"

# The packages the base installed by name; repose-apt-manual lists the
# ones installed since, for guestd to replay after a base change.
apt-mark showmanual | sort > /usr/local/share/repose/apt-manual.base

# dev's user manager runs from boot (linger).
mkdir -p /var/lib/systemd/linger
touch /var/lib/systemd/linger/dev

# Predictable interface names off: the one NIC is eth0 (network.nix).
ln -sf /dev/null /etc/systemd/network/99-default.link

# Ubuntu's two first-login notices (the sudo hint in every interactive
# shell until a sudo succeeds, the MOTD on each SSH login): a new home
# starts without them (Trust the reader).
touch /etc/skel/.sudo_as_admin_successful /etc/skel/.hushlogin

# /home/dev in the image is the mount point; its content comes from
# /etc/skel on the volume's first boot (initramfs/init).
rm -rf /home/dev && mkdir -p /home/dev && chown 1000:1000 /home/dev && chmod 0750 /home/dev
mkdir -p /var/lib/repose/services /var/lib/docker
chmod 0440 /etc/sudoers.d/repose
visudo -cf /etc/sudoers.d/repose >/dev/null

# Terminfo for every laptop terminal guest-conventions.md names (I-512,
# I-2102): check both /usr/share/terminfo and the /run/current-system/sw
# symlink target.
for t in xterm-256color xterm-ghostty ghostty xterm-kitty alacritty wezterm foot; do
  TERMINFO="$sw/share/terminfo" infocmp "$t" >/dev/null || { echo "missing terminfo entry for $t under $sw/share/terminfo (DECISIONS I-512, I-2102)" >&2; exit 1; }
done
# The base's tmux is 3.5 or later (DECISIONS I-1792): before 3.5 the
# server crashes when a session in a group is destroyed on detach, which
# every attach makes (I-1067, I-1166). Then /etc/tmux.conf loads clean
# under it: a line that tmux does not take is a config error on every
# attach (I-1756). Run with TERM=xterm-ghostty so the build proves tmux
# accepts Ghostty's TERM with the installed terminfo (I-2102).
tv=$(tmux -V)
case $tv in
  "tmux "[0-2].* | "tmux 3."[0-4] | "tmux 3."[0-4][a-z])
    echo "the base's tmux is ${tv#tmux }; it must be 3.5 or later (DECISIONS I-1792)" >&2; exit 1 ;;
esac
# Built with systemd: a pane is a scope of its own (I-494, I-697).
ldd "$(command -v tmux)" | grep -q libsystemd || { echo "the base's tmux is built without systemd; each pane must be a tmux-spawn scope (DECISIONS I-1792)" >&2; exit 1; }
rc=0
TERM=xterm-ghostty tmux -L conf-check -f /dev/null new-session -d \; source-file /etc/tmux.conf || rc=$?
tmux -L conf-check kill-server 2>/dev/null || true
[ "$rc" = 0 ] || { echo "/etc/tmux.conf has a line $tv does not take or TERM=xterm-ghostty failed (above)" >&2; exit 1; }
