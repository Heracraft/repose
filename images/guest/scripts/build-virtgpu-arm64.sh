#!/usr/bin/env bash
# Builds the 16 KiB VRAM-aligned virtio-gpu.ko for Ubuntu arm64 guests
# (DECISIONS I-2809) so 4 KiB Linux guests map Apple Silicon 16 KiB host
# SHM BAR pages cleanly via VZVirtioSharedMemoryRegion.
#
# No-op on amd64. When linux-headers and kernel source are available in the
# image build environment, builds and installs the patched virtio-gpu.ko in
# place and refreshes depmod.
set -euo pipefail

arch=$(dpkg --print-architecture)
if [ "$arch" != "arm64" ]; then
  exit 0
fi

patch_file=$1
kv=$(ls /lib/modules)
kbuild="/lib/modules/$kv/build"
target_dir="/lib/modules/$kv/kernel/drivers/gpu/drm/virtio"

if [ ! -d "$kbuild" ]; then
  echo "build-virtgpu-arm64: skipping (no kernel headers at $kbuild)" >&2
  exit 0
fi

src_tar=$(find /usr/src -maxdepth 2 -name 'linux-source-*.tar.bz2' -o -name 'linux-source-*.tar.xz' | head -n 1 || true)
if [ -z "$src_tar" ]; then
  echo "build-virtgpu-arm64: skipping (no linux-source archive in /usr/src)" >&2
  exit 0
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

tar -C "$work" -xf "$src_tar" --wildcards '*/drivers/gpu/drm/virtio/*'
src_root=$(find "$work" -maxdepth 1 -mindepth 1 -type d | head -n 1)
patch -d "$src_root" -p1 < "$patch_file"

make -C "$kbuild" M="$src_root/drivers/gpu/drm/virtio" modules -j"$(nproc)"
built="$src_root/drivers/gpu/drm/virtio/virtio-gpu.ko"
[ -f "$built" ] || { echo "build-virtgpu-arm64: virtio-gpu.ko was not built" >&2; exit 1; }

if [ -f "$target_dir/virtio-gpu.ko.zst" ]; then
  zstd -q -f "$built" -o "$target_dir/virtio-gpu.ko.zst"
elif [ -f "$target_dir/virtio-gpu.ko.xz" ]; then
  xz -f -c "$built" > "$target_dir/virtio-gpu.ko.xz"
else
  cp "$built" "$target_dir/virtio-gpu.ko"
fi
depmod -a "$kv"
echo "build-virtgpu-arm64: installed 16 KiB aligned virtio-gpu.ko for $kv"
