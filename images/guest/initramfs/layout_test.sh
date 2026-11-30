#!/bin/sh
# layout_test.sh: the volume-layout part of the erofs guest's initramfs
# (init, between "layout begin" and "layout end"; DECISIONS I-1866) run
# under BusyBox sh against a scratch directory, with a crash before each
# mv, mkdir and rm a base-change boot makes, then the next boot run whole.
#
#   images/guest/initramfs/layout_test.sh [shell]   default: busybox sh
#
# Prints one line a failed check and exits 1 if any failed. CI runs it in
# the fast checks.
set -u
here=$(cd "$(dirname "$0")" && pwd)
shell=${1:-busybox sh}
T=$(mktemp -d "${TMPDIR:-/tmp}/layout.XXXXXX")
trap 'chmod -R u+w "$T" 2>/dev/null; rm -rf "$T"' EXIT
sed -n '/^# layout begin$/,/^# layout end$/p' "$here/init" > "$T/layout.sh"
grep -q 'stamp' "$T/layout.sh" || { echo "FAIL no layout section in init"; exit 1; }
mkdir -p "$T/ro/etc/skel"
echo skel > "$T/ro/etc/skel/.profile"

# A boot: BASE CRASH_AT. CRASH_AT 0 runs it whole and prints the number
# of mv, mkdir and rm calls; N ends the boot before the Nth. Exit 0 a
# boot that handed over, 1 a fail, 99 a crash.
cat > "$T/boot.sh" <<'EOF'
rw=$1; ro=$2; base=$3; crash=$4; n=0
say() { echo "say: $*" >> "$rw.say"; }
fail() { echo "fail: $*" >> "$rw.say"; exit 1; }
tick() { n=$((n + 1)); if [ "$n" = "$crash" ]; then exit 99; fi; }
mv() { tick; command mv "$@"; }
mkdir() { tick; command mkdir "$@"; }
rm() { tick; command rm "$@"; }
. "$5"
[ "$crash" = 0 ] && echo "$n"
exit 0
EOF
boot() { # VOL BASE CRASH_AT
  $shell "$T/boot.sh" "$1" "$T/ro" "$2" "$3" "$T/layout.sh" 2>> "$1.err"
}

fails=0
bad() { echo "FAIL $*"; fails=$((fails + 1)); }
want() { # name want got
  [ "$2" = "$3" ] || bad "$1: want \"$2\", got \"$3\""
}

# A volume that has booted base A and been used: packages in the upper, a
# full /tmp, the old design's tmp-old, and an upper.prev from an earlier
# base change.
used() { # VOL
  command rm -rf "$1" "$1.say"
  command mkdir -p "$1"
  boot "$1" A 0 > /dev/null || bad "fresh boot of A failed"
  command mkdir -p "$1/overlay/upper/tmp/d" "$1/overlay/upper/var/lib/repose/tmp-old/x/tmp" \
    "$1/overlay/upper.prev/tmp" "$1/overlay/upper/etc"
  echo user > "$1/overlay/upper/etc/apt-state"
  echo f > "$1/overlay/upper/tmp/d/f"
  echo partial > "$1/overlay/upper/var/lib/repose/tmp-old/x/tmp/p"
  echo older > "$1/overlay/upper.prev/older"
}

# What a base-change boot must leave, however many boots it took.
rotated() { # VOL CASE
  v=$1; c=$2
  want "$c: base-version" B "$(cat "$v/.base-version" 2>/dev/null)"
  want "$c: base-upgraded" "A B" "$(cat "$v/.base-upgraded" 2>/dev/null)"
  want "$c: the user's upper is upper.prev" user "$(cat "$v/overlay/upper.prev/etc/apt-state" 2>/dev/null)"
  want "$c: the new upper is empty" "" "$(ls -A "$v/overlay/upper" 2>&1)"
  [ -d "$v/overlay/work" ] || bad "$c: no overlay/work"
  [ -e "$v/.base-rotating" ] && bad "$c: .base-rotating left"
  [ -e "$v/overlay/upper.prev/older" ] && bad "$c: the older upper.prev is still upper.prev"
  [ -e "$v/overlay/upper.prev/tmp" ] && bad "$c: upper.prev/tmp not set aside"
  [ -e "$v/overlay/upper.prev/var/lib/repose/tmp-old" ] && bad "$c: upper.prev's old tmp-old not set aside"
  want "$c: tmp-old mode" 700 "$(stat -c %a "$v/tmp-old" 2>/dev/null)"
  find "$v/tmp-old" -path '*/upper.prev-tmp/d/f' | grep -q . || bad "$c: the last /tmp is not in tmp-old"
  grep -q fail "$v.say" 2>/dev/null && bad "$c: $(grep fail "$v.say" | head -1)"
}

