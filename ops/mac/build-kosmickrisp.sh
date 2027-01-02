#!/usr/bin/env bash
# Build libvulkan_kosmickrisp.dylib (plus companion libSPIRV-Tools.dylib and
# libc++.1.dylib) from pinned upstream Mesa source with Repose's Apple Silicon
# Vulkan-to-Metal platform patch (DECISIONS I-2808, I-3044, I-3052).
#
# Runs on macOS on Apple Silicon. When LLVM 21.1, libclc, SPIRV-Tools,
# LLVMSPIRVLib, meson, and ninja are not already on PATH / PKG_CONFIG_PATH,
# bootstraps an isolated pinned conda-forge LLVM 21.1.8 toolchain + static
# SPIRV-LLVM-Translator inside a temporary working directory (or
# REPOSE_KK_TOOLCHAIN_DIR if set).
#
# Usage:
#   ops/mac/build-kosmickrisp.sh OUT_DIR [MESA_SRC_DIR]
#
# When MESA_SRC_DIR is omitted, fetches and SHA-256 verifies pinned upstream
# Mesa MESA_COMMIT into a temporary directory. Writes ad-hoc codesigned
# libvulkan_kosmickrisp.dylib, libSPIRV-Tools.dylib, and libc++.1.dylib (all
# normalized to @loader_path rpaths with zero non-system absolute references)
# into OUT_DIR.
set -euo pipefail

MESA_COMMIT=40b9935220e9c38880d6528a5e3f8e270a573c95
MESA_URL="https://gitlab.freedesktop.org/mesa/mesa/-/archive/$MESA_COMMIT/mesa-$MESA_COMMIT.tar.gz"
MESA_SHA256=72d226a9b400e79d6ab214ff82e23ebb0037d86fe1234d367ebe1f540a6181b9

MICROMAMBA_VERSION=2.10.0-1
MICROMAMBA_URL="https://github.com/mamba-org/micromamba-releases/releases/download/$MICROMAMBA_VERSION/micromamba-osx-arm64"
MICROMAMBA_SHA256=488515013ecdeb3756bb81439a58d612866abecd0b3f3bbbc69de5e31a04efff

SPIRV_LLVM_COMMIT=4e80512ef8dde658ea6c5db66078b257e193be5d
SPIRV_LLVM_URL="https://github.com/KhronosGroup/SPIRV-LLVM-Translator/archive/$SPIRV_LLVM_COMMIT.tar.gz"
SPIRV_LLVM_SHA256=2a2c17dd4d066e9c4b4ad25dc6fbd5697d536affc6ed840ba97bca6022ab59a1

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

for tool in curl tar shasum git patch /usr/bin/clang /usr/bin/clang++ install_name_tool otool codesign xcrun; do
  command -v "$tool" >/dev/null || { echo "build-kosmickrisp: $tool is not available" >&2; exit 1; }
done

fetch() { # url sha256 dest
  curl -fsSL --retry 5 --retry-all-errors --retry-delay 3 -o "$3" "$1"
  echo "$2  $3" | shasum -a 256 -c - >/dev/null || {
    echo "build-kosmickrisp: $1 does not match pinned sha256 $2" >&2
    exit 1
  }
}

toolchain_ready() {
  command -v meson >/dev/null 2>&1 || return 1
  command -v ninja >/dev/null 2>&1 || return 1
  command -v pkg-config >/dev/null 2>&1 || return 1
  command -v llvm-config >/dev/null 2>&1 || return 1
  case "$(llvm-config --version 2>/dev/null || true)" in
    21.1.*) ;;
    *) return 1 ;;
  esac
  pkg-config --exists SPIRV-Tools LLVMSPIRVLib libclc 2>/dev/null
}

work=$(mktemp -d "${TMPDIR:-/tmp}/repose-kk.XXXXXX")
trap 'rm -rf "$work"' EXIT
ncpu=$(sysctl -n hw.ncpu)

export CC=/usr/bin/clang
export CXX=/usr/bin/clang++
export OBJC=/usr/bin/clang
export SDKROOT="${SDKROOT:-$(xcrun --show-sdk-path)}"

