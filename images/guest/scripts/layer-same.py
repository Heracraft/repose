#!/usr/bin/env python3
"""Fails when a base image's root and the core layer built from the same
checkout differ in a file both have (DECISIONS I-2687): a machine must not
change what it reads by getting the one after the other.

usage: layer-same.py ROOTFS.tar LAYER-MANIFEST.json
"""
import hashlib
import json
import sys
import tarfile

# The programs carry their release's version, and the base has no updater.
PROGRAMS = {"guestd", "repose-hook", "repose-workspace", "repose-hold", "repose-layer"}

want = {f["path"]: f for f in json.load(open(sys.argv[2]))["files"]}
want = {p: f for p, f in want.items() if p.removeprefix("/usr/local/bin/") not in PROGRAMS}
bad, seen = [], set()
with tarfile.open(sys.argv[1], "r|") as tar:
    for m in tar:
        path = "/" + m.name.removeprefix("./").strip("/")
        f = want.get(path)
        if f is None or m.isdir():
            continue
        seen.add(path)
        if m.issym():
            if m.linkname != f.get("link"):
                bad.append(f"{path}: a link to {m.linkname} in the base")
        elif not m.isfile():
            bad.append(f"{path}: not a file in the base")
        elif hashlib.sha256(tar.extractfile(m).read()).hexdigest() != f.get("sha"):
            bad.append(f"{path}: other content")
        elif m.mode & 0o777 != f["mode"]:
            bad.append(f"{path}: mode {m.mode & 0o777:o} in the base, {f['mode']:o} in the layer")
bad += [f"{p}: not in the base" for p in sorted(set(want) - seen)]
if bad or not seen:
    sys.exit("the base and the core layer differ:\n  " + "\n  ".join(bad or ["nothing in common"]))
print(f"the base and the core layer agree on {len(seen)} files")
