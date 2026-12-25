#!/usr/bin/env bash
# Builds the erofs guest bundle (DECISIONS I-1466; guest-conventions.md
# "The erofs guest") for one or both architectures:
#
#   <out>/<version>/<arch>/vmlinuz        bzImage (amd64), plain Image (arm64)
#   <out>/<version>/<arch>/initramfs.img  BusyBox init that composes the root
#   <out>/<version>/<arch>/rootfs.erofs   the Dockerfile's root, lz4hc level 9
#   <out>/<version>/<arch>/manifest.json  version, arch, kernel_version,
#                                         git_sha, sizes, sha256 of each file
#   <out>/<version>/<arch>/rootfs.blocks  the hash of every block of rootfs.erofs
#   <out>/<version>/<arch>/hot-*.zst      the blocks a boot and each agent read,
#                                         so a host's first machine starts before
#                                         it has the rest (--hot; DECISIONS I-2678)
#   <out>/<version>/<arch>/SHA256SUMS
#
# guestd, repose-hook, repose-workspace and repose-hold are built from this checkout (CGO_ENABLED=0) and
# stamped with its git SHA. The root is exported with buildx's tar output,
# so no image is loaded into the Docker daemon.
#
# usage: build.sh [--arch amd64|arm64]... [--version YYYY.MM.DD.N] [--out DIR]
#                 [--builder NAME] [--hot]
#   --arch     repeat for both; default both
#   --version  default today's date, .1
#   --out      default /mnt/nixstore/tmp/nonix-guest/out when that exists,
#              else images/guest/out
#   --hot      boot the image under QEMU, some minutes, and write rootfs.blocks
#              and the packs; needs qemu-system-x86 and qemu-system-arm
#   --builder  a buildx builder (a container builder whose state lives off
#              the root disk, on a small dev box); default the current one
# Needs: docker with buildx (binfmt for a foreign arch), go, mkfs.erofs,
# fsck.erofs and dump.erofs (erofs-utils 1.9.4 or later: 1.7.1 writes an
# image the guest kernel cannot read, DECISIONS I-1556), python3, jq,
# openssl, sha256sum.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
repo=$(git -C "$here" rev-parse --show-toplevel)
archs=()
version=$(date -u +%Y.%m.%d).1
out=""
builder=()
hot=0
while [ $# -gt 0 ]; do
  case "$1" in
    --arch) archs+=("$2"); shift ;;
    --version) version=$2; shift ;;
    --out) out=$2; shift ;;
    --hot) hot=1 ;;
    --builder) builder=(--builder "$2"); shift ;;
    -h|--help) sed -n '2,27p' "$0"; exit 0 ;;
    *) echo "build.sh: unknown argument $1" >&2; exit 64 ;;
  esac
  shift
done
[ ${#archs[@]} -gt 0 ] || archs=(amd64 arm64)
if [ -z "$out" ]; then
  if [ -d /mnt/nixstore/tmp ]; then out=/mnt/nixstore/tmp/nonix-guest/out; else out=$here/out; fi
fi
if ! [[ $version =~ ^[0-9]{4}\.[0-9]{2}\.[0-9]{2}\.[0-9]+$ ]]; then
  echo "build.sh: --version must be YYYY.MM.DD.N, not $version" >&2
  exit 64
fi
for a in "${archs[@]}"; do
  case "$a" in amd64|arm64) ;; *) echo "build.sh: --arch is amd64 or arm64, not $a" >&2; exit 64 ;; esac
done
# erofs-utils 1.7.1 (Ubuntu noble's) wrote the guest's small files as
# compressed inodes with no data, and guest 2026.11.22.11 froze at boot
# (DECISIONS I-1556). 1.9.4 is the oldest release proven on this root. 1.7
# has no -V; its usage text ends "mkfs.erofs 1.7.1".
erofs_min=1.9.4
for t in mkfs.erofs fsck.erofs dump.erofs; do
  command -v "$t" >/dev/null || { echo "build.sh: $t (erofs-utils) is not on PATH" >&2; exit 1; }
  v=$("$t" -V 2>&1 || true)
  v=$(grep -oE "^$t( \(erofs-utils\))? [0-9]+(\.[0-9]+)+" <<<"$v" | grep -oE '[0-9]+(\.[0-9]+)+$' | head -1 || true)
  if [ -z "$v" ] || [ "$(printf '%s\n%s\n' "$erofs_min" "$v" | sort -V | head -1)" != "$erofs_min" ]; then
    echo "build.sh: $t is erofs-utils ${v:-of unknown version} ($(command -v "$t")); the build needs $erofs_min or later, older releases write images the guest kernel cannot read (DECISIONS I-1556)" >&2
    exit 1
  fi