# 1. A new volume.
v=$T/new
command mkdir -p "$v"
boot "$v" A 0 > /dev/null || bad "new volume: the boot failed"
want "new volume: base-version" A "$(cat "$v/.base-version" 2>/dev/null)"
want "new volume: home seeded" skel "$(cat "$v/home-dev/.profile" 2>/dev/null)"
for d in overlay/upper overlay/work docker services; do [ -d "$v/$d" ] || bad "new volume: no $d"; done
[ -s "$v/etc-persist/machine-id" ] || bad "new volume: no machine id"
[ -e "$v/tmp-old" ] && bad "new volume: a tmp-old was made"
[ -e "$v/.base-upgraded" ] && bad "new volume: .base-upgraded written"

# 2. The same base again writes nothing but the /tmp rename.
v=$T/same
used "$v"
before=$(stat -c %i "$v/.base-version")
boot "$v" A 0 > /dev/null || bad "same base: the boot failed"
want "same base: base-version not rewritten" "$before" "$(stat -c %i "$v/.base-version")"
want "same base: /tmp set aside" "" "$(ls -A "$v/overlay/upper/tmp" 2>&1 | grep -v 'No such')"
find "$v/tmp-old" -path '*/upper-var-tmp-old/x/tmp/p' | grep -q . || bad "same base: the old design's tmp-old is not in tmp-old"
want "same base: the upper kept" user "$(cat "$v/overlay/upper/etc/apt-state")"

# 3. A same-base boot on a volume that cannot be written: it still hands over.
if [ "$(id -u)" != 0 ]; then
  v=$T/full
  used "$v"
  chmod a-w "$v" "$v/overlay" "$v/overlay/upper" "$v/overlay/upper.prev"
  boot "$v" A 0 > /dev/null || bad "unwritable volume, same base: the boot failed: $(cat "$v.say")"
  chmod u+w "$v" "$v/overlay" "$v/overlay/upper" "$v/overlay/upper.prev"
else
  echo "note: running as root, the unwritable-volume case cannot be made"
fi

# 4. A base change, whole.
v=$T/whole
used "$v"
steps=$(boot "$v" B 0) || bad "base change: the boot failed"
rotated "$v" "base change"
[ "${steps:-0}" -gt 3 ] || bad "base change: only ${steps:-0} steps counted"

# 5. A base change that crashes before step k, then a boot, maybe crashing
# before step j, then a whole boot.
k=1
while [ "$k" -le "$steps" ]; do
  v=$T/k$k
  used "$v"
  boot "$v" B "$k" > /dev/null; rc=$?
  [ "$rc" = 99 ] || bad "crash before step $k: the boot did not crash (exit $rc)"
  boot "$v" B 0 > /dev/null || bad "crash before step $k: the next boot failed: $(cat "$v.say")"
  rotated "$v" "crash before step $k"
  j=1
  while [ "$j" -le "$steps" ]; do
    v=$T/k$k-j$j
    used "$v"
    boot "$v" B "$k" > /dev/null
    boot "$v" B "$j" > /dev/null
    boot "$v" B 0 > /dev/null || bad "crash before steps $k then $j: the boot failed: $(cat "$v.say")"
    rotated "$v" "crash before steps $k then $j"
    command rm -rf "$v" "$v.say"
    j=$((j + 1))
  done
  k=$((k + 1))
done

# 6. A rotation to a base that never finished, then another base.
v=$T/other
used "$v"
boot "$v" X 7 > /dev/null
boot "$v" B 0 > /dev/null || bad "other base: the boot failed"
want "other base: the user's upper survives" user "$(cat "$v/overlay/upper.prev/etc/apt-state" 2>/dev/null)"
want "other base: base-version" B "$(cat "$v/.base-version" 2>/dev/null)"

[ "$fails" = 0 ] && echo "ok   initramfs layout: new volume, same base, base change, a crash before each of $steps steps and each pair"
[ "$fails" = 0 ]
