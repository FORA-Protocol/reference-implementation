"""E2E: a hosted seat enters the running Broker through its seat registry file.

The subject is exchange-a's third seat (``third-seat.exchange.example``), which the
Broker's bootstrap registry file leaves out. The runner writes the Broker's seat
registry file on a volume both share (``harness/seat_registry.py``); the Broker
re-reads it on every refresher pass, every 30 seconds, with no restart. Each
state the seat passes through is observed through BrokerService, ExchangeService,
the MCP tools and the Broker's own log lines. Nothing reads a database.

Entries are never removed from the Broker's registry and the file lives on a
volume, so state carries over between tests and between passes. The absent case
is its own test and runs first: registration at the seat succeeds, and the
Broker refuses to buy there because it does not know the seat. Once the file
exists, nothing can show that case again, so the test skips, and the skip is in
the report. Every later state is one test, in order:

2. DISCOVERED: the Broker knows the seat and still refuses to pay it;
3. VERIFIED: within 60 seconds, Resolve offers the seat and a purchase is bought;
4. the same file again: still routable, one offer group, no probe change;
5. BLOCKED, beside an entry claiming exchange-a's own domain under another id:
   that entry is skipped and logged, exchange-a keeps serving, and the block
   applies within 60 seconds;
6. VERIFIED again under the same id: bought again once a probe finds it live.

The test leaves the seat VERIFIED.
"""

from __future__ import annotations

from collections.abc import Callable
from datetime import UTC, datetime

import pytest
from fora_sdk.core import VerifiedOffer
from fora_sdk.sync import Client

from .broker_purchase import resolve_request, resource_query
from .exchanges import EXCHANGE_A_DOMAIN, THIRD_SEAT_OF_EXCHANGE_A, THIRD_SEAT_OF_EXCHANGE_A_DOMAIN
from .fresh_agent import FreshAgent
from .mcp_agents import McpAgentFactory
from .mcp_client import mcp_session
from .mcp_helpers import register_and_confirm
from .money_path import (
    ARISTOTLE,
    PROGRAMME,
    broker_buy,
    one_group_per_uri,
    resolve_offers,
)
from .poll import poll_until
from .seat_registry import (
    SEAT_REGISTRY_FILE,
    broker_records,
    publish_seats,
    seat_entry,
    settled_broker_records,
)
from .seed import SeededFixture
from .seed_accounts import open_active_account
from .stack_urls import StackURLs

pytestmark = pytest.mark.stack_isolation("shared-clean-fixtures")

_SEAT = THIRD_SEAT_OF_EXCHANGE_A_DOMAIN
#: The design's deadline for a change in the file to reach routing.
_DEADLINE_S = 60.0
_UNREGISTERED = "is not a registered exchange"
_NOT_APPROVED = "is registered but not approved for purchases"


def _seat(trust_level: str) -> str:
    return seat_entry(THIRD_SEAT_OF_EXCHANGE_A, _SEAT, trust_level)


def _seat_offer(seat: Client) -> VerifiedOffer:
    """The seat's own offer for its programme, discovered from the seat itself."""
    found = seat.discover(resource_query(_SEAT, [PROGRAMME]))
    group = one_group_per_uri(found, [PROGRAMME], f"discovery at {_SEAT}")[PROGRAMME]
    (offer,) = group.result.verified
    return offer


def _refusal(agent: FreshAgent, offer: VerifiedOffer) -> str:
    """Why the Broker refuses to buy ``offer``, or "" when it buys it."""
    bought = broker_buy(agent, offer, f"a purchase at {_SEAT}")
    return bought if isinstance(bought, str) else ""


def _within_deadline(condition: Callable[[], bool], what: str) -> None:
    poll_until(condition, _DEADLINE_S, interval_s=2.0, failure=lambda: f"not within 60 s: {what}")


async def _register_through_mcp(identity: StackURLs, factory: McpAgentFactory) -> None:
    """A fresh MCP agent registers at the seat, which no configuration names."""
    agent = factory()
    async with mcp_session(identity, agent.bearer) as mcp:
        await register_and_confirm(mcp, _SEAT, {"company_name": "Stoa Press"})


