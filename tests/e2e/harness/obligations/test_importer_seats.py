"""The importer job over two seats of one Exchange, and what it sends (PUB-020 to PUB-026).

The importer reads every seat in exchange-a's database and pushes each active
seat's listings to ``https://<seat domain>``, through the stack's TLS front and the
capture proxy, trusting the stack's CA as a deployment trusts a public one. Two
of those seats have a console of their own: ``tenant-seat-a`` (``exchange:8081``),
through ``console``, and ``tenant-seat-a2`` (``second-seat.exchange.example``),
through ``console-b``. Each journey here registers a fresh publisher's site on
each of the two through its own console, runs the stack's ``importer`` job, and
reads what the run did three ways: the job's own ``importer.*`` lines, the pushes
the capture proxy recorded on their way to the seats, and what each seat then
offers an agent through DiscoverResources.

  1. Two seats in one run (PUB-020, PUB-022 to PUB-024, PUB-026). One run imports both
     sites. The site on tenant-seat-a lists more licensed pages than one
     PushResources submission holds, so its listing goes out in more than one
     push, and the checks on the pushes' headers cover every push of a listing.
     Each site goes out in exactly the pushes its pages need, every licensed
     page once, and the run's ``importer.start`` line counts the listings the
     run then logged, in all and for each seat it counts, tenant-seat-a3 with no
     eligible listing as 0.
  2. A seat that does not answer (PUB-021). For one run the capture proxy drops
     every push the importer sends to ``exchange:8081``: it records the push and
     closes the front's connection without an answer, as it does for a party it
     cannot reach. In this stack only
     the importer labels its pushes (``X-Fora-Catalog-Source: auto-import``), and
     the fault names that label, so no other sender's request to the seat is
     touched. The run takes the seats in tenant-id order, so the seat that does
     not answer is imported before tenant-seat-a2; the test checks that order
     from the positions of the two listings' lines. A second run, with the fault
     disarmed, follows.
  3. A push held past the listing deadline (PUB-025). One run, with its listing
     timeout set short, imports a fresh site on tenant-seat-a whose listing goes
     out in two pushes. The capture proxy forwards the first push and holds the
     second for far longer than the listing timeout: if the importer gives up on
     it, the push never reaches the seat, and if it waits the hold out, the push is
     forwarded. The listing is unconfirmed; the first and last pages of the first
     push stay offered, and those of the held push are not.

The listing outcome is read from the job's log line, because no public or admin
surface reports it (``harness/importer.py``). Nothing reads or writes a database.
Each journey claims its own logins, domains and agent, so the module passes again
on a stack it has already run on (ADR-028 D7).
"""

from __future__ import annotations

from collections import Counter
from collections.abc import Iterator
from dataclasses import dataclass

import pytest
from wire.models import PushResourcesRequest

from ..broker_purchase import discover_group
from ..capture_proxy import CapturedRequest, CaptureProxy
from ..conftest import StackURLs
from ..e2e_catalog import CATALOG_CONTRIBUTOR_ID, catalog_uri
from ..exchanges import (
    EXCHANGE_A_DOMAIN,
    SECOND_SEAT_OF_EXCHANGE_A,
    SECOND_SEAT_OF_EXCHANGE_A_DOMAIN,
    THIRD_SEAT_OF_EXCHANGE_A,
    seat_exchange_url,
    seat_tenant_id,
)
from ..fresh_agent import AgentFactory, FreshAgent
from ..importer import (
    AUTO_IMPORT,
    COMPLETE,
    RECORDED_LISTING,
    SOURCE_HEADER,
    UNCONFIRMED,
    ImportRun,
    entries_per_push,
    is_listing_line,
    run_import_job,
)
from ..in_network import in_network
from ..mcp_transport import REQUEST_ID_HEADER
from ..obligation_registry import Obligation, obligation
from ..publisher_accounts import PublisherFactory
from ..publisher_journey import onboard
from ..publisher_sites import Site, mint_site
from ..seed import SeededFixture

# ADR-008 D5. The one shared setting a journey changes is the capture proxy's
# fault, which dropping() and holding() disarm however the run ends.
pytestmark = pytest.mark.stack_isolation("shared-clean-fixtures")

#: More licensed pages than one submission holds: the pinned protocol module
#: bounds PushResourcesRequest.entries at 256 (repeated.max_items). The first
#: journey checks that the listing did go out in more than one push.
_MANY_STORIES = 300


@dataclass(frozen=True)
class Seat:
    """A seat of exchange-a with a console: its tenant id, its hostname, and its console.

    ``endpoint`` is where that console calls the seat's Exchange, and so the
    Exchange a site's edge package must name for the console to verify it
    (:func:`seat_exchange_url`).
    """

    tenant_id: str
    hostname: str
    console: str
    endpoint: str


