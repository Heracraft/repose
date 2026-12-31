#!/usr/bin/env bash
# Builds and signs a per-agent live-update pack from images/guest/versions.json
# with no Docker (DECISIONS I-2777). Each upstream archive/binary is verified
# against its SRI SHA-256 hash in versions.json before staging.
#
# usage: build-agent-pack.sh --agent claude|codex|agy|gemini|opencode|pi
#                            --key FILE --out DIR
#                            [--versions FILE] [--arch amd64|arm64]... [--trusted]
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
agent="" key="" out="" versions="$here/versions.json"
archs=() trusted=()
while [ $# -gt 0 ]; do
  case "$1" in
    --agent) agent=$2; shift ;;
    --key) key=$2; shift ;;
    --out) out=$2; shift ;;
    --versions) versions=$2; shift ;;
    --arch) archs+=("$2"); shift ;;
    --trusted) trusted=(-trusted) ;;
    *) sed -n '2,9p' "$0" >&2; exit 64 ;;
  esac
  shift
done
[ -n "$agent" ] && [ -r "$key" ] && [ -n "$out" ] && [ -r "$versions" ] || {
  echo "build-agent-pack.sh: --agent, --key, and --out are required" >&2
  exit 64
}
[ ${#archs[@]} -gt 0 ] || archs=(amd64 arm64)

v() { jq -r "$1" "$versions"; }

fetch() {
  local url=$1 sri=$2 dest=$3 got
  curl -fsSL --retry 3 -o "$dest" "$url"
  got="sha256-$(openssl dgst -sha256 -binary "$dest" | base64 -w0)"
  if [ "$got" != "$sri" ]; then
    echo "build-agent-pack.sh: $url: hash $got, versions.json says $sri" >&2
    exit 1
  fi
}

for arch in "${archs[@]}"; do
  case "$arch" in
    amd64) sys=x86_64-linux; rust=x86_64-unknown-linux-musl ;;
    arm64) sys=aarch64-linux; rust=aarch64-unknown-linux-musl ;;
    *) echo "build-agent-pack.sh: unknown arch $arch" >&2; exit 64 ;;
  esac

  work=$(mktemp -d)
  trap 'rm -rf "$work"' EXIT
  stage=$work/stage dl=$work/dl
  mkdir -p "$stage" "$dl"

  runtime=""
  selfcheck="--version"
  env_flags=()

  case "$agent" in
    claude)
      ver=$(v '."claude-code".version')
      fetch "$(v ".\"claude-code\".\"$sys\".url")" "$(v ".\"claude-code\".\"$sys\".hash")" "$stage/claude"
      chmod 0755 "$stage/claude"
      entry="claude"
      env_flags=(-env DISABLE_AUTOUPDATER=1 -env DISABLE_INSTALLATION_CHECKS=1 -env USE_BUILTIN_RIPGREP=0)
      ;;
    opencode)
      ver=$(v '.opencode.version')
      fetch "$(v ".opencode.\"$sys\".url")" "$(v ".opencode.\"$sys\".hash")" "$dl/opencode.tgz"
      tar -xzf "$dl/opencode.tgz" -C "$dl" package/bin/opencode
      install -m 0755 "$dl/package/bin/opencode" "$stage/opencode"
      entry="opencode"
      env_flags=(-env OPENCODE_DISABLE_AUTOUPDATE=1)
      ;;
    codex)
      ver=$(v '.codex.version')
      mkdir -p "$stage/bin" "$stage/codex-resources"
      fetch "$(v ".codex.\"$sys\".url")" "$(v ".codex.\"$sys\".hash")" "$dl/codex.tgz"
      fetch "$(v ".codex.\"$sys\".\"code-mode-host\".url")" "$(v ".codex.\"$sys\".\"code-mode-host\".hash")" "$dl/host.tgz"
      fetch "$(v ".codex.\"$sys\".bwrap.url")" "$(v ".codex.\"$sys\".bwrap.hash")" "$dl/bwrap.tgz"
      tar -xzf "$dl/codex.tgz" -C "$dl" "codex-$rust"
      tar -xzf "$dl/host.tgz" -C "$dl" "codex-code-mode-host-$rust"
      tar -xzf "$dl/bwrap.tgz" -C "$dl" "bwrap-$rust"
      install -m 0755 "$dl/codex-$rust" "$stage/bin/codex"
      install -m 0755 "$dl/codex-code-mode-host-$rust" "$stage/bin/codex-code-mode-host"
      install -m 0755 "$dl/bwrap-$rust" "$stage/codex-resources/bwrap"
      jq -n --arg v "$ver" --arg t "$rust" \
        '{layoutVersion: 1, version: $v, target: $t, variant: "codex", entrypoint: "bin/codex", resourcesDir: "codex-resources"}' \
        > "$stage/codex-package.json"
      entry="bin/codex"
      ;;
    gemini)
      ver=$(v '."gemini-cli".version')
      dest="$stage/lib/node_modules/@google/gemini-cli"
      mkdir -p "$dest"
      fetch "$(v '."gemini-cli".npm.url')" "$(v '."gemini-cli".npm.hash')" "$dl/gemini.tgz"
      tar -xzf "$dl/gemini.tgz" -C "$dest" --strip-components=1
      bin_rel=$(jq -r '.bin | if type == "object" then .gemini else . end' "$dest/package.json")
      bin_rel=${bin_rel#./}
      entry="lib/node_modules/@google/gemini-cli/$bin_rel"
      runtime="node"
      ;;
    pi)
      ver=$(v '."pi-coding-agent".version')
      fetch "$(v ".\"pi-coding-agent\".\"$sys\".url")" "$(v ".\"pi-coding-agent\".\"$sys\".hash")" "$dl/pi.tgz"
      mkdir -p "$dl/pi" && tar -xzf "$dl/pi.tgz" -C "$dl/pi"
      src=$(dirname "$(find "$dl/pi" -name pi -type f -perm -u+x | head -n1)")
      cp -a "$src/." "$stage/"
      chmod 0755 "$stage/pi"
      entry="pi"
      env_flags=(-env PI_SKIP_VERSION_CHECK=1)
      ;;
    agy)
      ver=$(v '."antigravity-cli".version')
      fetch "$(v ".\"antigravity-cli\".\"$sys\".url")" "$(v ".\"antigravity-cli\".\"$sys\".hash")" "$dl/agy.tgz"
      tar -xzf "$dl/agy.tgz" -C "$dl" antigravity
      install -m 0755 "$dl/antigravity" "$stage/agy"
      entry="agy"
      env_flags=(-env AGY_CLI_DISABLE_AUTO_UPDATE=true)
      ;;
    *)
      echo "build-agent-pack.sh: unknown agent $agent" >&2
      exit 64
      ;;
  esac

  out_dir="$(realpath -m "$out")/$arch"
  rm -rf "$out_dir"
  (cd "$repo" && go run ./cmd/agent-pack-release \
    -agent "$agent" \
    -version "$ver" \
    -arch "$arch" \
    -dir "$stage" \
    -entrypoint "$entry" \
    -runtime "$runtime" \
    -selfcheck "$selfcheck" \
    "${env_flags[@]}" \
    -key "$key" \
    "${trusted[@]}" \
    -out "$out_dir")
  rm -rf "$work"
done
