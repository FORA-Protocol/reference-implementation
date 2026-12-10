"""The TypeScript SDK's side of the SDK pin gate's scratch trees.

Both edge directories pin ``@fora-protocol/sdk`` in a manifest and a lock, and
carry an installed copy the gate reads. The helpers here read and move those
pins, for ``sdk_pin_tree``'s release-tree derivation and for ``sdk_pin_tagged``'s
re-pins, so the two edit the same fields the same way.
"""

from __future__ import annotations

import json
import re
import shutil
from collections.abc import Callable
from pathlib import Path
from typing import Any

# The TypeScript SDK's npm package name, and the key of its entry in a
# package-lock's "packages" map.
SDK_PACKAGE = "@fora-protocol/sdk"
SDK_ENTRY = f"node_modules/{SDK_PACKAGE}"

# The two edge directories. Each has a manifest and a lock that pin the SDK, and
# a node_modules the SDK-metadata section reads. That section needs an INSTALLED
# copy of the SDK to compare each lockfile's recorded metadata against, and
# building one per case would mean an npm install per case. The gate reads
# exactly two files of an installed tree, so those two are copied into each
# case's scratch tree: a case may then forge the installed copy without touching
# the working tree.
EDGE_DIRS = ("src/edge", "tests/e2e/fastly-edge")
INSTALLED_FILES = (
    "node_modules/.package-lock.json",
    f"{SDK_ENTRY}/package.json",
)

# A well-formed sha512 SRI that names no tarball, for a forged lock entry. npm
# would refuse it at install time; the gate only reads it, so it passes the SRI
# shape check and fails only a comparison with another integrity.
FORGED_INTEGRITY = "sha512-" + "A" * 86 + "=="


def edit_json(root: Path, rel: str, edit: Callable[[dict[str, Any]], object]) -> None:
    """Apply ``edit`` to the JSON file at ``rel`` in place, written back as npm writes it."""
    path = root / rel
    doc = json.loads(path.read_text(encoding="utf-8"))
    edit(doc)
    path.write_text(json.dumps(doc, indent=2) + "\n", encoding="utf-8")


def sdk_version(manifest: str) -> str:
    """The exact version an edge package.json pins @fora-protocol/sdk at.

    A range would not match: the gate requires an exact version, and a case that
    accepted one would stop driving the section it is about.
    """
    doc = json.loads(manifest)
    pinned = (doc.get("dependencies") or {}).get(SDK_PACKAGE)
    if isinstance(pinned, str) and re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", pinned):
        return pinned
    raise AssertionError(
        f"fixture package.json does not pin the SDK at an exact version: {pinned!r}"
    )


def sdk_commit(manifest: str) -> str:
    """The full commit a pre-release edge package.json pins the SDK at."""
    doc = json.loads(manifest)
    pinned = (doc.get("dependencies") or {}).get(SDK_PACKAGE)
    found = re.fullmatch(r"github:FORA-Protocol/protocol#([0-9a-f]{40})", str(pinned))
    if found:
        return found.group(1)
    raise AssertionError(f"fixture package.json does not pin the SDK at a commit: {pinned!r}")


def install_sdk_files(target: Path, source: Path) -> None:
    """Copy the two files of an installed tree the gate reads from ``source``."""
    for name in INSTALLED_FILES:
        (target / name).parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(source / name, target / name)


def repin_sdk(
    doc: dict[str, Any], version: str, entry: Callable[[dict[str, Any]], dict[str, Any]]
) -> None:
    """Move one package.json or package-lock document's SDK pin to ``version``, in place.

    The SDK spec is rewritten in ``dependencies`` and ``devDependencies``, of the
    document itself (a manifest) and of every entry of its "packages" map (a lock),
    because the gate reads both fields. Each entry of the SDK itself, nested ones
    included, is replaced by ``entry(old_entry)``: a release re-pin swaps in the
    registry's entry whole, a forged one edits the fields it moves. Only the SDK's
    own entries are touched, because other packages in the same lock carry the
    same version strings.
    """
    packages: dict[str, dict[str, Any]] = doc.get("packages") or {}
    for holder in (doc, *packages.values()):
        for field in ("dependencies", "devDependencies"):
            deps = holder.get(field) or {}
            if SDK_PACKAGE in deps:
                deps[SDK_PACKAGE] = version
    for path, package in packages.items():
        if path.rsplit("node_modules/", 1)[-1] == SDK_PACKAGE:
            packages[path] = entry(package)
