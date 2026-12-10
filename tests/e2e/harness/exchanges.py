"""The identity each exchange in the stack publishes, and the URL it answers on.

The two are different things and the stack is where that is easiest to see. An
exchange's IDENTITY is the value it stamps into the offers it issues and the
name it answers to as the recipient of a request — ``EXCHANGE_DOMAIN`` in
``docker-compose.e2e.yml``. Its URL is wherever the suite can reach it, which
inside the compose network is the same string and from the host is an ephemeral
``127.0.0.1`` port that names no exchange at all.

Every addressed request carries the identity, so a suite that has a URL and needs
to say who it is talking to comes here. This module holds the four identities,
the in-network URL built from each, and the mapping between a URL and an identity
in both directions. Other views of the same exchanges exist elsewhere. The seed
maps each identity to the URL a run reaches it at, and derives its keys from the
constants here rather than respelling them. Each exchange's boot fixture declares
its seat under the identity as a literal, and
``test_guards_exchange_boot_fixtures.py`` holds it to the constants here.

The SEAT each exchange runs is here too. A ``fora.tenants`` row is the Exchange
seat rather than a publisher, so the seat's domain IS the exchange identity
below, and the seat's tenant id is a property of the exchange rather than of any
publisher.
"""

from __future__ import annotations

from functools import lru_cache
from urllib.parse import SplitResult, urlsplit

from ._compose import running_service_env
from .stack_urls import StackURLs

# Per-exchange identity domains. These MUST equal the EXCHANGE_DOMAIN values in
# docker-compose.e2e.yml: an exchange refuses a request that names anything else.
EXCHANGE_A_DOMAIN = "exchange:8081"
EXCHANGE_B_DOMAIN = "exchange-b:8081"
# exchange-c is the MCP account suite's RESERVED never-registered target: that
# suite's shared agent never opens an account there. Three of its assertions are
# claims about a total — this agent has no account here — and a refusal cannot be
# observed anywhere the agent already holds one, because Register is idempotent.
# Accounts are per agent, so a test's own agent (fresh_agent) opening one here
# leaves the reservation intact. See the docstring of test_multi_exchange_mcp and
# exchange-c's own compose block.
EXCHANGE_C_DOMAIN = "exchange-c:8081"
# exchange-d is the seat that REFUSES purchases the Broker relays: its boot
# fixture declares it with allow_broker_relay false. It sells the archive site only.
EXCHANGE_D_DOMAIN = "exchange-d:8081"

# The URL each exchange answers on INSIDE the compose network, where the host and
# the identity are the same string. Derived rather than written out, so the two
# cannot come apart: a service renamed in compose changes one constant above and
# both the identity and the URL follow. A host run reaches the same exchanges
# through ephemeral 127.0.0.1 ports instead — ``StackURLs`` carries those.
EXCHANGE_A_INTERNAL_URL = f"https://{EXCHANGE_A_DOMAIN}"
EXCHANGE_B_INTERNAL_URL = f"https://{EXCHANGE_B_DOMAIN}"
EXCHANGE_C_INTERNAL_URL = f"https://{EXCHANGE_C_DOMAIN}"
EXCHANGE_D_INTERNAL_URL = f"https://{EXCHANGE_D_DOMAIN}"


def exchange_url(stack: StackURLs, domain: str) -> str:
    """The URL this stack reaches ``domain`` at.

    The harness's in-network equivalent of the well-known endpoint resolution a
    real client does: an offer names an exchange by domain, and the caller has to
    turn that into somewhere to dial.
    """
    return {
        EXCHANGE_A_DOMAIN: stack.exchange,
        EXCHANGE_B_DOMAIN: stack.exchange_b,
        EXCHANGE_C_DOMAIN: stack.exchange_c,
        EXCHANGE_D_DOMAIN: stack.exchange_d,
    }[domain]


