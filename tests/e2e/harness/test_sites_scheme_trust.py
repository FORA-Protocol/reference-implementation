"""The sites service believes X-Forwarded-Proto from the capture proxy alone.

A site registered with the publisher's edge package refuses an AI agent the way
the package does, and names the site's discovery document in X-Content-Rules
under the scheme the client used (tests/e2e/sites/server.py). Behind the stack's
TLS front that scheme is the https the client used, reported in
X-Forwarded-Proto by the capture proxy, the one peer the service believes
(SCHEME_FRONT_TRUSTED_PEER, the same rule the edges' scheme front applies). Any
other container reaches the service over plain http by its own name, and a
header it sends claiming https is not believed.

Both cases go through the service's public surface: the refusal an AI agent gets
for a licensed page. In-network only.
"""

from __future__ import annotations

from http import HTTPStatus

import pytest

from .constants import AI_BOT_UA, MANIFEST_PATH
from .edge_fetch import present
from .local_ca import require_in_network
from .publisher_sites import LICENSED_PATH, html_page, mint_site, register_files
from .stack_urls import StackURLs

pytestmark = pytest.mark.stack_isolation("shared-without-cleanup")

_PAGE = f"{LICENSED_PATH}story.html"


def _site_with_package(stack: StackURLs) -> str:
    site = mint_site()
    register_files(
        stack,
        site.domain,
        {_PAGE: html_page("A story")},
        package={"guards": [LICENSED_PATH], "exchange_origin": stack.exchange},
    )
    return site.domain


def test_an_agent_refused_through_the_tls_front_is_sent_to_the_https_document(
    compose_stack: StackURLs,
) -> None:
    """Through the front, the capture proxy reports https and the service believes it."""
    require_in_network()
    domain = _site_with_package(compose_stack)
    refused = present(f"https://{domain}{_PAGE}", headers={"User-Agent": AI_BOT_UA})
    assert refused.status == HTTPStatus.FORBIDDEN, refused.text
    assert refused.header("X-Content-Rules") == f"https://{domain}{MANIFEST_PATH}", refused


def test_a_caller_that_is_not_the_proxy_cannot_claim_https(compose_stack: StackURLs) -> None:
    """Sent straight to the service with X-Forwarded-Proto: https, the claim is not believed."""
    require_in_network()
    domain = _site_with_package(compose_stack)
    refused = present(
        f"{compose_stack.sites}{_PAGE}",
        headers={"Host": domain, "User-Agent": AI_BOT_UA, "X-Forwarded-Proto": "https"},
    )
    assert refused.status == HTTPStatus.FORBIDDEN, refused.text
    assert refused.header("X-Content-Rules") == f"http://{domain}{MANIFEST_PATH}", refused
