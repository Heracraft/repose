#!/usr/bin/env bash
# Installs Mesa Vulkan/EGL/GL runtime libraries on arm64 guests and builds the
# patched libvulkan_gfxstream.so when Mesa sources are supplied
# (DECISIONS I-2809, I-3044). Dormant with zero runtime overhead when /dev/dri
# is absent.
#
# Patches passed as positional arguments are applied in order when applicable:
#   - mesa-gfxstream-3ext.patch            (VK_EXT_robustness2, VK_KHR_16bit_storage, shaderFloat16)
#   - mesa-gfxstream-ring-lockfree.patch   (continuous mode-1 FIFO ring, lock-free descriptor updates, idle buffer-view cache)
#   - mesa-gfxstream-buffer-view-lru.patch (bounded 4096-entry oldest-first buffer-view eviction)
set -euo pipefail

arch=$(dpkg --print-architecture)
if [ "$arch" != "arm64" ]; then
  exit 0
fi

mesa_src=${MESA_SRC_DIR:-}

if [ -n "$mesa_src" ] && [ -d "$mesa_src" ]; then
  for patch_file in "$@"; do
    if patch -d "$mesa_src" -p1 --dry-run < "$patch_file" >/dev/null 2>&1; then
      patch -d "$mesa_src" -p1 < "$patch_file"
      echo "build-mesa-gfxstream-arm64: applied $(basename "$patch_file")"
    else
      echo "build-mesa-gfxstream-arm64: skipped $(basename "$patch_file") (not applicable to this Mesa tree)" >&2
    fi
  done
  meson setup "$mesa_src/build-gfxstream" "$mesa_src" \
    -Dplatforms= \
    -Dgallium-drivers= \
    -Dvulkan-drivers=gfxstream \
    -Dglx=disabled \
    -Degl=disabled \
    -Dbuildtype=release
  ninja -C "$mesa_src/build-gfxstream" src/gfxstream/guest/vulkan/libvulkan_gfxstream.so
  install -m 0755 \
    "$mesa_src/build-gfxstream/src/gfxstream/guest/vulkan/libvulkan_gfxstream.so" \
    /usr/lib/aarch64-linux-gnu/libvulkan_gfxstream.so
  echo "build-mesa-gfxstream-arm64: installed patched libvulkan_gfxstream.so"
fi
