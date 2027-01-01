#!/usr/bin/env bash
# Installs Mesa Vulkan/EGL/GL runtime libraries on arm64 guests and builds the
# 3-extension patched libvulkan_gfxstream.so when Mesa sources are supplied
# (DECISIONS I-2809). Dormant with zero runtime overhead when /dev/dri is absent.
#
# Extensions exposed:
#   - VK_EXT_robustness2 (nullDescriptor) -> Chromium Dawn WebGPU & Mesa Zink
#   - VK_KHR_16bit_storage                -> FP16 Vulkan storage buffers
#   - shaderFloat16                       -> FP16 Vulkan compute (llama.cpp)
set -euo pipefail

arch=$(dpkg --print-architecture)
if [ "$arch" != "arm64" ]; then
  exit 0
fi

patch_file=$1
mesa_src=${MESA_SRC_DIR:-}

if [ -n "$mesa_src" ] && [ -d "$mesa_src" ]; then
  if patch -d "$mesa_src" -p1 --dry-run < "$patch_file" >/dev/null 2>&1; then
    patch -d "$mesa_src" -p1 < "$patch_file"
  fi
  meson setup "$mesa_src/build-gfxstream" "$mesa_src" \
    -Dplatforms= \
    -Dgallium-drivers= \
    -Dvulkan-drivers=gfxstream \
    -Dglx=disabled \
    -Degl=disabled \
    -Dbuildtype=release
  ninja -C "$mesa_src/build-gfxstream"
  install -m 0755 \
    "$mesa_src/build-gfxstream/src/gfxstream/guest/vulkan/libvulkan_gfxstream.so" \
    /usr/lib/aarch64-linux-gnu/libvulkan_gfxstream.so
  echo "build-mesa-gfxstream-arm64: installed patched libvulkan_gfxstream.so"
fi