done

# COPY keeps the context's modes, directories included, and git keeps no
# directory modes: a checkout made under umask 002 gave the image a
# group-writable /etc, which sshd refuses for its CA and principals files.
find "$here/rootfs" "$here/rootfs-late" -perm /022 ! -type l -exec chmod go-w {} +

sha=$(git -C "$repo" rev-parse HEAD)
if [ -n "$(git -C "$repo" status --porcelain -- cmd internal proto go.mod go.sum images/guest)" ]; then
  sha="$sha-dirty"
fi

for arch in "${archs[@]}"; do
  start=$(date +%s)
  dest=$out/$version/$arch
  work=$out/.work/$version-$arch
  rm -rf "$work" "$dest"
  mkdir -p "$work/bin" "$dest"

  echo "== $arch: guestd, repose-hook, repose-workspace and repose-hold ($sha)"
  for b in guestd repose-hook repose-workspace repose-hold; do
    (cd "$repo" && CGO_ENABLED=0 GOOS=linux GOARCH=$arch \
      go build -trimpath -ldflags "-s -w -X main.version=$version+$sha" -o "$work/bin/$b" "./cmd/$b")
  done

  common=(
    "${builder[@]}"
    --platform "linux/$arch"
    --build-context "bin=$work/bin"
    --build-context "viewer=$repo/nix/guest/base/desktop/viewer"
    --build-context "nixbase=$repo/nix/guest/base"
    --build-arg "BASE_VERSION=$version"
    --build-arg "GIT_SHA=$sha"
    --file "$here/Dockerfile"
    --progress plain
  )

  echo "== $arch: kernel and initramfs"
  docker buildx build "${common[@]}" --target bundle --output "type=local,dest=$work/bundle" "$here"
  echo "== $arch: root filesystem"
  docker buildx build "${common[@]}" --target rootfs --output "type=tar,dest=$work/rootfs.tar" "$here"

  # The core layer of this checkout says the same as the base (I-2687).
  # The key is thrown away: nothing of this layer is published.
  openssl ecparam -name prime256v1 -genkey -noout -out "$work/key.pem"
  "$here/build-layer.sh" --version "$version" --arch "$arch" --key "$work/key.pem" --out "$work/layer" >/dev/null
  python3 "$here/scripts/layer-same.py" "$work/rootfs.tar" "$work/layer/$arch/manifest.json"

  echo "== $arch: rootfs.erofs"
  # BuildKit's tar has no entry for the root directory, and mkfs.erofs then
  # gives / the caller's uid and mode 0777: a "./" entry, root 0755, goes
  # first.
  mkdir -m 0755 "$work/empty"
  tar -C "$work/empty" --owner=0 --group=0 --numeric-owner -cf "$work/root.tar" .
  tar --concatenate -f "$work/root.tar" "$work/rootfs.tar"
  mv "$work/root.tar" "$work/rootfs.tar"
  # --tar=f reads the tar straight into the image; the uid, gid and modes
  # are the tar's, and every file's time is the build's (-T0, reproducible).
  mkfs.erofs -zlz4hc,9 -T0 --tar=f "$dest/rootfs.erofs" "$work/rootfs.tar" >/dev/null
  # The image must be readable before anything else is asked of it
  # (DECISIONS I-1556): fsck.erofs --extract decompresses every file, and
  # the feature gate checks each inode against what the guest kernel (6.8)
  # accepts, so an image it would refuse fails here, not at boot.
  fsck.erofs --extract "$dest/rootfs.erofs"
  python3 "$here/scripts/erofs-features-gate.py" "$dest/rootfs.erofs"
  # The artifact gate: the modes and owners sshd, sudo and every user's
  # temp files depend on, read from the produced image's inodes.
  python3 "$here/scripts/erofs-gate.py" "$(command -v dump.erofs)" "$dest/rootfs.erofs"

  install -m 0644 "$work/bundle/vmlinuz" "$work/bundle/initramfs.img" "$dest/"
  kv=$(cat "$work/bundle/kernel-version")
  # A file over 1900 MiB is published as <name>.part0, .part1, ... of at
  # most 1900 MiB, which concatenated in order are the file (DECISIONS
  # I-1504, I-1506): GitHub caps a release asset at 2 GiB. The whole file
  # stays here for a local boot; SHA256SUMS lists what is published (the
  # parts in its place) and the manifest keeps the whole file's sha256 and
  # size with its parts.
  part_max=$((1900 * 1024 * 1024))
  files='{}'
  : > "$dest/SHA256SUMS"
  for f in vmlinuz initramfs.img rootfs.erofs; do
    size=$(stat -c %s "$dest/$f")
    sum=$(sha256sum "$dest/$f" | cut -d' ' -f1)
    entry=$(jq -n --arg s "$sum" --argjson z "$size" '{sha256: $s, size: $z}')
    if [ "$size" -gt "$part_max" ]; then
      (cd "$dest" && split -b "$part_max" --numeric-suffixes=0 -a 1 "$f" "$f.part")
      parts='[]'
      # One suffix digit (-a 1): part0..part9 sort as the glob lists them.
      plist=("$dest/$f".part*)
      for p in "${plist[@]##*/}"; do
        psum=$(sha256sum "$dest/$p" | cut -d' ' -f1)
        printf '%s  %s\n' "$psum" "$p" >> "$dest/SHA256SUMS"
        parts=$(jq --arg n "$p" --arg s "$psum" --argjson z "$(stat -c %s "$dest/$p")" '. + [{name: $n, sha256: $s, size: $z}]' <<<"$parts")
      done
      [ "$(cat "${plist[@]}" | sha256sum | cut -d' ' -f1)" = "$sum" ] \
        || { echo "build.sh: the parts of $f do not concatenate to it" >&2; exit 1; }
      entry=$(jq --argjson p "$parts" '. + {parts: $p}' <<<"$entry")
    else
      printf '%s  %s\n' "$sum" "$f" >> "$dest/SHA256SUMS"
    fi
    files=$(jq --arg f "$f" --argjson e "$entry" '. + {($f): $e}' <<<"$files")
  done
  if [ "$hot" = 1 ]; then
    echo "== $arch: what a first machine reads"
    # A list only makes a first machine faster, so an image that cannot be
    # recorded goes out without one, and the job says so.
    if (cd "$repo" && go run ./images/guest/hot -arch "$arch" "$dest"); then
      for p in "$dest"/rootfs.blocks "$dest"/hot-*.zst; do
        f=${p##*/}
        psum=$(sha256sum "$p" | cut -d' ' -f1)
        printf '%s  %s\n' "$psum" "$f" >> "$dest/SHA256SUMS"
        files=$(jq --arg f "$f" --arg s "$psum" --argjson z "$(stat -c %s "$p")" '. + {($f): {sha256: $s, size: $z}}' <<<"$files")
      done
    else
      rm -f "$dest"/rootfs.blocks "$dest"/hot-*.zst
      echo "::warning::$arch: no block list; a host's first machine waits for the whole image"
    fi
  fi
  jq -n --arg version "$version" --arg arch "$arch" --arg kv "$kv" --arg sha "$sha" --argjson files "$files" \
    '{version: $version, arch: $arch, kernel_version: $kv, git_sha: $sha, files: $files}' > "$dest/manifest.json"
  (cd "$dest" && sha256sum manifest.json >> SHA256SUMS)
  rm -rf "$work"
  echo "== $arch: done in $(( $(date +%s) - start )) s"
  jq -c '{arch, kernel_version, files: (.files | map_values(.size))}' "$dest/manifest.json"
done
