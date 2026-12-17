#!/usr/bin/env bash
# install-desktop.sh: universal user-space Linux installer for Repose Desktop.
# Installs into ~/.local/opt/repose-desktop with atomic symlink switching,
# signed ECDSA P-256 OTA verification, boot-health rollback launcher, hicolor
# icons, desktop entry, and repose:// URI registration (zero root required).
#
# Usage:
#   curl -fsSL https://github.com/Heracraft/repose-desktop/releases/download/desktop-stable/install-desktop.sh | bash
#   bash install-desktop.sh [--channel stable|nightly] [--version X.Y.Z] [--dir ROOT] [--local-tarball PATH]
set -euo pipefail

REPO="Heracraft/repose-desktop"
ALLOWED_DOWNLOAD_PREFIX="https://github.com/${REPO}/releases/download/"

# Pinned ECDSA P-256 release signing public key (DECISIONS I-430, I-2586).
# Must remain byte-for-byte identical to install.sh, internal/cli/versionupdate.go,
# internal/machost/manifest.go, and apps/desktop/src/main/ota/releaseKey.ts.
RELEASE_PUBKEY='-----BEGIN PUBLIC KEY-----
MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEzGfgguQH61tcd28NNaDeMgVcTFlo
XArVCtk/sWAEANMmWuj7RwF/vxjjSVfXZrGwRG0PQdmP84OFft2mFHOK0A==
-----END PUBLIC KEY-----'

CHANNEL="stable"
VERSION=""
INSTALL_ROOT="${HOME}/.local/opt/repose-desktop"
LOCAL_TARBALL=""

usage() {
  cat <<'EOF'
Usage: install-desktop.sh [options]

Options:
  --channel stable|nightly   Update channel to install (default: stable)
  --version <ver>            Specific desktop version (e.g. 0.2.0 or desktop-v0.2.0)
  --dir <root>               Install root directory (default: ~/.local/opt/repose-desktop)
  --local-tarball <path>     Install from a local portable tarball (offline/CI mode)
  -h, --help                 Show this help message
EOF
}

while [ "$#" -gt 0 ]; do
  case "$1" in
    --channel)
      [ "$#" -ge 2 ] || { echo "repose-desktop: --channel requires a value" >&2; exit 2; }
      CHANNEL="$2"
      shift 2
      ;;
    --channel=*)
      CHANNEL="${1#--channel=}"
      shift
      ;;
    --version)
      [ "$#" -ge 2 ] || { echo "repose-desktop: --version requires a value" >&2; exit 2; }
      VERSION="$2"
      shift 2
      ;;
    --version=*)
      VERSION="${1#--version=}"
      shift
      ;;
    --dir)
      [ "$#" -ge 2 ] || { echo "repose-desktop: --dir requires a value" >&2; exit 2; }
      INSTALL_ROOT="$2"
      shift 2
      ;;
    --dir=*)
      INSTALL_ROOT="${1#--dir=}"
      shift
      ;;
    --local-tarball)
      [ "$#" -ge 2 ] || { echo "repose-desktop: --local-tarball requires a value" >&2; exit 2; }
      LOCAL_TARBALL="$2"
      shift 2
      ;;
    --local-tarball=*)
      LOCAL_TARBALL="${1#--local-tarball=}"
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "repose-desktop: unknown option: $1" >&2
      exit 2
      ;;
  esac
done

case "$CHANNEL" in
  stable|nightly) ;;
  *)
    echo "repose-desktop: unsupported channel '$CHANNEL' (use stable or nightly)" >&2
    exit 2
    ;;
esac

if [ "$(uname -s)" != "Linux" ]; then
  echo "repose-desktop: install-desktop.sh supports Linux only" >&2
  exit 1
fi

arch_raw="$(uname -m)"
case "$arch_raw" in
  x86_64|amd64) PLATFORM_KEY="linux-x64" ;;
  aarch64|arm64) PLATFORM_KEY="linux-arm64" ;;
  *)
    echo "repose-desktop: unsupported architecture '$arch_raw' (supports x86_64, aarch64)" >&2
    exit 1
    ;;
