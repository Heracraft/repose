#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DESKTOP_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
REPO_ROOT="$(cd "${DESKTOP_DIR}/../.." && pwd)"
OUT_DIR="${DESKTOP_DIR}/out/linux"
STAGE_DIR="${OUT_DIR}/repose-desktop"
PKG_VERSION="$(node -p "require('${DESKTOP_DIR}/package.json').version")"
VERSION="${REPOSE_DESKTOP_VERSION:-${PKG_VERSION}}"
VERSION="${VERSION#v}"

echo "==> Building repose-desktopd (Go sidecar, version ${VERSION})"
mkdir -p "${DESKTOP_DIR}/dist/bin"
(cd "${REPO_ROOT}" && CGO_ENABLED=0 go build -tags desktopd -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o "${DESKTOP_DIR}/dist/bin/repose-desktopd" ./cmd/repose-desktopd)

echo "==> Building Electron main + preload and apps/web static renderer"
(cd "${DESKTOP_DIR}" && NODE_ENV=production npm run build)

echo "==> Staging portable Linux bundle at ${STAGE_DIR}"
ELECTRON_DIST="${DESKTOP_DIR}/node_modules/electron/dist"
if [ ! -f "${ELECTRON_DIST}/electron" ] || [ ! -f "${ELECTRON_DIST}/libffmpeg.so" ]; then
  echo "build-linux: missing Linux Electron runtime in ${ELECTRON_DIST}" >&2
  echo "Run 'npm --prefix apps/desktop ci' on Linux before building the Linux bundle." >&2
  exit 1
fi
rm -rf "${STAGE_DIR}"
mkdir -p "${STAGE_DIR}/resources/app" "${STAGE_DIR}/resources/bin"

cp -a "${ELECTRON_DIST}/." "${STAGE_DIR}/"
mv "${STAGE_DIR}/electron" "${STAGE_DIR}/repose-desktop-bin"
# default_app.asar is the app Electron starts when it finds none. This bundle
# ships resources/app, so nothing reads it, and an installed 0.1.4 or 0.1.5
# cannot unpack an update that holds a ".asar" path (check-linux-tarball.sh).
rm -f "${STAGE_DIR}/resources/default_app.asar"

cp -a "${DESKTOP_DIR}/package.json" "${STAGE_DIR}/resources/app/"
if [ "${VERSION}" != "${PKG_VERSION}" ]; then
  node -e '
    const fs = require("node:fs");
    const p = process.argv[1];
    const pkg = JSON.parse(fs.readFileSync(p, "utf8"));
    pkg.version = process.argv[2];
    fs.writeFileSync(p, JSON.stringify(pkg, null, "\t") + "\n");
  ' "${STAGE_DIR}/resources/app/package.json" "${VERSION}"
fi
cp -a "${DESKTOP_DIR}/dist" "${STAGE_DIR}/resources/app/"
cp -a "${DESKTOP_DIR}/assets" "${STAGE_DIR}/resources/app/"
cp -a "${DESKTOP_DIR}/dist/bin/repose-desktopd" "${STAGE_DIR}/resources/bin/repose-desktopd"
rm -rf "${STAGE_DIR}/resources/app/dist/bin"
cp -a "${DESKTOP_DIR}/packaging/linux/repose-desktop.desktop" "${STAGE_DIR}/repose-desktop.desktop"

cat > "${STAGE_DIR}/repose-desktop" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
export REPOSE_DESKTOPD_BIN="${HERE}/resources/bin/repose-desktopd"
export GDK_GL="${GDK_GL:-disable}"

user_ozone=0
user_gpu_compositing=0
for arg in "$@"; do
  case "$arg" in
    --ozone-platform|--ozone-platform=*|--ozone-platform-hint|--ozone-platform-hint=*)
      user_ozone=1
      ;;
    --enable-gpu-compositing|--disable-gpu-compositing)
      user_gpu_compositing=1
      ;;
  esac
done

