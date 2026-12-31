#!/usr/bin/env bash
# build-linux-packages.sh: builds the portable Linux bundle via build-linux.sh
# and emits .deb and .rpm packages via nfpm when nfpm is installed.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DESKTOP_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
OUT_DIR="${DESKTOP_DIR}/out/linux"
NFPM_DIR="${DESKTOP_DIR}/packaging/nfpm"

PKG_VERSION="$(node -p "require('${DESKTOP_DIR}/package.json').version")"
VERSION="${REPOSE_DESKTOP_VERSION:-${PKG_VERSION}}"
VERSION="${VERSION#v}"

REPOSE_DESKTOP_VERSION="${VERSION}" "${SCRIPT_DIR}/build-linux.sh"

case "$(uname -m)" in
  x86_64|amd64)
    NFPM_ARCH="amd64"
    DEB_ARCH="amd64"
    RPM_ARCH="x86_64"
    ;;
  aarch64|arm64)
    NFPM_ARCH="arm64"
    DEB_ARCH="arm64"
    RPM_ARCH="aarch64"
    ;;
  *)
    echo "build-linux-packages: unsupported architecture $(uname -m)" >&2
    exit 1
    ;;
esac

if ! command -v nfpm >/dev/null 2>&1; then
  echo "==> nfpm not found on PATH; skipping .deb and .rpm generation (portable tarball built in ${OUT_DIR})"
  exit 0
fi

DEB_OUT="${OUT_DIR}/repose-desktop_${VERSION}_${DEB_ARCH}.deb"
RPM_OUT="${OUT_DIR}/repose-desktop-${VERSION}-1.${RPM_ARCH}.rpm"

echo "==> Packaging ${DEB_OUT}"
(cd "${NFPM_DIR}" && REPOSE_DESKTOP_VERSION="${VERSION}" NFPM_ARCH="${NFPM_ARCH}" nfpm package --config nfpm.yaml --packager deb --target "${DEB_OUT}")

echo "==> Packaging ${RPM_OUT}"
(cd "${NFPM_DIR}" && REPOSE_DESKTOP_VERSION="${VERSION}" NFPM_ARCH="${NFPM_ARCH}" nfpm package --config nfpm.yaml --packager rpm --target "${RPM_OUT}")

echo "==> Verifying .deb and .rpm packages"
node "${SCRIPT_DIR}/check-linux-packages.mjs" \
  --deb "${DEB_OUT}" \
  --rpm "${RPM_OUT}" \
  --version "${VERSION}" \
  --deb-arch "${DEB_ARCH}" \
  --rpm-arch "${RPM_ARCH}"

echo "==> Linux packages ready:"
ls -lh "${OUT_DIR}/repose-desktop-linux-"*.tar.gz "${DEB_OUT}" "${RPM_OUT}"
