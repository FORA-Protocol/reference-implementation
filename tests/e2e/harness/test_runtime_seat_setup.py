"""E2E: a seat created at runtime by the seat setup program, then suspended and resumed.

The subject is exchange-a's fourth seat, ``tenant-seat-a4`` with the domain
``fourth-seat.exchange.example`` and the console hostname ``console-c``. No boot
fixture and no registry file names it. The runner runs the real program,
``fora-seat``, on the stack, the way ``harness/seat_setup.py`` describes: prepare,
the bootstrap's tenant mode for the seat's console client, then activate.

Each state is observed through the surfaces that own it: the program's result
line, the files it writes in the seat directory (the Broker's registry file, the
key, proxy and credentials files), the MCP tools, the Exchange's own seat through
the SDK, the Broker's purchases and log lines, the console's sign-in and the
login provider's token endpoint. Nothing reads a database: the seat's
``status_changed_at`` is read through ``fora-seat status``.

The tests are one journey, in order, and each needs the ones before it:

1. before setup, the seat is unknown: an MCP registration there is refused, and
   the Broker's registry file has no entry for it;
2. after prepare, the seat is pending: its entry is BLOCKED, the Broker read the
   file, and a registration is still refused;
3. the seat's credentials file is truncated, as a run that stopped after the
   login client was made and before the file was whole leaves it: activate fails
   at the console status check and the seat keeps its status, while a sign-in on
   console-b still works. The tenant mode run again writes the file whole;
4. activate makes the seat active and its entry VERIFIED; a sign-in started at
   console-c goes to the publishers' issuer with the seat's client; a publisher
   onboards at console-c, and a fresh agent registers at the seat and buys
   through the Broker within 60 seconds;
5. the press site, behind an edge of its own that verifies against the seat's
   key directory, sells a URL at the seat; it is onboarded on the first pass;
   then the step-4 publisher's console-c dashboard lists its sale and income,
   and the first seat's console shows none of it;
6. a second setup changes nothing: every step keeps what exists, the key, proxy,
   credentials and registry files keep their bytes and times, the seat's
   status_changed_at does not move, and the client secret is still accepted;
7. conflicting inputs are refused, exit 2, and the seat is unchanged;
8. suspend: within 60 seconds the Broker refuses a purchase there, the entry is
   BLOCKED, the URL bought at the press site is delivered through its edge and a
   report is still accepted, while exchange-a's own seat still sells; an
   ordinary setup leaves the seat suspended;
9. resume: active and VERIFIED again, and purchases work again;
10. the press site's edge, restarted so it reads the seat's key directory again,
    refuses a URL for the press page signed with another seat's key, and still
    serves the fourth seat's own URL for it;
11. a key published after that read is refused there until the edge reads the
    directory again, and served after;
12. that key, revoked while the seat is suspended, is still served until the
    edge reads again and refused after; the seat is resumed, with its signing
    key alone, as the next pass expects to find it.

The seat stays set up, so a second pass on the same stack finds it: the first two
tests then skip with a note, as test_runtime_seat_publish.py does, and the rest
run against the existing seat, which is active.
"""

from __future__ import annotations

import time
import warnings
from collections.abc import Callable, Iterator
from dataclasses import dataclass, field, replace
from datetime import UTC, datetime
from decimal import Decimal
from http import HTTPStatus
from pathlib import Path
from typing import Any

import pytest
from fora_sdk.client import CallError, CallErrorKind
from fora_sdk.core import VerifiedOffer
from fora_sdk.sync import Client
from wire.models import TransactionResultItem