is_hybrid_intel_nvidia() {
  local has_intel_gpu=0
  local has_nvidia_gpu=0
  local dev cls ven
  if [ -d /sys/module/nvidia_drm ]; then
    has_nvidia_gpu=1
  fi
  for dev in /sys/bus/pci/devices/*; do
    [ -r "$dev/class" ] && [ -r "$dev/vendor" ] || continue
    read -r cls < "$dev/class" || continue
    case "$cls" in
      0x03*|0X03*)
        read -r ven < "$dev/vendor" || continue
        case "$ven" in
          0x8086|0X8086) has_intel_gpu=1 ;;
          0x10de|0x10DE|0X10de|0X10DE) has_nvidia_gpu=1 ;;
        esac
        ;;
    esac
    if [ "$has_intel_gpu" -eq 1 ] && [ "$has_nvidia_gpu" -eq 1 ]; then
      return 0
    fi
  done
  return 1
}

extra_flags=()
if [ "$user_ozone" -eq 0 ]; then
  gpu_mode="${REPOSE_DESKTOP_GPU:-auto}"
  gpu_mode="${gpu_mode,,}"
  saved_fallback=""
  prefs_file="${XDG_CONFIG_HOME:-$HOME/.config}/repose-desktop/runtime-prefs.json"
  if [ -r "$prefs_file" ]; then
    pref_content=""
    IFS= read -r -d '' pref_content < "$prefs_file" || true
    case "$pref_content" in
      *'"gpuFallback":"x11"'*|*'"gpuFallback": "x11"'*) saved_fallback="x11" ;;
      *'"gpuFallback":"software"'*|*'"gpuFallback": "software"'*) saved_fallback="software" ;;
    esac
  fi

  case "$gpu_mode" in
    x11)
      extra_flags+=(--ozone-platform=x11)
      ;;
    wayland)
      extra_flags+=(--ozone-platform=wayland)
      ;;
    software)
      if [ -n "${WAYLAND_DISPLAY:-}" ]; then
        extra_flags+=(--ozone-platform=wayland --disable-gpu)
      else
        extra_flags+=(--ozone-platform=x11 --disable-gpu)
      fi
      ;;
    *)
      if [ "$saved_fallback" = "x11" ] && [ -n "${DISPLAY:-}" ]; then
        extra_flags+=(--ozone-platform=x11)
        if [ "$user_gpu_compositing" -eq 0 ] && is_hybrid_intel_nvidia; then
          extra_flags+=(--disable-gpu-compositing)
        fi
      elif [ "$saved_fallback" = "software" ] || [ "$saved_fallback" = "x11" ]; then
        if [ -n "${WAYLAND_DISPLAY:-}" ]; then
          extra_flags+=(--ozone-platform=wayland --disable-gpu)
        else
          extra_flags+=(--ozone-platform=x11 --disable-gpu)
        fi
      elif [ -n "${WAYLAND_DISPLAY:-}" ]; then
        if is_hybrid_intel_nvidia; then
          if [ -n "${DISPLAY:-}" ]; then
            extra_flags+=(--ozone-platform=x11)
            if [ "$user_gpu_compositing" -eq 0 ]; then
              extra_flags+=(--disable-gpu-compositing)
            fi
          else
            extra_flags+=(--ozone-platform=wayland --disable-gpu)
          fi
        else
          extra_flags+=(--ozone-platform=wayland)
        fi
      else
        extra_flags+=(--ozone-platform=x11)
      fi
      ;;
  esac
  export REPOSE_DESKTOP_WRAPPER_OZONE=1
fi

exec "${HERE}/repose-desktop-bin" "${extra_flags[@]}" --password-store=basic --no-proxy-server "$@"
EOF
chmod +x "${STAGE_DIR}/repose-desktop"

TARBALL="${OUT_DIR}/repose-desktop-linux-$(uname -m).tar.gz"
tar -C "${OUT_DIR}" -czf "${TARBALL}" repose-desktop
"${SCRIPT_DIR}/check-linux-tarball.sh" "${TARBALL}"
echo "==> Done: ${TARBALL}"
