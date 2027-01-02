#!/usr/bin/env bash
# Builds and stages patched Mesa libvulkan_gfxstream.so and its Vulkan ICD JSON
# for Ubuntu 24.04 arm64 guests (DECISIONS I-2809, I-3044, I-3052).
#
# Dormant with zero runtime overhead when /dev/dri/renderD128 is absent.
# No-op on non-arm64 architectures unless REPOSE_MESA_ALLOW_ANY_ARCH=1 is set.
#
# Usage:
#   build-mesa-gfxstream-arm64.sh [--out DIR] PATCH...
#
# When MESA_SRC_DIR is unset, downloads and SHA-256 verifies pinned upstream
# Mesa df1275b06a309052cc7425a37292b3c1df4c2fbc (which already includes
# VK_EXT_robustness2, VK_KHR_16bit_storage, and shaderFloat16 upstream),
# applies every patch argument in order with --fuzz=0 (failing closed on any
# mismatch), compiles libvulkan_gfxstream.so with X11 + Wayland WSI, strips
# symbols, verifies dynamic library resolution with ldd, and writes:
#   <out>/usr/lib/<multiarch>/libvulkan_gfxstream.so
#   <out>/usr/share/vulkan/icd.d/gfxstream_vk_icd.json
set -euo pipefail

MESA_COMMIT=df1275b06a309052cc7425a37292b3c1df4c2fbc
MESA_URL="https://gitlab.freedesktop.org/mesa/mesa/-/archive/$MESA_COMMIT/mesa-$MESA_COMMIT.tar.gz"
MESA_SHA256=73dc8b614ee8654a8dcf818c573b886890d94b0ddc1a8e7e403bee629741e68a

out_dir=""
while [ $# -gt 0 ]; do
  case "$1" in
    --out)
      [ $# -ge 2 ] || { echo "build-mesa-gfxstream-arm64: --out needs a directory" >&2; exit 2; }
      out_dir=$2
      shift 2
      ;;
    --)
      shift
      break
      ;;
    -*)
      echo "build-mesa-gfxstream-arm64: unknown option $1" >&2
      exit 2
      ;;
    *)
      break
      ;;
  esac
done

arch=$(dpkg --print-architecture)
if [ "$arch" != "arm64" ] && [ "${REPOSE_MESA_ALLOW_ANY_ARCH:-0}" != "1" ]; then
  exit 0
fi

multiarch=$(dpkg-architecture -qDEB_HOST_MULTIARCH)
[ -n "$multiarch" ] || { echo "build-mesa-gfxstream-arm64: failed to detect multiarch" >&2; exit 1; }

for tool in meson ninja patch strip ldd curl tar sha256sum; do
  command -v "$tool" >/dev/null || { echo "build-mesa-gfxstream-arm64: $tool is not on PATH" >&2; exit 1; }
done

work=$(mktemp -d "${TMPDIR:-/tmp}/repose-mesa-gfxstream.XXXXXX")
trap 'rm -rf "$work"' EXIT

mesa_src=${MESA_SRC_DIR:-}
if [ -z "$mesa_src" ]; then
  tarball="$work/mesa-$MESA_COMMIT.tar.gz"
  curl -fsSL --retry 5 --retry-all-errors --retry-delay 3 -o "$tarball" "$MESA_URL"
  echo "$MESA_SHA256  $tarball" | sha256sum -c - >/dev/null || {
    echo "build-mesa-gfxstream-arm64: $MESA_URL does not match pinned sha256 $MESA_SHA256" >&2
    exit 1
  }
  mesa_src="$work/src"
  mkdir -p "$mesa_src"
  tar -xzf "$tarball" -C "$mesa_src" --strip-components=1
elif [ ! -d "$mesa_src" ]; then
  echo "build-mesa-gfxstream-arm64: MESA_SRC_DIR '$mesa_src' does not exist" >&2
  exit 1
fi

for patch_file in "$@"; do
  [ -f "$patch_file" ] || { echo "build-mesa-gfxstream-arm64: missing patch $patch_file" >&2; exit 1; }
  patch -d "$mesa_src" -p1 --fuzz=0 < "$patch_file"
  echo "build-mesa-gfxstream-arm64: applied $(basename "$patch_file") (fuzz=0)"
done

build_dir="$work/build"
meson setup "$build_dir" "$mesa_src" \
  --prefix=/usr \
  --libdir="lib/$multiarch" \
  --buildtype=release \
  --strip \
  -Dvulkan-drivers=gfxstream \
  -Dgallium-drivers= \
  -Dplatforms=x11,wayland \
  -Dglx=disabled \
  -Degl=disabled \
  -Dgbm=disabled \
  -Dopengl=false \
  -Dgles1=disabled \
  -Dgles2=disabled \
  -Dllvm=disabled \
  -Dvideo-codecs= \
  -Dvalgrind=disabled \
  -Dlibunwind=disabled \
  -Dbuild-tests=false

ninja -C "$build_dir" -j"$(nproc)" src/gfxstream/guest/vulkan/libvulkan_gfxstream.so

built="$build_dir/src/gfxstream/guest/vulkan/libvulkan_gfxstream.so"
[ -s "$built" ] || { echo "build-mesa-gfxstream-arm64: built library missing" >&2; exit 1; }
strip --strip-unneeded "$built"

ldd_out=$(ldd "$built")
case "$ldd_out" in
  *'not found'*)
    printf '%s\n' "$ldd_out" >&2
    echo "build-mesa-gfxstream-arm64: unresolved dynamic library dependency" >&2
    exit 1
    ;;
esac

dest_lib="${out_dir}/usr/lib/${multiarch}/libvulkan_gfxstream.so"
dest_icd="${out_dir}/usr/share/vulkan/icd.d/gfxstream_vk_icd.json"
install -D -m 0755 "$built" "$dest_lib"
install -d -m 0755 "$(dirname "$dest_icd")"
cat > "$dest_icd" <<EOF
{
    "file_format_version": "1.0.1",
    "ICD": {
        "library_path": "/usr/lib/${multiarch}/libvulkan_gfxstream.so",
        "api_version": "1.4.0"
    }
}
EOF
chmod 0644 "$dest_icd"

sum=$(sha256sum "$dest_lib" | awk '{ print $1 }')
echo "build-mesa-gfxstream-arm64: staged $dest_lib sha256=$sum mesa=$MESA_COMMIT"
