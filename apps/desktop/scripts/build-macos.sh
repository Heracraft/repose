#!/usr/bin/env bash
# build-macos.sh: builds Repose.app with bundled repose-desktopd, optionally
# signs inside-out with Hardened Runtime entitlements and notarizes via
# xcrun notarytool + stapler when APPLE_SIGN_IDENTITY is set, and produces
# both Repose-<ver>-macos-<arch>.dmg and Repose-<ver>-macos-<arch>.zip.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DESKTOP_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
REPO_ROOT="$(cd "${DESKTOP_DIR}/../.." && pwd)"
OUT_DIR="${DESKTOP_DIR}/out/macos"
APP_BUNDLE="${OUT_DIR}/Repose.app"
CONTENTS="${APP_BUNDLE}/Contents"
ENTITLEMENTS="${DESKTOP_DIR}/packaging/macos/entitlements.plist"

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

echo "==> Building repose-desktopd (Go sidecar, darwin/${GO_ARCH}, version ${VERSION})"
mkdir -p "${DESKTOP_DIR}/dist/bin"
(cd "${REPO_ROOT}" && GOOS=darwin GOARCH="${GO_ARCH}" CGO_ENABLED=0 go build -tags desktopd -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o "${DESKTOP_DIR}/dist/bin/repose-desktopd" ./cmd/repose-desktopd)

echo "==> Building Electron main + preload and apps/web static renderer"
(cd "${DESKTOP_DIR}" && NODE_ENV=production npm run build)

echo "==> Assembling macOS .app layout at ${APP_BUNDLE}"
rm -rf "${APP_BUNDLE}"
mkdir -p "${CONTENTS}/MacOS" "${CONTENTS}/Resources/app" "${CONTENTS}/Resources/bin"

if [[ -d "${DESKTOP_DIR}/node_modules/electron/dist/Electron.app" ]]; then
  cp -a "${DESKTOP_DIR}/node_modules/electron/dist/Electron.app/." "${APP_BUNDLE}/"
  if [[ -f "${CONTENTS}/MacOS/Electron" ]]; then
    mv "${CONTENTS}/MacOS/Electron" "${CONTENTS}/MacOS/Repose"
  fi
fi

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

sign_with_developer_id() {
  local id="$1"
  echo "==> Signing Repose.app inside-out with Developer ID"
  codesign --force --options runtime --timestamp --sign "${id}" \
    "${CONTENTS}/Resources/bin/repose-desktopd"

  if [[ -d "${CONTENTS}/Frameworks" ]]; then
    while IFS= read -r -d '' bin; do
      codesign --force --options runtime --timestamp --entitlements "${ENTITLEMENTS}" --sign "${id}" "${bin}"
    done < <(find "${CONTENTS}/Frameworks" -type f \( -name "*.dylib" -o -name "*.so" -o -name "*.node" \) -print0)

    while IFS= read -r -d '' helper; do
      codesign --force --options runtime --timestamp --entitlements "${ENTITLEMENTS}" --sign "${id}" "${helper}"
    done < <(find "${CONTENTS}/Frameworks" -maxdepth 2 -type d \( -name "*.app" -o -name "*.framework" \) -print0)
  fi

  codesign --force --options runtime --timestamp --entitlements "${ENTITLEMENTS}" --sign "${id}" "${APP_BUNDLE}"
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
    sign_with_developer_id "${APPLE_SIGN_IDENTITY}"
  else
    echo "==> APPLE_SIGN_IDENTITY unset; applying ad-hoc signature"
    codesign --force --deep --sign - "${APP_BUNDLE}"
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
}

echo "==> Creating OTA zip ${ZIP_PATH}"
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
  cp -a "${APP_BUNDLE}" "${DMG_STAGE}/Repose.app"
  ln -s /Applications "${DMG_STAGE}/Applications"
  hdiutil create -volname "Repose" -srcfolder "${DMG_STAGE}" -ov -format UDZO "${DMG_PATH}"

  if [[ -n "${APPLE_SIGN_IDENTITY:-}" ]] && command -v codesign >/dev/null 2>&1; then
    codesign --force --timestamp --sign "${APPLE_SIGN_IDENTITY}" "${DMG_PATH}"
    if command -v xcrun >/dev/null 2>&1 && notarize_artifact "${DMG_PATH}"; then
      xcrun stapler staple "${DMG_PATH}"
    fi
  fi
fi

echo "==> Done: ${APP_BUNDLE}"
ls -lh "${ZIP_PATH}" "${DMG_PATH}" 2>/dev/null || ls -lh "${ZIP_PATH}"