from . import seat_setup
from .broker_purchase import resource_query
from .catalog_calls import Catalog, accepted, fresh_entry, keyfile_signer
from .console_client import CLOUDFLARE_PACKAGE, Wizard, wrangler_vars
from .constants import BROWSER_UA, MANIFEST_PATH, WBA_DIRECTORY_PATH
from .edge_fetch import EdgeAnswer, browse, fetch_signed
from .catalog_push import PRICING_MODEL_PER_UNIT, license_term
from .console_dashboard import Period, income_total, page_answer, transaction_path, transactions
from .console_login import sign_in
from .fresh_agent import AgentFactory, FreshAgent
from .in_network import in_network
from .lambda_edge import ExchangeDeliveryKey, load_exchange_delivery_key, mint_delivery_url
from .mcp_agents import McpAgentFactory
from .mcp_client import mcp_session
from .mcp_helpers import register_and_confirm
from .exchanges import EXCHANGE_A_DOMAIN, seat_exchange_url
from .money_path import ARISTOTLE, assert_bought, broker_buy, one_group_per_uri, resolve_offers
from .poll import poll_until
from .publisher_accounts import PUBLISHERS_TOKEN_FILE, Login, PublisherFactory, import_login
from .publisher_journey import MANIFEST_FILE, onboard
from .publisher_sites import Site, mint_site, mint_site_key, publish
from .reporting import report_body
from .seat_registry import SEAT_REGISTRY_FILE, broker_records, registry_entries
from .seed import SeededFixture
from .seed_accounts import SeedRegistrationError, open_active_account
from .sdk_client import offer_verifier
from .stack_urls import StackURLs

pytestmark = [
    pytest.mark.stack_isolation("shared-clean-fixtures"),
    pytest.mark.skipif(
        not in_network(),
        reason="the seat setup program runs on the stack's network, from the runner only",
    ),
]

_DOMAIN = seat_setup.DOMAIN
#: The design's deadline for a seat's change to reach routing.
_DEADLINE_S = 60.0
#: The seat's console origin, the one its credentials file names.
_CONSOLE_C = f"https://{seat_setup.CONSOLE_HOSTNAME}:8085"
#: CONSOLE_OIDC_ISSUER of the console and of the seat-setup service.
_ISSUER = "http://zitadel-publishers:8080"
_UNREGISTERED = "is not a registered exchange"
_FIELDS = {"company_name": "Stoa Press"}
#: What every entry the module pushes charges: one access at 0.05.
_TERM = license_term(model=PRICING_MODEL_PER_UNIT, rate=0.05, unit="accesses", estimated_quantity=1)
#: How long the seat's key directory may take to show a key change.
_DIRECTORY_S = 30.0
#: The edge keeps the directory it read for an hour. A leg that needs that copy
#: to predate what it does starts only while the copy is younger than this.
_CACHE_MARGIN_S = 50 * 60.0


@dataclass
class Journey:
    """What the legs hand on to the later ones."""

    existed: bool
    status_before: str = ""
    buyer: FreshAgent | None = None
    seat: Client | None = None
    uris: list[str] = field(default_factory=list)
    sale: TransactionResultItem | None = None
    #: The delivery URL bought at the press site while the seat was active, and
    #: the name its page carries.
    press_url: str = ""
    press_page: str = ""
    #: The press page's own URL, which every later leg buys or signs afresh.
    press_page_url: str = ""
    #: When the press site's edge last read the seat's key directory, by
    #: time.monotonic(): the first URL it served after a restart.
    edge_read_at: float | None = None
    #: The key published while the edge's copy of the directory was older, and
    #: its ref: the key itself, read from its file before it is revoked.
    next_key: ExchangeDeliveryKey | None = None
    next_key_ref: str = ""
    #: The publisher that onboarded at console-c in this pass, whose page ``sale`` bought.
    publisher: Login | None = None


@pytest.fixture(scope="module")
def journey(
    compose_stack: StackURLs,
    seeded: SeededFixture,  # noqa: ARG001 — ordering: the stack's seats exist first
    tmp_path_factory: pytest.TempPathFactory,
) -> Iterator[Journey]:
    """The module's state, and its own buying agent."""
    factory = AgentFactory(compose_stack, tmp_path_factory.mktemp("seat-a4-buyer"))
    yield Journey(existed=_entry() is not None, buyer=factory())
    factory.close()


def _entry() -> dict[str, Any] | None:
    """The seat's entry in the Broker's registry file, None when it has none."""
    return next((e for e in registry_entries() if e.get("domain") == _DOMAIN), None)


def _trust() -> str:
    entry = _entry()
    assert entry is not None, f"{SEAT_REGISTRY_FILE} has no entry for {_DOMAIN}"
    assert entry["id"] == seat_setup.SEAT, entry
    return str(entry["trust_level"])


def _within_deadline(condition: Callable[[], Any], what: str) -> Any:
    return poll_until(
        condition, _DEADLINE_S, interval_s=2.0, failure=lambda: f"not within 60 s: {what}"
    )


