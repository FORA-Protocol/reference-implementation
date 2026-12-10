"""Guard: the sites service reads X-Forwarded-Proto and its peer as the shared vectors say.

testdata/forwarded-proto-vectors.json is the one statement of how a service
behind the stack's trusted front reads the client's scheme, the platform's own
rule (runhttp.ForwardedProto, tested against the same file, as is the edges'
scheme front). testdata/trusted-peer-vectors.json does the same for how a
connection's address is matched with the trusted peer (the capture proxy and the
scheme front are tested against it too). The sites service is a stub server, not
a package, so its readers are loaded from its file and run over every case.

Host tier: the runner image carries neither the vectors nor the stub servers.
"""

from __future__ import annotations

import importlib.util
import json
import os
import sys
from types import ModuleType

import pytest

from .conftest import REPO_ROOT
from .guard_harness import guard_marks, run_command

_VECTORS = REPO_ROOT / "testdata" / "forwarded-proto-vectors.json"
_PEER_VECTORS = REPO_ROOT / "testdata" / "trusted-peer-vectors.json"
_SITES = REPO_ROOT / "tests" / "e2e" / "sites" / "server.py"

pytestmark = guard_marks(
    skip_when=not (_VECTORS.is_file() and _PEER_VECTORS.is_file() and _SITES.is_file()),
    reason="testdata/ and the sites stub server are not in the runner image; the host tier runs this",
)

#: testdata/trusted-peer-vectors.json, read once: its matching cases and the peers
#: refused at start. Empty where the file is absent, the runner image, which the
#: skip above already answers.
_PEER = (
    json.loads(_PEER_VECTORS.read_text())
    if _PEER_VECTORS.is_file()
    else {"cases": [], "accepted_at_start": [], "refused_at_start": []}
)


def _sites(monkeypatch: pytest.MonkeyPatch, peer: str = "127.0.0.1") -> ModuleType:
    """The sites server's module, imported with the two settings it reads at import.

    The trusted peer is read when the module is imported, as when the server
    starts, so a peer it refuses stops the import.
    """
    monkeypatch.setenv("SITE_ZONE", "sites.example")
    monkeypatch.setenv("SCHEME_FRONT_TRUSTED_PEER", peer)
    spec = importlib.util.spec_from_file_location("sites_server", _SITES)
    assert spec is not None and spec.loader is not None
    module = importlib.util.module_from_spec(spec)
    # Its dataclasses resolve their module by name while they are built.
    monkeypatch.setitem(sys.modules, spec.name, module)
    spec.loader.exec_module(module)
    return module


def test_the_sites_service_reads_the_forwarded_scheme_as_the_vectors_say(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    cases = json.loads(_VECTORS.read_text())["cases"]
    assert cases
    forwarded_https = _sites(monkeypatch).forwarded_https
    wrong = [c["name"] for c in cases if forwarded_https(c["lines"]) != c["https"]]
    assert not wrong, f"read differently from the shared vectors: {wrong}"


def test_the_sites_service_matches_its_trusted_peer_as_the_vectors_say(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    cases = _PEER["cases"]
    assert cases
    peer_address = _sites(monkeypatch).peer_address
    wrong = [c["name"] for c in cases if (peer_address(c["address"]) == c["trusted"]) != c["match"]]
    assert not wrong, f"matched differently from the shared vectors: {wrong}"


def test_the_shared_vectors_hold_peers_accepted_and_refused_at_start() -> None:
    """The start cases below are parametrized from these lists; an empty list would
    run none of them and still pass."""
    assert _PEER["accepted_at_start"] and _PEER["refused_at_start"], _PEER.keys()


@pytest.mark.parametrize("case", _PEER.get("accepted_at_start", []), ids=lambda case: case["name"])
def test_the_sites_service_starts_with_a_peer_a_caller_can_match(
    case: dict[str, str], monkeypatch: pytest.MonkeyPatch
) -> None:
    assert _sites(monkeypatch, case["trusted"]).TRUSTED_PEER == case["trusted"]


@pytest.mark.parametrize(
    "case",
    _PEER["refused_at_start"],
    ids=lambda case: case["name"],
)
def test_the_sites_service_refuses_to_start_with_a_peer_no_caller_could_match(
    case: dict[str, str],
) -> None:
    """The server, started as the stack starts it, stops at start on each refused peer."""
    env = {**os.environ, "SITE_ZONE": "sites.example", "SCHEME_FRONT_TRUSTED_PEER": case["trusted"]}
    done = run_command([sys.executable, str(_SITES)], env=env)
    assert done.returncode != 0, done.stdout
    assert "would match no caller" in done.stderr, done.stderr
