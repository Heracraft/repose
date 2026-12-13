#!/bin/sh
# End-to-end test for images/guest/rootfs/usr/local/libexec/repose/repose-apt-manual
# (DECISIONS I-1476, I-2085). Uses real mktemp, sort, comm, chmod, mv with a
# stub apt-mark on PATH so no root or dpkg state is touched.
set -eu

script="$(cd "$(dirname "$0")/.." && pwd)/rootfs/usr/local/libexec/repose/repose-apt-manual"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

rw="$tmp/rw"
base="$tmp/apt-manual.base"
bin="$tmp/bin"
mkdir -p "$rw" "$bin"
printf 'base-a\nbase-b\n' > "$base"

cat > "$bin/apt-mark" <<'EOF'
#!/bin/sh
if [ "${STUB_FAIL:-0}" = "1" ]; then
  exit 1
fi
printf '%s\n' $STUB_MANUAL
EOF
chmod +x "$bin/apt-mark"

run_hook() {
  PATH="$bin:$PATH" REPOSE_RW="$rw" REPOSE_APT_BASE="$base" STUB_MANUAL="$1" STUB_FAIL="${2:-0}" sh "$script"
}

want() {
  desc="$1"
  expected="$2"
  got=$(cat "$rw/apt-manual.list" 2>/dev/null || true)
  if [ "$got" != "$expected" ]; then
    printf 'FAIL %s:\n  got:  %s\n  want: %s\n' "$desc" "$(printf '%s' "$got" | tr '\n' ',')" "$(printf '%s' "$expected" | tr '\n' ',')" >&2
    exit 1
  fi
}

# 1. Normal dpkg run writes manual minus base.
run_hook "base-a base-b curl htop ripgrep"
want "normal write" "$(printf 'curl\nhtop\nripgrep')"

# 2. Normal removal without .base-upgraded drops the removed package.
run_hook "base-a base-b curl htop"
want "normal removal" "$(printf 'curl\nhtop')"

# 3. Base upgrade in progress (.base-upgraded present): installing pkgA alone
#    must union with the existing list instead of clobbering pkgB and pkgC.
printf 'pkg-a\npkg-b\npkg-c\n' > "$rw/apt-manual.list"
printf 'v1 v2\n' > "$rw/.base-upgraded"
run_hook "base-a base-b pkg-a"
want "union mid-replay preserves remaining packages" "$(printf 'pkg-a\npkg-b\npkg-c')"

# 4. User installs pkg-new mid-replay: union keeps both existing and new.
run_hook "base-a base-b pkg-a pkg-new"
want "union keeps user install mid-replay" "$(printf 'pkg-a\npkg-b\npkg-c\npkg-new')"

# 5. Replay finishes (.base-upgraded removed): permanently missing pkg-c is pruned.
rm -f "$rw/.base-upgraded"
run_hook "base-a base-b pkg-a pkg-b pkg-new"
want "post-replay refresh prunes missing package" "$(printf 'pkg-a\npkg-b\npkg-new')"

# 6. apt-mark failure leaves apt-manual.list untouched and leaks no temp files.
run_hook "" 1
want "apt-mark failure leaves list intact" "$(printf 'pkg-a\npkg-b\npkg-new')"
leftover=$(find "$rw" -name '.apt-manual*' | wc -l)
if [ "$leftover" -ne 0 ]; then
  echo "FAIL: leaked $leftover temp files in $rw" >&2
  exit 1
fi

echo "PASS: repose-apt-manual (6/6)"
