"""Obligations MCP-014, MCP-015 and MCP-016: what fora_report, fora_discover and fora_execute send and return.

The contract is the identity service overview of the pinned protocol module
``github.com/FORA-Protocol/protocol``
(``website/src/content/docs/components/identity/overview.mdx``), "The five tools".

THE SURFACE. The tools are called through the MCP send seam (``mcp_client.py``).
What the identity service sent the Broker, an Exchange or a delivery edge is read
off the stack's capture proxy (``harness.capture_proxy``, ADR-028 D8 H12), scoped
by the calling agent's subdomain, and what it logged is read from the identity
container's own JSON log. Every test signs up agents of its own (ADR-028 D7).
"""

from __future__ import annotations

import uuid
from urllib.parse import urlsplit

import pytest
from wire.models import DiscoveryRequest, RequesterType, UsageReport

from .._compose import await_one_log_record
from ..capture_proxy import BROKER_DOMAIN, CaptureProxy
from ..e2e_catalog import DEMO_PHILOSOPHY_DOMAIN
from ..edge_fetch import present
from ..exchanges import EXCHANGE_A_DOMAIN
from ..identity_requests import PRICED_SELLER, PRICED_URI
from ..mcp_agents import McpAgentFactory, assert_signed_as
from ..mcp_client import mcp_session
from ..mcp_helpers import buy, first_discovered_offer, report_arguments
from ..money_path import ARISTOTLE
from ..obligation_registry import Obligation, obligation
from ..publisher_origins import PUBLISHER_ORIGINS
from ..seed import SeededFixture
from ..seed_accounts import REGISTRATION_DATA
from ..stack_urls import StackURLs

pytestmark = pytest.mark.stack_isolation("shared-clean-fixtures")


@obligation(Obligation.MCP_014)
async def test_report_goes_from_the_service_to_the_selling_exchange_signed_by_the_buyer(
    identity_ready: StackURLs,
    fresh_mcp_agent_factory: McpAgentFactory,
    seeded: SeededFixture,  # The seller's seat and catalog must exist before Register.
    capture_proxy: CaptureProxy,
) -> None:
    """fora_report sends one UsageReport, to exchange-c only, signed as the buying agent.

    The service is configured with no Exchange, and the Broker is the one peer it
    is configured with. The report goes to neither: the one UsageReport on the
    record goes from the identity service to exchange-c, the Exchange the offer
    names. It carries the transaction, the idempotency key and the usage function
    the agent passed, it is signed as the agent with a key the agent's own
    directory publishes, and it carries no bearer.
    """
    agent = fresh_mcp_agent_factory()
    traffic = capture_proxy.watch(agent.subdomain)
    async with mcp_session(identity_ready, agent.bearer) as mcp:
        await mcp.call("fora_register", {"exchange": PRICED_SELLER, "fields": REGISTRATION_DATA})
        item = await buy(mcp, PRICED_URI, PRICED_SELLER)
        report = report_arguments(PRICED_SELLER, item)
        await mcp.call("fora_report", report)

    (sent,) = traffic.await_carrying(UsageReport, caller="identity")
    assert sent.target == PRICED_SELLER, (
        f"the report went to {sent.target}, not the seller {PRICED_SELLER}"
    )
    assert not traffic.carrying(UsageReport, target=BROKER_DOMAIN), "a report went to the Broker"
    assert not traffic.carrying(UsageReport, target=EXCHANGE_A_DOMAIN), (
        "a report went to exchange-a"
    )
    message = sent.message_as(UsageReport)
    assert message.transaction_id == report["transaction_id"], message
    assert message.idempotency_key == report["idempotency_key"], message
    assert message.usage is not None, f"the report carries no usage: {message}"
    assert list(message.usage.function or []) == report["function"], (
        f"the report names function {message.usage.function}, the agent passed {report['function']}"
    )
    assert_signed_as(sent, agent)
    assert not sent.header("authorization"), "the agent's bearer travelled to the Exchange"