esac

sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{ print $1 }'
  else
    shasum -a 256 "$1" | awk '{ print $1 }'
  fi
}

atomic_symlink() {
  local target="$1"
  local link_path="$2"
  local parent tmp_link
  parent="$(dirname "$link_path")"
  mkdir -p "$parent"
  tmp_link="${parent}/.$(basename "$link_path").$$.tmp"
  rm -f "$tmp_link"
  ln -s "$target" "$tmp_link"
  mv -Tf "$tmp_link" "$link_path"
}

# Reconstruct canonical signed text matching apps/desktop/src/main/ota/manifest.ts
# formatSignedText() byte-for-byte, and extract target asset fields.
parse_manifest() {
  local manifest_file="$1"
  local signed_out="$2"
  local env_out="$3"
  local platform_key="$4"

  if command -v jq >/dev/null 2>&1; then
    jq -r '
      if (.schema != 1) or ((.channel != "stable") and (.channel != "nightly")) then
        error("invalid manifest schema or channel")
      else
        [
          "repose-desktop-manifest v1",
          "channel \(.channel)",
          "version \(.version)",
          "seq \(.seq)",
          "published \(.publishedAt)",
          "halt \(if .halt then "true" else "false" end)",
          "min_version \(.minVersion // "")"
        ] + (
          (.assets // {}) | to_entries | sort_by(.key) |
          map("asset \(.key) \(.value.size) \(.value.sha256) \(.value.url)")
        ) | join("\n")
      end
    ' "$manifest_file" > "$signed_out"
    jq -r --arg k "$platform_key" '
      "M_CHANNEL=\(.channel | @sh)",
      "M_VERSION=\(.version | @sh)",
      "M_HALT=\((if .halt then "true" else "false" end) | @sh)",
      "M_ASSET_URL=\((.assets[$k].url // "") | @sh)",
      "M_ASSET_SHA256=\((.assets[$k].sha256 // "") | @sh)",
      "M_ASSET_SIZE=\(((.assets[$k].size // 0) | tostring) | @sh)"
    ' "$manifest_file" > "$env_out"
  elif command -v python3 >/dev/null 2>&1; then
    python3 - "$manifest_file" "$signed_out" "$env_out" "$platform_key" <<'PYEOF'
import json, shlex, sys

manifest_file, signed_out, env_out, platform_key = sys.argv[1:5]
with open(manifest_file, "r", encoding="utf-8") as f:
    m = json.load(f)

if m.get("schema") != 1 or m.get("channel") not in ("stable", "nightly"):
    raise SystemExit("invalid manifest schema or channel")

lines = [
    "repose-desktop-manifest v1",
    f"channel {m['channel']}",
    f"version {m['version']}",
    f"seq {m['seq']}",
    f"published {m['publishedAt']}",
    f"halt {'true' if m.get('halt') else 'false'}",
    f"min_version {m.get('minVersion') or ''}",
]
assets = m.get("assets") or {}
for k in sorted(assets.keys()):
    a = assets[k]
    lines.append(f"asset {k} {a['size']} {a['sha256']} {a['url']}")

with open(signed_out, "w", encoding="utf-8") as f:
    f.write("\n".join(lines) + "\n")

target = assets.get(platform_key) or {}
with open(env_out, "w", encoding="utf-8") as f:
    f.write(f"M_CHANNEL={shlex.quote(str(m['channel']))}\n")
    f.write(f"M_VERSION={shlex.quote(str(m['version']))}\n")
    f.write(f"M_HALT={shlex.quote('true' if m.get('halt') else 'false')}\n")
    f.write(f"M_ASSET_URL={shlex.quote(str(target.get('url', '')))}\n")
    f.write(f"M_ASSET_SHA256={shlex.quote(str(target.get('sha256', '')))}\n")
    f.write(f"M_ASSET_SIZE={shlex.quote(str(target.get('size', 0)))}\n")
PYEOF
  else
    echo "repose-desktop: jq or python3 is required to parse manifest.json" >&2
    exit 1
  fi
}

# Normalize raw DER or base64-encoded DER signature into raw DER bytes for openssl.
normalize_sig_to_der() {
  local sig_in="$1"
  local der_out="$2"
  local first_byte
  first_byte="$(od -An -tx1 -N1 "$sig_in" | tr -d ' \n')"
  if [ "$first_byte" = "30" ]; then
    cp "$sig_in" "$der_out"
  else
    tr -d ' \r\n\t' < "$sig_in" | base64 -d > "$der_out"
  fi
}

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT

TARBALL_PATH=""
RESOLVED_VERSION=""

if [ -n "$LOCAL_TARBALL" ]; then
  if [ ! -f "$LOCAL_TARBALL" ]; then
    echo "repose-desktop: local tarball not found: $LOCAL_TARBALL" >&2
    exit 1
  fi
  TARBALL_PATH="$LOCAL_TARBALL"
else
  for cmd in curl openssl tar; do
    if ! command -v "$cmd" >/dev/null 2>&1; then
      echo "repose-desktop: required tool '$cmd' not found on PATH" >&2
      exit 1
    fi
  done

  if [ -n "${REPOSE_DESKTOP_INSTALL_BASE_URL:-}" ]; then
    BASE_URL="${REPOSE_DESKTOP_INSTALL_BASE_URL%/}"
  elif [ -n "$VERSION" ]; then
    case "$VERSION" in
      desktop-*) TAG="$VERSION" ;;
      v*) TAG="desktop-${VERSION}" ;;
      *) TAG="desktop-v${VERSION}" ;;
    esac
    BASE_URL="${ALLOWED_DOWNLOAD_PREFIX}${TAG}"
  else
    BASE_URL="${ALLOWED_DOWNLOAD_PREFIX}desktop-${CHANNEL}"
  fi

  MANIFEST_FILE="${TMP_DIR}/manifest.json"
  SIG_RAW="${TMP_DIR}/manifest.json.sig"
  SIG_DER="${TMP_DIR}/manifest.json.sig.der"
  SIGNED_TEXT="${TMP_DIR}/signed.txt"
  PARSED_ENV="${TMP_DIR}/manifest.env"
  PUBKEY_FILE="${TMP_DIR}/release.pub.pem"

  echo "Fetching desktop manifest from ${BASE_URL}..." >&2
  if ! curl -fsSL "${BASE_URL}/manifest.json" -o "$MANIFEST_FILE"; then
    echo "repose-desktop: failed to fetch manifest.json from ${BASE_URL}" >&2
    exit 1
  fi
  if ! curl -fsSL "${BASE_URL}/manifest.json.sig" -o "$SIG_RAW"; then
    echo "repose-desktop: release has no signature (manifest.json.sig); refusing to install" >&2
    exit 1
  fi

  if [ -n "${REPOSE_DESKTOP_INSTALL_BASE_URL:-}" ] && [ -n "${REPOSE_DESKTOP_INSTALL_PUBKEY:-}" ]; then
    cp "$REPOSE_DESKTOP_INSTALL_PUBKEY" "$PUBKEY_FILE"
  else
    printf '%s\n' "$RELEASE_PUBKEY" > "$PUBKEY_FILE"
  fi

  parse_manifest "$MANIFEST_FILE" "$SIGNED_TEXT" "$PARSED_ENV" "$PLATFORM_KEY"
  normalize_sig_to_der "$SIG_RAW" "$SIG_DER"

  if ! openssl dgst -sha256 -verify "$PUBKEY_FILE" -signature "$SIG_DER" "$SIGNED_TEXT" >/dev/null 2>&1; then
    echo "repose-desktop: manifest signature failed verification against pinned release key; refusing to install" >&2
    exit 1
  fi

  # shellcheck disable=SC1090
  source "$PARSED_ENV"

  if [ -z "$VERSION" ] && [ "$M_CHANNEL" != "$CHANNEL" ]; then
    echo "repose-desktop: manifest channel '$M_CHANNEL' does not match requested '$CHANNEL'" >&2
    exit 1
  fi
  if [ "$M_HALT" = "true" ]; then
    echo "repose-desktop: rollout for ${M_VERSION} is halted; refusing to install" >&2
    exit 1
  fi
  if [ -z "$M_ASSET_URL" ] || [ -z "$M_ASSET_SHA256" ]; then
    echo "repose-desktop: manifest has no asset for ${PLATFORM_KEY}" >&2
    exit 1
  fi
  if [ -z "${REPOSE_DESKTOP_INSTALL_BASE_URL:-}" ]; then
    case "$M_ASSET_URL" in
      "${ALLOWED_DOWNLOAD_PREFIX}"*) ;;
      *)
        echo "repose-desktop: refusing asset URL outside ${ALLOWED_DOWNLOAD_PREFIX}" >&2
        exit 1
        ;;
    esac
  fi

  RESOLVED_VERSION="${M_VERSION#v}"
  TARBALL_PATH="${TMP_DIR}/repose-desktop-${RESOLVED_VERSION}.tar.gz"
  echo "Downloading Repose Desktop ${RESOLVED_VERSION} (${PLATFORM_KEY})..." >&2
  if ! curl -fsSL "$M_ASSET_URL" -o "$TARBALL_PATH"; then
    echo "repose-desktop: failed to download ${M_ASSET_URL}" >&2
    exit 1
  fi

  ACTUAL_SHA="$(sha256_of "$TARBALL_PATH")"
  if [ "$ACTUAL_SHA" != "$M_ASSET_SHA256" ]; then
    echo "repose-desktop: SHA-256 verification failed (expected ${M_ASSET_SHA256}, got ${ACTUAL_SHA})" >&2
    exit 1
  fi
