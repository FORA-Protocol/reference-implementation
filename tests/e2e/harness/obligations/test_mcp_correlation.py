"""Obligations MCP-009 and MCP-022: every fora_* tool at every version, and the caller's X-Request-ID.

The contract is the identity service overview of the pinned protocol module
``github.com/FORA-Protocol/protocol``
(``website/src/content/docs/components/identity/overview.mdx``), "The five tools"
and "MCP transport", and this service's runbook (``src/identity/RUNBOOK.md``) for
the correlation id: it "arrives or is created as the ``X-Request-ID`` header and
is passed outbound", and every tool returns it as ``request_id``. Structured
logging carries the same id as ``request_id`` on every line a call writes.

THE SURFACE. Every request is a raw JSON-RPC POST through ``mcp_transport.py``,
because an MCP client neither sets ``X-Request-ID`` nor shows the answer's headers.
The endpoint issues no session id, so a client that reuses its session sends the
same independent POSTs these tests send. What the identity service sent the Broker
or an Exchange is read off the stack's capture proxy (``harness.capture_proxy``,
ADR-028 D8 H12), and what it logged is read from the identity container's own JSON
log. Every test signs up agents of its own (ADR-028 D7).
"""

from __future__ import annotations

import uuid
from dataclasses import dataclass
from typing import Any

import pytest
from pydantic import BaseModel
from wire.models import (
    DiscoveryRequest,
    GetAccountStatusRequest,
    RegisterRequest,
    TransactionRequest,
    UsageReport,
)

from .._compose import await_one_log_record
from ..capture_proxy import CapturedRequest, CaptureProxy, Traffic
from ..constants import MANIFEST_PATH
from ..identity_requests import PRICED_SELLER, PRICED_URI
from ..mcp_agents import McpAgent, McpAgentFactory, assert_signed_as
from ..mcp_helpers import report_arguments
from ..mcp_transport import (
    LEGACY_VERSIONS,
    REQUEST_ID_HEADER,
    STATELESS_VERSION,
    McpHttpAnswer,
    McpHttpRequest,
    initialize,
    rpc,
    send,
    tool_call,
)
from ..obligation_registry import Obligation, obligation
from ..seed import SeededFixture
from ..seed_accounts import REGISTRATION_DATA
from ..stack_urls import StackURLs

pytestmark = pytest.mark.stack_isolation("shared-clean-fixtures")

#: The five tools the endpoint lists.
_TOOLS = {"fora_register", "fora_status", "fora_discover", "fora_execute", "fora_report"}

#: Each tool's outbound message, so its correlation id can be found on the record.
_OUTBOUND: dict[str, type[BaseModel]] = {
    "fora_status": GetAccountStatusRequest,
    "fora_register": RegisterRequest,
    "fora_discover": DiscoveryRequest,
    "fora_execute": TransactionRequest,
    "fora_report": UsageReport,
}

#: The line fora_status writes for an answer from a named Exchange.
_STATUS_LINE = "identity.mcp.status"

#: Every version, each with the handshakes it is served after: initialize for a
#: legacy version, server/discover for the stateless one, and none for either.
_VERSION_CASES = [
    *[(version, True) for version in LEGACY_VERSIONS],
    *[(version, False) for version in LEGACY_VERSIONS],
    (STATELESS_VERSION, True),
    (STATELESS_VERSION, False),
]


def _new_request_id() -> str:
    return f"e2e-{uuid.uuid4().hex}"


def _assert_logged_once(message: str, request_id: str) -> None:
    """The identity service logged one ``message`` line for the call, carrying its id once.

    The raw line is counted, not the decoded record: slog appends an attribute it
    is given twice, so a logger built from a context that already held an id would
    write two ``request_id`` keys, and decoding keeps only the last.
    """
    line, _ = await_one_log_record(
        "identity", message, matching=lambda line, _: request_id in line, what=request_id
    )
    keys = line.count('"request_id":')
    assert keys == 1, f"the {message} line carries {keys} request_id keys: {line}"
    assert f'"request_id":"{request_id}"' in line, f"the {message} line is {line}"