async def _registration_refused(identity: StackURLs, factory: McpAgentFactory) -> None:
    agent = factory()
    async with mcp_session(identity, agent.bearer) as mcp:
        refused = await mcp.refused("fora_register", {"exchange": _DOMAIN, "fields": _FIELDS})
    assert refused.tool == "fora_register", refused


def _offer(seat: Client, uri: str) -> VerifiedOffer:
    """The seat's own offer for ``uri``, discovered at the seat."""
    found = seat.discover(resource_query(_DOMAIN, [uri]))
    group = one_group_per_uri(found, [uri], f"discovery at {_DOMAIN}")[uri]
    assert len(group.result.verified) == 1, f"{_DOMAIN} offers {uri} as {group}"
    return group.result.verified[0]


def _refused_at_the_seat(seat: Client, offer: VerifiedOffer) -> bool:
    """Whether the seat itself refuses a direct purchase, the Broker bypassed, as suspended."""
    try:
        seat.execute(offer)
    except CallError as refused:
        said = f"{refused.peer_message} {refused}"
        return refused.kind is CallErrorKind.REFUSED and "suspended" in said
    return False


def _bought(journey: Journey, uri: str) -> TransactionResultItem | None:
    """A purchase of ``uri`` through the Broker, None while the seat is not sold through."""
    assert journey.buyer is not None and journey.seat is not None
    try:
        offer = _offer(journey.seat, uri)
    except CallError:
        return None  # the Exchange has not reread the seat yet
    bought = broker_buy(journey.buyer, offer, f"a purchase at {_DOMAIN}")
    return None if isinstance(bought, str) else bought


def _opened(seat: Client, agent_id: str) -> bool:
    """Whether the agent's account at the seat is open: False while the seat refuses."""
    try:
        open_active_account(seat, _DOMAIN, agent_id)
    except SeedRegistrationError as refused:
        cause = refused.__cause__
        assert isinstance(cause, CallError) and cause.code == "failed_precondition", refused
        return False
    return True


def _console_c(stack: StackURLs) -> StackURLs:
    """The stack as the seat's publisher sees it: its console, and its Exchange.

    The Exchange is the one the site's edge package names (seat_exchange_url).
    """
    return stack._replace(console=_CONSOLE_C, exchange=seat_exchange_url(_DOMAIN))


def _onboard(stack: StackURLs, site: Site) -> tuple[str, Login]:
    """Onboard ``site`` at console-c as a fresh publisher; returns its discovery document
    and the publisher's login.

    The edge package the console hands over names the seat's own key directory,
    which is what the publisher's edge verifies delivered URLs against.
    """
    publishers = PublisherFactory(stack)
    publisher = publishers()
    onboarding = onboard(stack, publisher, site)
    package = Wizard(publisher.browser, stack.console).download(
        onboarding.files[CLOUDFLARE_PACKAGE].url
    )
    publishers.close()
    assert onboarding.connected.verified, f"{site.domain} was not verified: {onboarding}"
    exchanges = onboarding.manifest.exchanges or []
    assert [e.domain for e in exchanges] == [_DOMAIN], exchanges
    settings = wrangler_vars(package)
    assert settings["EXCHANGE_WBA_URL"] == f"https://{_DOMAIN}{WBA_DIRECTORY_PATH}", settings
    return onboarding.files[MANIFEST_FILE].body, publisher.login


def _ran_clean(run: seat_setup.SeatRun, what: str) -> None:
    assert run.exit == 0, f"{what} exited {run.exit}: {run.result}\n{run.output[-3000:]}"


async def test_before_setup_the_seat_is_unknown(
    identity_ready: StackURLs, fresh_mcp_agent_factory: McpAgentFactory, journey: Journey
) -> None:
    """No registry entry names the seat, and an MCP registration there is refused."""
    if journey.existed:
        pytest.skip(f"{SEAT_REGISTRY_FILE} names {_DOMAIN} from an earlier pass: the seat exists")
    await _registration_refused(identity_ready, fresh_mcp_agent_factory)


async def test_after_prepare_the_seat_is_pending_and_blocked(
    identity_ready: StackURLs, fresh_mcp_agent_factory: McpAgentFactory, journey: Journey
) -> None:
    """prepare creates the seat pending, writes its entry BLOCKED, and the Broker reads it."""
    started = datetime.now(UTC)
    run = seat_setup.prepare()
    _ran_clean(run, "prepare")
    journey.status_before = run.status
    if journey.existed:
        pytest.skip(f"the seat existed before this pass and is {run.status}, not new")
    assert run.status == "pending", run.result
    assert run.results()["seat_row"] == "done", run.result
    assert _trust() == "BLOCKED"
    broker_records(
        "broker.registry.tenant_file.applied",
        started,
        what="the Broker read the file prepare wrote",
        deadline_s=_DEADLINE_S,
    )
    await _registration_refused(identity_ready, fresh_mcp_agent_factory)