fi

# Extract into a clean staging directory and unwrap the top-level directory if present.
EXTRACT_DIR="${TMP_DIR}/extract"
mkdir -p "$EXTRACT_DIR"
tar -xzf "$TARBALL_PATH" -C "$EXTRACT_DIR"

PAYLOAD_DIR="$EXTRACT_DIR"
if [ ! -f "${PAYLOAD_DIR}/repose-desktop" ] && [ -f "${EXTRACT_DIR}/repose-desktop/repose-desktop" ]; then
  PAYLOAD_DIR="${EXTRACT_DIR}/repose-desktop"
fi
if [ ! -f "${PAYLOAD_DIR}/repose-desktop" ] || [ ! -x "${PAYLOAD_DIR}/repose-desktop" ]; then
  echo "repose-desktop: archive does not contain an executable repose-desktop launcher" >&2
  exit 1
fi

if [ -z "$RESOLVED_VERSION" ]; then
  if [ -n "$VERSION" ]; then
    RESOLVED_VERSION="${VERSION#desktop-}"
    RESOLVED_VERSION="${RESOLVED_VERSION#v}"
  elif [ -f "${PAYLOAD_DIR}/resources/app/package.json" ]; then
    RESOLVED_VERSION="$(sed -n 's/.*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "${PAYLOAD_DIR}/resources/app/package.json" | head -n 1)"
  fi
