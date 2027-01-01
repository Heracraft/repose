#!/usr/bin/env bash
# build-macos.sh: builds Repose.app with bundled repose-desktopd, verifies bundle
# layout, framework symlinks, and Mach-O @rpath closure, signs inside-out with
# Hardened Runtime entitlements and notarizes via xcrun notarytool + stapler when
# APPLE_SIGN_IDENTITY is set (or signs inside-out ad-hoc when unset), and produces
# verified Repose-<ver>-macos-<arch>.dmg and Repose-<ver>-macos-<arch>.zip. The
# DMG opens as a laid-out Finder window when Finder can be scripted on the build
# machine, and as a plain one when it cannot.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DESKTOP_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
REPO_ROOT="$(cd "${DESKTOP_DIR}/../.." && pwd)"
OUT_DIR="${DESKTOP_DIR}/out/macos"
APP_BUNDLE="${OUT_DIR}/Repose.app"
CONTENTS="${APP_BUNDLE}/Contents"
ENTITLEMENTS="${DESKTOP_DIR}/packaging/macos/entitlements.plist"
ELECTRON_APP="${DESKTOP_DIR}/node_modules/electron/dist/Electron.app"
CHECK_BUNDLE="${SCRIPT_DIR}/check-macos-bundle.mjs"

PKG_VERSION="$(node -p "require('${DESKTOP_DIR}/package.json').version")"
VERSION="${REPOSE_DESKTOP_VERSION:-${PKG_VERSION}}"
VERSION="${VERSION#v}"

RAW_ARCH="${REPOSE_DESKTOP_ARCH:-$(uname -m)}"
case "${RAW_ARCH}" in
  arm64|aarch64)
    ARCH_LABEL="arm64"
    GO_ARCH="arm64"
    ;;
  x86_64|amd64|x64)
    ARCH_LABEL="x64"
    GO_ARCH="amd64"
    ;;
  *)
    echo "build-macos: unsupported architecture ${RAW_ARCH}" >&2
    exit 1
    ;;
esac

# Fail fast before compiling if the macOS Electron.app runtime is missing or damaged.
if [[ ! -d "${ELECTRON_APP}" || ! -f "${ELECTRON_APP}/Contents/MacOS/Electron" ]]; then
  echo "build-macos: missing macOS Electron runtime at ${ELECTRON_APP}" >&2
  echo "Run 'npm --prefix apps/desktop ci' on macOS before building Repose.app." >&2
  exit 1
fi
if [[ ! -L "${ELECTRON_APP}/Contents/Frameworks/Electron Framework.framework/Electron Framework" \
   || ! -f "${ELECTRON_APP}/Contents/Frameworks/Electron Framework.framework/Electron Framework" ]]; then
  echo "build-macos: Electron Framework symlink is missing or broken inside ${ELECTRON_APP}" >&2
  echo "Reinstall Electron with 'rm -rf apps/desktop/node_modules/electron && npm --prefix apps/desktop ci'." >&2
  exit 1
fi

copy_bundle() {
  local src="$1"
  local dst="$2"
  rm -rf "${dst}"
  if command -v ditto >/dev/null 2>&1; then
    ditto "${src}" "${dst}"
  else
    cp -a "${src}" "${dst}"
  fi
}

echo "==> Building repose-desktopd (Go sidecar, darwin/${GO_ARCH}, version ${VERSION})"
mkdir -p "${DESKTOP_DIR}/dist/bin"
(cd "${REPO_ROOT}" && GOOS=darwin GOARCH="${GO_ARCH}" CGO_ENABLED=0 go build -tags desktopd -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o "${DESKTOP_DIR}/dist/bin/repose-desktopd" ./cmd/repose-desktopd)

echo "==> Building Electron main + preload and apps/web static renderer"
(cd "${DESKTOP_DIR}" && NODE_ENV=production npm run build)