def test_an_incomplete_credentials_file_keeps_the_seat_as_it_was(
    compose_stack: StackURLs, second_console: str, journey: Journey
) -> None:
    """The console status check fails, the status stays, console-b still signs in."""
    assert journey.status_before, "prepare did not run before this leg"
    seat_setup.console_init()
    creds = seat_setup.credentials_file()
    creds.write_bytes(b"")  # what a run that stopped before the file was whole leaves
    try:
        run = seat_setup.activate()
        assert run.exit == 1, f"activate exited {run.exit}: {run.result}"
        assert run.failed_step() == "console_status", run.result
        assert run.status == journey.status_before, run.result
        login = import_login(compose_stack.zitadel_publishers, PUBLISHERS_TOKEN_FILE, verified=True)
        sign_in(second_console, login_name=login.name, password=login.password).close()
    finally:
        # Run again, the tenant mode finds the client and writes the file
        # whole. In a finally, so a failed check above does not leave the
        # empty file on the shared volume for the later legs.
        seat_setup.console_init()
    assert seat_setup.credentials_file_fields()["client_id"], creds.read_text()


def test_activate_makes_the_seat_active_and_sold_through_the_broker(
    compose_stack: StackURLs, journey: Journey
) -> None:
    """Active and VERIFIED; console-c signs in with the seat's client; an agent buys there."""
    run = seat_setup.activate()
    _ran_clean(run, "activate")
    assert run.status == "active", run.result
    assert _trust() == "VERIFIED"

    redirect = seat_setup.sign_in_redirect(seat_setup.CONSOLE_HOSTNAME)
    assert redirect.under(_ISSUER), redirect
    assert redirect.client_id == seat_setup.credentials_file_fields()["client_id"], redirect

    # The Exchange rereads its seats every 30 seconds. Once it has, the seat takes
    # new business, and the module's agent opens its account there.
    assert journey.buyer is not None
    # The seat's offers verify against the key directory it serves now that it is set up.
    seat = journey.seat = journey.buyer.seat_client(_DOMAIN, offer_verifier([_DOMAIN]))
    host = journey.buyer.host
    _within_deadline(lambda: _opened(seat, host), "the Exchange takes new business at the seat")

    # A publisher onboards at console-c and pushes a catalog to the seat.
    console_c = _console_c(compose_stack)
    site = mint_site()
    manifest, journey.publisher = _onboard(console_c, site)
    key = mint_site_key(site)
    publish(console_c, site, manifest=manifest, key=key)
    entries = [fresh_entry(site.domain, terms=(_TERM,)) for _ in range(3)]
    accepted(Catalog(f"https://{_DOMAIN}", key.signer).push(seat_setup.SEAT, entries))
    journey.uris = [f"{site.origin}{e.path}" for e in entries]

    # The module's agent buys through the Broker once the Broker routes to the seat.
    journey.sale = _within_deadline(
        lambda: _bought(journey, journey.uris[0]), "a purchase at the active seat"
    )


async def test_a_fresh_mcp_agent_registers_at_the_active_seat(
    identity_ready: StackURLs, fresh_mcp_agent_factory: McpAgentFactory, journey: Journey
) -> None:
    """The seat no configuration names takes an MCP registration and reports the account."""
    assert journey.sale is not None, "the seat was never set up in this pass"
    agent = fresh_mcp_agent_factory()
    async with mcp_session(identity_ready, agent.bearer) as mcp:
        await register_and_confirm(mcp, _DOMAIN, _FIELDS)


def _press_manifest() -> str | None:
    """The discovery document the press site serves, None before it was onboarded.

    Read through the site's edge, which passes the document through to the origin.
    """
    answer = browse(f"{seat_setup.PRESS_SITE.origin}{MANIFEST_PATH}", user_agent=BROWSER_UA)
    if answer.status == HTTPStatus.NOT_FOUND:
        return None
    assert answer.status == HTTPStatus.OK, answer
    return answer.text