async def _seat_offer_for(
    identity: StackURLs, factory: McpAgentFactory, agent: FreshAgent
) -> VerifiedOffer:
    """Register at the seat through MCP and as ``agent``; return the seat's own offer."""
    await _register_through_mcp(identity, factory)
    seat = agent.seat_client(_SEAT)
    open_active_account(seat, _SEAT, agent.host)
    return _seat_offer(seat)


async def test_a_seat_in_no_registry_file_is_refused(
    identity_ready: StackURLs,
    fresh_mcp_agent_factory: McpAgentFactory,
    fresh_agent: FreshAgent,
    seeded: SeededFixture,  # The seat's catalog must exist before discovery.
) -> None:
    """Registration at the unlisted seat succeeds; the Broker refuses to buy there."""
    if SEAT_REGISTRY_FILE.exists():
        pytest.skip(f"{SEAT_REGISTRY_FILE} exists from an earlier run: the seat is already known")
    offer = await _seat_offer_for(identity_ready, fresh_mcp_agent_factory, fresh_agent)
    assert _UNREGISTERED in _refusal(fresh_agent, offer), (
        "the Broker bought from a seat it never heard of"
    )


async def test_a_seat_published_at_runtime_follows_its_entry_in_the_file(
    identity_ready: StackURLs,
    fresh_mcp_agent_factory: McpAgentFactory,
    fresh_agent: FreshAgent,
    seeded: SeededFixture,  # The seat's catalog must exist before discovery.
) -> None:
    """DISCOVERED, VERIFIED, rewritten, BLOCKED beside a conflict, VERIFIED again."""
    offer = await _seat_offer_for(identity_ready, fresh_mcp_agent_factory, fresh_agent)

    # 2. DISCOVERED: known, live, and still not paid.
    publish_seats(_seat("DISCOVERED"))
    _within_deadline(
        lambda: _NOT_APPROVED in _refusal(fresh_agent, offer), "the seat is known but not approved"
    )

    # 3. VERIFIED, with no restart: bought, and offered by Resolve.
    publish_seats(_seat("VERIFIED"))
    _within_deadline(lambda: _refusal(fresh_agent, offer) == "", "a purchase at the verified seat")
    resolve_offers(fresh_agent, [PROGRAMME])

    # 4. The same file again: read, applied, and nothing changes.
    rewritten = datetime.now(UTC)
    publish_seats(_seat("VERIFIED"))
    broker_records(
        "broker.registry.tenant_file.applied",
        rewritten,
        what="the Broker read the rewritten file",
        deadline_s=_DEADLINE_S,
    )
    changes = [
        r
        for r in settled_broker_records("broker.registry.probe_state_changed", rewritten)
        if r.get("exchange_id") == THIRD_SEAT_OF_EXCHANGE_A
    ]
    assert changes == [], f"rewriting the same entry changed the seat's probe state: {changes}"
    resolve_offers(fresh_agent, [PROGRAMME])  # exactly one group, and its one offer from the seat
    assert _refusal(fresh_agent, offer) == "", "the seat stopped being bought after the same file"

    # 5. BLOCKED, beside an entry that claims exchange-a's domain under another id.
    blocked = datetime.now(UTC)
    intruder = seat_entry(
        "tenant-intruder", EXCHANGE_A_DOMAIN, "VERIFIED", endpoint=f"https://{EXCHANGE_A_DOMAIN}"
    )
    publish_seats(intruder, _seat("BLOCKED"))
    _within_deadline(
        lambda: _UNREGISTERED in _refusal(fresh_agent, offer), "the blocked seat is refused"
    )
    resolved = fresh_agent.broker.resolve(resolve_request([PROGRAMME]))
    assert not resolved.groups, f"Resolve still offers the blocked seat: {resolved.groups}"
    (skipped, *_) = broker_records(
        "broker.registry.tenant_file.entry_failed", blocked, what="the intruder's entry"
    )
    assert skipped.get("exchange_id") == "tenant-intruder", skipped
    assert skipped.get("domain_owner_id") == "ex-demo", skipped
    (aristotle,) = resolve_offers(fresh_agent, [ARISTOTLE])
    assert aristotle.offer.get("exchange") == EXCHANGE_A_DOMAIN, (
        "exchange-a stopped being routed to"
    )

    # 6. VERIFIED again under the same id.
    publish_seats(_seat("VERIFIED"))
    _within_deadline(
        lambda: _refusal(fresh_agent, offer) == "", "a purchase at the seat verified again"
    )