fi
if [ -z "$RESOLVED_VERSION" ]; then
  RESOLVED_VERSION="0.1.0"
fi
case "$RESOLVED_VERSION" in
  */*|*..*|""|*[[:space:]]*)
    echo "repose-desktop: refusing unsafe version string '${RESOLVED_VERSION}'" >&2
    exit 1
    ;;
esac

mkdir -p "${INSTALL_ROOT}/versions"
STAGING_VERSION_DIR="${INSTALL_ROOT}/versions/.staging-${RESOLVED_VERSION}-$$"
FINAL_VERSION_DIR="${INSTALL_ROOT}/versions/${RESOLVED_VERSION}"
rm -rf "$STAGING_VERSION_DIR"
mkdir -p "$STAGING_VERSION_DIR"
cp -a "${PAYLOAD_DIR}/." "$STAGING_VERSION_DIR/"

# Write portable ownership metadata where detectInstallMode() checks both execPath and resourcesPath.
ESCAPED_ROOT="${INSTALL_ROOT//\\/\\\\}"
ESCAPED_ROOT="${ESCAPED_ROOT//\"/\\\"}"
META_JSON="$(printf '{"managedBy":"portable","installRoot":"%s","channel":"%s"}' "$ESCAPED_ROOT" "$CHANNEL")"
printf '%s\n' "$META_JSON" > "${STAGING_VERSION_DIR}/install-meta.json"
if [ -d "${STAGING_VERSION_DIR}/resources" ]; then
  printf '%s\n' "$META_JSON" > "${STAGING_VERSION_DIR}/resources/install-meta.json"
fi

rm -rf "$FINAL_VERSION_DIR"
mv "$STAGING_VERSION_DIR" "$FINAL_VERSION_DIR"

# Atomically move previous -> old current, then current -> versions/<ver>.
CURRENT_LINK="${INSTALL_ROOT}/current"
PREVIOUS_LINK="${INSTALL_ROOT}/previous"
NEW_TARGET="versions/${RESOLVED_VERSION}"
if [ -L "$CURRENT_LINK" ]; then
  OLD_TARGET="$(readlink "$CURRENT_LINK" || true)"
  if [ -n "$OLD_TARGET" ] && [ "$OLD_TARGET" != "$NEW_TARGET" ]; then
    atomic_symlink "$OLD_TARGET" "$PREVIOUS_LINK"
  fi
fi
atomic_symlink "$NEW_TARGET" "$CURRENT_LINK"

# Install thin boot-health-latch launcher at ~/.local/bin/repose-desktop.
BIN_DIR="${HOME}/.local/bin"
LAUNCHER_PATH="${BIN_DIR}/repose-desktop"
mkdir -p "$BIN_DIR"
LAUNCHER_TMP="${BIN_DIR}/.repose-desktop.$$.tmp"
cat > "$LAUNCHER_TMP" <<EOF
#!/usr/bin/env bash
set -euo pipefail

INSTALL_ROOT=${INSTALL_ROOT@Q}
CURRENT_LINK="\${INSTALL_ROOT}/current"
PREVIOUS_LINK="\${INSTALL_ROOT}/previous"
OTA_DIR="\${XDG_CONFIG_HOME:-\$HOME/.config}/repose-desktop/ota"
LATCH_FILE="\${OTA_DIR}/pending-update.json"
SKIPPED_FILE="\${OTA_DIR}/skipped-version"

record_skipped_version() {
  if [ -r "\$LATCH_FILE" ]; then
    local bad_ver tmp_skip
    bad_ver="\$(sed -n 's/.*"to"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "\$LATCH_FILE" | head -n 1)"
    if [ -n "\$bad_ver" ]; then
      mkdir -p "\$OTA_DIR"
      tmp_skip="\${SKIPPED_FILE}.\$\$.tmp"
      printf '%s\n' "\$bad_ver" > "\$tmp_skip"
      chmod 600 "\$tmp_skip" 2>/dev/null || true
      mv -f "\$tmp_skip" "\$SKIPPED_FILE"
    fi
  fi
}

rollback_to_previous() {
  if [ -L "\$PREVIOUS_LINK" ]; then
    local prev_target tmp_link
    prev_target="\$(readlink "\$PREVIOUS_LINK" || true)"
    if [ -n "\$prev_target" ]; then
      record_skipped_version
      tmp_link="\${INSTALL_ROOT}/.current.\$\$.tmp"
      rm -f "\$tmp_link"
      ln -s "\$prev_target" "\$tmp_link"
      mv -Tf "\$tmp_link" "\$CURRENT_LINK"
      rm -f "\$LATCH_FILE"
    fi
  fi
}

if [ -r "\$LATCH_FILE" ]; then
  attempts="\$(sed -n 's/.*"attempts"[[:space:]]*:[[:space:]]*\([0-9][0-9]*\).*/\1/p' "\$LATCH_FILE" | head -n 1)"
  attempts="\${attempts:-0}"
  if [ "\$attempts" -ge 2 ]; then
    rollback_to_previous
  elif { [ ! -f "\${CURRENT_LINK}/repose-desktop" ] || [ ! -x "\${CURRENT_LINK}/repose-desktop" ]; } && [ -L "\$PREVIOUS_LINK" ]; then
    rollback_to_previous
  else
    next_attempts=\$((attempts + 1))
    tmp_latch="\${LATCH_FILE}.\$\$.tmp"
    if grep -q '"attempts"' "\$LATCH_FILE" 2>/dev/null; then
      sed "s/\"attempts\"[[:space:]]*:[[:space:]]*[0-9][0-9]*/\"attempts\": \${next_attempts}/" "\$LATCH_FILE" > "\$tmp_latch"
      chmod 600 "\$tmp_latch" 2>/dev/null || true
      mv -f "\$tmp_latch" "\$LATCH_FILE"
      export REPOSE_DESKTOP_LATCH_INCREMENTED=1
    fi
  fi