def test_a_site_behind_its_own_edge_sells_at_the_seat(
    compose_stack: StackURLs, journey: Journey
) -> None:
    """The press site sells a URL at the seat; the suspension leg fetches it later.

    The site is the same on every pass, because its edge names it, and a domain
    is registered in the console once: the first pass onboards it, and a later
    pass finds its discovery document and keeps it. Each pass pushes a new page,
    signed with the site's own key, and buys it through the Broker. The URL is
    not fetched here, so on a stack's first pass the edge reads the seat's key
    directory for the first time after the seat is suspended. The edge keeps
    the directory for up to an hour. A later pass within that hour uses the
    cached keys, and only the suspension leg's own read of the directory shows
    that the seat still serves them.
    """
    assert journey.sale is not None, "the seat was never set up in this pass"
    console_c = _console_c(compose_stack)
    site = seat_setup.PRESS_SITE
    manifest = _press_manifest() or _onboard(console_c, site)[0]
    entry = fresh_entry(site.domain, terms=(_TERM,))
    url = f"{site.origin}{entry.path}"
    # The site serves the new page beside the ones it had, with its document kept.
    publish(console_c, replace(site, licensed=(*site.licensed, url)), manifest=manifest)
    accepted(
        Catalog(f"https://{_DOMAIN}", keyfile_signer(seat_setup.PRESS_KEY_PATH)).push(
            seat_setup.SEAT, [entry]
        )
    )
    sale = _within_deadline(lambda: _bought(journey, url), "a purchase at the press site")
    assert sale.retrieval_endpoint, sale
    journey.press_url = sale.retrieval_endpoint
    journey.press_page = url.rsplit("/", 1)[-1]
    journey.press_page_url = url


def test_console_c_shows_the_seats_sale_and_the_first_seats_console_does_not(
    compose_stack: StackURLs, journey: Journey
) -> None:
    """The seat's publisher reads its sale on console-c, and nothing of it on console.

    The transaction list on console-c holds exactly the sale of its page, and the
    income file's total is its price. Other tests sell at exchange-a's own seat
    on the same process and database, so the single row also shows that
    console-c lists none of them. The same login on the first seat's console has
    no business; once it names one there, its list is empty, its income file
    counts nothing, and the sale's page answers 404.
    """
    sale, login = journey.sale, journey.publisher
    assert sale is not None and sale.cost is not None, "the seat was never set up in this pass"
    assert login is not None, "no publisher onboarded at console-c in this pass"
    sold, period = str(sale.transaction_id), Period.around_today()
    with sign_in(_CONSOLE_C, login_name=login.name, password=login.password) as on_c:
        total = _within_deadline(
            lambda: (t := income_total(on_c, _CONSOLE_C, period)).transactions and t,
            "the sale in console-c's income file",
        )
        rows = transactions(on_c, _CONSOLE_C, period)
    assert [r.transaction_id for r in rows] == [sold], rows
    assert (total.transactions, total.gross, total.currency) == (
        1,
        Decimal(sale.cost.amount or "0"),
        sale.cost.currency,
    ), total

    console = compose_stack.console
    with sign_in(console, login_name=login.name, password=login.password) as on_a:
        wizard = Wizard(on_a, console)
        assert not wizard.registered, "the business named on console-c is on console too"
        wizard.register_publisher("Stoa Press")
        assert transactions(on_a, console, period) == []
        assert income_total(on_a, console, period).transactions == 0
        assert page_answer(on_a, console, transaction_path(sold)).status == HTTPStatus.NOT_FOUND


def _changed_at() -> str:
    """When the seat's status last changed, as ``fora-seat status`` reports it."""
    run = seat_setup.status()
    _ran_clean(run, "status")
    return str(run.result["seat"]["status_changed_at"])


def _snapshot() -> dict[Path, tuple[bytes, int]]:
    """Every file the setup writes for the seat: its bytes and modification time."""
    files = [
        *sorted(seat_setup.key_folder().iterdir()),
        seat_setup.proxy_file(),
        seat_setup.credentials_file(),
        SEAT_REGISTRY_FILE,
    ]
    return {p: (p.read_bytes(), p.stat().st_mtime_ns) for p in files}