@obligation(Obligation.MCP_015)
async def test_discover_keeps_one_group_per_uri_across_issuers_and_names_the_caller(
    identity_ready: StackURLs,
    fresh_mcp_agent_factory: McpAgentFactory,
    seeded: SeededFixture,  # The catalogs must exist before discovery.
    capture_proxy: CaptureProxy,
) -> None:
    """A batch of three URIs comes back as three groups, in order, each with its own issuer's offers.

    The first URI is sold by exchange-a and the second by exchange-c, so the
    service verifies offers against two Exchanges' keys; every offer in a group
    names that group's URI as its canonical URL. The third is in no
    catalog and comes back as an empty, unlicensed group with its typed reason,
    never dropped. The Resolve the service sent the Broker carries the URIs
    verbatim, names the calling agent as an agent requester by its https origin,
    and carries no bearer. The service sends no request that names the agent to
    any party but the Broker. To verify the offers, the service may read each
    issuer's offer-signing key from that Exchange's key directory. That read
    names no agent, so this check neither sees it nor claims anything about it.
    The service logs one discovery line at INFO with no offer rejected.
    """
    agent = fresh_mcp_agent_factory()
    unknown = f"http://{DEMO_PHILOSOPHY_DOMAIN}/articles/never-seeded-{uuid.uuid4().hex}.txt"
    # ARISTOTLE is sold by exchange-a, so a batch naming it beside PRICED_URI
    # spans two issuers.
    uris = [ARISTOTLE, PRICED_URI, unknown]
    traffic = capture_proxy.watch(agent.subdomain)
    async with mcp_session(identity_ready, agent.bearer) as mcp:
        discovered = (await mcp.call("fora_discover", {"uris": uris})).structured

    groups = discovered["offer_groups"]
    assert [group["uri"] for group in groups] == uris, f"the groups are {groups}"
    for group, issuer in ((groups[0], EXCHANGE_A_DOMAIN), (groups[1], PRICED_SELLER)):
        assert group["offers"], f"{group['uri']} carried no offer: {group}"
        assert group["licensed"] is True, f"{group['uri']} has offers and is not licensed: {group}"
        assert {offer["exchange"] for offer in group["offers"]} == {issuer}, group
        named = {offer.get("identity", {}).get("canonical_url") for offer in group["offers"]}
        assert named == {group["uri"]}, f"{group['uri']} carries offers for {named}"
    assert not groups[2].get("offers"), f"an uncatalogued URI carried offers: {groups[2]}"
    assert groups[2]["licensed"] is False, f"an uncatalogued URI is licensed: {groups[2]}"
    assert groups[2].get("absence_reason") == "OFFER_ABSENCE_REASON_NOT_IN_CATALOG", groups[2]
    for group in groups:
        assert not group.get("rejected"), f"{group['uri']}: offers were rejected: {group}"

    (resolve,) = traffic.await_carrying(DiscoveryRequest, caller="identity", target=BROKER_DOMAIN)
    sent = resolve.message_as(DiscoveryRequest)
    assert list(sent.uris or []) == uris, f"the Broker was asked for {sent.uris}, want {uris}"
    assert sent.requester is not None, f"the Resolve names no requester: {sent}"
    assert str(sent.requester.id) == agent.signing_origin, sent.requester
    assert sent.requester.type == RequesterType.REQUESTER_TYPE_AGENT, sent.requester
    assert not resolve.header("authorization"), "the agent's bearer travelled to the Broker"
    elsewhere = [
        (r.target, r.path)
        for r in traffic.requests()
        if r.caller == "identity" and r.target != BROKER_DOMAIN
    ]
    assert not elsewhere, f"the service sent the agent's discovery past the Broker: {elsewhere}"

    _, logged = await_one_log_record(
        "identity",
        "identity.mcp.discover",
        matching=lambda _, record: record.get("subdomain") == agent.subdomain,
        what=agent.subdomain,
    )
    assert logged.get("level") == "INFO", f"the discovery was logged as {logged}"
    assert (logged.get("uris"), logged.get("groups"), logged.get("rejected")) == (3, 3, 0), logged


@pytest.mark.parametrize("embed", [None, True], ids=["embed-absent", "embed-true"])
@obligation(Obligation.MCP_016)
async def test_delivered_content_is_named_by_its_canonical_url_never_the_signed_one(
    identity_ready: StackURLs,
    fresh_mcp_agent_factory: McpAgentFactory,
    seeded: SeededFixture,
    capture_proxy: CaptureProxy,
    embed: bool | None,
) -> None:
    """The embedded resource is the origin's bytes, named by the canonical URL, with a bare media type.

    fora_execute embeds the content when embed_content is absent and when it is
    true. The delivery URL is a credential bound to the agent's key, so it must not
    be what names the content in the tool result. The one resource carries exactly
    the bytes the publisher's origin serves for the page, fetched from the delivery
    edge once. Its uri is the canonical URL the offer identifies, carries no
    signature or key binding, and its media type is the origin's without parameters.
    """
    agent = fresh_mcp_agent_factory()
    arguments: dict[str, object] = {}
    if embed is not None:
        arguments["embed_content"] = embed
    traffic = capture_proxy.watch(agent.subdomain)
    async with mcp_session(identity_ready, agent.bearer) as mcp:
        offer = await first_discovered_offer(mcp, seeded.free.uri)
        executed = await mcp.call("fora_execute", {"offers": [offer], **arguments})

    assert len(executed.structured["items"]) == 1, executed.structured
    assert len(executed.text_copy["items"]) == 1, executed.text_copy
    (resource,) = executed.embedded
    origin = present(
        f"{PUBLISHER_ORIGINS[seeded.free.domain]}{urlsplit(seeded.free.uri).path}", headers={}
    )
    assert origin.status == 200, f"the origin answered {origin.status} for {seeded.free.uri}"
    assert resource.body == origin.body, (
        f"the embedded bytes differ from the origin's: {resource.body[:200]!r}"
    )
    assert origin.media_type, f"the origin names no media type for {seeded.free.uri}"
    assert resource.mime_type == origin.media_type, (
        f"the media type is {resource.mime_type!r}, want the origin's bare {origin.media_type!r}"
    )
    canonical = offer.get("identity", {}).get("canonical_url")
    assert canonical, f"the seeded offer names no canonical URL: {offer}"
    assert resource.uri == canonical, f"the content is named {resource.uri!r}, not {canonical!r}"
    for credential in ("sig=", "agent_id=", "kid="):
        assert credential not in resource.uri, (
            f"the resource uri carries {credential}: {resource.uri}"
        )
    fetched = [r for r in traffic.requests() if r.target == seeded.free.domain]
    assert len(fetched) == 1, f"the edge was asked {len(fetched)} times: {fetched}"