elif { [ ! -f "\${CURRENT_LINK}/repose-desktop" ] || [ ! -x "\${CURRENT_LINK}/repose-desktop" ]; } && [ -L "\$PREVIOUS_LINK" ]; then
  rollback_to_previous
fi

exec "\${CURRENT_LINK}/repose-desktop" "\$@"
EOF
chmod 755 "$LAUNCHER_TMP"
mv -f "$LAUNCHER_TMP" "$LAUNCHER_PATH"

# Install hicolor icons into ~/.local/share/icons/hicolor/.
XDG_DATA="${XDG_DATA_HOME:-${HOME}/.local/share}"
ICON_SRC_DIR="${FINAL_VERSION_DIR}/resources/app/assets/icons/hicolor"
ICON_DST_DIR="${XDG_DATA}/icons/hicolor"
if [ -d "$ICON_SRC_DIR" ]; then
  for sz in 16 24 32 48 64 128 256 512; do
    src_png="${ICON_SRC_DIR}/${sz}x${sz}/apps/repose-desktop.png"
    if [ -f "$src_png" ]; then
      install -Dm644 "$src_png" "${ICON_DST_DIR}/${sz}x${sz}/apps/repose-desktop.png"
    fi
  done
  src_svg="${ICON_SRC_DIR}/scalable/apps/repose-desktop.svg"
  if [ -f "$src_svg" ]; then
    install -Dm644 "$src_svg" "${ICON_DST_DIR}/scalable/apps/repose-desktop.svg"
  fi