echo "==> Assembling macOS .app layout at ${APP_BUNDLE}"
mkdir -p "${OUT_DIR}"
# Clone Electron.app onto a clean destination with ditto before creating Resources/app
# and Resources/bin so macOS framework symlinks and bundle metadata stay intact.
copy_bundle "${ELECTRON_APP}" "${APP_BUNDLE}"
mv "${CONTENTS}/MacOS/Electron" "${CONTENTS}/MacOS/Repose"
rm -f "${CONTENTS}/Resources/default_app.asar" "${CONTENTS}/Resources/electron.icns"
mkdir -p "${CONTENTS}/Resources/app" "${CONTENTS}/Resources/bin"

cp -a "${DESKTOP_DIR}/package.json" "${CONTENTS}/Resources/app/"
if [[ "${VERSION}" != "${PKG_VERSION}" ]]; then
  node -e '
    const fs = require("node:fs");
    const p = process.argv[1];
    const pkg = JSON.parse(fs.readFileSync(p, "utf8"));
    pkg.version = process.argv[2];
    fs.writeFileSync(p, JSON.stringify(pkg, null, "\t") + "\n");
  ' "${CONTENTS}/Resources/app/package.json" "${VERSION}"
fi
cp -a "${DESKTOP_DIR}/dist" "${CONTENTS}/Resources/app/"
cp -a "${DESKTOP_DIR}/assets" "${CONTENTS}/Resources/app/"
if [[ -f "${DESKTOP_DIR}/assets/icon.icns" ]]; then
  cp -a "${DESKTOP_DIR}/assets/icon.icns" "${CONTENTS}/Resources/icon.icns"
fi
cp -a "${DESKTOP_DIR}/dist/bin/repose-desktopd" "${CONTENTS}/Resources/bin/repose-desktopd"
rm -rf "${CONTENTS}/Resources/app/dist/bin"
chmod +x "${CONTENTS}/Resources/bin/repose-desktopd"

cat > "${CONTENTS}/Info.plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleName</key>
  <string>Repose</string>
  <key>CFBundleDisplayName</key>
  <string>Repose</string>
  <key>CFBundleIconFile</key>
  <string>icon.icns</string>
  <key>CFBundleIdentifier</key>
  <string>run.repose.desktop</string>
  <key>CFBundleVersion</key>
  <string>${VERSION}</string>
  <key>CFBundleShortVersionString</key>
  <string>${VERSION}</string>
  <key>CFBundleExecutable</key>
  <string>Repose</string>
  <key>CFBundlePackageType</key>
  <string>APPL</string>
  <key>LSMinimumSystemVersion</key>
  <string>13.0</string>
  <key>NSHighResolutionCapable</key>
  <true/>
  <key>CFBundleURLTypes</key>
  <array>
    <dict>
      <key>CFBundleURLName</key>
      <string>Repose Deep Link</string>
      <key>CFBundleURLSchemes</key>
      <array>
        <string>repose</string>
      </array>
    </dict>
  </array>
</dict>
</plist>
EOF

echo "==> Verifying assembled Repose.app layout, symlinks, and Mach-O @rpath closure"
node "${CHECK_BUNDLE}" --app "${APP_BUNDLE}" --arch "${ARCH_LABEL}" --version "${VERSION}"

# Clear quarantine, FinderInfo, and provenance xattrs so codesign never fails on detritus.
if command -v xattr >/dev/null 2>&1; then
  xattr -cr "${APP_BUNDLE}"
fi

