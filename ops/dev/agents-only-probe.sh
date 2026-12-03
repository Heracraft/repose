#!/usr/bin/env bash
# Agents-only probe (docs/proposals/2026-12-02-agents-only.md). Run as dev, with sudo, on a
# THROWAWAY machine. It asks: does a root-owned systemd slice plus one
# nftables rule keep guestd's connector port (127.0.0.1:9228, [::1]:9228)
# to the processes in that slice and everything they start, and nothing
# else? It adds a transient slice and one nft table, and removes both.
set -u
# A dash in a slice name nests it: repose-agentsprobe.slice sits under
# repose.slice, at level 2, as the real repose-agents.slice would.
slice=repose-agentsprobe.slice
cg=/sys/fs/cgroup/repose.slice/$slice
p=$(mktemp /tmp/agents-probe.XXXXXX.sh)
cat > "$p" <<'PROBE'
#!/usr/bin/env bash
# probe 4|6: the HTTP status guestd answers, or "refused".
if [ "$1" = 6 ]; then u='http://[::1]:9228/nothere/'; else u=http://127.0.0.1:9228/nothere/; fi
c=$(curl -s -o /dev/null -m 3 -w '%{http_code}' "$u" 2>/dev/null) && echo "$c" || echo refused
PROBE
chmod 0755 "$p"
line() { printf '%-46s %s\n' "$1" "$2"; }
inscope() { sudo systemd-run --quiet --scope --slice="$slice" --uid="$(id -u)" --gid="$(id -g)" -- bash -c "$1" 2>&1; }

line "kernel" "$(uname -r)"
line "nft" "$(nft --version 2>/dev/null || echo missing)"
line "yama ptrace_scope" "$(cat /proc/sys/kernel/yama/ptrace_scope 2>/dev/null || echo none)"
line "before the rule, plain shell (v4)" "$("$p" 4)"

# A service in the slice that lives through the probe, so the slice's
# cgroup exists when the rule is loaded (nft resolves the path then). A
# service, not a backgrounded scope: it survives a non-interactive exec.
sudo systemctl stop agents-probe-hold.service >/dev/null 2>&1; sudo systemctl reset-failed agents-probe-hold.service >/dev/null 2>&1
sudo systemd-run --quiet --unit=agents-probe-hold --slice="$slice" --uid="$(id -u)" --gid="$(id -g)" sleep 300
for _ in $(seq 1 30); do [ -d "$cg" ] && break; sleep 0.3; done
line "slice cgroup owner and mode" "$(stat -c '%U %a' "$cg" 2>/dev/null || echo missing)"
line "slice ControlGroup" "$(systemctl show -p ControlGroup --value "$slice" 2>/dev/null)"

if sudo nft -f - <<'NFT'
table inet repose_agents_test {
  chain output {
    type filter hook output priority 0; policy accept;
    tcp dport 9228 ip daddr 127.0.0.1 socket cgroupv2 level 2 "repose.slice/repose-agentsprobe.slice" accept
    tcp dport 9228 ip6 daddr ::1 socket cgroupv2 level 2 "repose.slice/repose-agentsprobe.slice" accept
    tcp dport 9228 ip daddr 127.0.0.1 reject with tcp reset
    tcp dport 9228 ip6 daddr ::1 reject with tcp reset
  }
}
NFT
then line "rule loaded" "yes"; else line "rule loaded" "NO (kernel or nft refused socket cgroupv2)"; fi

line "plain shell (v4), want refused" "$("$p" 4)"
line "plain shell (v6), want refused" "$("$p" 6)"
line "in the slice (v4), want 404" "$(inscope "$p 4")"
line "in the slice (v6), want 404" "$(inscope "$p 6")"
line "grandchild in the slice, want 404" "$(inscope "bash -c '$p 4'")"
line "setsid+nohup child in the slice, want 404" "$(inscope "setsid nohup $p 4 > /tmp/agents-probe.out 2>&1 < /dev/null & sleep 3; cat /tmp/agents-probe.out")"
line "in the slice runs as" "$(inscope 'id -un')"
# Leaving: a slice process writes itself into dev's own (delegated) cgroup.
ucg=/sys/fs/cgroup/user.slice/user-$(id -u).slice/user@$(id -u).service/app.slice
[ -d "$ucg" ] || ucg=/sys/fs/cgroup$(awk -F: '{print $3}' /proc/self/cgroup)
line "leave for $(basename "$ucg"), want denied" "$(inscope "echo \$\$ > $ucg/cgroup.procs 2>/dev/null && echo MOVED || echo denied")"
# Joining: a plain process writes itself into a cgroup of the slice.
target=$(ls -d "$cg"/*.service "$cg"/*.scope 2>/dev/null | head -1)
line "join $(basename "${target:-none}"), want denied" "$( (echo $$ > "$target/cgroup.procs") 2>/dev/null && echo JOINED || echo denied)"
line "join the slice itself, want denied" "$( (echo $$ > "$cg/cgroup.procs") 2>/dev/null && echo JOINED || echo denied)"

sudo nft delete table inet repose_agents_test 2>/dev/null
sudo systemctl stop agents-probe-hold.service "$slice" 2>/dev/null
rm -f /tmp/agents-probe.out "$p"
line "after cleanup, plain shell (v4)" "$(bash -c 'c=$(curl -s -o /dev/null -m 3 -w "%{http_code}" http://127.0.0.1:9228/nothere/) && echo $c || echo refused')"
