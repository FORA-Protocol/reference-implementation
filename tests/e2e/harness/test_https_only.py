"""E2E: each service refuses an http well-known, site or catalog address, or reads its https form.

No service has a setting that selects another scheme. Each test drives one
service's public surface on the stack, which runs with the SDK's guard on and
serves every name over TLS:

* the Broker answers the http form of a sold page with no offer, because the
  catalog holds the page under its https address;
* the identity service refuses an Exchange named on the TLS front's plaintext
  port, and sends no Register, while the same call at its TLS port registers;
* the console's site check reaches the publisher's site, and the Exchange
  refuses, at the console's licensing step, a sitemap address that is not https.

A plaintext request never reaches the capture proxy: the TLS front answers port
80 itself with a redirect. So these tests show what each service reached, not
that nothing was attempted in plaintext; the SDK's guard, which refuses a
plaintext leg, is what stops that.

The onboarding preview's test is with its other obligations, in a file the
public reference tree does not carry.
"""

from __future__ import annotations

from http import HTTPStatus

import pytest
from wire.models import OfferAbsenceReason, RegisterRequest

from .broker_purchase import one_group_per_uri, only_verified_offer, resolve_request
from .capture_proxy import CaptureProxy
from .console_client import Wizard
from .console_login import CONSOLE_IN_NETWORK_ONLY
from .e2e_catalog import DEMO_PHILOSOPHY_DOMAIN
from .exchanges import EXCHANGE_B_DOMAIN
from .fresh_agent import FreshAgent
from .mcp_agents import McpAgentFactory
from .mcp_client import mcp_session
from .publisher_accounts import PublisherFactory
from .publisher_sites import LICENSED_PATH, mint_site, publish
from .seed import SeededFixture
from .seed_accounts import REGISTRATION_DATA
from .stack_urls import StackURLs

pytestmark = pytest.mark.stack_isolation("shared-clean-fixtures")

_SOCRATES_PATH = "/articles/philosophers/socrates.txt"


def test_the_broker_finds_no_offer_for_the_http_form_of_a_sold_page(
    fresh_agent: FreshAgent,
) -> None:
    """One Resolve names a sold page twice: over https it has an offer, over http none."""
    https = f"https://{DEMO_PHILOSOPHY_DOMAIN}{_SOCRATES_PATH}"
    http = f"http://{DEMO_PHILOSOPHY_DOMAIN}{_SOCRATES_PATH}"
    result = fresh_agent.broker.resolve(resolve_request([https, http]))
    groups = one_group_per_uri(result, [https, http], "the two forms of one page")

    only_verified_offer(groups[https], "the https form")
    absent = groups[http]
    assert not absent.result.verified and not absent.result.rejected, absent
    assert absent.absence_reason == OfferAbsenceReason.OFFER_ABSENCE_REASON_NOT_IN_CATALOG.value, (
        absent
    )


async def test_the_identity_service_refuses_an_exchange_on_the_plaintext_port(
    identity_ready: StackURLs,
    fresh_mcp_agent_factory: McpAgentFactory,
    seeded: SeededFixture,  # The seat must exist before Register.
    capture_proxy: CaptureProxy,
) -> None:
    """exchange-b named on port 80, where the TLS front answers only plaintext, is refused.

    The same call at exchange-b's TLS port then registers, so the two calls
    differ only in the port, and the port is what the refusal is about. Only
    the second call sends a Register.
    """
    agent = fresh_mcp_agent_factory()
    plaintext = EXCHANGE_B_DOMAIN.split(":", 1)[0] + ":80"
    traffic = capture_proxy.watch(agent.subdomain)

    async with mcp_session(identity_ready, agent.bearer) as mcp:
        await mcp.refused("fora_register", {"exchange": plaintext, "fields": REGISTRATION_DATA})
        await mcp.call(
            "fora_register", {"exchange": EXCHANGE_B_DOMAIN, "fields": REGISTRATION_DATA}
        )

    (register,) = traffic.await_carrying(RegisterRequest, caller="identity")
    assert register.target == EXCHANGE_B_DOMAIN, f"the Register went to {register.target}"


@CONSOLE_IN_NETWORK_ONLY
def test_the_console_reaches_the_site_and_refuses_an_http_sitemap(
    compose_stack: StackURLs,
    fresh_publisher: PublisherFactory,
    capture_proxy: CaptureProxy,
) -> None:
    """The site check reaches the licensed path; an http sitemap is refused, the https one saved.

    The refused terms and the saved ones differ only in the sitemap's scheme, so
    the scheme is what the refusal is about. The check's request to the licensed
    path is recorded, which an http request, refused by the guard, would not be.
    """
    site = mint_site()
    publish(compose_stack, site, manifest=None)
    wizard = Wizard(fresh_publisher().browser, compose_stack.console)
    wizard.register_publisher("Stoa Press")
    lookup = wizard.lookup(site.domain)
    wizard.save_domain(site.domain, cdn=lookup.provider, content_paths=LICENSED_PATH)
    terms = {"pricing_model": "free", "permitted_functions": ["search"]}
    assert site.sitemap_url.startswith("https://"), site.sitemap_url
    plaintext_sitemap = "http://" + site.sitemap_url.removeprefix("https://")

    refusal = wizard.set_terms_refused(site.domain, terms, sitemap_url=plaintext_sitemap)
    assert refusal.status == HTTPStatus.BAD_REQUEST, refusal
    assert "sitemap address must start with https://" in refusal.message, refusal
    wizard.set_terms(site.domain, terms, sitemap_url=site.sitemap_url)

    traffic = capture_proxy.watch(site.domain)
    wizard.check(site.domain)
    reached = traffic.paths(caller="console", target=site.domain)
    assert LICENSED_PATH in reached, f"the site check did not reach {LICENSED_PATH}: {reached}"
