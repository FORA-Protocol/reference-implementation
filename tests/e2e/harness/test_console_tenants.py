"""One console, two tenant hostnames: each hostname is its own tenant's console.

The console service answers on two names on this network: ``console``, the
current tenant (exchange-a's seat), and ``console-b``, exchange-a's second seat,
whose boot fixture names console-b as its console hostname. The console picks
the tenant from the request's Host. Each hostname signs people in with its own
client at the publishers' login provider, and calls its own tenant's Exchange
hostname: second-seat.exchange.example, which the capture proxy answers for
exchange-a, like every other Exchange name on this network.

Every leg goes through the surfaces a person uses: the provider's login pages,
the console's pages and the wizard's calls. Each test signs in a login of its
own, so nothing a previous test or run left decides what this one sees.

The case of a person whose business, domain and sale are on the current
tenant, and who has no grant on console-b, needs a sale, so it is part of the
publisher journey (obligations/test_publisher_journey.py).
"""

from __future__ import annotations

import io
import zipfile
from http import HTTPStatus
from urllib.parse import quote, urlsplit

import pytest

from .conftest import StackURLs
from .console_client import CLOUDFLARE_PACKAGE, Wizard, wrangler_vars
from .console_dashboard import registered_sites
from .console_login import (
    CONSOLE_IN_NETWORK_ONLY,
    ConsoleBrowser,
    landed_in_console,
    redirects_to_sign_in,
    sign_in,
)
from .constants import WBA_DIRECTORY_PATH
from .e2e_catalog import DEMO_PHILOSOPHY_DOMAIN
from .exchanges import SECOND_SEAT_OF_EXCHANGE_A_DOMAIN
from .local_ca import https_request
from .provider_login import is_login_page, pass_provider, submit_credentials
from .publisher_accounts import PUBLISHERS_TOKEN_FILE, Login, import_login
from .publisher_sites import LICENSED_PATH, Site, mint_site, publish

# ADR-008 D5 — declare stack-isolation contract.
pytestmark = [
    pytest.mark.stack_isolation("shared-clean-fixtures"),
    CONSOLE_IN_NETWORK_ONLY,
]


def _login(stack: StackURLs) -> Login:
    """A new verified login at the publishers' provider."""
    return import_login(stack.zitadel_publishers, PUBLISHERS_TOKEN_FILE, verified=True)


def _sign_in(base: str, login: Login) -> ConsoleBrowser:
    """A browser signed in to the console at ``base`` as ``login``."""
    return sign_in(base, login_name=login.name, password=login.password)


def _business_and_domain(stack: StackURLs, browser: ConsoleBrowser, base: str) -> Site:
    """Name a business and save a fresh site's domain on the console at ``base``."""
    site = mint_site()
    publish(stack, site, manifest=None)
    wizard = Wizard(browser, base)
    assert wizard.steps[0] == "name", wizard.steps
    wizard.register_publisher("Harmonia Records")
    lookup = wizard.lookup(site.domain)
    assert lookup.supported and not lookup.taken, lookup
    wizard.save_domain(site.domain, cdn=lookup.provider, content_paths=LICENSED_PATH)
    return site


def test_a_business_and_domain_registered_on_console_b_stay_on_its_tenant(
    compose_stack: StackURLs, second_console: str
) -> None:
    """A sign-in on console-b lands there, and what it registers is not on console.

    The person names a business and saves a domain on console-b, and its domains
    page lists that domain. The same person signed in on console has no business
    there: the wizard opens on its business step. The current tenant's own
    registration, the demo publisher's site, is still held: a business on
    console looks the site up and finds it taken by someone else.
    """
    login = _login(compose_stack)
    with _sign_in(second_console, login) as on_b:
        site = _business_and_domain(compose_stack, on_b, second_console)
        assert [s.domain for s in registered_sites(on_b, second_console)] == [site.domain]

    with _sign_in(compose_stack.console, login) as on_a:
        wizard = Wizard(on_a, compose_stack.console)
        assert not wizard.registered, "the business named on console-b is on console too"
        assert wizard.steps[0] == "name", wizard.steps
        wizard.register_publisher("Harmonia Records")
        assert registered_sites(on_a, compose_stack.console) == []
        demo = wizard.lookup(DEMO_PHILOSOPHY_DOMAIN)
        assert demo.taken and not demo.yours, demo