def _assert_manifest_read_under(traffic: Traffic, request_id: str, where: str) -> None:
    """Fail unless at least one manifest read identity sent in the call carries ``request_id``."""
    reads = [
        request
        for request in traffic.requests()
        if request.caller == "identity" and request.path.startswith(MANIFEST_PATH)
    ]
    assert reads, f"{where}: identity read no manifest under X-Request-ID {request_id!r}"
    for read in reads:
        assert read.header(REQUEST_ID_HEADER) == request_id, (
            f"{where}: identity read {read.target}{read.path} under X-Request-ID "
            f"{read.header(REQUEST_ID_HEADER)!r}"
        )


@dataclass(frozen=True)
class _Call:
    """One tool call: its structured result and the request it sent the Broker or an Exchange."""

    result: dict[str, Any]
    outbound: CapturedRequest


class _RawCaller:
    """Calls tools as one agent at one version, each request under a fresh X-Request-ID.

    It opens the session first when ``handshake`` is set, as a client does at the
    version (initialize, or server/discover), then lists the tools.
    """

    def __init__(
        self,
        stack: StackURLs,
        capture: CaptureProxy,
        agent: McpAgent,
        version: str,
        *,
        handshake: bool,
    ):
        self._stack = stack
        self._capture = capture
        self._agent = agent
        self._version = version
        if handshake:
            self._handshake()
        listed = self.send(rpc("tools/list", version=version, bearer=agent.bearer), "tools/list")
        self.contracts = listed.contracts()

    def _handshake(self) -> None:
        """Open the session the way a client does at the version; the answer echoes its own id."""
        bearer, version = self._agent.bearer, self._version
        if version == STATELESS_VERSION:
            self.send(rpc("server/discover", version=version, bearer=bearer), "server/discover")
            return
        agreed = self.send(initialize(version=version, bearer=bearer), "initialize").result()
        assert agreed.get("protocolVersion") == version, agreed

    def send(self, request: McpHttpRequest, what: str) -> McpHttpAnswer:
        """Send ``request`` under a fresh X-Request-ID; fail unless the answer echoes it."""
        return self._send_with_id(request, _new_request_id(), what)

    def _send_with_id(self, request: McpHttpRequest, request_id: str, what: str) -> McpHttpAnswer:
        """Send ``request`` under ``request_id``; fail unless the answer's header echoes it."""
        answer = send(self._stack.identity, request.with_header(REQUEST_ID_HEADER, request_id))
        assert answer.request_id == request_id, (
            f"{what} at {self._version} answered X-Request-ID {answer.request_id!r}, "
            f"want the {request_id!r} sent"
        )
        return answer

    def call(self, tool: str, arguments: dict[str, Any]) -> _Call:
        """Call ``tool``; check its id comes back, goes outbound alone and unauthorized, and is logged."""
        request_id = _new_request_id()
        traffic = self._capture.watch(request_id)
        request = tool_call(tool, arguments, version=self._version, bearer=self._agent.bearer)
        where = f"{tool} at {self._version}"
        answer = self._send_with_id(request, request_id, tool)
        result = answer.tool_result(self.contracts[tool])
        assert result.get("request_id") == request_id, (
            f"{where} returned request_id {result.get('request_id')!r}, want the {request_id!r} sent"
        )
        (outbound,) = traffic.await_carrying(_OUTBOUND[tool], caller="identity")
        assert outbound.header(REQUEST_ID_HEADER) == request_id, (
            f"{where} sent {outbound.target} X-Request-ID {outbound.header(REQUEST_ID_HEADER)!r}"
        )
        assert not outbound.header("authorization"), (
            f"{where}: the agent's bearer travelled to {outbound.target}"
        )
        if tool == "fora_register":
            _assert_manifest_read_under(traffic, request_id, where)
        if tool == "fora_status":
            _assert_logged_once(_STATUS_LINE, request_id)
        return _Call(result=result, outbound=outbound)


