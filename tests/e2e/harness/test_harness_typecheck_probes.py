"""typecheck_probes/check.py fails on a probe that could never fail.

check.py finds the probe pairs beside it. A half without its twin, or a bad probe
that marks no line ``# expect:``, would be read by mypy without ever being able to
fail, so check.py refuses both before it runs mypy. Each case runs a copy of
check.py, through its command line, beside the planted probes: the same script
``make typecheck`` runs, with nothing added to it for the test.
"""

from __future__ import annotations

import shutil
import sys
from pathlib import Path

import pytest

from .ast_scan import E2E_ROOT
from .guard_harness import REPOSITORY_CHECKOUT, guard_marks, run_command

_CHECK = E2E_ROOT / "typecheck_probes" / "check.py"

# The runner image copies the harness but not typecheck_probes; make typecheck
# runs check.py on the host, so this does too.
pytestmark = guard_marks(
    skip_when=not REPOSITORY_CHECKOUT,
    reason="typecheck_probes/check.py runs on the host, in make typecheck",
)

_MARKED = "x: int = 'a'  # expect: assignment\n"
_UNMARKED = "x: int = 1\n"

_CASES = {
    "a bad half with no clean twin": (
        {"lone_bad.py": _MARKED},
        "each probe needs its clean and bad half; missing: ['lone_clean.py']",
    ),
    "a clean half with no bad twin": (
        {"lone_clean.py": _UNMARKED},
        "each probe needs its clean and bad half; missing: ['lone_bad.py']",
    ),
    "a bad probe that marks no line": (
        {"quiet_clean.py": _UNMARKED, "quiet_bad.py": _UNMARKED},
        "a bad probe marks no line '# expect:', so it cannot fail: ['quiet_bad.py']",
    ),
}


@pytest.mark.parametrize("case", list(_CASES))
def test_check_refuses_a_probe_that_cannot_fail(tmp_path: Path, case: str) -> None:
    probes, message = _CASES[case]
    probe_dir = tmp_path / "typecheck_probes"
    probe_dir.mkdir()
    shutil.copy(_CHECK, probe_dir / "check.py")
    for name, text in probes.items():
        (probe_dir / name).write_text(text)
    done = run_command([sys.executable, str(probe_dir / "check.py")])
    assert done.returncode == 1, done.stdout + done.stderr
    assert f"FAIL  {message}" in done.stdout, done.stdout
