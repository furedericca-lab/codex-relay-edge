#!/usr/bin/env python3
"""Check the Linux x86-64 archive, manifest, digest and glibc floor without running it."""

import hashlib
import json
from pathlib import Path
import re
import subprocess
import sys
import tarfile
import tempfile

PLUGIN = Path(__file__).resolve().parents[1] / "plugin.json"
RPC_VERSION = 9
ENTRY = "bin/relay-edge"
LIMIT = 32 * 1024 * 1024
MAX_SUPPORTED_FLOOR = (2, 34, 0)


def require(ok, message):
    if not ok:
        raise SystemExit(message)


def check(path):
    require(0 < path.stat().st_size <= LIMIT, "Archive exceeds the RS upload limit.")
    checksum, name = path.with_name(path.name + ".sha256").read_text().split()
    digest = hashlib.sha256(path.read_bytes()).hexdigest()
    require(digest == checksum and name == path.name, "Bad release checksum.")
    source = json.loads(PLUGIN.read_text())
    resources = source.get("resources", {})
    with tarfile.open(path, "r:gz") as tf:
        parts = tf.getmembers()
        require(
            sorted(m.name for m in parts) == sorted([ENTRY, "plugin.json", *resources])
            and all(m.isfile() and 0 < m.size <= LIMIT for m in parts),
            "The RS archive must contain only the declared regular files.",
        )
        metadata = json.load(tf.extractfile("plugin.json"))
        executable = tf.extractfile(ENTRY).read()
        hashes={ENTRY: hashlib.sha256(executable).hexdigest()}
        for resource in resources:
            raw=tf.extractfile(resource).read()
            require(raw==(PLUGIN.parent/resource).read_bytes(), "Unexpected packaged resource.")
            hashes[resource]=hashlib.sha256(raw).hexdigest()
        require(tf.getmember(ENTRY).mode & 0o111, "Plugin entry point is not executable.")
    source = json.loads(PLUGIN.read_text())
    require(all(metadata.get(k) == v for k, v in source.items()), "Packaged manifest differs from source.")
    require(
        metadata.get("package") == {
            "protocolVersion": RPC_VERSION,
            "target": {"os": "linux", "architecture": "x86_64"},
            "files": hashes,
        },
        "Unexpected RS package protocol, platform or executable digest.",
    )
    require(
        executable[:6] == b"\x7fELF\x02\x01" and executable[18:20] == b"\x3e\0",
        "Plugin entry point is not little-endian x86-64 ELF.",
    )
    # Inspect the binary without invoking ldd or running a supplied archive.
    with tempfile.NamedTemporaryFile() as elf:
        elf.write(executable)
        elf.flush()
        info = subprocess.check_output(
            ["readelf", "--wide", "--program-headers", "--version-info", elf.name],
            text=True,
            env={"PATH": "/usr/bin:/bin", "LC_ALL": "C"},
        )
    require("ld-linux-x86-64.so.2" in info, "Package must target the GNU dynamic linker.")
    require("GLIBC_ABI_" not in info and "GLIBC_PRIVATE" not in info, "Unexpected glibc ABI requirement.")
    versions = [
        (int(major), int(minor), int(patch or 0))
        for major, minor, patch in re.findall(r"\bGLIBC_(\d+)\.(\d+)(?:\.(\d+))?\b", info)
    ]
    require(bool(versions) and max(versions) <= MAX_SUPPORTED_FLOOR, "Build on a glibc 2.34-compatible Linux base.")
    floor = ".".join(str(n) for n in max(versions)[:2])
    print(json.dumps({"sha256": digest, "platform": "linux/amd64", "glibc": floor, "protocol": metadata["package"]["protocolVersion"]}))


if __name__ == "__main__":
    if len(sys.argv) != 2:
        raise SystemExit("usage: python3 qa/check_package.py dist/PLUGIN.tar.gz")
    check(Path(sys.argv[1]).resolve())