if ! toolchain_ready; then
  tc="${REPOSE_KK_TOOLCHAIN_DIR:-$work/toolchain}"
  conda="$tc/conda"
  mkdir -p "$tc"
  if [ ! -x "$conda/bin/llvm-config" ]; then
    echo "build-kosmickrisp: bootstrapping pinned conda-forge LLVM 21.1.8 toolchain in $tc"
    mm="$tc/micromamba"
    if [ ! -x "$mm" ]; then
      fetch "$MICROMAMBA_URL" "$MICROMAMBA_SHA256" "$mm"
      chmod 0755 "$mm"
    fi
    MAMBA_ROOT_PREFIX="$tc/mamba" "$mm" create -y -q -p "$conda" \
      --override-channels -c conda-forge \
      python=3.12 meson ninja cmake pkg-config mako pyyaml packaging bison flex \
      llvmdev=21.1.8 clangdev=21.1.8 libclc=21.1.8 spirv-tools=2026.5 glslang zstd expat zlib libxml2
  fi
  export PATH="$conda/bin:$PATH"
  export PKG_CONFIG_PATH="$conda/lib/pkgconfig:$conda/share/pkgconfig${PKG_CONFIG_PATH:+:$PKG_CONFIG_PATH}"
  export CMAKE_PREFIX_PATH="$conda${CMAKE_PREFIX_PATH:+:$CMAKE_PREFIX_PATH}"

  if ! pkg-config --exists LLVMSPIRVLib 2>/dev/null; then
    echo "build-kosmickrisp: building static SPIRV-LLVM-Translator ($SPIRV_LLVM_COMMIT)"
    spv_tar="$work/spirv-llvm-translator.tar.gz"
    spv_src="$work/spirv-llvm-translator"
    spv_build="$work/build-llvmspirv"
    fetch "$SPIRV_LLVM_URL" "$SPIRV_LLVM_SHA256" "$spv_tar"
    mkdir -p "$spv_src"
    tar -xzf "$spv_tar" -C "$spv_src" --strip-components=1
    cmake -S "$spv_src" -B "$spv_build" -G Ninja \
      -DCMAKE_BUILD_TYPE=Release \
      -DCMAKE_C_COMPILER=/usr/bin/clang \
      -DCMAKE_CXX_COMPILER=/usr/bin/clang++ \
      -DLLVM_DIR="$conda/lib/cmake/llvm" \
      -DLLVM_SPIRV_INCLUDE_TESTS=OFF \
      -DCMAKE_INSTALL_PREFIX="$conda" \
      -DBUILD_SHARED_LIBS=OFF \
      -DCMAKE_PREFIX_PATH="$conda"
    ninja -C "$spv_build" -j"$ncpu" install
  fi
fi

toolchain_ready || { echo "build-kosmickrisp: LLVM 21.1 / libclc / SPIRV-Tools / LLVMSPIRVLib toolchain is incomplete" >&2; exit 1; }
dep_lib_dir=$(pkg-config --variable=libdir SPIRV-Tools)
[ -d "$dep_lib_dir" ] || { echo "build-kosmickrisp: SPIRV-Tools libdir '$dep_lib_dir' not found" >&2; exit 1; }

if [ -z "$mesa_src" ]; then
  mesa_tar="$work/mesa.tar.gz"
  mesa_src="$work/mesa"
  fetch "$MESA_URL" "$MESA_SHA256" "$mesa_tar"
  mkdir -p "$mesa_src"
  tar -xzf "$mesa_tar" -C "$mesa_src" --strip-components=1
fi

if patch -d "$mesa_src" -p1 --fuzz=0 --dry-run < "$patch_file" >/dev/null 2>&1; then
  patch -d "$mesa_src" -p1 --fuzz=0 < "$patch_file"
else
  echo "build-kosmickrisp: $patch_file does not apply cleanly with --fuzz=0 to $mesa_src (expected Mesa $MESA_COMMIT)" >&2
  exit 1
fi

build_dir="$work/build"

# Include dep_lib_dir in link rpath during build so host build-time tools
# (mesa_clc) locate conda's libSPIRV-Tools.dylib and libc++.1.dylib under SIP.
# All non-@loader_path rpaths are stripped from the installed dylibs below.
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
  -Dc_link_args="-Wl,-rpath,$dep_lib_dir -Wl,-rpath,@loader_path" \
  -Dcpp_link_args="-Wl,-rpath,$dep_lib_dir -Wl,-rpath,@loader_path"

