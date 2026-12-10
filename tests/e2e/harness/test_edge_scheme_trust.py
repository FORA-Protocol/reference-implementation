"""Each edge believes X-Forwarded-Proto from the capture proxy alone.

Every edge in the stack runs behind the scheme front (src/edge/scripts/
scheme-front.mjs), which hands the runtime the URL the client used: the https
URL when the capture proxy behind the stack's TLS front reports https in
X-Forwarded-Proto, and the plain http URL in every other case. The proxy is the
one peer the front believes (SCHEME_FRONT_TRUSTED_PEER). Any other container
reaches an edge over plain http by its own name, and a header it sends claiming
https must not be believed, or a caller could make the edge treat a plain
request as the https one a signature or a discovery URL names.

Each runtime is read through the surface where the scheme shows:

* Cloudflare (Miniflare) and Fastly (Viceroy) refuse an AI agent on a licensed
  page and name the publisher's discovery document in X-Content-Rules under the
  scheme of the URL the runtime saw (``src/edge/src/app.ts``, ``denyBot``).
* The AWS shim checks a CloudFront canned policy whose Resource is the https URL
  the purchase delivered, against the URL the shim saw: the same address is
  served through the TLS front and refused when sent straight to the shim, in
  origin form with the claim, and as an absolute-form target.

Lambda@Edge has no front: the harness invokes its function directly. In-network
only: the TLS front and the edges' own names resolve only inside the compose
network.
"""

from __future__ import annotations

from http import HTTPStatus
from urllib.parse import urlsplit

import pytest

from .broker_purchase import resolve_and_buy
from .constants import AI_BOT_UA, MANIFEST_PATH
from .edge_fetch import fetch_signed, present
from .edge_runtimes import CLOUDFLARE, FASTLY, EdgeRuntime, read
from .fresh_agent import FreshAgent
from .seed import SeededFixture
from .local_ca import require_in_network
from .stack_urls import StackURLs

pytestmark = pytest.mark.stack_isolation("shared-clean-fixtures")

_FRONTED = pytest.mark.parametrize("runtime", (CLOUDFLARE, FASTLY), ids=str)


def _direct(stack: StackURLs, runtime: EdgeRuntime) -> str:
    """The edge's own address on the compose network, past the TLS front."""
    return {"edge": stack.edge, "fastly-edge": stack.fastly_edge}[runtime.edge_service]


@_FRONTED
def test_an_ai_agent_refused_through_the_tls_front_is_sent_to_the_https_rules(
    compose_stack: StackURLs, runtime: EdgeRuntime
) -> None:
    """Through the front, the capture proxy reports https and the edge believes it."""
    require_in_network()
    refused = read(compose_stack, runtime, runtime.article, headers={"User-Agent": AI_BOT_UA})
    assert refused.status == HTTPStatus.FORBIDDEN, refused
    assert refused.header("X-Content-Rules") == runtime.manifest_url, refused


@_FRONTED
def test_a_caller_that_is_not_the_proxy_cannot_claim_https_at_the_edge(
    compose_stack: StackURLs, runtime: EdgeRuntime
) -> None:
    """Sent straight to the edge with X-Forwarded-Proto: https, the claim is not believed."""
    require_in_network()
    path = urlsplit(runtime.article).path
    refused = present(
        f"{_direct(compose_stack, runtime)}{path}",
        headers={
            "Host": runtime.publisher,
            "User-Agent": AI_BOT_UA,
            "X-Forwarded-Proto": "https",
        },
    )
    assert refused.status == HTTPStatus.FORBIDDEN, refused.text
    assert refused.header("X-Content-Rules") == f"http://{runtime.publisher}{MANIFEST_PATH}", (
        refused
    )


def test_the_aws_shim_checks_a_signed_url_under_the_scheme_the_proxy_reports(
    compose_stack: StackURLs, seeded: SeededFixture, fresh_agent: FreshAgent
) -> None:
    """One delivered https URL: served through the front, refused sent straight with a claim."""
    require_in_network()
    item = resolve_and_buy(fresh_agent, seeded.aws.uri)
    assert item.retrieval_endpoint, f"the purchase answered no delivery URL: {item}"
    signed = item.retrieval_endpoint
    fetch_signed(
        signed, compose_stack, expect_marker="rain-on-tin-roof", key_path=fresh_agent.key_path
    )
    parts = urlsplit(signed)
    forged = present(
        f"{compose_stack.aws_edge}{parts.path}?{parts.query}",
        headers={"Host": parts.netloc, "X-Forwarded-Proto": "https"},
    )
    assert forged.status == HTTPStatus.FORBIDDEN, forged.text
    assert "signature_mismatch" in forged.text, forged.text
    # The same URL as an absolute-form target names its own https scheme: refused.
    absolute = present(f"{compose_stack.aws_edge}/", headers={"Host": parts.netloc}, target=signed)
    assert absolute.status == HTTPStatus.BAD_REQUEST, absolute.text
