"""Obligations MCP-002, MCP-013, MCP-020 and MCP-021: what fora_register and fora_status put on the wire.

The contract is the identity service overview of the pinned protocol module
``github.com/FORA-Protocol/protocol``
(``website/src/content/docs/components/identity/overview.mdx``), "The five tools":
``fora_register`` takes the target Exchange and a ``fields`` object whose shape that
Exchange publishes in its own ``fora.json``, and "submitting a registration accepts
that Exchange's terms at the revision its digest names, and the call echoes the
digest". What ``fora_status`` answers without an Exchange is this service's own
design, recorded in ``src/identity/RUNBOOK.md``: a local note, read "without a
network call".

THE SURFACE. Every tool call goes through the MCP send seam (``mcp_client.py``).
What the identity service sent an Exchange on the agent's behalf is read off the
stack's capture proxy (``harness.capture_proxy``, ADR-028 D8 H12), scoped by the
agent's subdomain, and decoded as the protocol message the RPC carries. Every test
signs up agents of its own (ADR-028 D7), so no account or note another test made
reaches these assertions.

THE EXCHANGES. exchange-a publishes neither a registration schema nor terms.
exchange-b publishes both, and exchange-c publishes a schema with required
members. The payloads below are written here; what each test reads from the
Exchange's own manifest is whether it publishes a schema and terms, the terms
digest, and the schema's required members, which must all be members the payload
supplies.
"""

from __future__ import annotations

import asyncio
import json
import re
from datetime import datetime, timedelta
from typing import Any

import pytest
from wire.models import GetAccountStatusRequest, RegisterRequest

from ..capture_proxy import CapturedRequest, CaptureProxy, Traffic
from ..exchanges import EXCHANGE_A_DOMAIN, EXCHANGE_B_DOMAIN, EXCHANGE_C_DOMAIN
from ..mcp_agents import McpAgentFactory, assert_signed_as
from ..mcp_client import McpSession, mcp_session
from ..mcp_helpers import status_entry
from ..obligation_registry import Obligation, obligation
from ..protocol_documents import published_registration
from ..seed import SeededFixture
from ..stack_urls import StackURLs

pytestmark = pytest.mark.stack_isolation("shared-clean-fixtures")

#: Fields exchange-b's and exchange-c's published schemas accept, with an optional
#: member as well, so a dropped or added member changes what arrives. Each test
#: that sends them checks the Exchange requires no member they lack.
_SCHEMA_FIELDS = {
    "company_name": "Acme GmbH",
    "billing_email": "billing@acme.example",
    "vat_id": "DE123456789",
}

#: Values distinctive enough that finding one anywhere in an answer can only be
#: the submitted payload being carried there.
_SENTINEL_FIELDS = {
    "company_name": "sentinel-company-7f3a",
    "billing_email": "sentinel-7f3a@buyer.example",
}


def _only_register(traffic: Traffic, exchange: str) -> CapturedRequest:
    """The one Register the identity service sent ``exchange`` for the watched agent."""
    (register,) = traffic.await_carrying(RegisterRequest, target=exchange, caller="identity")
    return register


async def _entries(mcp: McpSession, arguments: dict[str, Any]) -> list[dict[str, Any]]:
    return list((await mcp.call("fora_status", arguments)).structured["accounts"])


#: An RFC 3339 date-time (Section 5.6): a ``T`` between date and time, seconds,
#: optional fractions, and an offset. ``datetime.fromisoformat`` alone would also
#: take forms RFC 3339 does not, such as a space for the ``T``.
_RFC3339 = re.compile(r"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})")


def _utc(as_of: str) -> datetime:
    """``as_of`` read as an RFC 3339 instant, failing unless it is one and is in UTC."""
    assert _RFC3339.fullmatch(as_of), f"as_of {as_of!r} is not an RFC 3339 date-time"
    instant = datetime.fromisoformat(as_of)
    assert instant.utcoffset() == timedelta(0), f"as_of {as_of!r} is not an instant in UTC"
    return instant