def test_a_second_setup_changes_nothing(journey: Journey) -> None:
    """Every step keeps what exists; no file moves; the client secret still works."""
    assert journey.sale is not None, "the seat was never set up in this pass"
    before = _snapshot()
    changed_at = _changed_at()
    creds = seat_setup.credentials_file_fields()
    assert seat_setup.token_endpoint_accepts(_ISSUER, creds["client_id"], creds["client_secret"])

    again = seat_setup.setup()
    _ran_clean(again.activate, "the second activate")
    changed = {
        name: result
        for run in (again.prepare, again.activate)
        for name, result in run.results().items()
        if result not in ("kept", "skipped") and name != "wait"
    }
    assert changed == {}, f"the second setup changed: {changed}"
    assert again.activate.status == "active", again.activate.result
    assert _snapshot() == before, "the second setup rewrote a seat file"
    assert _changed_at() == changed_at, "the second setup changed the seat's status_changed_at"
    assert seat_setup.token_endpoint_accepts(_ISSUER, creds["client_id"], creds["client_secret"])


@pytest.mark.parametrize(
    ("domain", "console_hostname"),
    [
        pytest.param("other-seat.exchange.example", seat_setup.CONSOLE_HOSTNAME, id="domain"),
        pytest.param(_DOMAIN, "console-b", id="another-seats-console-hostname"),
    ],
)
def test_conflicting_inputs_are_refused_and_the_seat_is_unchanged(
    journey: Journey, domain: str, console_hostname: str
) -> None:
    """A different domain, or a hostname another seat holds: exit 2, nothing written."""
    assert journey.sale is not None, "the seat was never set up in this pass"
    before = _snapshot()
    refused = seat_setup.prepare(domain=domain, console_hostname=console_hostname)
    assert refused.exit == 2, f"prepare exited {refused.exit}: {refused.result}"
    assert _snapshot() == before, "a refused prepare wrote a seat file"
    again = seat_setup.prepare()
    _ran_clean(again, "prepare with the stored inputs")
    assert (again.result["domain"], again.result["console_hostname"]) == (
        _DOMAIN,
        seat_setup.CONSOLE_HOSTNAME,
    ), again.result
    assert set(again.results().values()) <= {"kept", "skipped"}, again.result


def test_a_suspended_seat_takes_no_new_business_and_keeps_its_old(
    compose_stack: StackURLs, journey: Journey
) -> None:
    """Purchases refused within 60 s through the Broker and at the seat, BLOCKED.

    What the seat already sold keeps working: the key directory still serves the
    same keys, the URL bought at the press site is delivered through its edge,
    which checks it against that directory, and a usage report is accepted. The
    process's own seat, exchange-a, still sells to the same buyer meanwhile.
    """
    assert journey.seat is not None and journey.sale is not None and journey.press_url
    offer = _offer(journey.seat, journey.uris[1])
    keys = seat_setup.directory_keys(_DOMAIN)

    run = seat_setup.suspend("e2e: the seat setup test suspends the seat")
    _ran_clean(run, "suspend")
    assert run.status == "suspended", run.result
    assert _trust() == "BLOCKED"
    assert journey.buyer is not None
    buyer = journey.buyer
    _within_deadline(
        lambda: _UNREGISTERED in str(broker_buy(buyer, offer, "a purchase at the suspended seat")),
        "the Broker refuses the suspended seat",
    )
    seat = journey.seat
    _within_deadline(
        lambda: _refused_at_the_seat(seat, offer), "the Exchange refuses a direct purchase"
    )

    # The process's other seat keeps selling while this one is suspended.
    buyer.fund(EXCHANGE_A_DOMAIN)
    other = buyer.broker.execute(resolve_offers(buyer, [ARISTOTLE]))
    assert len(other.items or []) == 1, other
    assert_bought(
        (other.items or [])[0], f"a purchase at {EXCHANGE_A_DOMAIN} while {_DOMAIN} is suspended"
    )

    # A paid URL is verified by the edge against this directory; it still serves it.
    assert seat_setup.directory_keys(_DOMAIN) == keys
    fetch_signed(
        journey.press_url, compose_stack, key_path=buyer.key_path, expect_marker=journey.press_page
    )
    sale = journey.sale
    report = report_body(
        exchange=_DOMAIN,
        transaction_id=str(sale.transaction_id),
        billing_id=sale.billing_id,
        consumed_quantity=1,  # the one access the entry estimates
    )
    assert journey.seat.report_usage(report).report_id, "the suspended seat refused the report"

    ordinary = seat_setup.setup()
    _ran_clean(ordinary.activate, "an ordinary setup of the suspended seat")
    assert ordinary.activate.status == "suspended", ordinary.activate.result
    assert _trust() == "BLOCKED"


