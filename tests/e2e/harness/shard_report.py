"""Check and combine the shards of one sharded run (``harness.shards``).

    python -m harness.shard_report <dir>...

Each directory holds the records shards wrote with ``--e2e-shard-out``:
``<shard>.nodes.json`` and ``<shard>.claims.json``. The check fails, with exit
status 1, when a shard is missing, when two shards collected different suites,
or when a collected test ran in no shard or in more than one. Then the claims of
every shard are combined and the obligation states of the whole run are derived
and printed, as an unsharded run's report prints them, and written to
``obligation-report.json`` in the first directory. Last, each shard's total
seconds from its ``<shard>.seconds.json`` are printed, and every file's seconds
are written to ``shard_weights.json`` in the first directory, the file that
updates the shard weights (see ``harness.shards``).
"""

from __future__ import annotations

import json
import sys
from collections import Counter
from pathlib import Path

from .obligation_registry import (
    REGISTRY,
    REPORT_FILE,
    derive_states,
    group_claims,
    summary_lines,
    write_report,
)
from .shards import SHARDS


def coverage_errors(records: list[dict]) -> list[str]:
    """Every way the shard records fail to cover the suite exactly once."""
    errors: list[str] = []
    seen = Counter(r["shard"] for r in records)
    errors += [f"shard {s} left no record" for s in SHARDS if s not in seen]
    errors += [f"shard {s} left {n} records" for s, n in seen.items() if n > 1]
    if not records:
        return errors
    suite = set(records[0]["collected"])
    errors += [
        f"shard {r['shard']} collected a different suite than shard {records[0]['shard']}"
        for r in records[1:]
        if set(r["collected"]) != suite
    ]
    ran = Counter(node for r in records for node in r["selected"])
    errors += [f"{node} ran in no shard" for node in sorted(suite - set(ran))]
    errors += [f"{node} ran in {n} shards" for node, n in sorted(ran.items()) if n > 1]
    return errors


#: The file the report writes every test file's measured seconds to.
WEIGHTS_FILE = "shard_weights.json"


def file_seconds(tables: list[dict[str, float]]) -> dict[str, float]:
    """Every shard's seconds per test file in one table, in the weights file's shape."""
    out: dict[str, float] = {}
    for table in tables:
        for path, seconds in table.items():
            out[path] = round(out.get(path, 0.0) + seconds, 1)
    return dict(sorted(out.items()))


def _report_seconds(paths: list[Path]) -> None:
    """Print each shard's total seconds and write the combined weights file."""
    tables: list[dict[str, float]] = []
    for path in (p for d in paths for p in sorted(d.glob("*.seconds.json"))):
        table = json.loads(path.read_text())
        tables.append(table)
        shard = path.name.removesuffix(".seconds.json")
        print(f"shard {shard}: {sum(table.values()):.0f} s in {len(table)} files")
    if paths and tables:
        weights = paths[0] / WEIGHTS_FILE
        weights.write_text(json.dumps(file_seconds(tables), indent=1) + "\n")
        print(f"measured weights written to {weights}")


def main(dirs: list[str]) -> int:
    paths = [Path(d) for d in dirs]
    records = [json.loads(p.read_text()) for d in paths for p in sorted(d.glob("*.nodes.json"))]
    errors = coverage_errors(records)
    total = len(records[0]["collected"]) if records else 0
    print(f"shards: {len(records)} of {len(SHARDS)}, {total} tests collected")
    claimed: list[tuple[str, str, bool, bool]] = []
    skipped: dict[str, str] = {}
    for path in (p for d in paths for p in sorted(d.glob("*.claims.json"))):
        raw = json.loads(path.read_text())
        claimed += [(str(n), str(o), bool(s), bool(g)) for n, o, s, g in raw["claims"]]
        skipped.update(raw["skipped"])
    statuses = derive_states(REGISTRY, group_claims(claimed, skipped))
    if paths:
        write_report(paths[0] / REPORT_FILE, statuses)
    print("obligations, all shards combined:")
    print("\n".join(summary_lines(statuses)))
    _report_seconds(paths)
    for error in errors:
        print(f"shard coverage: {error}", file=sys.stderr)
    return 1 if errors else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
