"""E2E: one Broker purchase across exchange-a and its hosted second seat.

exchange-a's process sells as two seats here: its own (``exchange:8081``) and the
second seat (``second-seat.exchange.example``), both in the Broker's registry file
as VERIFIED. A batch with one item from each goes to the same process twice, once
per seat, and each answer must come back from the seat whose offer it was.

Purchase approval is separate from MCP registration, and other tests carry it:
the Broker refuses an Exchange it only knows as DISCOVERED
(``obligations/test_relay_faults.py``, the unapproved impostor), and an Exchange
whose probe was refused is not admitted (the Broker's
``purchase_registry_endpoint_integration_test.go``). A seat where the agent's
registration succeeded and the Broker still refuses to buy, first while the seat
is absent from the registry and then while it is DISCOVERED, is the third seat in
``test_runtime_seat_publish.py``.

Everything goes through BrokerService and ExchangeService.
"""

from __future__ import annotations

import pytest
from fora_sdk.client import CallError
from fora_sdk.sync import Client

from .admin_plane import admin_plane_reachable
from .exchanges import EXCHANGE_A_DOMAIN, SECOND_SEAT_OF_EXCHANGE_A_DOMAIN
from .fresh_agent import FreshAgent
from .misbehaving_exchange import FAULT_URIS, MISBEHAVING_DOMAIN, MisbehavingExchange, Mode
from .money_path import ARISTOTLE, READING_LIST, assert_bought, resolve_offers
from .reporting import readdressed, report_body
from .seed_accounts import open_active_account

pytestmark = [
    pytest.mark.stack_isolation("shared-clean-fixtures"),
    # A host run seeds no hosted seat's catalog and cannot name the seat as Host.
    pytest.mark.skipif(
        not admin_plane_reachable(), reason="hosted seats are reachable in-network only"
    ),
]


def _second_seat(agent: FreshAgent) -> Client:
    """A client for the second seat, with an active account there holding its welcome credit."""
    client = agent.seat_client(SECOND_SEAT_OF_EXCHANGE_A_DOMAIN)
    open_active_account(client, SECOND_SEAT_OF_EXCHANGE_A_DOMAIN, agent.host)
    return client


def test_a_batch_across_two_seats_of_one_process_is_answered_by_each_seat(
    fresh_agent: FreshAgent,
) -> None:
    """Each item comes back in its position from its own seat, and each sale is reported only there.

    The two reports are each accepted by the seat that sold. Each, readdressed to
    the other seat of the same process, is refused not_found: that seat holds no
    such transaction.
    """
    fresh_agent.fund(EXCHANGE_A_DOMAIN)
    second = _second_seat(fresh_agent)
    offers = resolve_offers(fresh_agent, [ARISTOTLE, READING_LIST])

    response = fresh_agent.broker.execute(offers)

    items = response.items or []
    assert [item.offer_id for item in items] == [o.offer.get("offer_id") for o in offers], items
    for item, seat in zip(
        items, (EXCHANGE_A_DOMAIN, SECOND_SEAT_OF_EXCHANGE_A_DOMAIN), strict=True
    ):
        assert_bought(item, f"the item sold by {seat}")
    sold_at_a, sold_at_a2 = items
    report_a = report_body(
        exchange=EXCHANGE_A_DOMAIN,
        transaction_id=str(sold_at_a.transaction_id),
        billing_id=sold_at_a.billing_id,
    )
    report_a2 = report_body(
        exchange=SECOND_SEAT_OF_EXCHANGE_A_DOMAIN,
        transaction_id=str(sold_at_a2.transaction_id),
        billing_id=sold_at_a2.billing_id,
    )
    seat_a = fresh_agent.exchange(EXCHANGE_A_DOMAIN)

    for client, report, leg in (
        (
            second,
            readdressed(report_a, SECOND_SEAT_OF_EXCHANGE_A_DOMAIN),
            "exchange-a's sale at the second seat",
        ),
        (seat_a, readdressed(report_a2, EXCHANGE_A_DOMAIN), "the second seat's sale at exchange-a"),
    ):
        with pytest.raises(CallError) as refused:
            client.report_usage(report)
        assert refused.value.code == "not_found", f"{leg}: refused as {refused.value.code!r}"
    assert seat_a.report_usage(report_a).report_id, (
        "exchange-a's seat did not take its own sale's report"
    )
    assert second.report_usage(report_a2).report_id, (
        "the second seat did not take its own sale's report"
    )


def test_an_answer_naming_an_offer_nobody_sent_is_refused_for_its_group_only(
    fresh_agent: FreshAgent, misbehaving_exchange: MisbehavingExchange
) -> None:
    """The impostor answers with the right count and a foreign offer_id; only its items are refused.

    The batch holds the impostor's items and the second seat's. The impostor's
    answer carries one result per item, but the first names an offer the Broker
    never sent, so the Broker cannot place it: every item of that group is refused
    ``internal``. The second seat's item, answered by exchange-a's process, is bought.
    """
    second = _second_seat(fresh_agent)
    impostor_offers = [
        misbehaving_exchange.offer(fresh_agent, MISBEHAVING_DOMAIN, uri) for uri in FAULT_URIS
    ]
    (seat_offer,) = resolve_offers(fresh_agent, [READING_LIST])
    misbehaving_exchange.answer(fresh_agent, Mode.FOREIGN)

    response = fresh_agent.broker.execute([*impostor_offers, seat_offer])

    *refused, bought = response.items or []
    assert len(refused) == len(impostor_offers), response.items
    for item, offer in zip(refused, impostor_offers, strict=True):
        assert item.offer_id == offer.offer.get("offer_id"), item
        assert item.refusal is not None and item.refusal.code == "internal", item
        assert item.refusal.party == MISBEHAVING_DOMAIN, item
    assert_bought(bought, "the second seat's item beside the foreign answer")
    assert second.report_usage(
        report_body(
            exchange=SECOND_SEAT_OF_EXCHANGE_A_DOMAIN,
            transaction_id=str(bought.transaction_id),
            billing_id=bought.billing_id,
        )
    ).report_id, "the second seat did not take the report of the item it sold"
