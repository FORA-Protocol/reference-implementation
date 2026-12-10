"""E2E: with no Exchange allowlist, an agent registers at an Exchange no configuration names.

The identity service runs as the deployment runs it: it sets no
``IDENTITY_MCP_EXCHANGE_ALLOWLIST``, so its policy permits every Exchange
(``test_guards_exchange_identity.py`` holds that). Nothing in its configuration
names exchange-b. An agent that names exchange-b in ``fora_register`` reaches it,
and exchange-b opens the account. The proof is what only exchange-b can answer: a
targeted ``fora_status`` there reports the account and the welcome credit
exchange-b granted. A refusal by the identity service itself could not produce
either, so this test does not accept one as evidence.

The Exchange still applies its own rules. That half is carried by existing tests,
not repeated here:

* refused by the Exchange or by the identity service's pre-check of the
  Exchange's published schema, with no account opened:
  ``test_multi_exchange_mcp.py::test_register_is_refused_when_the_payload_misses_a_published_member``
  (the tool error does not say which layer refused, and that test says so);
* refused by the Exchange, which reports no account to an agent that never
  registered there: ``test_hosted_seats_mcp.py``, the second seat's status before
  the agent registers at it;
* refused locally by the identity service, before any Exchange is dialled: an
  Exchange given as a URL (``obligations/test_mcp_tools.py``), and, in the Go
  integration tests of ``src/identity/internal/mcp``, a domain that is not bare,
  an endpoint on another host or port, an unsupported manifest major version, an
  Exchange on a private address under the fetch guard, and payloads past the
  protocol bounds. Another minor version of the same major is accepted there.

One fresh agent. Nothing registers at exchange-c, which
``test_multi_exchange_mcp.py`` reserves.
"""

from __future__ import annotations

from decimal import Decimal

import pytest

from .exchanges import EXCHANGE_B_DOMAIN
from .mcp_agents import McpAgentFactory
from .mcp_client import mcp_session
from .mcp_helpers import register_and_confirm, status_entry
from .seed import SeededFixture
from .seed_accounts import REGISTRATION_DATA
from .stack_urls import StackURLs

pytestmark = pytest.mark.stack_isolation("shared-clean-fixtures")


async def test_register_at_an_exchange_no_configuration_names_opens_an_account_there(
    identity_ready: StackURLs,
    fresh_mcp_agent_factory: McpAgentFactory,
    seeded: SeededFixture,  # The seat must exist before Register.
) -> None:
    """fora_register at exchange-b succeeds, and exchange-b reports the account and its welcome credit."""
    agent = fresh_mcp_agent_factory()
    async with mcp_session(identity_ready, agent.bearer) as mcp:
        was = await status_entry(mcp, EXCHANGE_B_DOMAIN)
        _, entry = await register_and_confirm(mcp, EXCHANGE_B_DOMAIN, REGISTRATION_DATA)

    assert was["registered"] is False, f"a fresh agent already has an account at exchange-b: {was}"
    credit = [Decimal(b["amount"]) for b in entry["balances"]]
    assert credit and all(amount > 0 for amount in credit), (
        f"exchange-b granted no welcome credit: {entry['balances']}"
    )