def test_resume_makes_the_seat_sold_through_again(journey: Journey) -> None:
    """Active and VERIFIED again, and a purchase through the Broker goes through."""
    run = seat_setup.resume("e2e: the seat setup test resumes the seat")
    _ran_clean(run, "resume")
    assert run.status == "active", run.result
    assert _trust() == "VERIFIED"
    _within_deadline(lambda: _bought(journey, journey.uris[2]), "a purchase at the resumed seat")


def _minted(key: ExchangeDeliveryKey, journey: Journey) -> str:
    """A URL for the press page signed now with ``key``, bound to the module's buyer."""
    assert journey.buyer is not None
    return mint_delivery_url(key, journey.press_page_url, agent_id=journey.buyer.thumbprint)


def _press_control(journey: Journey) -> str:
    """A delivery URL for the press page bought now through the Broker: Exchange-signed."""
    sale = _within_deadline(
        lambda: _bought(journey, journey.press_page_url), "a purchase of the press page"
    )
    assert sale.retrieval_endpoint, sale
    return str(sale.retrieval_endpoint)


def _at_press_edge(journey: Journey, url: str) -> EdgeAnswer:
    assert journey.buyer is not None
    return seat_setup.presented(url, journey.buyer.key_path)


def _edge_reread(journey: Journey, control: Callable[[], str]) -> None:
    """Restart the press edge and have it serve ``control()``: that is its read of the directory."""
    seat_setup.restart_press_edge()
    served = _at_press_edge(journey, control())
    seat_setup.assert_served(served, journey.press_page, "the control after the restart")
    journey.edge_read_at = time.monotonic()


def test_the_press_edge_refuses_a_url_signed_with_another_seats_key(
    compose_stack: StackURLs, journey: Journey
) -> None:
    """A URL signed with exchange-a's key is refused at the press site's edge.

    The verifier is seat-a4-edge, a Cloudflare Worker under Miniflare that trusts
    only the fourth seat's key directory. The controls are the Exchange's own
    URLs, each bought through the Broker for the press page just before it is
    presented. The foreign URL is signed by the harness with exchange-a's fixture
    key and bound to the buyer, so only its key differs from a control's. It is
    minted just before it is presented, so its expiry cannot be the reason it is
    refused.

    The edge is restarted first, so the first URL it serves afterwards is its
    read of the directory, at a known time the next leg reads.
    """
    assert journey.buyer is not None and journey.press_page_url, "the press site sold nothing"
    page = journey.press_page
    _edge_reread(journey, lambda: _press_control(journey))

    foreign = load_exchange_delivery_key(compose_stack.exchange)
    answer = _at_press_edge(journey, _minted(foreign, journey))
    seat_setup.assert_key_refused(answer, page, "the URL signed with exchange-a's key")
    seat_setup.assert_served(_at_press_edge(journey, _press_control(journey)), page, "a control")


def test_a_key_published_after_the_edges_read_is_trusted_from_its_next_read(
    journey: Journey,
) -> None:
    """A newly published key verifies at the press edge only after the edge reads again.

    The verifier is seat-a4-edge (Miniflare), which keeps the seat's directory for
    an hour and does not read it early for a key id it does not know. The
    Exchange signs with a new key only after the switch, 70 minutes after it is
    published, so the harness signs the new key's URLs, from the seat's key file.
    The controls are the Exchange's own URLs, bought through the Broker. The
    restart stands in for the edge's hourly read.
    """
    read_at = journey.edge_read_at
    assert read_at is not None, "the leg before did not record the edge's read of the directory"
    age = time.monotonic() - read_at
    assert age < _CACHE_MARGIN_S, f"the edge read the directory {age:.0f} s ago: it may read again"
    seat = seat_setup.status().result["seat"]
    assert seat["status"] == "active", f"the seat is not active: {seat}"
    page, before = journey.press_page, seat_setup.key_refs()

    run = seat_setup.rotate("--publish-only")
    _ran_clean(
        run, "rotate --publish-only (a key left from an earlier pass is 'published already')"
    )
    (ref,) = seat_setup.key_refs() - before
    assert ref in str(run.result), f"the result line does not name the new key {ref}: {run.result}"
    next_key = journey.next_key = seat_setup.seat_key(ref)
    journey.next_key_ref = ref
    poll_until(
        lambda: next_key.kid in seat_setup.directory_kids(_DOMAIN),
        _DIRECTORY_S,
        failure=lambda: f"the seat's directory does not list {ref} within 30 s",
    )

    answer = _at_press_edge(journey, _minted(next_key, journey))
    seat_setup.assert_key_refused(answer, page, "the new key's URL before the edge reads again")
    seat_setup.assert_served(_at_press_edge(journey, _press_control(journey)), page, "a control")

    _edge_reread(journey, lambda: _press_control(journey))
    answer = _at_press_edge(journey, _minted(next_key, journey))
    seat_setup.assert_served(answer, page, "the new key's URL after the edge read again")


