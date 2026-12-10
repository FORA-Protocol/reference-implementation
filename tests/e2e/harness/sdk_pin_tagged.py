"""Release trees re-pinned to a tagged prerelease, for test_guards_sdk_pin_tagged.

The protocol cuts betas and release candidates before a final, and the platform
pins one: go.mod ``v1.3.0-beta.1``, npm ``1.3.0-beta.1``, PyPI ``1.3.0b1``. The
gate checks that pin in its release form, with every invariant a final release
gets, including that go.mod's version resolves to a tag of the same name.

No tagged prerelease of the protocol needs to be published for these cases to
run. The gate reads the tag through the Go toolchain, so ``module_proxy_env``
serves a forged version from a module proxy on disk, into a module cache of its
own. The forged tag therefore never reaches the developer's module cache, where
it would later stand in for a real release of the same version.

The trees start from ``build_release_tree`` and move every pin the way a re-pin
moves it: the manifests, the locks, and the two installed files the gate reads.
"""

from __future__ import annotations

import json
import os
import re
import zipfile
from pathlib import Path
from typing import Any

from .sdk_pin_npm import (
    EDGE_DIRS,
    FORGED_INTEGRITY,
    SDK_ENTRY,
    SDK_PACKAGE,
    edit_json,
    repin_sdk,
)
from .sdk_pin_tree import (
    CORPORA,
    MODULE,
    PYPROJECT,
    UV_LOCK,
    WRAPPED_CORPORA,
    module_corpus,
    pyproject_version,
    read,
    replace_module_version,
    retable,
    write,
)

# The commit the forged tags name. The gate reads the tag ref, not the commit.
_FORGED_TAG_COMMIT = "0" * 40


def _escaped(path: str) -> str:
    """A module path as the module proxy protocol spells it: an uppercase letter as !lower."""
    return re.sub(r"[A-Z]", lambda m: "!" + m.group(0).lower(), path)


def module_proxy_env(root: Path, tree: Path, version: str) -> dict[str, str]:
    """The environment of a gate run that resolves ``version`` from a proxy on disk.

    The version is served as a tag of the protocol module whose zip ships the
    corpora ``tree`` carries, at the paths the gate compares them with. The corpus
    section then passes, and a case drives only the section it is about. The proxy
    and the module cache both live under ``root``. GONOSUMDB keeps the checksum
    database out of the lookup.

    Nothing in the caller's setup may send the module past the proxy. GOENV=off
    stops the go command reading the go env file that `go env -w` writes, where a
    GOPRIVATE or GONOPROXY setting would otherwise route the module to a direct
    fetch. GOPRIVATE and GONOPROXY are also set to empty strings, which override
    the same variables exported in the caller's shell; the go command reads an
    empty value as unset, and with the file off nothing then fills it in.
    """
    at = root / "goproxy" / _escaped(MODULE) / "@v"
    at.mkdir(parents=True)
    gomod = f"module {MODULE}\n\ngo 1.22\n"
    origin = {
        "VCS": "git",
        "URL": f"https://{MODULE}",
        "Hash": _FORGED_TAG_COMMIT,
        "Ref": f"refs/tags/{version}",
    }
    info = {"Version": version, "Time": "2026-11-20T00:00:00Z", "Origin": origin}
    (at / "list").write_text(f"{version}\n", encoding="utf-8")
    (at / f"{version}.info").write_text(json.dumps(info), encoding="utf-8")
    (at / f"{version}.mod").write_text(gomod, encoding="utf-8")
    # The module's root inside the zip, as the module proxy protocol lays it out.
    zipped = Path(f"{MODULE}@{version}")
    with zipfile.ZipFile(at / f"{version}.zip", "w") as archive:
        archive.writestr((zipped / "go.mod").as_posix(), gomod)
        for rel in CORPORA:
            body = read(tree, rel)
            if rel in WRAPPED_CORPORA:
                body = json.dumps(json.loads(body)["vectors"], indent=2)
            archive.writestr(module_corpus(zipped, rel).as_posix(), body)
    return {
        **os.environ,
        "GOENV": "off",
        "GOPROXY": (root / "goproxy").as_uri(),
        "GONOSUMDB": MODULE,
        "GOPRIVATE": "",
        "GONOPROXY": "",
        "GOMODCACHE": str(root / "gomodcache"),
        "GOFLAGS": "-modcacherw",
    }


def repin_python(tree: Path, version: str) -> None:
    """Both PyPI distributions pinned and locked at ``version``, as written.

    The lock records the same string, which is what uv writes for a version
    already in PEP 440's normalized spelling. A case that pins another spelling
    edits the pyproject on its own afterwards.
    """
    pyproject, lock = read(tree, PYPROJECT), read(tree, UV_LOCK)
    for dep in ("fora-protocol", "fora-protocol-sdk"):
        old = pyproject_version(pyproject, dep)
        pyproject = pyproject.replace(f'"{dep}=={old}"', f'"{dep}=={version}"')
        lock = retable(lock, dep, "version", version)
        lock = lock.replace(
            f'{{ name = "{dep}", specifier = "=={old}" }}',
            f'{{ name = "{dep}", specifier = "=={version}" }}',
        )
    write(tree, PYPROJECT, pyproject)
    write(tree, UV_LOCK, lock)


def repin_npm(tree: Path, rel: str, version: str) -> None:
    """One edge directory pinned, locked and installed at the npm ``version``.

    The manifest, the lock's root dependency and SDK entry, and the two installed
    files the gate reads all move together, the way `npm install` moves them.
    ``repin_sdk`` makes the edit, as it does for the release tree's derivation.
    """
    tarball = f"https://registry.npmjs.org/{SDK_PACKAGE}/-/sdk-{version}.tgz"

    def forged(entry: dict[str, Any]) -> dict[str, Any]:
        return {**entry, "version": version, "resolved": tarball, "integrity": FORGED_INTEGRITY}

    for name in ("package.json", "package-lock.json", "node_modules/.package-lock.json"):
        edit_json(tree, f"{rel}/{name}", lambda doc: repin_sdk(doc, version, forged))
    edit_json(tree, f"{rel}/{SDK_ENTRY}/package.json", lambda doc: doc.update(version=version))


def repin_release(tree: Path, go: str, python: str, npm: str) -> None:
    """A release tree re-pinned to one version per ecosystem, each in its own spelling.

    ``go`` carries its leading v. The three spellings of one release give a
    consistent tree, and two different releases give the split a case is about.
    """
    write(tree, "go.mod", replace_module_version(read(tree, "go.mod"), go))
    repin_python(tree, python)
    for rel in EDGE_DIRS:
        repin_npm(tree, rel, npm)