def _required_by(stack: StackURLs, domain: str) -> set[str]:
    """The members ``domain``'s published schema requires, failing unless _SCHEMA_FIELDS has each."""
    schema, _digest = published_registration(stack, domain)
    required = set(schema.get("required") or [])
    assert required, f"{domain} requires nothing, so nothing can be missing: {schema}"
    assert required <= set(_SCHEMA_FIELDS), (
        f"{domain} requires {sorted(required)}; the payload here supplies {sorted(_SCHEMA_FIELDS)}"
    )
    return required


@obligation(Obligation.MCP_013, Obligation.MCP_020)
async def test_register_sends_exactly_the_agents_fields_and_the_published_digest(
    identity_ready: StackURLs,
    fresh_mcp_agent_factory: McpAgentFactory,
    seeded: SeededFixture,  # The seat must exist before Register.
    capture_proxy: CaptureProxy,
) -> None:
    """At exchange-b the Register carries the agent's fields unchanged and the digest it publishes.

    The tool answers for exchange-b with an active account. The Register is read
    off the capture proxy. Its registration_data is the fields the agent passed,
    member for member, so nothing was filled in from the service's own store and
    nothing was dropped. Its terms_digest is the one exchange-b's manifest
    publishes, read now. It is signed as the agent, with the agent's own key, and
    it carries no bearer: the bearer authenticates the caller to the identity
    service and never travels further.
    """
    _required_by(identity_ready, EXCHANGE_B_DOMAIN)
    _schema, digest = published_registration(identity_ready, EXCHANGE_B_DOMAIN)
    assert digest, "exchange-b publishes no terms digest, so there is nothing to echo"
    agent = fresh_mcp_agent_factory()
    traffic = capture_proxy.watch(agent.subdomain)

    async with mcp_session(identity_ready, agent.bearer) as mcp:
        registered = (
            await mcp.call(
                "fora_register", {"exchange": EXCHANGE_B_DOMAIN, "fields": _SCHEMA_FIELDS}
            )
        ).structured

    assert registered["billing_ref"], f"the registration opened no account: {registered}"
    assert registered["exchange"] == EXCHANGE_B_DOMAIN, registered
    assert registered["active"] is True, f"the account is not active: {registered}"
    captured = _only_register(traffic, EXCHANGE_B_DOMAIN)
    sent = captured.message_as(RegisterRequest)
    assert dict(sent.registration_data or {}) == _SCHEMA_FIELDS, (
        f"the Register carried {sent.registration_data}, want exactly {_SCHEMA_FIELDS}"
    )
    assert sent.terms_digest == digest, (
        f"the Register echoed {sent.terms_digest!r}; exchange-b publishes {digest!r}"
    )
    assert_signed_as(captured, agent)
    assert not captured.header("authorization"), "the agent's bearer travelled to the Exchange"


@obligation(Obligation.MCP_020)
async def test_register_at_an_exchange_asking_nothing_sends_no_digest_and_no_fields(
    identity_ready: StackURLs,
    fresh_mcp_agent_factory: McpAgentFactory,
    seeded: SeededFixture,  # The seat must exist before Register.
    capture_proxy: CaptureProxy,
) -> None:
    """At exchange-a, which publishes no schema and no terms, a register with no fields succeeds.

    The Register carries no terms digest at all, because there is no revision to
    accept, and an empty registration_data, because the agent supplied nothing and
    nothing is filled in for it. A second agent registers there with fields, a
    number among them, and its Register carries them unchanged: with no schema to
    check against, the payload passes through as it came.
    """
    schema, digest = published_registration(identity_ready, EXCHANGE_A_DOMAIN)
    assert not schema and not digest, f"exchange-a publishes {schema!r} and {digest!r}"
    bare, with_fields = fresh_mcp_agent_factory(), fresh_mcp_agent_factory()
    fields = {"company_name": "Stoa Press", "unasked": "kept as sent", "count": 3}
    bare_traffic = capture_proxy.watch(bare.subdomain)
    fields_traffic = capture_proxy.watch(with_fields.subdomain)

    async with mcp_session(identity_ready, bare.bearer) as mcp:
        opened = (await mcp.call("fora_register", {"exchange": EXCHANGE_A_DOMAIN})).structured
    async with mcp_session(identity_ready, with_fields.bearer) as mcp:
        await mcp.call("fora_register", {"exchange": EXCHANGE_A_DOMAIN, "fields": fields})

    assert opened["billing_ref"], f"a register with no fields opened no account: {opened}"
    sent = _only_register(bare_traffic, EXCHANGE_A_DOMAIN).message_as(RegisterRequest)
    assert sent.terms_digest is None, f"a digest was sent to an Exchange publishing none: {sent}"
    assert not dict(sent.registration_data or {}), f"data was filled in: {sent.registration_data}"
    passed = _only_register(fields_traffic, EXCHANGE_A_DOMAIN).message_as(RegisterRequest)
    assert dict(passed.registration_data or {}) == fields, (
        f"the Register carried {passed.registration_data}, want exactly {fields}"
    )


