"""The tree walk every source-scan guard in this package needs.

Four suites here answer the same question about different things: does any ``.py``
under ``tests/e2e/`` still contain a shape we have decided to be rid of? Each one
owns a matcher -- a redundant ``or``, a camelCase ``.get()``, a single-offer
request body, a body that does not stamp ``ver`` -- and each one used to own a
private copy of the walk that drives it, the root it walks from, and the helper
that reads a dict literal's string keys.

The copies had already drifted, in the way that matters most for a guard: what
they refuse to look at. ``no_redundant_or`` skipped ``node_modules``,
``ver_wire`` skipped ``.venv``, and ``denial_reason_key`` and
``single_offer_wire`` skipped neither -- so on a developer machine with a synced
virtualenv two of the four walked 3,861 files where the others walked 148. None
of that difference was a decision anyone made; it is what four independent
copies converge on. One walk with one exclusion set is what makes the four
guards agree on their own subject.

This module is deliberately not part of ``guard_harness``. That one exists to
drive a shipped script against a synthetic tree -- scratch git repositories,
gate runners, planted keys -- and a guard that only reads source needs none of
it.

The walk itself, :func:`walk`, also serves the guards that read other trees (the
key-file guard reads ``scripts/``, ``deploy/`` and the rest, the no-test-switches
guard every file under ``tests/e2e/``): every guard here skips the same
directories that hold no source, so no two disagree about what is source.

It imports nothing beyond the standard library and reads no file when imported,
so importing it can never be what makes collection fail where ``scripts/`` is
absent. :func:`source_files` and :func:`scan_tree` read only ``tests/e2e/``, and
:func:`walk` only the roots its caller names.
"""

from __future__ import annotations

import ast
import os
from collections.abc import Callable, Iterable
from pathlib import Path

E2E_ROOT = Path(__file__).resolve().parent.parent  # tests/e2e/

# Directories that hold no source this repository owns: installed dependencies
# (.venv, node_modules), caches (__pycache__, .terraform), version control (.git)
# and build output (dist, bin, and any *.egg-info). A guard that walks into them
# reports on files no one here edits, and pays for thousands of them. Matched by
# name, so a directory of one of these names at any depth is skipped.
NOT_SOURCE_DIRS = frozenset(
    {".venv", "node_modules", "__pycache__", ".terraform", ".git", "dist", "bin"}
)


def _holds_source(name: str) -> bool:
    return name not in NOT_SOURCE_DIRS and not name.endswith(".egg-info")


def walk(
    roots: Iterable[Path],
    *,
    skip_dirs: Iterable[str] = (),
    skip: Iterable[Path] = (),
    keep: Callable[[Path], bool] = lambda _path: True,
) -> list[Path]:
    """Every file under ``roots`` that ``keep`` accepts, sorted.

    The walk never enters a directory that holds no source (``NOT_SOURCE_DIRS``),
    one named in ``skip_dirs`` below a root, or one of the paths in ``skip``, and
    leaves out the files in ``skip``, so its cost is the size of the sources, not
    of what is installed beside them. A root that is a file is taken itself.
    """
    skipped = {path.resolve() for path in skip}
    named = frozenset(skip_dirs)
    found: list[Path] = []
    for root in roots:
        candidates = [root] if root.is_file() else []
        for top, dirs, names in os.walk(root):
            dirs[:] = [
                d
                for d in dirs
                if _holds_source(d) and d not in named and Path(top, d).resolve() not in skipped
            ]
            candidates += [Path(top, name) for name in names]
        found += [path for path in candidates if path.resolve() not in skipped and keep(path)]
    return sorted(found)


# A matcher reads one parsed file and returns (line, reason) for each offence.
# The reason may be empty when the guard's own failure message already says what
# the offence is; scan_tree then emits the location alone.
Matcher = Callable[[ast.AST], Iterable[tuple[int, str]]]


def dict_string_keys(node: ast.Dict) -> set[str]:
    """The literal string keys of ``node``.

    ``**spread`` entries and computed keys are ignored: they appear in
    ``node.keys`` as ``None`` or as a non-constant expression, and no wire body
    in this harness spells a key any way but a plain string literal.
    """
    return {
        key.value
        for key in node.keys
        if isinstance(key, ast.Constant) and isinstance(key.value, str)
    }


def source_files(*, exclude: Path | None = None) -> list[Path]:
    """Every ``.py`` this repository owns under ``tests/e2e/``, sorted.

    ``exclude`` drops one file, which each guard passes for itself: a guard's
    meta-cases spell the very shape it forbids, so scanning its own source would
    report its fixtures as offences.
    """
    return walk(
        [E2E_ROOT],
        skip=[exclude] if exclude is not None else [],
        keep=lambda path: path.suffix == ".py",
    )


def scan_tree(matcher: Matcher, *, exclude: Path | None = None) -> list[str]:
    """Run ``matcher`` over every owned source file; return located offences.

    Each offence is rendered ``tests/e2e/<rel>:<line>``, with ``  <reason>``
    appended when the matcher supplied one. The path is relative so a failure
    message reads the same from the repository root, from ``tests/e2e/``, and
    from inside the runner image.
    """
    hits: list[str] = []
    for path in source_files(exclude=exclude):
        tree = ast.parse(path.read_text(encoding="utf-8"), filename=str(path))
        rel = path.relative_to(E2E_ROOT)
        hits.extend(
            f"tests/e2e/{rel}:{lineno}" + (f" — {reason}" if reason else "")
            for lineno, reason in matcher(tree)
        )
    return hits
