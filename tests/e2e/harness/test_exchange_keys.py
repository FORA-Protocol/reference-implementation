"""The e2e Exchanges' private keys, as the rsa-keygen one-shot leaves them in the stack.

The keys sit in the rsa-keys volume, which the Exchanges, the aws-edge shim and the
runner mount read-only. Each private key is a service key: root owns it and the
Exchanges' group, 65532, reads it, so an Exchange cannot write the key it reads;
only the RSA public halves are open to every service. The modes of the keys in that
volume are read inside aws-edge, a service that mounts the volume and carries
``stat``, so the test reads the files the stack runs on.

exchange-a reads the keys of the seats it boots with from the seats volume:
rsa-keygen copies exchange-a's Ed25519 key into each seat's folder, under the ref
the seat's row names, as a service key too. The runner mounts the same seats volume,
so those copies, and the key they copy, are read in the runner.
"""

from __future__ import annotations

import stat
from pathlib import Path

import pytest

from ._compose import exec_in_service
from .exchange_boot_fixtures import read_boot_fixture
from .lambda_edge import delivery_key_from_pem
from .seat_setup import SEAT_DIR

pytestmark = pytest.mark.stack_isolation("shared-without-cleanup")

_READER = "aws-edge"
#: A service key's mode and owner, as ``stat -c "%a %u:%g"`` prints them. Written
#: out here, not taken from the key library, so a change to the library's value
#: fails these tests instead of moving their expectation with it.
_SERVICE_KEY = "640 0:65532"
#: exchange-a's Ed25519 key, which each of its seats' key files copies.
_EXCHANGE_A_KEY = Path("/rsa-keys/ed25519-private.pem")
_PRIVATE = [
    "rsa-private.pem",
    "ed25519-private.pem",
    "rsa-b-private.pem",
    "ed25519-b-private.pem",
    "rsa-c-private.pem",
    "ed25519-c-private.pem",
    "ed25519-d-private.pem",
]
_PUBLIC = ["rsa-public.pem", "rsa-b-public.pem", "rsa-c-public.pem"]


def _modes_and_owners(names: list[str]) -> dict[str, str]:
    """``{name: "<mode> <uid>:<gid>"}`` for each file of the rsa-keys volume, read inside aws-edge."""
    paths = [f"/rsa-keys/{name}" for name in names]
    exit_code, output = exec_in_service(_READER, ["stat", "-c", "%n %a %u:%g", *paths])
    assert exit_code == 0, f"stat in {_READER} failed: {output}"
    found = {}
    for line in output.splitlines():
        path, mode, uid = line.split()
        found[path.rsplit("/", 1)[-1]] = f"{mode} {uid}"
    return found


def test_each_exchange_private_key_is_roots_and_read_by_the_exchanges_group() -> None:
    found = _modes_and_owners(_PRIVATE)
    assert found == dict.fromkeys(_PRIVATE, _SERVICE_KEY), found


def test_the_rsa_public_halves_are_open_to_every_service() -> None:
    found = _modes_and_owners(_PUBLIC)
    assert found == dict.fromkeys(_PUBLIC, "444 0:0"), found


def test_each_seat_exchange_a_boots_with_holds_its_key_as_a_service_key() -> None:
    """Each seat in exchange-a's boot fixture holds exchange-a's own key, under the
    ref its row names, as a service key. The keys are compared by thumbprint, so no
    key bytes reach a failure message, and delivery_key_from_pem reads each file
    through the service-key keep check."""
    seats = read_boot_fixture("exchange")["seats"]
    assert seats, "exchange-a's boot fixture names no seat"
    copies = {
        str(seat["tenant_id"]): SEAT_DIR
        / "tenants"
        / str(seat["tenant_id"])
        / "keys"
        / str(seat["ed25519_key_ref"])
        for seat in seats
    }
    found = {}
    for tenant, path in copies.items():
        info = path.lstat()
        found[tenant] = f"{stat.S_IMODE(info.st_mode):o} {info.st_uid}:{info.st_gid}"
    assert found == dict.fromkeys(copies, _SERVICE_KEY), found
    want = delivery_key_from_pem(_EXCHANGE_A_KEY).kid
    kids = {tenant: delivery_key_from_pem(path).kid for tenant, path in copies.items()}
    assert kids == dict.fromkeys(copies, want), kids