sign_bundle_inside_out() {
  local id="$1"
  local hardened="$2"
  local base_flags=(--force --sign "${id}")
  if [[ "${hardened}" == "1" ]]; then
    base_flags+=(--options runtime --timestamp)
  fi

  # 1. Bundled Go sidecar (no JIT entitlements).
  codesign "${base_flags[@]}" "${CONTENTS}/Resources/bin/repose-desktopd"

  if [[ -d "${CONTENTS}/Frameworks" ]]; then
    # 2. Native libraries inside Frameworks.
    while IFS= read -r bin; do
      [[ -n "${bin}" ]] || continue
      codesign "${base_flags[@]}" "${bin}"
    done < <(find "${CONTENTS}/Frameworks" -type f \( -name "*.dylib" -o -name "*.so" -o -name "*.node" \) | LC_ALL=C sort)

    # 3. Extensionless Mach-O helper binaries nested inside frameworks (required for notarization).
    while IFS= read -r nested_exec; do
      [[ -n "${nested_exec}" ]] || continue
      codesign "${base_flags[@]}" "${nested_exec}"
    done < <(find "${CONTENTS}/Frameworks" -type f -perm -111 \( -path "*/Versions/*/Helpers/*" -o -name "ShipIt" \) | LC_ALL=C sort)

    # 4. Framework bundles before helper apps that link against them.
    while IFS= read -r fw; do
      [[ -n "${fw}" ]] || continue
      codesign "${base_flags[@]}" "${fw}"
    done < <(find "${CONTENTS}/Frameworks" -maxdepth 1 -type d -name "*.framework" | LC_ALL=C sort)

    # 5. Electron Helper .app bundles with JIT/library-validation entitlements when hardened.
    while IFS= read -r helper; do
      [[ -n "${helper}" ]] || continue
      if [[ "${hardened}" == "1" ]]; then
        codesign "${base_flags[@]}" --entitlements "${ENTITLEMENTS}" "${helper}"
      else
        codesign "${base_flags[@]}" "${helper}"
      fi
    done < <(find "${CONTENTS}/Frameworks" -maxdepth 1 -type d -name "*.app" | LC_ALL=C sort)
  fi

  # 6. Outer Repose.app bundle.
  if [[ "${hardened}" == "1" ]]; then
    codesign "${base_flags[@]}" --entitlements "${ENTITLEMENTS}" "${APP_BUNDLE}"
  else
    codesign "${base_flags[@]}" "${APP_BUNDLE}"
  fi

  codesign --verify --deep --strict --verbose=2 "${APP_BUNDLE}"
}

notarize_artifact() {
  local artifact="$1"
  if [[ -n "${APPLE_NOTARY_KEY_PATH:-}" && -n "${APPLE_NOTARY_KEY_ID:-}" && -n "${APPLE_NOTARY_ISSUER_ID:-}" ]]; then
    xcrun notarytool submit "${artifact}" \
      --key "${APPLE_NOTARY_KEY_PATH}" \
      --key-id "${APPLE_NOTARY_KEY_ID}" \
      --issuer "${APPLE_NOTARY_ISSUER_ID}" \
      --wait
    return 0
  elif [[ -n "${APPLE_ID:-}" && -n "${APPLE_TEAM_ID:-}" && -n "${APPLE_APP_SPECIFIC_PASSWORD:-}" ]]; then
    xcrun notarytool submit "${artifact}" \
      --apple-id "${APPLE_ID}" \
      --team-id "${APPLE_TEAM_ID}" \
      --password "${APPLE_APP_SPECIFIC_PASSWORD}" \
      --wait
    return 0
  fi
  return 1
}

if command -v codesign >/dev/null 2>&1; then
  if [[ -n "${APPLE_SIGN_IDENTITY:-}" ]]; then
    echo "==> Signing Repose.app inside-out with Developer ID"
    sign_bundle_inside_out "${APPLE_SIGN_IDENTITY}" 1
  else
    echo "==> APPLE_SIGN_IDENTITY unset; applying inside-out ad-hoc signature"
    sign_bundle_inside_out "-" 0
  fi
fi

ZIP_PATH="${OUT_DIR}/Repose-${VERSION}-macos-${ARCH_LABEL}.zip"
DMG_PATH="${OUT_DIR}/Repose-${VERSION}-macos-${ARCH_LABEL}.dmg"
rm -f "${ZIP_PATH}" "${DMG_PATH}"

create_zip() {
  rm -f "${ZIP_PATH}"
  if command -v ditto >/dev/null 2>&1; then
    ditto -c -k --sequesterRsrc --keepParent "${APP_BUNDLE}" "${ZIP_PATH}"
  else
    (cd "${OUT_DIR}" && zip -qry "${ZIP_PATH}" "Repose.app")
  fi
  node "${CHECK_BUNDLE}" --zip "${ZIP_PATH}" --arch "${ARCH_LABEL}" --version "${VERSION}"
}

echo "==> Creating and verifying OTA zip ${ZIP_PATH}"
create_zip