# The compose service that runs each exchange, and the identity that exchange
# publishes. A host run reaches them through ephemeral 127.0.0.1 ports; in-network
# the host IS the identity, so both directions of the mapping resolve through one
# table.
#
# Exported because it is the answer to "which exchanges does this stack run, and
# what is each one called" and more than this module asks it. The compose guard
# had grown its own copy of the same pairs, plus a second table keyed on the
# same service names, so an exchange added here would have left that guard
# green while it silently stopped checking the new one.
SERVICE_IDENTITIES = {
    "exchange": EXCHANGE_A_DOMAIN,
    "exchange-b": EXCHANGE_B_DOMAIN,
    "exchange-c": EXCHANGE_C_DOMAIN,
    "exchange-d": EXCHANGE_D_DOMAIN,
}

# The exchanges whose seat refuses purchases the Broker relays. The boot fixtures
# declare allow_broker_relay false on exactly these seats and true on every other
# one (test_guards_exchange_boot_fixtures.py).
RELAY_REFUSING_EXCHANGES = frozenset({EXCHANGE_D_DOMAIN})

# Two hosted seats on exchange-a: other tenants on the same process and the same
# database. A call that names one is a call for that tenant. Each domain resolves
# to the capture proxy, which forwards it to exchange-a, and the Exchange selects
# the seat by the Host. The second seat is in the Broker's registry file; the
# third is not, and a test publishes it to the Broker at runtime.
SECOND_SEAT_OF_EXCHANGE_A = "tenant-seat-a2"
SECOND_SEAT_OF_EXCHANGE_A_DOMAIN = "second-seat.exchange.example"
THIRD_SEAT_OF_EXCHANGE_A = "tenant-seat-a3"
THIRD_SEAT_OF_EXCHANGE_A_DOMAIN = "third-seat.exchange.example"
# A fourth seat on exchange-a, in no boot fixture and no registry file: the seat
# setup program creates it at runtime (harness/seat_setup.py), with a console
# hostname of its own, console-c. Not in HOSTED_SEAT_HOSTS or SEAT_TENANT_IDS,
# because nothing but its own test may count on it existing.
FOURTH_SEAT_OF_EXCHANGE_A = "tenant-seat-a4"
FOURTH_SEAT_OF_EXCHANGE_A_DOMAIN = "fourth-seat.exchange.example"
FOURTH_SEAT_CONSOLE_HOSTNAME = "console-c"

# The seat each exchange runs, as a tenant id.
#
# A tenant row is one Exchange identity that sells on a deployment. Its
# ``fora.tenants.domain`` is the exchange's own hostname — the identity above —
# and the row holds the seller settings and the URL-signing key refs. It is not
# a publisher: a publisher is a ``fora.publishers`` row, its site a
# ``fora.publisher_domains`` row, and the site offered on a seat a
# ``fora.publisher_domain_listings`` row.
#
# Every catalog row an exchange stores is scoped to its own seat, so this is the
# tenant id a push to that exchange carries and the one its catalog rows read
# back under. What tells the demo publishers apart is
# ``catalog.resource_owner_id``, not the tenant id.
SEAT_TENANT_IDS = {
    EXCHANGE_A_DOMAIN: "tenant-seat-a",
    EXCHANGE_B_DOMAIN: "tenant-seat-b",
    EXCHANGE_C_DOMAIN: "tenant-seat-c",
    EXCHANGE_D_DOMAIN: "tenant-seat-d",
    SECOND_SEAT_OF_EXCHANGE_A_DOMAIN: SECOND_SEAT_OF_EXCHANGE_A,
    THIRD_SEAT_OF_EXCHANGE_A_DOMAIN: THIRD_SEAT_OF_EXCHANGE_A,
}

# The Exchange each hosted seat runs on, by domain. A hosted seat is reached at
# https://<its domain>, which the capture proxy forwards to that Exchange.
HOSTED_SEAT_HOSTS = {
    SECOND_SEAT_OF_EXCHANGE_A_DOMAIN: EXCHANGE_A_DOMAIN,
    THIRD_SEAT_OF_EXCHANGE_A_DOMAIN: EXCHANGE_A_DOMAIN,
}


def seat_tenant_id(exchange_domain: str) -> str:
    """The tenant id of the seat ``exchange_domain`` runs."""
    return SEAT_TENANT_IDS[exchange_domain]


#: The compose service of the stack's one console, which serves every seat's
#: console hostname, and the setting it calls every seat's Exchange by.
_CONSOLE_SERVICE = "console"
_CONSOLE_EXCHANGE_URL = "CONSOLE_EXCHANGE_URL"


