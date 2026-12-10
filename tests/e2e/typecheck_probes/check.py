"""mypy refuses the forms the harness types exist to refuse, before anything runs.

Pairs of probe modules sit beside this script, ``X_clean.py`` and ``X_bad.py``.
Each bad probe's docstring states the form mypy must refuse, and marks each
line it must refuse with ``# expect: <code>``; its clean twin holds the accepted
form. This script runs mypy over every pair it finds, so a new pair is read
without editing it. A half without its twin, or a bad probe with no marker, is a
failure: neither could fail on its own. The result must be exactly the errors
the bad probes mark, nothing in the clean probes, and exit status 1. A harness
package mypy cannot find counts as a failure too: the configuration ignores
missing imports, so ``Obligation`` and ``KeptKey`` would become ``Any`` and mypy
would report nothing at all.

``make typecheck`` runs this right after the main mypy pass, which leaves the
cache warm. It is not in the per-commit pytest tier because mypy already runs in
this target, and a cold mypy run cost that tier about five seconds.

Exits 0 when mypy reports exactly the marked errors, 1 otherwise.
"""

from __future__ import annotations

import os
import re
import sys
from pathlib import Path

from mypy import api

_HERE = Path(__file__).resolve().parent
_E2E_ROOT = _HERE.parent
_HALVES = ("_clean.py", "_bad.py")
_EXPECT = re.compile(r"#\s*expect:\s*([a-z-]+)\s*$")
_ERROR = re.compile(r"^(.+?):(\d+): error: .*\[([a-z-]+)\]$", re.M)

Finding = tuple[str, int, str]


def probe_pairs() -> tuple[list[Path], list[str]]:
    """The probe modules beside this script, and the name of each half with no pair."""
    names = {probe.name.removesuffix(half) for half in _HALVES for probe in _HERE.glob(f"*{half}")}
    probes = sorted(_HERE / f"{name}{half}" for name in names for half in _HALVES)
    return [p for p in probes if p.exists()], [p.name for p in probes if not p.exists()]


def expected_errors(probes: list[Path]) -> list[Finding]:
    """Every ``# expect: <code>`` marker in the probes, as (file, line, code)."""
    found = []
    for probe in probes:
        for number, line in enumerate(probe.read_text(encoding="utf-8").splitlines(), 1):
            marker = _EXPECT.search(line)
            if marker:
                found.append((probe.name, number, marker.group(1)))
    return sorted(found)


def main() -> int:
    probes, unpaired = probe_pairs()
    if unpaired:
        print(f"FAIL  each probe needs its clean and bad half; missing: {unpaired}")
        return 1
    want = expected_errors(probes)
    marked = {name for name, _, _ in want}
    unmarked = [p.name for p in probes if p.name.endswith("_bad.py") and p.name not in marked]
    if unmarked:
        print(f"FAIL  a bad probe marks no line '# expect:', so it cannot fail: {unmarked}")
        return 1
    # mypy finds the harness package through the working directory.
    os.chdir(_E2E_ROOT)
    stdout, stderr, status = api.run(
        [
            "--config-file",
            str(_E2E_ROOT / "pyproject.toml"),
            "--no-error-summary",
            "--show-error-codes",
            *(str(probe) for probe in probes),
        ]
    )
    got = sorted(
        (Path(m.group(1)).name, int(m.group(2)), m.group(3)) for m in _ERROR.finditer(stdout)
    )
    if got != want or status != 1:
        print(
            f"FAIL  mypy did not refuse exactly the marked lines: expected {want}, "
            f"got {got} (exit status {status})\n{stdout}{stderr}"
        )
        return 1
    print(f"PASS  mypy refuses each marked line in the probes, and nothing else ({len(want)})")
    return 0


if __name__ == "__main__":
    sys.exit(main())
