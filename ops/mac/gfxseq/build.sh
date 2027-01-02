#!/usr/bin/env bash
# Build librepose-gfxseq.dylib (and optionally patch pinned dockless v0.6.2
# libgfxstream_backend.dylib) on macOS arm64 (DECISIONS I-3044).
#
# Usage:
#   ops/mac/gfxseq/build.sh OUT_DIR [GFXSTREAM_IN]
#
# Writes ad-hoc codesigned librepose-gfxseq.dylib into OUT_DIR. When
# GFXSTREAM_IN is given, applies gfxpatch.py (verifying exact SHA-256) and
# writes ad-hoc codesigned libgfxstream_backend.dylib into OUT_DIR.
set -euo pipefail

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
  "-ffile-prefix-map=$here=/repose/gfxseq" \
  -o "$out_dir/librepose-gfxseq.dylib" "$here/gfxseq.c"
chmod 0755 "$out_dir/librepose-gfxseq.dylib"
codesign --force --sign - --identifier "run.repose.librepose-gfxseq" "$out_dir/librepose-gfxseq.dylib"

if [ -n "$gfx_in" ]; then
  python3 "$here/gfxpatch.py" "$gfx_in" "$out_dir/libgfxstream_backend.dylib"
  chmod 0755 "$out_dir/libgfxstream_backend.dylib"
  codesign --force --sign - --identifier "run.repose.libgfxstream_backend" "$out_dir/libgfxstream_backend.dylib"
fi