def test_a_revoked_key_stops_verifying_at_the_edges_next_read(journey: Journey) -> None:
    """A key revoked at a suspended seat verifies at the press edge until the edge reads again.

    The verifier is seat-a4-edge (Miniflare). The leg revokes the next key the
    leg before published, and not the signing key: after the signing key is
    revoked, rotate switches to a new key at once and resume refuses for 70
    minutes, so the next pass on the same stack would find a seat it cannot
    resume. That procedure is proven with a controlled clock by the Go test
    TestRevokeReplacesASuspendedSeatsSigningKeyAndResumeWaitsTheLeadTime.

    This edge reads its keys from the directory only. An edge with the key
    pinned in FORA_VERIFY_KEYS keeps trusting it after a restart, until the pin
    is removed and the edge is redeployed: pinned keys are imported once and
    never fetched again. The fourth seat's keys are created at runtime, so no
    edge of the stack can pin them; that half, and the signing-key replacement,
    are a drill done by hand on the e2e stack and recorded in the repository's
    testing notes.

    The harness signs every URL presented while the seat is suspended: the
    revoked key's from the key it read before the revoke deleted the file, and
    the controls with the seat's signing key, read from its key file, because a
    suspended seat sells nothing. After resume the control is bought through the
    Broker. The window measured here ends at the restart, seconds after the
    revoke. In production it ends at the edge's next read, at most an hour after
    its last one.
    """
    next_key = journey.next_key
    assert next_key is not None, "the leg before published no next key"
    page = journey.press_page
    signing_ref = seat_setup.signing_key_ref()
    signing = seat_setup.seat_key(signing_ref)

    run = seat_setup.suspend("e2e: the key revocation leg suspends the seat")
    _ran_clean(run, "suspend")
    assert run.status == "suspended", run.result
    answer = _at_press_edge(journey, _minted(signing, journey))
    seat_setup.assert_served(answer, page, "the signing key's URL at the suspended seat")
    run = seat_setup.rotate("--revoke", journey.next_key_ref)
    _ran_clean(run, f"rotate --revoke {journey.next_key_ref}")
    revoked_at = time.monotonic()
    poll_until(
        lambda: next_key.kid not in seat_setup.directory_kids(_DOMAIN),
        _DIRECTORY_S,
        failure=lambda: f"the seat's directory still lists {journey.next_key_ref} after 30 s",
    )
    answer = _at_press_edge(journey, _minted(next_key, journey))
    seat_setup.assert_served(answer, page, "the revoked key's URL before the edge reads again")

    _edge_reread(journey, lambda: _minted(signing, journey))
    window = time.monotonic() - revoked_at
    # A warning reaches the run log's summary from every xdist worker; a print does not.
    warnings.warn(
        f"measured: the press edge trusted the revoked key for {window:.1f} s after the "
        "revoke, until its restart; in production, until its next read, at most an hour",
        stacklevel=1,
    )
    answer = _at_press_edge(journey, _minted(next_key, journey))
    what = f"the revoked key's URL, {window:.1f} s after the revoke"
    seat_setup.assert_key_refused(answer, page, what)

    run = seat_setup.resume("e2e: the key revocation leg resumes the seat")
    _ran_clean(run, "resume")
    assert run.status == "active", run.result
    assert _trust() == "VERIFIED"
    seat_setup.assert_served(_at_press_edge(journey, _press_control(journey)), page, "a control")
    assert seat_setup.key_refs() == {signing_ref}, (
        "the seat holds keys beside its signing key, which the next pass cannot rotate"
    )
