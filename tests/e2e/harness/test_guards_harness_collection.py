"""Meta-guard — importing this package must not require the gate scripts.

The guard suites read ``scripts/published-paths.sh`` and drive the shell gates
next to it. None of that exists in the e2e runner image. Its final stage copies
in the harness, the harness's ``pyproject.toml``, the demo fixtures and
``testdata``; the compose file mounts the signing keys, the compose file itself,
the docker socket and the revocation directory. Of ``scripts/`` the image carries
one file, ``scripts/lib/ed25519_keys.py``, the key library the harness reads its
keys through; the gate scripts arrive by neither route. Each of those suites
therefore carries a skip mark, and on the host —
where the files do exist — they run for real. That arrangement works only while
the absence is discovered at RUN time.

Discover it at IMPORT time instead and the skip mark never gets a chance, because
pytest has to import a module before it can read ``pytestmark``. What pytest does
with an exception raised during import is not "skip this module": it records a
collection error and ends the run with ``Interrupted: N errors during
collection``. The modules that imported fine are collected and then never run,
which is easy to mistake for a configuration problem rather than a failure.

That is not hypothetical. Two module-scope lines of the form
``shared_array("ALLOW_DOC_FILES")[0]`` did exactly this: the rest of the package
collected cleanly, those two raised on import, and a healthy unrelated module
never ran. The individual lines are gone; this case is what stops the next one,
whatever array or file it reaches for.

Deliberately carries no SKIP mark, unlike its sibling guards — only the isolation
mark they all share. It reads no gate and drives no shell script, so there is
nothing for it to skip on, and it has to run in both places: on the host it is
the only thing watching, and in the container it still holds because it supplies
the missing root itself.

The collection run cannot see one shape of the same failure, because it happens
only at the runner's depth. The image puts the harness at ``/runner/harness``, so
``Path(__file__).resolve().parent.parents[2]`` exists on every host checkout and
raises ``IndexError`` in the image. A guard suite in this package once computed
its repository with exactly that line, and passed every host run. A second case
therefore reads the package's syntax trees and refuses any index into
``.parents`` past 1: a module takes the repository from ``REPO_ROOT``, which
``_compose`` derives from the compose file the runner mounts, and skips on the
files it needs. The one walk left is the host fallback inside
``_compose.resolve_compose_file``, which runs only when ``FORA_E2E_COMPOSE_FILE``
is unset, and the runner always sets it.

That scan is written by hand, and it has two known limits. It reads only a
literal integer written directly as the index of ``.parents``: a computed index,
or ``.parents`` bound to a name first, is not read. And it reads the index, not
the path being indexed, so index 1 passes from any path. Index 1 is safe from a
module and from the harness directory, but ``ast_scan.E2E_ROOT`` is ``/runner``
in the image, which has only ``/`` above it, so ``E2E_ROOT.parents[1]`` passes
the scan and raises there. No module in the package writes any of these forms.
"""

from __future__ import annotations

import ast
import os
import sys
from pathlib import Path

import pytest

from .guard_harness import run_command
from .script_lib import ED25519_KEYS

HARNESS_DIR = Path(__file__).resolve().parent

# The deepest index into ``.parents`` the scan below allows, whatever path it is
# taken from. In the runner image a module sits at /runner/harness/<name>.py,
# whose parents are /runner/harness, /runner and /, and the harness directory has
# only /runner and /, so index 2 raises from the directory and index 1 raises
# from neither. Index 1 does raise from /runner, which has only /; the module
# docstring records that as a known limit of the scan. A walk past 1 heads for
# the repository, which REPO_ROOT already names.
_DEEPEST_PARENT = 1

# The one walk the package keeps, as (module, function): the host fallback that
# REPO_ROOT is derived from.
_SANCTIONED_WALK = ("_compose.py", "resolve_compose_file")

# Long enough for a cold interpreter to import every module in the package.
# Collection does no I/O beyond that, so this is generous rather than tuned.
_COLLECT_TIMEOUT = 180