def seat_exchange_url(hostname: str) -> str:
    """Where the console calls the seat at ``hostname``: the Exchange a site's edge package names.

    Derived as the console derives it (``exchangeURL`` in
    ``src/console/internal/tenant/tenant.go``), from the CONSOLE_EXCHANGE_URL the
    running console was started with: that URL's scheme, the seat's hostname, and
    that URL's port when the hostname carries none. In-network only, since it reads
    the running console's environment.
    """
    configured = urlsplit(running_service_env(_CONSOLE_SERVICE)[_CONSOLE_EXCHANGE_URL])
    host = hostname
    if urlsplit(f"//{hostname}").port is None and configured.port is not None:
        host = f"{hostname}:{configured.port}"
    return f"{configured.scheme}://{host}"


@lru_cache(maxsize=None)
def recipient_of(url: str) -> str:
    """Who a request posted to ``url`` is addressed to.

    In-network the answer is the URL's host, because that is the identity each
    exchange publishes there. From the host it is NOT: ``conftest`` maps the
    exchanges onto ephemeral ``127.0.0.1`` ports, and a port number names no
    exchange — a request addressed to one passes the wire's domain pattern and
    is then refused by the recipient check, which reads as a protocol failure
    rather than as the routing detail it is.

    Cached per URL: a host run answers this by asking compose which port belongs
    to which service, and the question is asked while building the body of every
    request and inside polling loops. The stack's port map does not change while
    a session runs, so one lookup per URL is enough.

    So a mapped port is resolved back to the identity behind it. A loopback port
    this stack publishes no exchange on raises, rather than naming a port number
    as the recipient; any other host is returned as it stands, which is right for
    a service-DNS URL and is the caller's problem for anything else. Returning
    the host regardless is what made a host run fail everywhere at once.
    """
    parts = urlsplit(url)
    host = parts.netloc or url
    service = parts.hostname or host.split(":", 1)[0]
    if service in SERVICE_IDENTITIES:
        return SERVICE_IDENTITIES[service]
    if not _is_mapped_port(parts, host):
        return host
    return _identity_behind(url, host)


def _is_mapped_port(parts: SplitResult, host: str) -> bool:
    """Whether host is a loopback address with a port — the host-run shape.

    Read through ``urlsplit`` rather than by splitting on the first colon: an
    IPv6 host arrives bracketed, so splitting yields "[" and the IPv6 loopback
    could never match. That branch was dead, and a bracketed loopback URL fell
    through to being returned as the recipient — a value the exchange refuses.
    """
    try:
        name, port = parts.hostname, parts.port
    except ValueError:
        # A malformed port. Not a mapped port, and not this function's to
        # report: the caller returns the host and the far end refuses it.
        return False
    if name is None or port is None:
        return ":" in host and host.split(":", 1)[0] in _LOOPBACK_NAMES
    return name in _LOOPBACK_NAMES


# Every spelling of loopback a URL in this harness can carry. urlsplit strips the
# brackets from an IPv6 literal, so "::1" is the value seen here.
_LOOPBACK_NAMES = frozenset({"127.0.0.1", "localhost", "::1"})


def _identity_behind(url: str, host: str) -> str:
    """Resolve a mapped loopback port back to the exchange identity behind it.

    The stack's own port map is the only thing that knows which exchange a port
    belongs to, so this asks compose rather than guessing.
    """
    from ._compose import COMPOSE_FILE, host_project, resolve_host_port

    project = host_project()
    for service, domain in SERVICE_IDENTITIES.items():
        try:
            mapped = resolve_host_port(COMPOSE_FILE, service, 8081, project=project)
        except RuntimeError:
            # The stack is not up, so compose can answer for no service. Keep
            # going: the caller's own error about an unreachable stack is more
            # use than one about a port table, and the raise below still names
            # what went wrong if no service matches.
            continue
        if host.endswith(f":{mapped}"):
            return domain
    msg = (
        f"recipient_of({url!r}): {host} is a loopback port, and this stack "
        f"publishes no exchange on it — either the stack is not running or the "
        f"port belongs to something else. A request addressed to a port number "
        f"is refused by the recipient check, so name the exchange explicitly."
    )
    raise LookupError(msg)