def _seats(stack: StackURLs) -> tuple[Seat, Seat]:
    """tenant-seat-a and tenant-seat-a2, in the order the importer takes them."""
    return (
        Seat(
            seat_tenant_id(EXCHANGE_A_DOMAIN),
            EXCHANGE_A_DOMAIN,
            stack.console,
            seat_exchange_url(EXCHANGE_A_DOMAIN),
        ),
        Seat(
            SECOND_SEAT_OF_EXCHANGE_A,
            SECOND_SEAT_OF_EXCHANGE_A_DOMAIN,
            stack.console_b,
            seat_exchange_url(SECOND_SEAT_OF_EXCHANGE_A_DOMAIN),
        ),
    )


@dataclass(frozen=True)
class Stack:
    """The stack as the module drives it: its URLs, the capture proxy, and an agent of its own."""

    urls: StackURLs
    proxy: CaptureProxy
    agent: FreshAgent

    @property
    def seats(self) -> tuple[Seat, Seat]:
        return _seats(self.urls)


@pytest.fixture(scope="module")
def stack(
    compose_stack: StackURLs,
    seeded: SeededFixture,  # noqa: ARG001 — ordering: registration needs the seed's seats
    tmp_path_factory: pytest.TempPathFactory,
) -> Iterator[Stack]:
    urls = compose_stack
    if not in_network() or not (urls.sites and urls.capture_proxy and urls.console_b):
        pytest.skip("the importer, the consoles and the capture proxy are in-network only")
    agents = AgentFactory(urls, tmp_path_factory.mktemp("importer-seats-agent"))
    yield Stack(urls, CaptureProxy(urls.capture_proxy), agents())
    agents.close()


def _register(stack: Stack, seat: Seat, site: Site) -> None:
    """Onboard ``site`` as a fresh publisher through ``seat``'s console, up to verified."""
    on_seat = stack.urls._replace(console=seat.console, exchange=seat.endpoint)
    publishers = PublisherFactory(on_seat)
    try:
        onboarding = onboard(on_seat, publishers(), site)
    finally:
        publishers.close()
    assert onboarding.connected.verified, (
        f"{site.domain} was not verified on {seat.tenant_id}: {onboarding.connected}"
    )
    named = [e.domain for e in onboarding.manifest.exchanges or []]
    assert named == [seat.hostname], f"{seat.console} built a file naming {named}"


def _pushes(proxy: CaptureProxy, site: Site, *, after: int, until: int) -> list[CapturedRequest]:
    """The catalog pushes naming ``site`` that the proxy recorded in (after, until]."""
    return [
        request
        for request in proxy.captured(site.domain, after=after)
        if request.carries(PushResourcesRequest) and request.seq <= until
    ]


def _offered(agent: FreshAgent, seat: Seat, uri: str) -> bool:
    """Whether ``seat`` offers ``uri``, discovered there as ``agent``."""
    client = agent.seat_client(seat.hostname)
    found = discover_group(client, seat.hostname, uri, f"{uri} at {seat.hostname}")
    return bool(found.result.verified)


@dataclass(frozen=True)
class ImportedRun:
    """One run of the job, its pushes for each seat's site, and the sites by tenant id."""

    run: ImportRun
    sites: dict[str, Site]
    pushes: dict[str, list[CapturedRequest]]

    def every_push(self) -> list[CapturedRequest]:
        return [push for pushes in self.pushes.values() for push in pushes]


def _import(
    stack: Stack, sites: dict[str, Site], *, listing_timeout_s: int | None = None
) -> ImportedRun:
    start = stack.proxy.latest()
    run = run_import_job(listing_timeout_s=listing_timeout_s)
    end = stack.proxy.latest()
    pushes = {
        tenant: _pushes(stack.proxy, site, after=start, until=end) for tenant, site in sites.items()
    }
    return ImportedRun(run, sites, pushes)


# ── Journey 1: two seats in one run ────────────────────────────────────────


@pytest.fixture(scope="module")
def two_seats(stack: Stack) -> ImportedRun:
    first, second = stack.seats
    sites = {first.tenant_id: mint_site(stories=_MANY_STORIES), second.tenant_id: mint_site()}
    for seat in stack.seats:
        _register(stack, seat, sites[seat.tenant_id])
    imported = _import(stack, sites)
    assert len(imported.pushes[first.tenant_id]) > 1, (
        f"the {_MANY_STORIES}-page listing went out in "
        f"{len(imported.pushes[first.tenant_id])} push, so no check here covers more than one"
    )
    return imported


