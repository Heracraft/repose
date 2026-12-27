#!/usr/bin/env bash
# Builds the core layer (DECISIONS I-2687, docs/interfaces/guest-layer.md)
# from this checkout, with the files and scripts the base image is built
# from, and no Docker:
#
#   <out>/<arch>/manifest.json  what the layer holds, and
#   <out>/<arch>/manifest.sig   its signature
#   <out>/<arch>/blobs/<sha256> the contents
#   <out>/<arch>/layer-<arch>.pack  all of it in one file: what is published
#
# usage: build-layer.sh --version YYYY.MM.DD.N --key FILE --out DIR
#                       [--arch amd64|arm64]... [--trusted] [--ldflags FLAGS]
#   --arch     repeat for both; default both
#   --trusted  fail unless every updater and host trusts the key
#   --ldflags  added to every Go build (a lab's own key)
# Needs: go, jq.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
archs=() version="" key="" out="" extra="" trusted=()
while [ $# -gt 0 ]; do
  case "$1" in
    --arch) archs+=("$2"); shift ;;
    --version) version=$2; shift ;;
    --key) key=$2; shift ;;
    --out) out=$2; shift ;;
    --trusted) trusted=(-trusted) ;;
    --ldflags) extra=$2; shift ;;
    *) sed -n '2,18p' "$0" >&2; exit 64 ;;
  esac
  shift
done
[ ${#archs[@]} -gt 0 ] || archs=(amd64 arm64)
if ! [[ $version =~ ^[0-9]{4}\.[0-9]{2}\.[0-9]{2}\.[0-9]+$ ]]; then
  echo "build-layer.sh: --version must be YYYY.MM.DD.N, not $version" >&2
  exit 64
fi
[ -r "$key" ] && [ -n "$out" ] || { echo "build-layer.sh: --key and --out are needed" >&2; exit 64; }

for arch in "${archs[@]}"; do
  work=$(mktemp -d)
  trap 'rm -rf "$work"' EXIT
  root=$work/root bin=$work/root/usr/local/bin
  mkdir -p "$root"
  cp -a "$here/rootfs/." "$root/"
  for c in guestd repose-hook repose-workspace repose-hold repose-layer; do
    (cd "$repo" && CGO_ENABLED=0 GOOS=linux GOARCH=$arch \
      go build -trimpath -buildvcs=false -ldflags "-s -w -X main.version=$version $extra" -o "$bin/$c" "./cmd/$c")
  done
  for n in repose-notify repose-ask repose-mcp repose-presence repose-browser-proxy; do ln -s repose-hook "$bin/$n"; done
  cp "$repo/nix/guest/base/remote-control.sh" "$root/usr/local/libexec/repose/"
  "$here/scripts/agent-files.sh" "$root" "$here/agent-guide.md"
  # git keeps no modes but the execute bit, and a checkout's umask is
  # anybody's: the modes are the base's, set as configure.sh sets them.
  find "$root" -type f -exec chmod 0644 {} +
  chmod 0755 "$root"/usr/local/libexec/repose/* "$root"/usr/local/bin/*
  rm -rf "${out:?}/$arch"
  (cd "$repo" && go run ./cmd/layer-release -root "$root" -spec "$here/layer.json" -version "$version" -arch "$arch" -key "$key" "${trusted[@]}" -out "$(realpath -m "$out")/$arch")
  rm -rf "$work"
done
