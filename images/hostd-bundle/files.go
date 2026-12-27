// Package appliance holds the host files of the x86 installer (host/),
// which embed.sh copies into the installer, and the tests of the host
// scripts with logic worth one. The name is design 1's Mac appliance,
// which shared these files and is gone (DECISIONS I-1776). HostFiles is the part hostd installs itself on a host that was set
// up before the file existed (DECISIONS I-1638).
package hostdbundle

import "embed"

// HostFiles are the files a hostd brings to an appliance or an installer
// host that lacks them: the zram swap (I-1626) and the snapshot store
// volume (I-1636), each a script and its unit, the updater with its
// unit and the rollout channel's key (I-2063, I-2064), and the WireGuard
// watchdog with its unit and timer (I-2595), and the park at a shutdown
// (I-2722), since the updater itself
// replaces only hostd's binary.
//
//go:embed host/bin/repose-zram host/bin/repose-snapshots-volume host/systemd/repose-zram.service host/systemd/repose-snapshots-volume.service host/bin/repose-hostd-update host/systemd/repose-hostd-update.service host/etc/repose/channel.pub host/bin/repose-wg-watchdog host/systemd/repose-wg-watchdog.service host/systemd/repose-wg-watchdog.timer host/systemd/repose-guest-park.service host/systemd/guest@.service.d/10-repose.conf host/systemd/virtiofsd@.service.d/10-repose.conf host/systemd/virtiofsd-auth@.service.d/10-repose.conf
var HostFiles embed.FS