@obligation(Obligation.PUB_020)
def test_one_run_pushes_each_seats_site_to_that_seats_own_hostname(
    stack: Stack, two_seats: ImportedRun
) -> None:
    """Each listing completes, every push of it names its own seat, and each seat offers its own pages.

    Each seat offers the first and last pages of its own site and neither of the
    other seat's.
    """
    for seat in stack.seats:
        site = two_seats.sites[seat.tenant_id]
        outcome = two_seats.run.listing(seat.tenant_id, site.domain)
        pages = len(site.licensed)
        assert (
            outcome.outcome,
            outcome.entries,
            outcome.accepted,
            outcome.refused,
            outcome.unconfirmed,
            outcome.unsent,
            outcome.skipped,
            outcome.level,
        ) == (COMPLETE, pages, pages, 0, 0, 0, 0, "INFO"), outcome
        pushes = two_seats.pushes[seat.tenant_id]
        assert pushes, f"no push for {site.domain} reached the capture proxy"
        for push in pushes:
            message = push.message_as(PushResourcesRequest)
            assert (push.target, message.exchange, message.tenant_id) == (
                seat.hostname,
                seat.hostname,
                seat.tenant_id,
            ), f"a push of {site.domain} went to {push.target} for {message.exchange}"
        _sent_once_in_the_fewest_pushes(site, pushes)

    first, second = stack.seats
    for seat, other in ((first, second), (second, first)):
        mine, theirs = two_seats.sites[seat.tenant_id], two_seats.sites[other.tenant_id]
        for own in (mine.licensed[0], mine.licensed[-1]):
            assert _offered(stack.agent, seat, own), f"{seat.hostname} does not offer {own}"
        for foreign in (theirs.licensed[0], theirs.licensed[-1]):
            assert not _offered(stack.agent, seat, foreign), (
                f"{seat.hostname} offers {foreign}, a page of the other seat's site"
            )