def _collection_aborted(combined: str) -> list[str]:
    """Return the lines of pytest output that report a COLLECTION abort.

    Matched against pytest's own markers, not the substring "error" anywhere in
    the output. That output lists every collected node id, so a bare substring
    match forbids the word "error" in any test name in the package -- which is a
    normal word for a test about an error detail, and cost one an afternoon.

    A collection failure prints "ERROR <module>" in the short summary and
    "Interrupted: N error(s) during collection"; neither can collide with a
    lowercase node id. Both spellings are matched because either can appear
    alone: -q trims the short summary on some runs, and the Interrupted line is
    absent when a plugin swallows the exception.

    Pure so it can be driven directly. The caller runs a real pytest subprocess
    and can only produce the passing path, so until this was a function of its
    own the detector had never been observed firing.
    """
    return [
        line
        for line in combined.splitlines()
        if line.startswith("ERROR ") or "during collection" in line
    ]


@pytest.mark.stack_isolation("isolated")
def test_the_package_collects_with_only_what_the_runner_image_holds(tmp_path: Path) -> None:
    """Collection succeeds when REPO_ROOT holds only what the runner image holds.

    ``conftest`` derives REPO_ROOT from the compose file's parent, and takes that
    file's path from FORA_E2E_COMPOSE_FILE when it is set. Pointing that variable
    at a directory that holds, of ``scripts/``, only the key library the image
    copies reproduces the container without a container: every path the guard
    suites reach for is absent, and the only correct response is to skip them
    and collect everything else.

    ``--collect-only`` is load-bearing twice over. It imports every module, which
    is the whole subject here, and it executes no test, so the inner run cannot
    reach this case and recurse into itself.
    """
    fake_root = tmp_path / "runner-root"
    (fake_root / "scripts" / "lib").mkdir(parents=True)
    # The file conftest resolves REPO_ROOT from, whose content is never read, and
    # the one file of scripts/ the runner image copies.
    (fake_root / "docker-compose.e2e.yml").touch()
    (fake_root / "scripts" / "lib" / ED25519_KEYS.name).symlink_to(ED25519_KEYS)

    env = dict(os.environ)
    env["FORA_E2E_COMPOSE_FILE"] = str(fake_root / "docker-compose.e2e.yml")

    proc = run_command(
        [sys.executable, "-m", "pytest", "-q", "--collect-only", str(HARNESS_DIR)],
        cwd=HARNESS_DIR.parent,
        timeout=_COLLECT_TIMEOUT,
        env=env,
    )

    combined = proc.stdout + proc.stderr
    # Three outcomes have to be told apart, and the exit status alone separates
    # none of them: a collection error and a plain usage mistake in the command
    # above both exit non-zero, and a run that imported nothing at all would exit
    # 0. The wording assertions are what distinguish the three.
    #
    # Matched against pytest's OWN markers, not the substring "error" anywhere in
    # the output. That output lists every collected node id, so a bare substring
    # match forbids the word "error" in any test name in the package — which is a
    # normal word for a test about an error detail, and cost one an afternoon.
    # A collection failure prints "ERROR <module>" in the short summary and
    # "Interrupted: N error(s) during collection"; neither can collide with a
    # lowercase node id.
    aborted = _collection_aborted(combined)
    assert not aborted, (
        "importing the harness raised with only the runner image's files, so pytest aborted "
        "collection and NO test in the package would run. Something now reads the "
        f"shared definition at module scope; move it into a test body.\n\n{combined}"
    )
    assert proc.returncode == 0, combined
    # Only meaningful once `aborted` is empty: pytest prints "N tests collected,
    # 1 error" on the failing path too, so this line alone separates nothing.
    assert "tests collected" in combined, combined