@obligation(Obligation.MCP_020, negative=True)
async def test_register_with_no_fields_where_members_are_required_sends_nothing(
    identity_ready: StackURLs,
    fresh_mcp_agent_factory: McpAgentFactory,
    seeded: SeededFixture,  # The seat must exist before Register.
    capture_proxy: CaptureProxy,
) -> None:
    """At exchange-c, whose schema requires members, a register with no fields is refused.

    The refusal is a fora_register tool error. No Register naming the agent
    reaches exchange-c, and exchange-c then answers that the agent holds no
    account there. The same agent, in the same session, then registers at
    exchange-c with fields that supply every required member, and that succeeds
    with exactly one Register. So exchange-c was reachable and its manifest was
    read, and the missing members are what the first call was refused for. The
    tool error carries its reason as text alone, which the harness does not read
    (ADR-028 D4).
    """
    _required_by(identity_ready, EXCHANGE_C_DOMAIN)
    agent = fresh_mcp_agent_factory()
    traffic = capture_proxy.watch(agent.subdomain)

    async with mcp_session(identity_ready, agent.bearer) as mcp:
        refusal = await mcp.refused("fora_register", {"exchange": EXCHANGE_C_DOMAIN})
        entry = await status_entry(mcp, EXCHANGE_C_DOMAIN)
        traffic.await_carrying(GetAccountStatusRequest, caller="identity", target=EXCHANGE_C_DOMAIN)
        unsent = traffic.carrying(RegisterRequest)
        registered = (
            await mcp.call(
                "fora_register", {"exchange": EXCHANGE_C_DOMAIN, "fields": _SCHEMA_FIELDS}
            )
        ).structured

    assert refusal.tool == "fora_register", refusal
    assert entry["registered"] is False, f"the refused call opened an account: {entry}"
    assert not unsent, f"the refused call sent a Register: {[(r.caller, r.target) for r in unsent]}"
    assert registered["billing_ref"], f"a complete payload opened no account: {registered}"
    _only_register(traffic, EXCHANGE_C_DOMAIN)


@obligation(Obligation.MCP_002, Obligation.MCP_013)
async def test_two_agents_registering_at_one_exchange_each_sign_as_themselves(
    identity_ready: StackURLs,
    fresh_mcp_agent_factory: McpAgentFactory,
    seeded: SeededFixture,  # The seat must exist before Register.
    capture_proxy: CaptureProxy,
) -> None:
    """Two agents register at exchange-a at the same time; each Register is signed as its own agent.

    The two calls are in flight together. Each Register's Signature-Agent names
    its own agent's https origin and its keyids are keys that agent's directory
    publishes. The two sets of keys are disjoint, so neither registration was
    signed as the other agent.
    """
    first, second = fresh_mcp_agent_factory(), fresh_mcp_agent_factory()
    first_traffic = capture_proxy.watch(first.subdomain)
    second_traffic = capture_proxy.watch(second.subdomain)

    async with (
        mcp_session(identity_ready, first.bearer) as one,
        mcp_session(identity_ready, second.bearer) as two,
    ):
        await asyncio.gather(
            one.call("fora_register", {"exchange": EXCHANGE_A_DOMAIN}),
            two.call("fora_register", {"exchange": EXCHANGE_A_DOMAIN}),
        )

    signed: dict[str, set[str]] = {}
    for agent, traffic in ((first, first_traffic), (second, second_traffic)):
        register = _only_register(traffic, EXCHANGE_A_DOMAIN)
        assert_signed_as(register, agent)
        signed[agent.subdomain] = set(register.keyids)
    assert not signed[first.subdomain] & signed[second.subdomain], (
        f"the two agents' Registers share a key: {signed}"
    )