ninja -C "$build_dir" -j"$ncpu" src/kosmickrisp/vulkan/libvulkan_kosmickrisp.dylib

normalize_dylib() { # path id need_loader_path
  local p=$1 id=$2 need_lp=$3
  local base rpath dep has_lp=0
  base=$(basename "$p")
  chmod 0755 "$p"
  install_name_tool -id "@rpath/$base" "$p"
  while IFS= read -r rpath; do
    [ -n "$rpath" ] || continue
    if [ "$rpath" = "@loader_path" ]; then
      has_lp=1
    else
      install_name_tool -delete_rpath "$rpath" "$p"
    fi
  done < <(otool -l "$p" | awk '$1=="cmd" && $2=="LC_RPATH" { f=1; next } f && $1=="path" { print $2; f=0 }')
  if [ "$need_lp" = "1" ] && [ "$has_lp" = "0" ]; then
    install_name_tool -add_rpath "@loader_path" "$p"
  fi
  while IFS= read -r dep; do
    [ -n "$dep" ] || continue
    case "$dep" in
      "$dep_lib_dir"/*)
        install_name_tool -change "$dep" "@rpath/$(basename "$dep")" "$p"
        ;;
    esac
  done < <(otool -L "$p" | tail -n +2 | awk '{ print $1 }')
  codesign --force --sign - --identifier "$id" "$p"
}

verify_dylib() { # path
  local p=$1 dep base rpath
  while IFS= read -r dep; do
    [ -n "$dep" ] || continue
    case "$dep" in
      /usr/lib/*|/System/Library/*) ;;
      @rpath/*|@loader_path/*)
        base=${dep#*/}
        if [ ! -f "$out_dir/$base" ]; then
          echo "build-kosmickrisp: $(basename "$p") links $dep but $out_dir/$base is missing" >&2
          exit 1
        fi
        ;;
      *)
        echo "build-kosmickrisp: $(basename "$p") has non-system absolute dependency $dep" >&2
        exit 1
        ;;
    esac
  done < <(otool -L "$p" | tail -n +2 | awk '{ print $1 }')
  while IFS= read -r rpath; do
    [ -n "$rpath" ] || continue
    if [ "$rpath" != "@loader_path" ]; then
      echo "build-kosmickrisp: $(basename "$p") retains non-@loader_path rpath $rpath" >&2
      exit 1
    fi
  done < <(otool -l "$p" | awk '$1=="cmd" && $2=="LC_RPATH" { f=1; next } f && $1=="path" { print $2; f=0 }')
  codesign --verify --strict "$p"
}

mkdir -p "$out_dir"
cp -L "$build_dir/src/kosmickrisp/vulkan/libvulkan_kosmickrisp.dylib" "$out_dir/libvulkan_kosmickrisp.dylib"
normalize_dylib "$out_dir/libvulkan_kosmickrisp.dylib" "run.repose.libvulkan_kosmickrisp" 1

for companion in libSPIRV-Tools.dylib libc++.1.dylib; do
  if [ -f "$dep_lib_dir/$companion" ]; then
    cp -L "$dep_lib_dir/$companion" "$out_dir/$companion"
    case "$companion" in
      libc++.1.dylib)
        normalize_dylib "$out_dir/$companion" "run.repose.libcxx.1" 0
        ;;
      *)
        normalize_dylib "$out_dir/$companion" "run.repose.${companion%.dylib}" 1
        ;;
    esac
  fi
done

verify_dylib "$out_dir/libvulkan_kosmickrisp.dylib"
for companion in libSPIRV-Tools.dylib libc++.1.dylib; do
  [ -f "$out_dir/$companion" ] && verify_dylib "$out_dir/$companion"
done

for lib in libvulkan_kosmickrisp.dylib libSPIRV-Tools.dylib libc++.1.dylib; do
  if [ -f "$out_dir/$lib" ]; then
    sum=$(shasum -a 256 "$out_dir/$lib" | awk '{ print $1 }')
    echo "build-kosmickrisp: $lib sha256=$sum mesa=$MESA_COMMIT"
  fi
done
