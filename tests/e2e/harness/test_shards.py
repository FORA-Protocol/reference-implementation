"""The shard assignment and the check that a sharded run ran every test exactly once.

``assign`` decides which stack runs which file, and ``coverage_errors`` is what
fails a sharded run that lost or repeated a test. Both are pure functions over
file names and node IDs. No stack needed.
"""

from __future__ import annotations

import json
from pathlib import Path

import pytest

from .shards import _WEIGHTS_FILE, PINNED, SHARDS, _FileSeconds, assign
from .shard_report import coverage_errors, file_seconds

pytestmark = pytest.mark.stack_isolation("isolated")


def test_every_file_gets_one_shard_and_pinned_files_keep_theirs() -> None:
    weights = json.loads(_WEIGHTS_FILE.read_text())
    files = [*weights, "harness/test_brand_new.py"]
    owner = assign(files, weights)
    assert set(owner) == set(files)
    assert set(owner.values()) == set(SHARDS)
    for path, shard in PINNED.items():
        assert owner[path] == shard


def test_unpinned_files_go_to_the_least_loaded_shard_largest_first() -> None:
    files = ["harness/a.py", "harness/b.py", "harness/c.py", *PINNED]
    weights = dict.fromkeys(PINNED, 100.0) | {"harness/a.py": 30.0, "harness/b.py": 20.0}
    owner = assign(files, weights)
    # Every shard starts at 100 s from its one pinned file: a (30 s) goes to the
    # first, b (20 s) to the second, and c (the 5 s default) to the third, the
    # first shard that still holds 100 s.
    assert [owner[f] for f in ("harness/a.py", "harness/b.py", "harness/c.py")] == [
        SHARDS[0],
        SHARDS[1],
        SHARDS[2],
    ]
    assert assign(list(reversed(files)), weights) == owner
    # A file named once per test in it still counts once.
    assert assign(files + [next(iter(PINNED))] * 20, weights) == owner


def _record(shard: str, collected: list[str], selected: list[str]) -> dict:
    return {"shard": shard, "collected": collected, "selected": selected}


def _covering(suite: list[str]) -> list[dict]:
    """One record per shard; the first shard ran the whole suite."""
    return [_record(s, suite, suite if i == 0 else []) for i, s in enumerate(SHARDS)]


def test_a_run_that_covers_the_suite_once_passes() -> None:
    assert coverage_errors(_covering(["t::a", "t::b"])) == []


def test_a_lost_repeated_or_foreign_test_and_a_missing_shard_are_each_refused() -> None:
    suite = ["t::a", "t::b"]
    lost = _covering(suite)
    lost[0]["selected"] = ["t::a"]
    assert coverage_errors(lost) == ["t::b ran in no shard"]

    repeated = _covering(suite)
    repeated[1]["selected"] = ["t::b"]
    assert coverage_errors(repeated) == ["t::b ran in 2 shards"]

    other = _covering(suite)
    other[-1]["collected"] = ["t::a"]
    assert coverage_errors(other) == [
        f"shard {SHARDS[-1]} collected a different suite than shard {SHARDS[0]}"
    ]

    missing = _covering(suite)[1:]
    missing[0]["selected"] = suite
    assert coverage_errors(missing) == [f"shard {SHARDS[0]} left no record"]


def test_the_seconds_of_each_file_are_added_up_and_written_when_the_run_ends(
    tmp_path: Path,
) -> None:
    out = tmp_path / "seat.seconds.json"
    timer = _FileSeconds(out)
    for nodeid, seconds in [
        ("harness/test_a.py::test_one", 1.2),
        ("harness/test_a.py::test_two[x]", 2.0),
        ("harness/test_b.py::test_three", 0.04),
    ]:
        report = pytest.TestReport(
            nodeid=nodeid,
            location=(nodeid, 0, nodeid),
            keywords={},
            outcome="passed",
            longrepr=None,
            when="call",
            duration=seconds,
        )
        timer.pytest_runtest_logreport(report)
    timer.pytest_sessionfinish()
    assert json.loads(out.read_text()) == {"harness/test_a.py": 3.2, "harness/test_b.py": 0.0}


def test_the_shards_seconds_combine_into_one_weights_table() -> None:
    tables = [
        {"harness/test_b.py": 2.0, "harness/test_a.py": 1.0},
        {"harness/test_c.py": 4.0, "harness/test_a.py": 0.5},
    ]
    assert file_seconds(tables) == {
        "harness/test_a.py": 1.5,
        "harness/test_b.py": 2.0,
        "harness/test_c.py": 4.0,
    }
    assert list(file_seconds(tables)) == [
        "harness/test_a.py",
        "harness/test_b.py",
        "harness/test_c.py",
    ]
