"""Split the suite into shards, one shard per stack, chosen by ``--e2e-shard``.

Each shard runs on a fresh stack of its own, so the shards can run at the same
time without sharing any state. Within a shard the tests run in collection order,
as in an unsharded run, so a file's tests keep their order and a stateful journey
stays on one stack.

Every collected test file belongs to exactly one shard:

- a file named in ``PINNED`` runs in that shard. Each of the four longest files
  gets a shard of its own: ``seat`` the seat setup journey, ``publish`` seat
  publishing, ``revocation`` the MCP revocation test, which waits out the
  identity directory's cache lifetime, and ``freshness`` the replay test, which
  resends one request for the signature's whole validity window;
- every other file goes to the shard with the least expected time so far, largest
  file first, using the per-file seconds in ``shard_weights.json`` (5 s for a file
  that has none).

The assignment depends only on the collected file names and the weights, so every
shard computes the same assignment from the same checkout. Without
``--e2e-shard`` the plugin does nothing and the whole suite runs.

The shard is a command-line option, not an environment variable, so a pytest run
that a test starts in a subprocess runs unsharded, as it would outside a shard.

With ``--e2e-shard-out`` the shard writes ``<shard>.nodes.json`` there: every
collected node ID and the ones this shard kept. The obligation report writes the
shard's claims beside it. The shard also writes ``<shard>.seconds.json``: the
seconds each of its test files took, setup, call and teardown of every test
added up. ``harness.shard_report`` checks that the shards of one run together
ran every test exactly once, combines their obligation claims, prints each
shard's total seconds and writes every file's seconds to ``shard_weights.json``.

Updating the weights. The weights only decide how evenly the shards are
loaded; a stale or missing weight never loses a test. When the shard totals the
report prints drift apart, or after adding a test file that takes minutes, run
the shards (``make test-e2e-shards``) and then the report (from ``tests/e2e``:
``uv run python -m harness.shard_report ../../logs/e2e-shard/*/``), or take
both from a CI run. Copy the ``shard_weights.json`` whose path the report
prints (under ``logs/e2e-shard/``) over ``tests/e2e/harness/shard_weights.json``,
from a run in which every shard passed. A file as long as the pinned ones
should get a shard of its own: add the shard to ``SHARDS``, the file to
``PINNED``, and the shard name to the ``E2E_SHARDS`` list the run is started
with.
"""

from __future__ import annotations

import json
from pathlib import Path

import pytest

#: Every shard. A sharded run must run each of them once.
SHARDS = ("seat", "publish", "revocation", "freshness")

PINNED = {
    "harness/test_runtime_seat_setup.py": "seat",
    "harness/test_runtime_seat_publish.py": "publish",
    "harness/obligations/test_mcp_revocation.py": "revocation",
    "harness/obligations/test_signature_freshness.py": "freshness",
}

#: The seconds assumed for a file the weights table does not list.
DEFAULT_WEIGHT = 5.0

_WEIGHTS_FILE = Path(__file__).with_name("shard_weights.json")


def assign(files: list[str], weights: dict[str, float]) -> dict[str, str]:
    """Map each file to its shard: pinned files first, the rest greedily by weight.

    ``files`` may name a file once per test in it; each file counts once.
    """
    load = dict.fromkeys(SHARDS, 0.0)
    out: dict[str, str] = {}
    for path in sorted(set(files)):
        if path in PINNED:
            out[path] = PINNED[path]
            load[PINNED[path]] += weights.get(path, DEFAULT_WEIGHT)
    rest = sorted(
        (f for f in set(files) if f not in PINNED),
        key=lambda f: (-weights.get(f, DEFAULT_WEIGHT), f),
    )
    for path in rest:
        shard = min(SHARDS, key=lambda s: (load[s], SHARDS.index(s)))
        out[path] = shard
        load[shard] += weights.get(path, DEFAULT_WEIGHT)
    return out


def pytest_addoption(parser: pytest.Parser) -> None:
    group = parser.getgroup("e2e shards")
    group.addoption("--e2e-shard", choices=SHARDS, help="run only this shard of the suite")
    group.addoption("--e2e-shard-out", help="directory for the shard's node and claim records")


class _FileSeconds:
    """Adds up the seconds each test file takes and writes them when the run ends.

    Under pytest-xdist every test report also reaches the controller, which
    finishes after every worker, so the file left on disk is the controller's,
    as for the obligation report.
    """

    def __init__(self, path: Path) -> None:
        self._path = path
        self._seconds: dict[str, float] = {}

    def pytest_runtest_logreport(self, report: pytest.TestReport) -> None:
        file = report.nodeid.split("::", 1)[0]
        self._seconds[file] = self._seconds.get(file, 0.0) + report.duration

    def pytest_sessionfinish(self) -> None:
        table = {f: round(s, 1) for f, s in sorted(self._seconds.items())}
        self._path.parent.mkdir(parents=True, exist_ok=True)
        self._path.write_text(json.dumps(table, indent=1) + "\n")


def pytest_configure(config: pytest.Config) -> None:
    shard = config.getoption("e2e_shard")
    out = config.getoption("e2e_shard_out")
    if shard and out:
        config.pluginmanager.register(_FileSeconds(Path(out) / f"{shard}.seconds.json"))


def _file_of(item: pytest.Item) -> str:
    return item.nodeid.split("::", 1)[0]


@pytest.hookimpl(trylast=True)
def pytest_collection_modifyitems(config: pytest.Config, items: list[pytest.Item]) -> None:
    shard = config.getoption("e2e_shard")
    if not shard:
        return
    weights: dict[str, float] = json.loads(_WEIGHTS_FILE.read_text())
    owner = assign([_file_of(item) for item in items], weights)
    collected = [item.nodeid for item in items]
    kept = [item for item in items if owner[_file_of(item)] == shard]
    dropped = [item for item in items if owner[_file_of(item)] != shard]
    items[:] = kept
    config.hook.pytest_deselected(items=dropped)
    out = config.getoption("e2e_shard_out")
    if out:
        record = {"shard": shard, "collected": collected, "selected": [i.nodeid for i in kept]}
        Path(out).mkdir(parents=True, exist_ok=True)
        (Path(out) / f"{shard}.nodes.json").write_text(json.dumps(record, indent=1))
