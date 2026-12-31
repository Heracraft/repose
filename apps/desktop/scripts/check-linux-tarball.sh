#!/usr/bin/env bash
# check-linux-tarball.sh: refuses a portable Linux tarball that an installed
# Repose Desktop could not take over the air (DECISIONS I-2630) or that is
# missing critical Electron/sidecar/renderer runtime files (DECISIONS I-2772).
#
# Usage: check-linux-tarball.sh <repose-desktop-linux-ARCH.tar.gz>
set -euo pipefail

TARBALL="${1:?usage: check-linux-tarball.sh <tarball>}"
LISTING="$(tar -tzf "${TARBALL}")"

# Electron's fs tests the whole path against /\.asar/i, so this does too.
ASAR_PATHS="$(grep -i '\.asar' <<<"${LISTING}" || true)"
if [ -n "${ASAR_PATHS}" ]; then
  {
    echo "check-linux-tarball: ${TARBALL} holds a path with \".asar\" in it:"
    sed 's/^/  /' <<<"${ASAR_PATHS}"
    echo "Repose Desktop 0.1.4 and 0.1.5 unpack an update through Electron's fs, which reads"
    echo "any path with \".asar\" in it as an archive and fails the write. No install of those"
    echo "versions could update to this build. Ship the app as the directory resources/app"
    echo "and leave Electron's default_app.asar out."
  } >&2
  exit 1
fi

REQUIRED_ENTRIES=(
  "repose-desktop/repose-desktop"
  "repose-desktop/repose-desktop-bin"
  "repose-desktop/libffmpeg.so"
  "repose-desktop/icudtl.dat"
  "repose-desktop/resources.pak"
  "repose-desktop/resources/app/package.json"
  "repose-desktop/resources/app/dist/main/index.js"
  "repose-desktop/resources/app/dist/preload/index.js"
  "repose-desktop/resources/app/dist/renderer/index.html"
  "repose-desktop/resources/bin/repose-desktopd"
)

MISSING=()
for entry in "${REQUIRED_ENTRIES[@]}"; do
  if ! grep -qxF "${entry}" <<<"${LISTING}"; then
    MISSING+=("${entry}")
  fi
done

if [ "${#MISSING[@]}" -gt 0 ]; then
  {
    echo "check-linux-tarball: ${TARBALL} is missing required runtime files:"
    for entry in "${MISSING[@]}"; do
      echo "  - ${entry}"
    done
  } >&2
  exit 1
fi
