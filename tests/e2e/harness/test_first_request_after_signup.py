"""E2E: the stack's TLS front serves a newly signed-up agent while its order queue
is busy, and issues certificates in the agent zone only to names the identity
service's private ask admits.
"""

from __future__ import annotations

import time

import pytest

from .exchanges import EXCHANGE_B_DOMAIN
from .identity_signup import EXCHANGE_LONGEST_READ_S
from .constants import WBA_DIRECTORY_PATH
from .local_ca import (
    ORDERS_PER_WINDOW,
    WINDOWS_PAST_A_READ,
    agent_zone,
    fresh_name,
    fresh_name_handshakes,
    https_request,
    queued_orders,
    require_in_network,
)
from .mcp_agents import McpAgentFactory
from .mcp_client import mcp_session
from .mcp_helpers import register_and_confirm
from .seed import SeededFixture
from .seed_accounts import REGISTRATION_DATA
from .stack_urls import StackURLs

pytestmark = pytest.mark.stack_isolation("shared-clean-fixtures")

#: The MCP call may itself wait behind the queue, so it gets more than the
#: harness default.
_CALL_TIMEOUT_S = 90.0


#: How many windows of unregistered names the burst holds.
_FLOOD_WINDOWS = 6

#: How long a sign-up may take right after the burst.
_SIGN_UP_BOUND_S = 20.0


async def test_first_signed_request_after_signup_succeeds_while_orders_are_queued(
    identity_ready: StackURLs,
    fresh_mcp_agent_factory: McpAgentFactory,
    seeded: SeededFixture,  # The seat must exist before Register.
) -> None:
    """fora_register right after sign-up opens an account while a fresh name is held back."""
    require_in_network()
    agent = fresh_mcp_agent_factory()

    with queued_orders(WINDOWS_PAST_A_READ) as queue:
        probe = queue.probe_fresh_name(within_s=EXCHANGE_LONGEST_READ_S)
        async with mcp_session(identity_ready, agent.bearer, timeout=_CALL_TIMEOUT_S) as mcp:
            await register_and_confirm(mcp, EXCHANGE_B_DOMAIN, REGISTRATION_DATA)
        held = probe.result()

    assert held.refused, (
        f"a fresh name was served within {EXCHANGE_LONGEST_READ_S}s while the orders were "
        f"queued ({held}); the queue held nothing back, so this run proves nothing"
    )


async def test_unregistered_names_in_the_agent_zone_neither_reach_the_ca_nor_delay_a_sign_up(
    identity_ready: StackURLs,
    fresh_mcp_agent_factory: McpAgentFactory,
    mcp_agent: str,  # A registered agent: its subdomain names the agent zone.
    seeded: SeededFixture,  # The seat must exist before Register.
) -> None:
    """A flood of unregistered agent names is refused at the handshake, and a sign-up right after it is not held."""
    require_in_network()
    zone = agent_zone(mcp_agent)

    with fresh_name_handshakes(zone, _FLOOD_WINDOWS * ORDERS_PER_WINDOW) as flood:
        started = time.monotonic()
        agent = fresh_mcp_agent_factory()
        signed_up_s = time.monotonic() - started
        async with mcp_session(identity_ready, agent.bearer, timeout=_CALL_TIMEOUT_S) as mcp:
            await register_and_confirm(mcp, EXCHANGE_B_DOMAIN, REGISTRATION_DATA)

    answers = [handshake.result() for handshake in flood]
    certified = [answer for answer in answers if not answer.refused]
    assert not certified, (
        f"the TLS front issued a certificate for {len(certified)} of {len(answers)} names no "
        f"agent holds, e.g. {certified[0]}"
    )
    # A flood that never reached the front would also come back without answers,
    # and would prove nothing: every refusal must be the front's own.
    elsewhere = [answer for answer in answers if not answer.refused_by_front]
    assert not elsewhere, (
        f"{len(elsewhere)} of {len(answers)} flood names failed somewhere other than at the "
        f"front's handshake, e.g. {elsewhere[0]}"
    )
    assert signed_up_s < _SIGN_UP_BOUND_S, (
        f"sign-up took {signed_up_s:.1f} s right after the burst, want under {_SIGN_UP_BOUND_S} s"
    )


def test_the_certificate_ask_is_not_served_on_the_public_names(mcp_agent: str) -> None:
    """The ask route answers 404 on the identity service's public names, even for its own agent.

    The route is on the identity service's ask listener, which no public site
    forwards to. Through the front, at the zone's apex and at a registered
    agent's own name, the public listener answers the path with 404.
    """
    require_in_network()
    zone = agent_zone(mcp_agent)
    query = f"/tls/ask?domain={mcp_agent}"
    answers = [https_request("GET", f"https://{host}{query}") for host in (zone, mcp_agent)]
    assert [answer.status for answer in answers] == [404, 404], answers


def test_the_front_asks_the_ask_listener_which_admits_only_a_registered_name(
    fresh_mcp_agent_factory: McpAgentFactory,
) -> None:
    """The front's certificate ask reaches the identity service's ask listener.

    Sign-up hands the agent out only once its address is served, so a sign-up
    that completes shows the ask admitted the new agent's name. A fresh name in
    the same zone, which no agent holds, is refused at the handshake.
    """
    require_in_network()
    agent = fresh_mcp_agent_factory()
    registered = https_request("GET", f"https://{agent.subdomain}{WBA_DIRECTORY_PATH}")
    unregistered = https_request(
        "GET", f"https://{fresh_name('unregistered', agent_zone(agent.subdomain))}/"
    )

    assert registered.status == 200, f"the new agent's directory was not served: {registered}"
    assert unregistered.refused_by_front, (
        f"the front did not refuse a name no agent holds: {unregistered}"
    )
