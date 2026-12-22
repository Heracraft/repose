#!/usr/bin/env bash
# check-linux-tarball.sh: refuses a portable Linux tarball that an installed
# Repose Desktop could not take over the air (DECISIONS I-2630).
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

# default_app.asar was Electron's fallback app. Without it, a tarball that lost
# resources/app starts nothing.
if ! grep -qx 'repose-desktop/resources/app/package.json' <<<"${LISTING}"; then
  echo "check-linux-tarball: ${TARBALL} has no repose-desktop/resources/app/package.json, so Electron has no app to start" >&2
  exit 1
fi