@pytest.mark.parametrize(
    ("version", "handshake"),
    _VERSION_CASES,
    ids=[f"{v}-{'handshake' if h else 'no-handshake'}" for v, h in _VERSION_CASES],
)
@obligation(Obligation.MCP_009, Obligation.MCP_022)
async def test_every_tool_answers_on_every_version_and_carries_the_callers_request_id(
    identity_ready: StackURLs,
    fresh_mcp_agent_factory: McpAgentFactory,
    seeded: SeededFixture,  # The seats and catalogs must exist before Register.
    capture_proxy: CaptureProxy,
    version: str,
    handshake: bool,
) -> None:
    """All five tools do their work at each version, and each echoes the caller's X-Request-ID.

    Every request carries its own X-Request-ID, the handshake and tools/list
    included, and each answer carries that id back. The agent registers at
    exchange-c, asks for its status there, discovers the priced resource exchange-c
    sells, buys it without fetching it, and reports the purchase. Each tool returns
    its call's id as ``request_id``; the one request it sent the Broker or exchange-c
    carries the same id and no bearer; at least one of fora_register's manifest reads
    from identity carries it too; and fora_status logs one line carrying the id
    once. A replay of the report, under the same idempotency key, answers the
    report_id the first call returned, so that id is the one exchange-c stored.
    """
    agent = fresh_mcp_agent_factory()
    caller = _RawCaller(identity_ready, capture_proxy, agent, version, handshake=handshake)
    assert set(caller.contracts) == _TOOLS, f"tools/list names {sorted(caller.contracts)}"

    caller.call("fora_register", {"exchange": PRICED_SELLER, "fields": REGISTRATION_DATA})
    status = caller.call("fora_status", {"exchange": PRICED_SELLER}).result
    (entry,) = status["accounts"]
    assert entry["registered"] is True, f"the registration is not reported: {entry}"
    discovered = caller.call("fora_discover", {"uris": [PRICED_URI]}).result
    (group,) = discovered["offer_groups"]
    (offer,) = group["offers"]
    executed = caller.call("fora_execute", {"offers": [offer], "embed_content": False}).result
    (item,) = executed["items"]
    assert not item.get("denial_reason"), f"the purchase was denied: {item}"
    report = report_arguments(offer["exchange"], item)
    filed = caller.call("fora_report", report).result
    assert filed.get("report_id"), f"the report was accepted with no report_id: {filed}"
    replayed = caller.call("fora_report", report).result
    assert replayed.get("report_id") == filed["report_id"], (
        f"a replay of the report answered {replayed.get('report_id')!r}, "
        f"want the {filed['report_id']!r} the first call returned"
    )


@pytest.mark.parametrize("version", [LEGACY_VERSIONS[0], STATELESS_VERSION])
@obligation(Obligation.MCP_022)
async def test_alternating_agents_each_call_carries_its_own_identity_and_request_id(
    identity_ready: StackURLs,
    fresh_mcp_agent_factory: McpAgentFactory,
    seeded: SeededFixture,  # The seller's seat must exist before Register.
    capture_proxy: CaptureProxy,
    version: str,
) -> None:
    """Two agents' status calls, in alternation after each opened its session, never mix.

    Each agent opens its session as a client does at the version (initialize, or
    server/discover) and registers at exchange-c. Their fora_status calls then
    alternate, one, two, one, two, each under its own X-Request-ID. Each call
    returns its own id, sends exchange-c one GetAccountStatus carrying that id and
    signed as the calling agent, and logs one status line carrying the id once. An
    id or a signing key held over from the handshake or the previous call fails one
    of those checks.
    """
    agents = (fresh_mcp_agent_factory(), fresh_mcp_agent_factory())
    callers = [
        _RawCaller(identity_ready, capture_proxy, agent, version, handshake=True)
        for agent in agents
    ]
    for caller in callers:
        caller.call("fora_register", {"exchange": PRICED_SELLER, "fields": REGISTRATION_DATA})

    keys: dict[str, set[str]] = {agent.subdomain: set() for agent in agents}
    for turn in range(4):
        caller, agent = callers[turn % 2], agents[turn % 2]
        status = caller.call("fora_status", {"exchange": PRICED_SELLER})
        assert status.outbound.target == PRICED_SELLER, status.outbound.target
        assert_signed_as(status.outbound, agent)
        keys[agent.subdomain] |= set(status.outbound.keyids)
    first, second = (keys[agent.subdomain] for agent in agents)
    assert not first & second, f"the two agents' status calls share a key: {keys}"