fi

# Install desktop entry and register repose:// URI scheme.
APPS_DIR="${XDG_DATA}/applications"
DESKTOP_DST="${APPS_DIR}/repose-desktop.desktop"
mkdir -p "$APPS_DIR"
cat > "$DESKTOP_DST" <<EOF
[Desktop Entry]
Type=Application
Name=Repose
Comment=Persistent Linux microVMs for coding agents
Exec=${LAUNCHER_PATH} %u
Icon=repose-desktop
Terminal=false
Categories=Development;IDE;Utility;
MimeType=x-scheme-handler/repose;
StartupWMClass=repose-desktop
Keywords=repose;agents;vm;workspace;ssh;
EOF
chmod 644 "$DESKTOP_DST"

if command -v update-desktop-database >/dev/null 2>&1; then
  update-desktop-database "$APPS_DIR" >/dev/null 2>&1 || true
fi
if command -v gtk-update-icon-cache >/dev/null 2>&1; then
  gtk-update-icon-cache -f -t "$ICON_DST_DIR" >/dev/null 2>&1 || true
fi
if command -v xdg-mime >/dev/null 2>&1; then
  xdg-mime default repose-desktop.desktop x-scheme-handler/repose >/dev/null 2>&1 || true
fi

echo "Installed Repose Desktop ${RESOLVED_VERSION} (${CHANNEL}) to ${INSTALL_ROOT}/current"
echo "Launcher: ${LAUNCHER_PATH}"
