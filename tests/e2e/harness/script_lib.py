"""The repository's key library, imported as one module by the harness.

scripts/lib is not a package: the key-gen scripts put the directory on
``sys.path`` and import ``ed25519_keys`` from it, and so does this module, on the
host and in the runner image, which copies the file to the same place under
REPO_ROOT. A normal import registers one module, so the harness and a plain
``import ed25519_keys`` share its classes (``KeptKey``, ``KeyKind``), and mypy,
which reads scripts/lib through ``mypy_path``, types every call through
``key_library``.
"""

from __future__ import annotations

import sys

from ._compose import REPO_ROOT

SCRIPT_LIB = REPO_ROOT / "scripts" / "lib"
ED25519_KEYS = SCRIPT_LIB / "ed25519_keys.py"

if str(SCRIPT_LIB) not in sys.path:
    sys.path.insert(0, str(SCRIPT_LIB))

import ed25519_keys as key_library  # noqa: E402

__all__ = ["ED25519_KEYS", "SCRIPT_LIB", "key_library"]