def test_the_setup_files_on_console_b_name_the_second_tenants_exchange(
    compose_stack: StackURLs, second_console: str
) -> None:
    """The files console-b hands over name the second seat's Exchange and key directory.

    The discovery document names the second seat's Exchange hostname; the edge
    package points the edge at that Exchange and at the key directory the
    Exchange's tenant lookup names. Both addresses answer from this network the
    way they would for a deployed edge, so the package is usable as written. No
    file, and nothing inside the package, carries a private key.
    """
    with _sign_in(second_console, _login(compose_stack)) as on_b:
        site = _business_and_domain(compose_stack, on_b, second_console)
        wizard = Wizard(on_b, second_console)
        files = wizard.files(site.domain)
        package = wizard.download(files[CLOUDFLARE_PACKAGE].url)

    exchanges = files["fora.json"].manifest().exchanges or []
    assert [e.domain for e in exchanges] == [SECOND_SEAT_OF_EXCHANGE_A_DOMAIN], exchanges
    endpoint = urlsplit(exchanges[0].endpoint)
    assert endpoint.hostname == SECOND_SEAT_OF_EXCHANGE_A_DOMAIN, exchanges[0]

    with zipfile.ZipFile(io.BytesIO(package)) as archive:
        texts = [archive.read(name).decode() for name in archive.namelist()]
    settings = wrangler_vars(package)
    assert settings["EXCHANGE_URL"] == exchanges[0].endpoint, settings
    assert settings["EXCHANGE_WBA_URL"] == (
        f"https://{SECOND_SEAT_OF_EXCHANGE_A_DOMAIN}{WBA_DIRECTORY_PATH}"
    ), settings
    for url in (settings["EXCHANGE_URL"] + WBA_DIRECTORY_PATH, settings["EXCHANGE_WBA_URL"]):
        answer = https_request("GET", url)
        assert answer.status == HTTPStatus.OK, answer
    for text in [f.body for f in files.values() if f.name != CLOUDFLARE_PACKAGE] + texts:
        assert "PRIVATE KEY" not in text, "a setup file carries a private key"


def test_a_code_from_a_sign_in_started_on_console_is_refused_at_console_b(
    compose_stack: StackURLs, second_console: str
) -> None:
    """A provider's answer to console is refused at console-b, and no session is made.

    The person signs in on console up to the provider's redirect back, and the
    browser takes the code to console-b's callback instead, with console's
    cookies copied there. The sign-in was started on another hostname, so
    console-b sends the browser back to its own sign-in without asking the
    provider about the code. The browser has no console-b session.
    """
    login = _login(compose_stack)
    console_callback = f"{compose_stack.console}/auth/callback"
    with ConsoleBrowser() as browser:
        page = browser.get(f"{compose_stack.console}/login")
        assert is_login_page(page), page.text[:400]
        _, back_to = submit_credentials(
            browser, page, login.name, password=login.password, stop_prefix=console_callback
        )
        assert back_to.startswith(console_callback), back_to
        browser.copy_cookies(compose_stack.console, second_console)
        refused = browser.request(
            "GET", second_console + back_to.removeprefix(compose_stack.console)
        )
        assert refused.status_code == HTTPStatus.FOUND, (
            refused.status_code,
            refused.text[:400],
        )
        assert refused.headers["location"] == "/login", refused.headers
        assert redirects_to_sign_in(browser, second_console)


@pytest.mark.parametrize("forged", ["https://exchange.example/", "//exchange.example/"])
def test_a_sign_in_on_console_b_returns_there_whatever_next_names(
    compose_stack: StackURLs, second_console: str, forged: str
) -> None:
    """A sign-in on console-b whose return names another origin still lands on console-b."""
    login = _login(compose_stack)
    with ConsoleBrowser() as browser:
        page = browser.get(f"{second_console}/login?next={quote(forged, safe='')}")
        page, _ = pass_provider(browser, page, login.at_provider(), accept_next_step=False)
        assert landed_in_console(second_console, page), (page.request.url, page.text[:400])
