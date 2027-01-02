#!/usr/bin/env bash
# Build libvulkan_kosmickrisp.dylib from pinned upstream Mesa source with
# Repose's Apple Silicon Vulkan-to-Metal platform patch (DECISIONS I-2808, I-3044).
#
# Runs on macOS on Apple Silicon with meson, ninja, LLVM/Clang 21, libclc,
# SPIRV-Tools, and SPIRV-LLVM-Translator on PATH / PKG_CONFIG_PATH.
#
# Usage:
#   ops/mac/build-kosmickrisp.sh OUT_DIR [MESA_SRC_DIR]
#
# When MESA_SRC_DIR is omitted, checks out upstream Mesa at MESA_COMMIT into a
# temporary directory. Writes libvulkan_kosmickrisp.dylib (ad-hoc codesigned
# with @loader_path rpath) into OUT_DIR.
set -euo pipefail

MESA_REPO=https://gitlab.freedesktop.org/mesa/mesa.git
MESA_COMMIT=40b9935220e9c38880d6528a5e3f8e270a573c95

if [ $# -lt 1 ] || [ $# -gt 2 ]; then
  sed -n '2,/^set -euo/p' "$0" | sed '$d; s/^# \{0,1\}//' >&2
  exit 2
fi
[ "$(uname -s)/$(uname -m)" = Darwin/arm64 ] || { echo "build-kosmickrisp: this runs on macOS on Apple silicon" >&2; exit 1; }

out_dir=$1
mesa_src=${2:-}
here=$(cd "$(dirname "$0")" && pwd)
patch_file="$here/patches/kosmickrisp-platform-perf.patch"
[ -f "$patch_file" ] || { echo "build-kosmickrisp: missing $patch_file" >&2; exit 1; }

for tool in git meson ninja clang clang++ install_name_tool codesign patch; do
  command -v "$tool" >/dev/null || { echo "build-kosmickrisp: $tool is not on PATH" >&2; exit 1; }
done

work=$(mktemp -d "${TMPDIR:-/tmp}/repose-kk.XXXXXX")
trap 'rm -rf "$work"' EXIT

if [ -z "$mesa_src" ]; then
  mesa_src="$work/mesa"
  mkdir -p "$mesa_src"
  git -C "$mesa_src" init -q
  git -C "$mesa_src" remote add origin "$MESA_REPO"
  git -C "$mesa_src" fetch -q --depth 1 origin "$MESA_COMMIT"
  git -C "$mesa_src" checkout -q FETCH_HEAD
fi

if patch -d "$mesa_src" -p1 --dry-run < "$patch_file" >/dev/null 2>&1; then
  patch -d "$mesa_src" -p1 < "$patch_file"
else
  echo "build-kosmickrisp: $patch_file does not apply cleanly to $mesa_src (expected Mesa $MESA_COMMIT)" >&2
  exit 1
fi

build_dir="$work/build"
ncpu=$(sysctl -n hw.ncpu)
export CC=/usr/bin/clang
export CXX=/usr/bin/clang++
export OBJC=/usr/bin/clang

meson setup "$build_dir" "$mesa_src" \
  --buildtype=release \
  -Db_ndebug=true \
  -Dplatforms=macos \
  -Dvulkan-drivers=kosmickrisp \
  -Dgallium-drivers= \
  -Dopengl=false \
  -Dzstd=disabled \
  --prefer-static \
  -Dc_args="-ffile-prefix-map=$work=/build" \
  -Dcpp_args="-ffile-prefix-map=$work=/build" \
  -Dobjc_args="-ffile-prefix-map=$work=/build" \
  -Dc_link_args="-Wl,-rpath,@loader_path" \
  -Dcpp_link_args="-Wl,-rpath,@loader_path"

ninja -C "$build_dir" -j"$ncpu" src/kosmickrisp/vulkan/libvulkan_kosmickrisp.dylib

mkdir -p "$out_dir"
cp "$build_dir/src/kosmickrisp/vulkan/libvulkan_kosmickrisp.dylib" "$out_dir/libvulkan_kosmickrisp.dylib"
chmod 0755 "$out_dir/libvulkan_kosmickrisp.dylib"
codesign --force --sign - --identifier "run.repose.libvulkan_kosmickrisp" "$out_dir/libvulkan_kosmickrisp.dylib"

sum=$(shasum -a 256 "$out_dir/libvulkan_kosmickrisp.dylib" | awk '{ print $1 }')
echo "build-kosmickrisp: libvulkan_kosmickrisp.dylib sha256=$sum mesa=$MESA_COMMIT"