if [[ -n "${APPLE_SIGN_IDENTITY:-}" ]] && command -v xcrun >/dev/null 2>&1; then
  if notarize_artifact "${ZIP_PATH}"; then
    echo "==> Stapling notarization ticket to Repose.app and rebuilding OTA zip"
    xcrun stapler staple "${APP_BUNDLE}"
    create_zip
  fi
fi

# The disk image's Finder window: 540 by 360 points, Repose.app on the left, the
# Applications link on the right, 96 point icons, over assets/dmg/dmg-bg (drawn by
# scripts/gen-dmg-bg.mjs, which holds the same numbers). Finder writes the layout
# into the volume's .DS_Store, so it is set on a mounted read-write image that is
# then compressed.
DMG_BG_DIR="${DESKTOP_DIR}/assets/dmg"
DMG_WINDOW_W=540
DMG_WINDOW_H=360
DMG_TITLEBAR_H=28
DMG_STYLE_TIMEOUT_S="${REPOSE_DMG_STYLE_TIMEOUT_S:-90}"

# Lays the window out through Finder. Finder needs a login session and permission
# to be scripted; a build machine may have neither, and the request can then wait
# for a prompt nobody answers. The call is bounded, and a failure is the caller's
# to report: the image is valid either way.
style_dmg_window() {
  local volume_name="$1"
  local background_name="$2"
  command -v osascript >/dev/null 2>&1 || return 1

  osascript - "${volume_name}" "${background_name}" \
    "${DMG_WINDOW_W}" "$((DMG_WINDOW_H + DMG_TITLEBAR_H))" <<'APPLESCRIPT' &
on run argv
  set volumeName to item 1 of argv
  set backgroundName to item 2 of argv
  set windowWidth to (item 3 of argv) as integer
  set windowHeight to (item 4 of argv) as integer
  tell application "Finder"
    tell disk volumeName
      open
      set current view of container window to icon view
      set toolbar visible of container window to false
      set statusbar visible of container window to false
      set the bounds of container window to {200, 120, 200 + windowWidth, 120 + windowHeight}
      set viewOptions to the icon view options of container window
      set arrangement of viewOptions to not arranged
      set icon size of viewOptions to 96
      set text size of viewOptions to 12
      set label position of viewOptions to bottom
      set background picture of viewOptions to file (".background:" & backgroundName)
      set position of item "Repose.app" of container window to {150, 170}
      set position of item "Applications" of container window to {390, 170}
      close
      open
      update without registering applications
      delay 2
      close
    end tell
  end tell
end run
APPLESCRIPT
  local script_pid=$!
  local waited=0
  while kill -0 "${script_pid}" 2>/dev/null; do
    if (( waited >= DMG_STYLE_TIMEOUT_S )); then
      kill "${script_pid}" 2>/dev/null || true
      wait "${script_pid}" 2>/dev/null || true
      return 1
    fi
    sleep 1
    waited=$((waited + 1))
  done
  wait "${script_pid}"
}

detach_dmg() {
  local device="$1"
  for _ in 1 2 3; do
    if hdiutil detach "${device}" >/dev/null 2>&1; then
      return 0
    fi
    sleep 2
  done
  hdiutil detach "${device}" -force >/dev/null
}