def _sent_once_in_the_fewest_pushes(site: Site, pushes: list[CapturedRequest]) -> None:
    """The pushes of ``site`` number as many as its licensed pages need, and carry each page once."""
    bound = entries_per_push()
    needed = -(-len(site.licensed) // bound)
    assert len(pushes) == needed, (
        f"{len(site.licensed)} pages of {site.domain} went out in {len(pushes)} pushes; "
        f"{bound} to a push, they need {needed}"
    )
    sent = [page for push in pushes for page in _sent(push)]
    assert sorted(sent) == sorted(site.licensed), (
        f"the pushes of {site.domain} carried {len(sent)} entries, "
        f"{len(set(sent))} of them distinct, for {len(site.licensed)} licensed pages"
    )


@obligation(Obligation.PUB_026)
def test_the_runs_start_line_counts_the_listings_of_each_seat(
    stack: Stack, two_seats: ImportedRun
) -> None:
    """importer.start, then the listing lines, then importer.done; importer.start counts the listings.

    It counts them in all and for each seat it counts, tenant-seat-a3, a seat with no
    eligible listing, as 0, and the listing lines are the ones the same run logged.
    """
    lines = two_seats.run.run_lines()
    messages = [str(line.get("msg")) for line in lines]
    listed = [at for at, line in enumerate(lines) if is_listing_line(line)]
    assert listed, messages
    assert messages.index("importer.start") < listed[0], messages
    assert listed[-1] < messages.index("importer.done"), messages
    started = two_seats.run.line("importer.start")
    assert started.get("level") == "INFO", started
    by_tenant = started.get("listings_by_tenant")
    assert isinstance(by_tenant, dict), started
    logged = Counter(str(line.get("tenant_id")) for line in two_seats.run.listing_lines())
    assert started.get("listings") == sum(logged.values()), (
        f"importer.start counts {started.get('listings')} listings; the run logged {logged}"
    )
    assert started.get("tenants") == len(by_tenant), started
    assert sum(by_tenant.values()) == started.get("listings"), started
    # Counter reads a seat with no line as 0.
    for tenant, counted in by_tenant.items():
        assert counted == logged[tenant], (
            f"importer.start counts {counted} listings on {tenant}; the run logged {logged[tenant]}"
        )
    for seat in stack.seats:
        assert logged[seat.tenant_id] > 0, f"the run logged no listing on {seat.tenant_id}"
    zero = (by_tenant.get(THIRD_SEAT_OF_EXCHANGE_A), logged[THIRD_SEAT_OF_EXCHANGE_A])
    assert zero == (0, 0), (
        f"importer.start counts {zero[0]} listings on {THIRD_SEAT_OF_EXCHANGE_A} and the run "
        f"logged {zero[1]}; this test needs that seat in the run with no eligible listing"
    )


@obligation(Obligation.PUB_022)
def test_every_push_of_the_run_carries_the_import_label_once(two_seats: ImportedRun) -> None:
    for push in two_seats.every_push():
        assert push.header_values(SOURCE_HEADER) == [AUTO_IMPORT], (
            f"push {push.seq} to {push.target} carried {SOURCE_HEADER} "
            f"{push.header_values(SOURCE_HEADER)}"
        )


@obligation(Obligation.PUB_023)
def test_the_runs_lines_and_pushes_carry_one_request_id(two_seats: ImportedRun) -> None:
    lines = two_seats.run.run_lines()
    logged = {str(line.get("msg")) for line in lines}
    assert {"importer.start", RECORDED_LISTING, "importer.done"} <= logged, logged
    ids = {line.get("request_id") for line in lines}
    assert len(ids) == 1, f"the run's importer.* lines carry the request ids {ids}"
    (run_id,) = ids
    assert isinstance(run_id, str) and run_id, f"the run's lines carry request_id {run_id!r}"
    for push in two_seats.every_push():
        assert push.header_values(REQUEST_ID_HEADER) == [run_id], (
            f"push {push.seq} to {push.target} carried {REQUEST_ID_HEADER} "
            f"{push.header_values(REQUEST_ID_HEADER)}; the run's lines carry {run_id}"
        )


@obligation(Obligation.PUB_024)
def test_every_push_of_the_run_names_the_contributors_own_origin(two_seats: ImportedRun) -> None:
    started = two_seats.run.line("importer.start")
    assert started.get("contributor") == CATALOG_CONTRIBUTOR_ID, started
    for push in two_seats.every_push():
        assert push.header("signature-agent") == f'sig1="https://{CATALOG_CONTRIBUTOR_ID}"', (
            f"push {push.seq} to {push.target} named Signature-Agent "
            f"{push.header('signature-agent')!r}"
        )


# ── Journey 2: a seat that does not answer ─────────────────────────────────


@dataclass(frozen=True)
class Unreachable:
    """The run while the capture proxy dropped the importer's pushes to tenant-seat-a, and the run after it.

    ``offered_during`` says, per tenant id, whether the seat offered its site's
    first page between the two runs.
    """

    dropped: ImportedRun
    offered_during: dict[str, bool]
    rerun: ImportedRun


@pytest.fixture(scope="module")
def unreachable(stack: Stack) -> Unreachable:
    dead = stack.seats[0]
    sites = {seat.tenant_id: mint_site() for seat in stack.seats}
    for seat in stack.seats:
        _register(stack, seat, sites[seat.tenant_id])
    with stack.proxy.dropping(
        PushResourcesRequest, target=dead.hostname, header=SOURCE_HEADER, value=AUTO_IMPORT
    ):
        dropped = _import(stack, sites)
    offered = {
        seat.tenant_id: _offered(stack.agent, seat, sites[seat.tenant_id].licensed[0])
        for seat in stack.seats
    }
    return Unreachable(dropped, offered, _import(stack, sites))


@obligation(Obligation.PUB_021, negative=True)
def test_a_seat_that_does_not_answer_leaves_its_listing_unconfirmed(
    stack: Stack, unreachable: Unreachable
) -> None:
    """Every push to the seat was dropped; the listing is unconfirmed and the run fails."""
    dead = stack.seats[0]
    dropped = unreachable.dropped
    site = dropped.sites[dead.tenant_id]
    outcome = dropped.run.listing(dead.tenant_id, site.domain)
    pages = len(site.licensed)
    assert (
        outcome.outcome,
        outcome.entries,
        outcome.unconfirmed,
        outcome.accepted,
        outcome.refused,
        outcome.unsent,
        outcome.level,
    ) == (UNCONFIRMED, pages, pages, 0, 0, 0, "WARN"), outcome
    pushes = dropped.pushes[dead.tenant_id]
    assert pushes, f"no push for {site.domain} reached the capture proxy"
    assert all(push.dropped and push.target == dead.hostname for push in pushes), [
        (push.seq, push.target, push.dropped) for push in pushes
    ]
    dropped.run.assert_failed()
    assert not unreachable.offered_during[dead.tenant_id], (
        f"{dead.hostname} offers {site.licensed[0]}, though no push of it was answered"
    )


@obligation(Obligation.PUB_021)
def test_the_run_goes_on_to_the_next_seat_and_a_later_run_completes(
    stack: Stack, unreachable: Unreachable
) -> None:
    """The seat after the one that did not answer completes in the same run; the next run completes the first."""
    dead, live = stack.seats
    dropped = unreachable.dropped
    live_site = dropped.sites[live.tenant_id]
    dead_site = dropped.sites[dead.tenant_id]
    # Going on to the next seat is shown only if the seat that failed came first.
    dead_at = dropped.run.listing_position(dead.tenant_id, dead_site.domain)
    live_at = dropped.run.listing_position(live.tenant_id, live_site.domain)
    assert dead_at < live_at, (
        f"{live.tenant_id} was imported before {dead.tenant_id} "
        f"(listing lines {live_at} and {dead_at}), so this run does not show it went on after a failure"
    )
    outcome = dropped.run.listing(live.tenant_id, live_site.domain)
    live_pages = len(live_site.licensed)
    assert (outcome.outcome, outcome.entries, outcome.accepted, outcome.level) == (
        COMPLETE,
        live_pages,
        live_pages,
        "INFO",
    ), outcome
    pushes = dropped.pushes[live.tenant_id]
    assert pushes and not any(push.dropped for push in pushes), [
        (push.seq, push.target, push.dropped) for push in pushes
    ]
    assert unreachable.offered_during[live.tenant_id], (
        f"{live.hostname} does not offer {live_site.licensed[0]}"
    )

    again = unreachable.rerun.run.listing(dead.tenant_id, dead_site.domain)
    assert (again.outcome, again.accepted) == (COMPLETE, len(dead_site.licensed)), again
    assert _offered(stack.agent, dead, dead_site.licensed[0]), (
        f"{dead.hostname} does not offer {dead_site.licensed[0]} after the run that completed"
    )


# ── Journey 3: a push held past the listing deadline ───────────────────────

#: The run's IMPORT_LISTING_TIMEOUT while a push is held. It bounds each listing of
#: the run on its own, the other tests' listings too.
_SHORT_LISTING_TIMEOUT_S = 30
#: How long the capture proxy holds the second push: far past the listing
#: timeout, so a push the deadline did not end waits the hold out and is forwarded.
_HOLD_S = 150


@dataclass(frozen=True)
class HeldPush:
    """The run in which the capture proxy held the second push of ``site``'s listing on ``seat``."""

    seat: Seat
    site: Site
    imported: ImportedRun

    @property
    def pushes(self) -> list[CapturedRequest]:
        return self.imported.pushes[self.seat.tenant_id]


@pytest.fixture(scope="module")
def held_push(stack: Stack) -> HeldPush:
    seat = stack.seats[0]
    site = mint_site(stories=_MANY_STORIES)
    _register(stack, seat, site)
    with stack.proxy.holding(
        PushResourcesRequest,
        target=seat.hostname,
        header=SOURCE_HEADER,
        value=AUTO_IMPORT,
        contains=site.domain,
        nth=2,
        seconds=_HOLD_S,
    ):
        imported = _import(
            stack, {seat.tenant_id: site}, listing_timeout_s=_SHORT_LISTING_TIMEOUT_S
        )
    return HeldPush(seat, site, imported)


def _sent(push: CapturedRequest) -> list[str]:
    """The pages ``push`` carried, in the order it carried them."""
    return [
        catalog_uri(entry.domain, entry.path)
        for entry in push.message_as(PushResourcesRequest).entries or []
    ]


@obligation(Obligation.PUB_025, negative=True)
def test_the_listing_deadline_ends_a_held_push_and_keeps_the_push_accepted_before_it(
    stack: Stack, held_push: HeldPush
) -> None:
    """The deadline ends the held push, and the listing is unconfirmed."""
    seat, site = held_push.seat, held_push.site
    pushes = held_push.pushes
    assert [push.held for push in pushes] == [False, True], [
        (push.seq, push.held) for push in pushes
    ]
    accepted, held = _sent(pushes[0]), _sent(pushes[1])
    run = held_push.imported.run
    outcome = run.listing(seat.tenant_id, site.domain)
    assert (
        outcome.outcome,
        outcome.entries,
        outcome.accepted,
        outcome.unconfirmed,
        outcome.refused,
        outcome.unsent,
        outcome.level,
    ) == (UNCONFIRMED, len(site.licensed), len(accepted), len(held), 0, 0, "WARN"), outcome
    run.assert_failed()
    for page in (accepted[0], accepted[-1]):
        assert _offered(stack.agent, seat, page), (
            f"{seat.hostname} does not offer {page}, which the push before the held one carried"
        )
    for page in (held[0], held[-1]):
        assert not _offered(stack.agent, seat, page), (
            f"{seat.hostname} offers {page}, which only the held push carried"
        )
