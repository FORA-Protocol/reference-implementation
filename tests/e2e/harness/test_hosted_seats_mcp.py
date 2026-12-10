"""E2E: the MCP account tools against exchange-a and its hosted second seat.

exchange-a's process holds a second seat, ``second-seat.exchange.example``: another
tenant on the same process and the same database, which the Broker's registry file
lists as VERIFIED. An agent reaches it through the same MCP tools it uses for any
Exchange, by naming its domain. Every call below goes from the identity service to
the seat itself, signed with the agent's own key, and the Exchange selects the seat
by the Host.

What this proves: each seat keeps its own account and its own sales. A status call
names the seat it was asked about and shows only that seat's account. A sale made at
one seat is reported there and is unknown at the other, although both answers come
from the same process.

One fresh agent per test, so nothing here depends on another test's registrations.
Nothing registers at exchange-c, which ``test_multi_exchange_mcp.py`` reserves.
"""

from __future__ import annotations


import pytest

from .exchanges import EXCHANGE_A_DOMAIN, SECOND_SEAT_OF_EXCHANGE_A_DOMAIN
from .mcp_agents import McpAgentFactory
from .mcp_client import mcp_session
from .mcp_helpers import buy, register_and_confirm, report_arguments, status_entry
from .money_path import ARISTOTLE, READING_LIST
from .seed import SeededFixture
from .stack_urls import StackURLs

pytestmark = pytest.mark.stack_isolation("shared-clean-fixtures")

_SEAT_A = EXCHANGE_A_DOMAIN
_SEAT_A2 = SECOND_SEAT_OF_EXCHANGE_A_DOMAIN

#: Neither seat publishes a registration schema: both run on exchange-a's process.
_FIELDS = {"company_name": "Stoa Press"}

#: Sold by exchange-a's own seat at a flat price in EUR.
_PAID_AT_A = ARISTOTLE
#: Sold only by the second seat, at a flat price in EUR.
_PAID_AT_A2 = READING_LIST


async def test_each_seat_of_one_process_answers_status_for_its_own_account(
    identity_ready: StackURLs,
    fresh_mcp_agent_factory: McpAgentFactory,
    seeded: SeededFixture,  # The seats and their catalogs must exist before Register.
) -> None:
    """Registered at exchange-a only, the agent has no account at the second seat; then it has one at each.

    The negative leg comes first: after a registration at exchange-a's own seat, a
    status naming the second seat reports no account there. After a registration
    at the second seat, each seat reports its own account, under its own name, with
    a billing handle of its own and the welcome credit each seat granted.
    """
    agent = fresh_mcp_agent_factory()
    async with mcp_session(identity_ready, agent.bearer) as mcp:
        _, first_a = await register_and_confirm(mcp, _SEAT_A, _FIELDS)
        unregistered = await status_entry(mcp, _SEAT_A2)
        _, status_a2 = await register_and_confirm(mcp, _SEAT_A2, _FIELDS)
        status_a = await status_entry(mcp, _SEAT_A)

    assert unregistered["registered"] is False, (
        f"the second seat reports an account the agent never opened there: {unregistered}"
    )
    assert status_a["registered"] is True, status_a
    assert status_a["billing_ref"] == first_a["billing_ref"], (first_a, status_a)
    assert status_a["billing_ref"] != status_a2["billing_ref"], (
        f"both seats report the billing handle {status_a['billing_ref']!r}; each seat opens its own account"
    )
    for entry in (status_a, status_a2):
        assert any(float(b["amount"]) > 0 for b in entry["balances"]), f"no welcome credit: {entry}"


async def test_a_sale_at_one_seat_is_reported_there_and_unknown_at_the_other(
    identity_ready: StackURLs,
    fresh_mcp_agent_factory: McpAgentFactory,
    seeded: SeededFixture,  # The seats and their catalogs must exist before Register.
) -> None:
    """One purchase per seat through fora_execute; each fora_report is taken only by the seat that sold.

    The agent buys a resource each seat sells and reports each sale at its seller,
    which accepts it. The second seat's sale, reported at exchange-a's own seat, is
    refused: that seat holds no such transaction, although it runs on the same
    process and the same database.
    """
    agent = fresh_mcp_agent_factory()
    async with mcp_session(identity_ready, agent.bearer) as mcp:
        for seat in (_SEAT_A, _SEAT_A2):
            await register_and_confirm(mcp, seat, _FIELDS)
        sold_at_a = await buy(mcp, _PAID_AT_A, _SEAT_A)
        sold_at_a2 = await buy(mcp, _PAID_AT_A2, _SEAT_A2)

        misaddressed = await mcp.refused("fora_report", report_arguments(_SEAT_A, sold_at_a2))
        filed_a = (await mcp.call("fora_report", report_arguments(_SEAT_A, sold_at_a))).structured
        filed_a2 = (
            await mcp.call("fora_report", report_arguments(_SEAT_A2, sold_at_a2))
        ).structured

    assert filed_a["report_id"], f"exchange-a's seat took the report with no report_id: {filed_a}"
    assert filed_a2["report_id"], f"the second seat took the report with no report_id: {filed_a2}"
    # The reason is not asserted here: the identity service passes a tool error
    # through as text only (defects.MCP_TOOL_ERROR_DETAIL_DROPPED). The same
    # misaddressed report is asserted not_found through ExchangeService in
    # test_hosted_seats_broker.py.
    assert misaddressed.tool == "fora_report", misaddressed