@pytest.mark.stack_isolation("shared-without-cleanup")
def test_the_abort_detector_reads_pytests_markers_not_the_word_error() -> None:
    """The detector fires on a real abort and stays quiet on a clean run.

    Three cases, and the first is the one that matters. A clean collection lists
    every node id it found, and a package that tests error handling has the word
    "error" all through those ids -- so a detector matching the bare substring
    reports an abort on a run where nothing went wrong. The other two are the two
    spellings pytest actually uses to say collection stopped.

    Drives the pure function rather than the subprocess: the subprocess can only
    produce the passing case, which is exactly why the failing ones were never
    seen.
    """
    clean = (
        "harness/test_error_detail.py::test_error_reason_is_decoded PASSED\n"
        "harness/test_guards_denial_reason_key.py::test_no_camelcase_error_key PASSED\n"
        "2 tests collected in 0.42s"
    )
    assert _collection_aborted(clean) == [], (
        "reported an abort on a clean run whose node ids merely contain the word "
        "'error' -- the detector is matching text, not pytest's markers"
    )

    short_summary = "ERROR harness/test_seed.py\n1 error in 0.11s"
    assert _collection_aborted(short_summary) == ["ERROR harness/test_seed.py"]

    interrupted = "!!!! Interrupted: 2 errors during collection !!!!"
    assert _collection_aborted(interrupted) == [interrupted]


def _deep_parent_walks(tree: ast.AST, *, sanctioned: str | None = None) -> list[int]:
    """Return the lines of ``tree`` that index ``.parents`` past ``_DEEPEST_PARENT``.

    Only a literal integer index is read; no module here walks by a computed one.
    ``sanctioned`` names a function whose body is not read. Pure so the test below
    can drive it with sources that contain the shape.
    """
    exempt: set[int] = set()
    for node in ast.walk(tree):
        if isinstance(node, ast.FunctionDef | ast.AsyncFunctionDef) and node.name == sanctioned:
            exempt |= {id(inner) for inner in ast.walk(node)}
    return sorted(
        node.lineno
        for node in ast.walk(tree)
        if id(node) not in exempt
        and isinstance(node, ast.Subscript)
        and isinstance(node.value, ast.Attribute)
        and node.value.attr == "parents"
        and isinstance(node.slice, ast.Constant)
        and type(node.slice.value) is int
        and node.slice.value > _DEEPEST_PARENT
    )


@pytest.mark.stack_isolation("shared-without-cleanup")
def test_no_harness_module_indexes_parents_past_the_runner_depth() -> None:
    """No module in the package walks up to the repository through ``.parents``.

    The collection run above cannot catch this, because the walk resolves on any
    host checkout and raises only at the runner's shallower path.
    """
    module, function = _SANCTIONED_WALK
    walks = [
        f"{path.relative_to(HARNESS_DIR).as_posix()}:{line}"
        for path in sorted(HARNESS_DIR.rglob("*.py"))
        for line in _deep_parent_walks(
            ast.parse(path.read_text(encoding="utf-8"), filename=str(path)),
            sanctioned=function if path == HARNESS_DIR / module else None,
        )
    ]
    assert not walks, (
        f"these index .parents past {_DEEPEST_PARENT}, which raises IndexError in the "
        "runner image, where the harness is /runner/harness, and aborts collection "
        "for the whole tier. Import REPO_ROOT from ._compose and skip the module "
        f"when the files it reads are absent: {walks}"
    )


@pytest.mark.stack_isolation("shared-without-cleanup")
def test_the_parents_scan_reports_a_deep_walk_and_honours_only_the_sanctioned_one() -> None:
    """The scan reports a deep walk at module scope and in a body, and only there."""
    source = (
        "from pathlib import Path\n"
        "HARNESS = Path(__file__).resolve().parent\n"
        "REPO = HARNESS.parents[2]\n"
        "E2E = Path(__file__).resolve().parents[1]\n"
        "def resolve_compose_file():\n"
        "    return Path(__file__).resolve().parents[3]\n"
        "def elsewhere():\n"
        "    return HARNESS.parents[3]\n"
    )
    tree = ast.parse(source)
    assert _deep_parent_walks(tree) == [3, 6, 8]
    assert _deep_parent_walks(tree, sanctioned="resolve_compose_file") == [3, 8]