@obligation(Obligation.MCP_021)
async def test_status_without_an_exchange_lists_the_callers_notes_with_no_network_call(
    identity_ready: StackURLs,
    fresh_mcp_agent_factory: McpAgentFactory,
    seeded: SeededFixture,  # The seats must exist before Register.
    capture_proxy: CaptureProxy,
) -> None:
    """The no-argument fora_status answers from the caller's own notes and asks no Exchange.

    Before registering, exchange-c answers for itself that the agent holds no
    account: registered false, no handle, and active null. After registering at
    exchange-a and exchange-b with distinctive field values, one Register reaching
    each, the no-argument status lists exactly those two as local hints. Each hint
    carries no handle, active null, an RFC 3339 as_of in UTC, an empty balance
    list, and none of the submitted values. The service sends the Broker and the
    Exchanges nothing for that call, a manifest read included. A second agent
    signed up beside it registers at exchange-c, and each agent lists its own
    registrations and none of the other's.
    """
    agent, other = fresh_mcp_agent_factory(), fresh_mcp_agent_factory()
    traffic = capture_proxy.watch(agent.subdomain)

    async with mcp_session(identity_ready, agent.bearer) as mcp:
        none_there = await status_entry(mcp, EXCHANGE_C_DOMAIN)
        await mcp.call("fora_register", {"exchange": EXCHANGE_A_DOMAIN, "fields": _SENTINEL_FIELDS})
        await mcp.call("fora_register", {"exchange": EXCHANGE_B_DOMAIN, "fields": _SENTINEL_FIELDS})
        with traffic.caller_sends_nothing(
            "identity", what="the no-argument status sent the Broker or an Exchange a request"
        ):
            hints = await _entries(mcp, {})
    async with mcp_session(identity_ready, other.bearer) as mcp:
        await mcp.call("fora_register", {"exchange": EXCHANGE_C_DOMAIN, "fields": _SCHEMA_FIELDS})
        others = await _entries(mcp, {})
    async with mcp_session(identity_ready, agent.bearer) as mcp:
        again = await _entries(mcp, {})

    assert none_there["source"] == "exchange", none_there
    assert none_there["registered"] is False, f"exchange-c reports an account: {none_there}"
    assert none_there["billing_ref"] == "", none_there
    assert none_there["active"] is None, none_there
    assert sorted(hint["exchange"] for hint in hints) == sorted(
        [EXCHANGE_A_DOMAIN, EXCHANGE_B_DOMAIN]
    ), f"the hints are {hints}"
    for exchange in (EXCHANGE_A_DOMAIN, EXCHANGE_B_DOMAIN):
        _only_register(traffic, exchange)
    for hint in hints:
        assert hint["source"] == "local_hint", hint
        assert hint["billing_ref"] == "", hint
        assert hint["active"] is None, hint
        assert hint["balances"] == [], hint
        _utc(hint["as_of"])
    carried = json.dumps(hints)
    for value in _SENTINEL_FIELDS.values():
        assert value not in carried, f"a hint carries the submitted value {value!r}: {hints}"
    assert [hint["exchange"] for hint in others] == [EXCHANGE_C_DOMAIN], (
        f"the second agent's notes are {others}"
    )
    assert sorted(hint["exchange"] for hint in again) == sorted(
        [EXCHANGE_A_DOMAIN, EXCHANGE_B_DOMAIN]
    ), f"the first agent sees another agent's notes: {again}"
