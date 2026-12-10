"""Shared MCP setup for the harness, over the MCP send seam (``mcp_client.py``).

Discovery, a purchase, and the arguments of the report that follows it: the
arrange steps every MCP suite repeats on the way to the call it is about.
"""

from __future__ import annotations

import uuid
from collections.abc import Mapping
from typing import Any

from .broker_purchase import AI_INPUT
from .mcp_client import McpSession


async def first_discovered_offer(mcp: McpSession, uri: str) -> dict[str, Any]:
    """Discover one URI over MCP and return its first group's first offer, unchanged."""
    groups = (await mcp.call("fora_discover", {"uris": [uri]})).structured["offer_groups"]
    assert groups and groups[0]["offers"], f"no offers discovered for {uri!r}: {groups}"
    offer: dict[str, Any] = groups[0]["offers"][0]
    return offer


async def execute_offer(mcp: McpSession, offer: Mapping[str, Any]) -> dict[str, Any]:
    """License ``offer`` through fora_execute without fetching its content; return the one item.

    Fails when the answer carries other than one item, or when the purchase was
    denied, so a test that goes on to report or fetch never does so with an item
    that was not bought.
    """
    executed = (
        await mcp.call("fora_execute", {"offers": [dict(offer)], "embed_content": False})
    ).structured
    items = executed["items"]
    assert len(items) == 1, f"one offer answered {len(items)} items: {executed}"
    item: dict[str, Any] = dict(items[0])
    assert not item.get("denial_reason"), f"the purchase was denied: {item}"
    return item


async def buy(mcp: McpSession, uri: str, seller: str) -> dict[str, Any]:
    """Discover ``uri``, check ``seller`` offers it, and buy it; return the one bought item."""
    offer = await first_discovered_offer(mcp, uri)
    assert offer.get("exchange") == seller, (
        f"{uri} is offered by {offer.get('exchange')}, want {seller}"
    )
    return await execute_offer(mcp, offer)


def report_arguments(exchange: str, item: Mapping[str, Any]) -> dict[str, Any]:
    """The fora_report arguments for the bought ``item`` sold by ``exchange``, under a fresh key."""
    report: dict[str, Any] = {
        "exchange": exchange,
        "transaction_id": str(item["transaction_id"]),
        "idempotency_key": f"report-{uuid.uuid4().hex}",
        "function": [AI_INPUT],
    }
    if item.get("billing_id"):
        report["billing_id"] = item["billing_id"]
    return report


async def status_entry(mcp: McpSession, exchange: str) -> dict[str, Any]:
    """The one account entry ``exchange`` itself answers a targeted fora_status with."""
    status = (await mcp.call("fora_status", {"exchange": exchange})).structured
    assert len(status["accounts"]) == 1, f"asked about {exchange}, answered {status}"
    entry = status["accounts"][0]
    assert entry["exchange"] == exchange, f"asked about {exchange}, answered for {entry}"
    assert entry["source"] == "exchange", f"not {exchange}'s own answer: {entry}"
    return dict(entry)


async def register_and_confirm(
    mcp: McpSession, exchange: str, fields: Mapping[str, Any]
) -> tuple[dict[str, Any], dict[str, Any]]:
    """Register at ``exchange``; return the registration and the account entry its status then reports.

    Asserts what only that Exchange can answer once it accepted the registration:
    its own entry says registered and carries the billing reference the
    registration returned.
    """
    registered: dict[str, Any] = (
        await mcp.call("fora_register", {"exchange": exchange, "fields": dict(fields)})
    ).structured
    entry = await status_entry(mcp, exchange)
    assert entry["registered"] is True, (
        f"{exchange} reports no account after the registration: {entry}"
    )
    assert registered["billing_ref"], (
        f"the registration at {exchange} opened no account: {registered}"
    )
    assert entry["billing_ref"] == registered["billing_ref"], (registered, entry)
    return registered, entry
