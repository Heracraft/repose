#!/bin/sh
# Builds repose-vm on a Mac (Xcode command line tools: swiftc, codesign) and
# signs it ad hoc with the virtualization entitlement, without which VZ
# refuses to make a VM. Usage: build.sh [OUT] (default ./repose-vm).
# REPOSE_VM_PREFIX_MAP=OLD=NEW maps the source path out of the binary, so
# the release bundle does not depend on where the checkout is
# (ops/mac/build-bundle.sh).
set -eu
here=$(cd "$(dirname "$0")" && pwd)
out=${1:-./repose-vm}
map=""
if [ -n "${REPOSE_VM_PREFIX_MAP:-}" ]; then
  map="-file-prefix-map $REPOSE_VM_PREFIX_MAP"
fi
sdk_ver=$(xcrun --show-sdk-version 2>/dev/null || echo "0")
sdk_major=${sdk_ver%%.*}
gpu_flags=""
sources="$here/main.swift $here/ReposeScanout.swift"
frameworks="-framework VideoToolbox -framework CoreMedia -framework CoreVideo -framework Metal -framework IOSurface"
if [ "${sdk_major:-0}" -ge 27 ] 2>/dev/null; then
  gpu_flags="-D HAS_VZ_CUSTOM_VIRTIO_DEVICE"
  sources="$here/main.swift $here/GfxstreamBridge.swift $here/VirtioGPUDevice.swift $here/ReposeScanout.swift"
fi
# shellcheck disable=SC2086 # map, gpu_flags, frameworks and sources are word-split intentionally
swiftc -O -swift-version 5 -target arm64-apple-macos14 $gpu_flags $frameworks $map -o "$out" $sources
codesign --force --sign - --identifier run.repose.repose-vm --entitlements "$here/entitlements.plist" "$out"
