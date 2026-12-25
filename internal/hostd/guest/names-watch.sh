# Runs inside the machine as repose-names.service while the machine asks
# its host for names (names.py starts it). The setting must not outlive a
# hostd that answers: a release taken back, a hostd that stays dead. Each
# minute it asks hostd whether it is there, after a miss each 15 s; after
# five misses in a row the machine has the base image's resolvers again. It
# counts misses and not time, so a machine paused or frozen for a week
# loses nothing by it.
# A resolver that was restarted may have a new configuration (DNS over TLS,
# DNSSEC): names are proven again, and the setting goes when they fail here
# while the gateway finds them. When the gateway finds none either, the host
# is offline: the setting stays, and the next minute proves them again.
gateway=$1 conf=$2 refused=$3; shift 3
pid() { systemctl show -p MainPID --value systemd-resolved; }
ask() { # TYPE CLASS NAME, the first two as \x bytes: the gateway's answer, past the machine's own resolver
  local l q=; for l in ${3//./ }; do q+=$(printf '\\x%02x%s' ${#l} "$l"); done
  exec 3<>"/dev/udp/$gateway/53" || return 1
  printf "\x72\x70\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00$q\x00$1$2" >&3
  timeout 3 dd bs=4096 count=1 <&3 2>/dev/null; exec 3>&-; }
there() { ask '\x00\x10' '\x00\x03' hostd.repose | tail -c 7 | grep -qa repose; } # only hostd says so
finds() { local n b; for n in "$@"; do read -ra b < <(ask '\x00\x01' '\x00\x01' "$n" | od -An -tu1 -N8)
  [ ${#b[@]} = 8 ] && { [ $((b[3] & 15)) = 3 ] || { [ $((b[3] & 15)) = 0 ] && [ $((b[6] + b[7])) -gt 0 ]; }; } && return 0; done; return 1; }
names() { # as names.py looks: "no such name" is an answer too
  local n; for _ in 1 2; do for n in "$@"; do timeout 4 /usr/bin/python3 -I -c 'import socket, sys
try: socket.getaddrinfo(sys.argv[1], 443)
except socket.gaierror as e: sys.exit(e.errno != socket.EAI_NONAME)' "$n" && return 0; done; done; return 1; }
back() { rm -f "$conf"; systemctl restart systemd-resolved; [ "$1" != proof ] || pid > "$refused"; exit 0; }
missed=0 was=$(pid)
while sleep $((missed ? 15 : 60)); do
  [ -e "$conf" ] || exit 0
  if there; then missed=0; else missed=$((missed + 1)); [ $missed -lt 5 ] || back absent; fi
  now=$(pid); [ "$now" = "$was" ] && continue
  if names "$@"; then was=$now; elif finds "$@"; then back proof; fi
done