if command -v hdiutil >/dev/null 2>&1; then
  echo "==> Creating DMG ${DMG_PATH}"
  DMG_STAGE="$(mktemp -d)"
  DMG_RW="$(mktemp -u "${TMPDIR:-/tmp}/repose-dmg-XXXXXX").dmg"
  trap 'rm -rf "${DMG_STAGE}" "${DMG_RW}"' EXIT
  copy_bundle "${APP_BUNDLE}" "${DMG_STAGE}/Repose.app"
  node "${CHECK_BUNDLE}" --app "${DMG_STAGE}/Repose.app" --arch "${ARCH_LABEL}" --version "${VERSION}"
  ln -s /Applications "${DMG_STAGE}/Applications"

  # The picture rides in a hidden folder. One TIFF holds the 1x and 2x drawings, so
  # the window is sharp on a Retina display; without tiffutil the 1x PNG stands in.
  DMG_BG_NAME=""
  if [[ -f "${DMG_BG_DIR}/dmg-bg.png" ]]; then
    mkdir -p "${DMG_STAGE}/.background"
    if command -v tiffutil >/dev/null 2>&1 && [[ -f "${DMG_BG_DIR}/dmg-bg@2x.png" ]] \
      && tiffutil -cathidpicheck "${DMG_BG_DIR}/dmg-bg.png" "${DMG_BG_DIR}/dmg-bg@2x.png" \
        -out "${DMG_STAGE}/.background/dmg-bg.tiff" >/dev/null 2>&1; then
      DMG_BG_NAME="dmg-bg.tiff"
    else
      rm -f "${DMG_STAGE}/.background/dmg-bg.tiff"
      cp "${DMG_BG_DIR}/dmg-bg.png" "${DMG_STAGE}/.background/dmg-bg.png"
      DMG_BG_NAME="dmg-bg.png"
    fi
  fi

  # Room for Finder's .DS_Store on top of the bundle.
  DMG_SIZE_MB=$(( $(du -sm "${DMG_STAGE}" | awk '{print $1}') + 48 ))
  hdiutil create -volname "Repose" -srcfolder "${DMG_STAGE}" -ov -fs HFS+ \
    -format UDRW -size "${DMG_SIZE_MB}m" "${DMG_RW}"

  DMG_STYLED=0
  DMG_ATTACH="$(hdiutil attach -readwrite -noverify -noautoopen "${DMG_RW}" 2>/dev/null)" || DMG_ATTACH=""
  DMG_DEVICE="$(printf '%s\n' "${DMG_ATTACH}" | awk '/^\/dev\// {print $1; exit}')"
  DMG_MOUNT="$(printf '%s\n' "${DMG_ATTACH}" | sed -n 's|^.*\(/Volumes/.*\)$|\1|p' | tail -n 1)"
  if [[ -n "${DMG_DEVICE}" && -n "${DMG_MOUNT}" && -d "${DMG_MOUNT}" ]]; then
    if [[ -n "${DMG_BG_NAME}" ]] && style_dmg_window "$(basename "${DMG_MOUNT}")" "${DMG_BG_NAME}"; then
      # Finder writes .DS_Store a moment after it closes the window.
      for _ in 1 2 3 4 5 6 7 8 9 10; do
        if [[ -s "${DMG_MOUNT}/.DS_Store" ]]; then
          DMG_STYLED=1
          break
        fi
        sleep 1
      done
    fi
    if command -v SetFile >/dev/null 2>&1 && [[ -d "${DMG_MOUNT}/.background" ]]; then
      SetFile -a V "${DMG_MOUNT}/.background" || true
    fi
    rm -rf "${DMG_MOUNT}/.fseventsd" "${DMG_MOUNT}/.Trashes" 2>/dev/null || true
    sync
    detach_dmg "${DMG_DEVICE}"
  else
    echo "build-macos: warning: could not mount the read-write disk image to lay out its window" >&2
    if [[ -n "${DMG_DEVICE}" ]]; then
      detach_dmg "${DMG_DEVICE}" || true
    fi
  fi
  if [[ "${DMG_STYLED}" == "1" ]]; then
    echo "==> Laid out the disk image's Finder window (${DMG_BG_NAME})"
  else
    echo "build-macos: warning: Finder did not lay out the disk image's window (no login session, or no permission to script Finder within ${DMG_STYLE_TIMEOUT_S}s). The DMG is valid and opens as a plain window." >&2
  fi

  hdiutil convert "${DMG_RW}" -ov -format UDZO -imagekey zlib-level=9 -o "${DMG_PATH}"
  rm -f "${DMG_RW}"
  hdiutil verify "${DMG_PATH}"

  if [[ -n "${APPLE_SIGN_IDENTITY:-}" ]] && command -v codesign >/dev/null 2>&1; then
    codesign --force --timestamp --sign "${APPLE_SIGN_IDENTITY}" "${DMG_PATH}"
    if command -v xcrun >/dev/null 2>&1 && notarize_artifact "${DMG_PATH}"; then
      xcrun stapler staple "${DMG_PATH}"
    fi
  fi
fi

echo "==> Done: ${APP_BUNDLE}"
ls -lh "${ZIP_PATH}" "${DMG_PATH}" 2>/dev/null || ls -lh "${ZIP_PATH}"
