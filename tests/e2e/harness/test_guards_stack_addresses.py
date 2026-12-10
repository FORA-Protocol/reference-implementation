"""Guard: every address an e2e stack can hold passes the SDK's SSRF guard.

The e2e stack emulates a real deployment with the SDK's SSRF guard switched on,
and the guard refuses every private, shared, loopback, documentation and
benchmarking range. So the stack's addresses have to be public ones, the way a
real deployment's peers are. ``scripts/e2e-stack.sh`` takes each stack's /24
from ``STACK_BLOCK``, a /16 of allocated public space, and its header says why.

This guard asks the SDK itself. For every /24 the script can hand a stack, it
puts each static address the compose files give out (``${FORA_E2E_NET}.<n>``)
and both ends of Docker's automatic range (.1 and .127) through
``fora_sdk.resolvers.blocked_address``, the classifier the guarded client dials
through. A change of block, or a new blocked range in the SDK, then fails here
instead of turning every guarded fetch in a run into a refusal.

Pure file reading: no stack, no Docker.
"""

from __future__ import annotations

import re
from collections.abc import Iterable

from fora_sdk.resolvers import blocked_address

from ._compose import stack_files
from .conftest import REPO_ROOT
from .guard_harness import guard_marks

_E2E_STACK = REPO_ROOT / "scripts" / "e2e-stack.sh"

# The assignment the script reads its block from: two octets, a /16.
_BLOCK_LINE = re.compile(r'^STACK_BLOCK="(?P<block>\d{1,3}\.\d{1,3})"$', re.MULTILINE)

# A static address in a compose file: the host number after the prefix variable.
_STATIC_ADDRESS = re.compile(r"\$\{FORA_E2E_NET\}\.(\d{1,3})(?![\w.])")

# Both ends of the lower half of the /24, which the script leaves to Docker
# (--ip-range .0/25) for containers that name no address of their own.
_AUTOMATIC_ENDS = (1, 127)

pytestmark = guard_marks(skip_when=not _E2E_STACK.is_file())


def _stack_block() -> str:
    match = _BLOCK_LINE.search(_E2E_STACK.read_text())
    assert match, f"{_E2E_STACK} sets no STACK_BLOCK of two octets"
    return match.group("block")


def _static_hosts() -> set[int]:
    hosts = {int(n) for path in stack_files() for n in _STATIC_ADDRESS.findall(path.read_text())}
    assert hosts, "no ${FORA_E2E_NET}.<n> address found in the stack's compose files"
    return hosts


def _blocked(block: str, hosts: Iterable[int]) -> list[str]:
    """Every address of ``block``'s /24s on ``hosts`` that the SDK's guard refuses."""
    return [
        address
        for third in range(256)
        for host in sorted(hosts)
        if blocked_address(address := f"{block}.{third}.{host}")
    ]


def test_every_stack_address_passes_the_sdk_guard() -> None:
    hosts = _static_hosts() | set(_AUTOMATIC_ENDS)
    blocked = _blocked(_stack_block(), hosts)
    assert not blocked, (
        f"the SDK's SSRF guard refuses {len(blocked)} address(es) a stack can hold, "
        f"e.g. {blocked[:5]}: take STACK_BLOCK in {_E2E_STACK.name} from public space"
    )


def test_a_private_block_is_reported() -> None:
    """The check is not vacuous: Docker's own default pool fails it."""
    assert _blocked("172.18", [187])
