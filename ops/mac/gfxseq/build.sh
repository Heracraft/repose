#!/usr/bin/env bash
# Build librepose-gfxseq.dylib (and optionally patch pinned dockless v0.6.2
# libgfxstream_backend.dylib) on macOS arm64 (DECISIONS I-3044, I-3052).
#
# Usage:
#   ops/mac/gfxseq/build.sh OUT_DIR [GFXSTREAM_IN | --fetch-dockless]
#
# Writes ad-hoc codesigned librepose-gfxseq.dylib into OUT_DIR. When
# GFXSTREAM_IN is given, applies gfxpatch.py (verifying exact SHA-256) and
# writes ad-hoc codesigned libgfxstream_backend.dylib into OUT_DIR. Passing
# --fetch-dockless downloads pinned dockless v0.6.2, verifies its zip and
# dylib SHA-256 checksums, and patches libgfxstream_backend.dylib.
set -euo pipefail

DOCKLESS_URL=https://github.com/tnayuki/dockless/releases/download/v0.6.2/dockless.zip
DOCKLESS_SHA256=b93c87e4d77ef1cccc45f5ee6f0ad14ed903f015e08ef7ac661ba0d5250cd95d

if [ $# -lt 1 ] || [ $# -gt 2 ]; then
  sed -n '2,/^set -euo/p' "$0" | sed '$d; s/^# \{0,1\}//' >&2
  exit 2
fi
[ "$(uname -s)/$(uname -m)" = Darwin/arm64 ] || { echo "gfxseq-build: this runs on macOS on Apple silicon" >&2; exit 1; }

out_dir=$1
gfx_in=${2:-}
here=$(cd "$(dirname "$0")" && pwd)

mkdir -p "$out_dir"
clang -O2 -dynamiclib -arch arm64 -mmacosx-version-min=14.0 \
  -install_name @loader_path/librepose-gfxseq.dylib \
  "-ffile-prefix-map=$here=/repose/gfxseq" \
  -o "$out_dir/librepose-gfxseq.dylib" "$here/gfxseq.c"
chmod 0755 "$out_dir/librepose-gfxseq.dylib"
codesign --force --sign - --identifier "run.repose.librepose-gfxseq" "$out_dir/librepose-gfxseq.dylib"

if [ "$gfx_in" = "--fetch-dockless" ]; then
  work=$(mktemp -d "${TMPDIR:-/tmp}/repose-dockless.XXXXXX")
  trap 'rm -rf "$work"' EXIT
  curl -fsSL --retry 5 --retry-all-errors --retry-delay 3 -o "$work/dockless.zip" "$DOCKLESS_URL"
  echo "$DOCKLESS_SHA256  $work/dockless.zip" | shasum -a 256 -c - >/dev/null || {
    echo "gfxseq-build: $DOCKLESS_URL does not match pinned sha256 $DOCKLESS_SHA256" >&2
    exit 1
  }
  unzip -qo "$work/dockless.zip" libgfxstream_backend.dylib -d "$work"
  gfx_in="$work/libgfxstream_backend.dylib"
fi

if [ -n "$gfx_in" ]; then
  python3 "$here/gfxpatch.py" "$gfx_in" "$out_dir/libgfxstream_backend.dylib"
  chmod 0755 "$out_dir/libgfxstream_backend.dylib"
  codesign --force --sign - --identifier "run.repose.libgfxstream_backend" "$out_dir/libgfxstream_backend.dylib"
fi
