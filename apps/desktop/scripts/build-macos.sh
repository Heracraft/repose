#!/usr/bin/env bash
# build-macos.sh: builds Repose.app with bundled repose-desktopd, verifies bundle
# layout, framework symlinks, and Mach-O @rpath closure, signs inside-out with
# Hardened Runtime entitlements and notarizes via xcrun notarytool + stapler when
# APPLE_SIGN_IDENTITY is set (or signs inside-out ad-hoc when unset), and produces
# verified Repose-<ver>-macos-<arch>.dmg and Repose-<ver>-macos-<arch>.zip.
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

if command -v hdiutil >/dev/null 2>&1; then
  echo "==> Creating DMG ${DMG_PATH}"
  DMG_STAGE="$(mktemp -d)"
  trap 'rm -rf "${DMG_STAGE}"' EXIT
  copy_bundle "${APP_BUNDLE}" "${DMG_STAGE}/Repose.app"
  node "${CHECK_BUNDLE}" --app "${DMG_STAGE}/Repose.app" --arch "${ARCH_LABEL}" --version "${VERSION}"
  ln -s /Applications "${DMG_STAGE}/Applications"
  hdiutil create -volname "Repose" -srcfolder "${DMG_STAGE}" -ov -format UDZO "${DMG_PATH}"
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
