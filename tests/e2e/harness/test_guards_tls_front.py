"""Guard: the stack's TLS endpoint answers for every name pointed at it, under ACME certificates.

The tls-front service (docker-compose.e2e.yml, configured by tests/e2e/acme/Caddyfile)
terminates TLS for every name a hosts entry (``x-through-capture-proxy``) or the
wildcard-DNS sidecar points at it. A name pointed at it with no site in the
Caddyfile fails every handshake; a site no name is pointed at is a certificate no
client can ask for. Both are checked here, at commit time, against the files; the
running stack is checked by harness/test_capture_proxy.py, which fetches every
name over https under the stack's CA alone.

A compose overlay that adds a service of its own mounts the service's site into
the front under the directory the Caddyfile imports, and points the service's
name at the front for the runner, which calls it, and for Pebble, which validates
it. The same two mistakes are checked for each overlay the stack is composed
from, by the same comparison.

The front's configuration is the Caddyfile and every site an overlay mounts into
it, and two more things hold for all of it. Every site is the Caddyfile's party
snippet on a port the capture proxy listens on, so each request reaches the
proxy. The one kind of site exempt is a listener bound to loopback alone, which
no client outside the front's container reaches: the ask router is one. Every
certificate comes over ACME from Pebble, the stack's stand-in for a public CA,
through the same ``acme_ca`` option the production Caddyfile carries:
so the Caddyfile names Pebble's directory, no site holds a certificate of its own
or asks Caddy's internal CA, and Pebble validates on the two ports Caddy answers
ACME challenges on.

Pure file reading: no stack, no Docker.
"""

from __future__ import annotations

import ipaddress
import json
import re
from collections.abc import Callable
from pathlib import Path, PurePosixPath
from urllib.parse import urlsplit

import pytest
import yaml

from ._compose import dnsmasq_addresses, stack_overlays, zone_route_problems
from .conftest import REPO_ROOT
from .constants import AGENT_DIRECTORY_SERVICE
from .guard_harness import guard_marks
from .local_ca import QUEUE_ZONE

_ACME = REPO_ROOT / "tests" / "e2e" / "acme"
_CADDYFILE = _ACME / "Caddyfile"
_PEBBLE_CONFIG = _ACME / "pebble-config.json"
_COMPOSE = REPO_ROOT / "docker-compose.e2e.yml"

pytestmark = guard_marks(
    skip_when=not (_CADDYFILE.is_file() and _COMPOSE.is_file()),
    reason="the Caddyfile and docker-compose.e2e.yml are not in the runner image",
)

#: A site block: its comma-separated addresses on the opening line, then its body.
_SITE = re.compile(r"^([^\s#(}{][^{\n]*)\{[ \t]*\n(.*?)^\}", re.MULTILINE | re.DOTALL)
#: The one body a site of the front has: the party snippet, on the party's port.
_PARTY = re.compile(r"import party (\d+)")
#: A ``tls`` line that serves a certificate from somewhere other than ACME.
_NOT_ACME = re.compile(r"^\s*tls\s+(internal|\S+\.(pem|crt))", re.MULTILINE)
#: A site's ``bind`` line: the interfaces its listener is bound to.
_BIND = re.compile(r"^\s*bind\s+(.+?)\s*$", re.MULTILINE)
#: The Caddyfile's import of the sites a compose overlay adds.
_IMPORT = re.compile(r"^import (/etc/caddy/sites\.d/\S+)$", re.MULTILINE)
_FRONT = "tls-front"
_CAPTURE_PROXY = "capture-proxy"
#: The services an overlay points its names at the front for: the runner calls
#: each name, and Pebble validates it before the front's certificate is issued.
_FRONT_CLIENTS = ("runner", "pebble")


def _tls_sites(caddyfile: str) -> list[re.Match[str]]:
    """Each TLS site block of ``caddyfile``.

    A site addressed ``http://`` serves plain http and holds no certificate, so it
    is no name a client can ask the front's TLS for: the ask router is one. The
    name check reads these sites; the capture-proxy check reads every site.
    """
    return [m for m in _SITE.finditer(caddyfile) if not m.group(1).strip().startswith("http://")]


def _address_hosts(site: re.Match[str]) -> list[str]:
    """The host each address of ``site`` names, lowercased, scheme and port dropped.

    Caddy separates a site's addresses by commas, spaces or both.
    """
    addresses = [a for a in re.split(r"[,\s]+", site.group(1).strip()) if a]
    hosts = [urlsplit(a if "//" in a else f"//{a}").hostname or "" for a in addresses]
    return [host.lower() for host in hosts]


def _site_hosts(caddyfile: str) -> set[str]:
    """Every host a TLS site block of ``caddyfile`` names."""
    return {host for match in _tls_sites(caddyfile) for host in _address_hosts(match) if host}


def _front_mounts(overlay: dict) -> list[dict]:
    """The site files ``overlay`` mounts into the front."""
    return ((overlay.get("services") or {}).get(_FRONT) or {}).get("configs") or []


def _mounted_sites(overlay: dict) -> list[str]:
    """The content of each site file ``overlay`` mounts into the front."""
    return [overlay["configs"][mount["source"]]["content"] for mount in _front_mounts(overlay)]


def _configuration(caddyfile: str, overlays: list[dict]) -> list[str]:
    """The front's whole configuration: the Caddyfile, then each site an overlay mounts into it."""
    return [caddyfile] + [site for overlay in overlays for site in _mounted_sites(overlay)]


def _stack_configuration() -> list[str]:
    """The front's configuration as the stack composes it: the Caddyfile and each overlay's sites."""
    return _configuration(_CADDYFILE.read_text(), [overlay for _, overlay in stack_overlays()])


def _entries(compose: dict) -> dict[str, str]:
    """Each name a hosts entry or the sidecar points somewhere, and where; zones in both forms."""
    entries = dict(compose["x-through-capture-proxy"])
    for zone, address in dnsmasq_addresses(compose["services"]).items():
        entries |= {zone: address, f"*.{zone}": address}
    return entries


def _global_options(caddyfile: str) -> str:
    """The Caddyfile's global options block: its first block, which names no site."""
    match = re.search(r"^\{\n(.*?)^\}", caddyfile, re.MULTILINE | re.DOTALL)
    assert match, "the Caddyfile has no global options block"
    return match.group(1)


def _disagreements(sites: set[str], entries: dict[str, str], front: str, who: str) -> list[str]:
    """Where the front's sites and the names ``who`` points at the front disagree.

    ``entries`` maps each name ``who`` resolves to the address it resolves to. A
    name sent anywhere but the front is reported as that, and still counts as
    named, so a site for it is not reported a second time.
    """
    named = {name.lower() for name in entries}
    problems = [
        f"{who} names {name}, which has no site at the TLS front" for name in sorted(named - sites)
    ]
    problems += [
        f"the TLS front has a site for {name}, which {who} does not point at it"
        for name in sorted(sites - named)
    ]
    return problems + [
        f"{who} points {name} at {address}, not the TLS front ({front})"
        for name, address in sorted(entries.items())
        if address != front
    ]


def _problems(caddyfile: str, compose: dict) -> list[str]:
    front = compose["x-tls-front-address"]
    return _disagreements(_site_hosts(caddyfile), _entries(compose), front, "the hosts list")


def test_the_front_answers_for_exactly_the_names_pointed_at_it() -> None:
    problems = _problems(_CADDYFILE.read_text(), yaml.safe_load(_COMPOSE.read_text()))
    assert not problems, "\n".join(problems)


@pytest.mark.parametrize(
    ("address", "hosts"),
    [
        ("a.example, b.example:8081", {"a.example", "b.example"}),
        ("https://a.example https://b.example", {"a.example", "b.example"}),
    ],
    ids=["separated-by-a-comma", "tls-addresses-separated-by-a-space"],
)
def test_the_name_check_reads_every_address_of_a_site(address: str, hosts: set[str]) -> None:
    assert _site_hosts(f"{address} {{\n  {_SITE_BODY}\n}}\n") == hosts


@pytest.mark.parametrize(
    ("edit", "expected"),
    [
        (lambda c: c.replace(", console-c, console-c:8085", ""), "names console-c,"),
        (lambda c: c.replace(", *.agents.example", ""), "names *.agents.example,"),
        (
            lambda c: c.replace("examplenews, ", "examplenews, stray-name, "),
            "a site for stray-name,",
        ),
    ],
    ids=["a-name-without-a-site", "a-zone-without-a-site", "a-site-without-a-name"],
)
def test_the_name_check_refuses_each_mistake(edit: Callable[[str], str], expected: str) -> None:
    problems = _problems(edit(_CADDYFILE.read_text()), yaml.safe_load(_COMPOSE.read_text()))
    assert any(expected in p for p in problems), problems


def test_the_address_check_refuses_a_name_sent_past_the_front() -> None:
    text = _COMPOSE.read_text()
    edited = text.replace("  exchange-b: *tls-front-address", '  exchange-b: "30.64.0.9"', 1)
    assert edited != text, "the hosts entry this test edits is gone; update the edit"
    problems = _problems(_CADDYFILE.read_text(), yaml.safe_load(edited))
    assert any("points exchange-b at 30.64.0.9" in p for p in problems), problems


def _not_over_acme(configuration: list[str]) -> list[str]:
    """Each line of the front's configuration that serves a certificate not issued over ACME."""
    return [match.group(0).strip() for text in configuration for match in _NOT_ACME.finditer(text)]


def test_every_certificate_comes_over_acme_from_pebble() -> None:
    caddyfile = _CADDYFILE.read_text()
    options = _global_options(caddyfile)
    assert re.search(r"^\s*acme_ca https://pebble:14000/dir\s*$", options, re.MULTILINE), options
    elsewhere = _not_over_acme(_stack_configuration())
    assert not elsewhere, f"a site serves a certificate that did not come over ACME: {elsewhere}"


def _capture_ports(compose: dict) -> set[str]:
    """The ports the capture proxy listens on (its CAPTURE_PORTS)."""
    ports = str(compose["services"][_CAPTURE_PROXY]["environment"]["CAPTURE_PORTS"])
    return {port.strip() for port in ports.split(",")}


def _is_loopback(host: str) -> bool:
    """Whether ``host`` is a loopback IP address. A name is not one, whatever it resolves to."""
    try:
        return ipaddress.ip_address(host.strip("[]")).is_loopback
    except ValueError:
        return False


def _loopback_only(site: re.Match[str]) -> bool:
    """Whether ``site`` listens on loopback alone, out of reach of clients outside the container.

    A site addressed ``http://127.0.0.1:9180`` with no ``bind`` line still listens
    on ``:9180``, every interface: its address only selects the requests it
    answers. So both are read: every address of the site names a loopback IP, and
    the site has a ``bind`` line naming loopback IPs only.
    """
    binds = [host for line in _BIND.findall(site.group(2)) for host in line.split()]
    return bool(binds) and all(map(_is_loopback, _address_hosts(site) + binds))


def _past_the_proxy(configuration: list[str], ports: set[str]) -> list[str]:
    """Each site, unless on loopback alone, that is not the party snippet on a capture-proxy port."""
    return [
        f"the site for {match.group(1).strip()} is not `import party <port>` on {sorted(ports)}"
        for text in configuration
        for match in _SITE.finditer(text)
        if not _loopback_only(match)
        and not ((party := _PARTY.fullmatch(match.group(2).strip())) and party.group(1) in ports)
    ]


def _ask_port_problems(compose: dict) -> list[str]:
    """Whether the capture proxy listens on the identity service's ask port (CAPTURE_PORTS)."""
    ask_port = compose["services"]["identity"]["environment"]["IDENTITY_ASK_ADDR"].rsplit(":", 1)[1]
    if ask_port in _capture_ports(compose):
        return [f"the capture proxy listens on the ask port {ask_port}"]
    return []


def test_the_capture_proxy_does_not_listen_on_the_ask_port() -> None:
    problems = _ask_port_problems(yaml.safe_load(_COMPOSE.read_text()))
    assert not problems, "\n".join(problems)


@pytest.mark.parametrize("ports", ["80,8087,", "80, 8087,"], ids=["listed", "listed-with-a-space"])
def test_the_ask_port_check_refuses_a_capture_proxy_on_the_ask_port(ports: str) -> None:
    text = _COMPOSE.read_text()
    edited = text.replace('CAPTURE_PORTS: "80,', f'CAPTURE_PORTS: "{ports}', 1)
    assert edited != text, "the CAPTURE_PORTS line this test edits is gone; update the edit"
    assert _ask_port_problems(yaml.safe_load(edited)), "the ask port in CAPTURE_PORTS passed"


def test_every_site_goes_to_the_capture_proxy() -> None:
    ports = _capture_ports(yaml.safe_load(_COMPOSE.read_text()))
    problems = _past_the_proxy(_stack_configuration(), ports)
    assert not problems, "\n".join(problems)


def _services_behind_the_front(compose: dict) -> dict[str, dict]:
    """Each FORA party that receives signed calls through the front: the Exchanges and Brokers.

    A service named in the hosts list that configures an Exchange or a Broker
    domain; a job such as the seat setup program configures one too, but no call
    reaches it.
    """
    pointed = set(compose["x-through-capture-proxy"])
    return {
        name: service.get("environment") or {}
        for name, service in compose["services"].items()
        if name in pointed
        and {"EXCHANGE_DOMAIN", "BROKER_DOMAIN"} & set(service.get("environment") or {})
    }


def _untrusting(compose: dict) -> list[str]:
    bundle = compose["x-tls-ca-bundle"]
    return [
        name
        for name, environment in _services_behind_the_front(compose).items()
        if environment.get("FORA_TRUST_PROXY_HEADERS") != "true"
        or environment.get("SSL_CERT_FILE") != bundle
    ]


def test_every_exchange_and_broker_sits_behind_the_front() -> None:
    """Each trusts the front's forwarding headers and the stack's CA (x-behind-tls-front).

    A party that did not trust X-Forwarded-Proto would refuse every call signed for
    its https URL; one that did not trust the stack's CA could reach no peer.
    """
    compose = yaml.safe_load(_COMPOSE.read_text())
    assert len(_services_behind_the_front(compose)) >= 6, _services_behind_the_front(compose)
    assert not _untrusting(compose), _untrusting(compose)


def test_the_behind_the_front_check_refuses_a_party_that_drops_the_anchor() -> None:
    text = _COMPOSE.read_text().replace(
        "<<: [*behind-tls-front, *exchange-billing]", "<<: [*exchange-billing]", 1
    )
    assert _untrusting(yaml.safe_load(text)), "an Exchange without the anchor passed"


def test_pebble_validates_on_the_ports_the_front_answers_challenges_on() -> None:
    pebble = json.loads(Path(_PEBBLE_CONFIG).read_text())["pebble"]
    assert (pebble["httpPort"], pebble["tlsPort"]) == (80, 443), pebble


def _overlay_problems(overlay: dict, front: str, imported: str) -> list[str]:
    """Where an overlay's front sites and the names it points at the front disagree.

    Also each site file it mounts where the Caddyfile's import does not read it:
    a ``*`` in the import matches within one path segment, as Caddy's glob does.
    """
    sites = {host for site in _mounted_sites(overlay) for host in _site_hosts(site)}
    problems = [
        f"{mount['target']} is outside the Caddyfile's import {imported}"
        for mount in _front_mounts(overlay)
        if not PurePosixPath(mount["target"]).match(imported)
    ]
    services = overlay.get("services") or {}
    for client in _FRONT_CLIENTS:
        hosts = (services.get(client) or {}).get("extra_hosts") or {}
        assert isinstance(hosts, dict), f"{client}'s extra_hosts is not a mapping: {hosts!r}"
        problems += _disagreements(sites, hosts, front, client)
    return problems


def test_each_overlay_points_at_the_front_exactly_the_names_it_adds_sites_for() -> None:
    front = yaml.safe_load(_COMPOSE.read_text())["x-tls-front-address"]
    imported = _IMPORT.search(_CADDYFILE.read_text())
    assert imported, "the Caddyfile imports no overlay sites"
    for path, overlay in stack_overlays():
        problems = _overlay_problems(overlay, front, imported.group(1))
        assert not problems, f"{path.name}: " + "\n".join(problems)


_FRONT_ADDRESS = "${FORA_E2E_NET}.187"
_SITES_D = "/etc/caddy/sites.d/*.caddy"
_POINTED = {"svc.example": _FRONT_ADDRESS}
_SITE_BODY = "import party 8080"


def _overlay(
    runner: dict,
    pebble: dict,
    *,
    target: str = "/etc/caddy/sites.d/svc.caddy",
    address: str = "svc.example",
    body: str = _SITE_BODY,
) -> dict:
    """An overlay that mounts one site into the front, for ``address``."""
    return {
        "configs": {"site": {"content": f"{address} {{\n  {body}\n}}\n"}},
        "services": {
            _FRONT: {"configs": [{"source": "site", "target": target}]},
            "runner": {"extra_hosts": runner},
            "pebble": {"extra_hosts": pebble},
        },
    }


def test_the_overlay_check_passes_an_overlay_that_agrees() -> None:
    assert not _overlay_problems(_overlay(_POINTED, _POINTED), _FRONT_ADDRESS, _SITES_D)


@pytest.mark.parametrize(
    ("overlay", "expected"),
    [
        (_overlay({}, _POINTED), "svc.example, which runner does not point"),
        (
            _overlay(_POINTED, {"svc.example": "${FORA_E2E_NET}.188"}),
            "pebble points svc.example at ${FORA_E2E_NET}.188, not the TLS front",
        ),
        (
            _overlay({**_POINTED, "other.example": _FRONT_ADDRESS}, _POINTED),
            "runner names other.example, which has no site",
        ),
        (
            _overlay(_POINTED, _POINTED, target="/etc/caddy/svc.caddy"),
            "outside the Caddyfile's import",
        ),
        (
            _overlay(_POINTED, _POINTED, target="/etc/caddy/sites.d/sub/svc.caddy"),
            "outside the Caddyfile's import",
        ),
    ],
    ids=[
        "runner-not-pointed",
        "pebble-pointed-elsewhere",
        "a-name-without-a-site",
        "unimported",
        "one-directory-too-deep",
    ],
)
def test_the_overlay_check_refuses_each_mistake(overlay: dict, expected: str) -> None:
    problems = _overlay_problems(overlay, _FRONT_ADDRESS, _SITES_D)
    assert any(expected in p for p in problems), problems


def test_the_acme_check_reads_the_overlay_sites() -> None:
    overlay = _overlay(_POINTED, _POINTED, body=f"tls internal\n  {_SITE_BODY}")
    elsewhere = _not_over_acme(_configuration(_CADDYFILE.read_text(), [overlay]))
    assert elsewhere == ["tls internal"], elsewhere


@pytest.mark.parametrize(
    ("address", "body"),
    [
        ("svc.example", "reverse_proxy svc:8080"),
        ("svc.example", "import party 9999"),
        ("svc.example", f"tls {{\n    on_demand\n  }}\n  {_SITE_BODY}"),
        ("http://svc.example", "reverse_proxy svc:80"),
        ("http://svc.example", "bind 0.0.0.0\n  reverse_proxy svc:80"),
        ("http://svc.example", "bind 127.0.0.1\n  reverse_proxy svc:80"),
        ("http://127.0.0.1:9181", "reverse_proxy svc:80"),
        ("http://127.0.0.1:9181", "bind 0.0.0.0\n  reverse_proxy svc:80"),
        ("http://127.0.0.1:9181", "bind 127.0.0.1 0.0.0.0\n  reverse_proxy svc:80"),
        ("http://127.0.0.1:9181 http://svc.example", "bind 127.0.0.1\n  reverse_proxy svc:80"),
    ],
    ids=[
        "straight-to-the-service",
        "a-port-the-proxy-does-not-listen-on",
        "the-snippet-written-out",
        "plain-http-straight-to-the-service",
        "plain-http-bound-to-every-interface",
        "plain-http-for-a-name-bound-to-loopback",
        "a-loopback-address-not-bound",
        "a-loopback-address-bound-to-every-interface",
        "bound-to-loopback-and-every-interface",
        "a-loopback-and-a-name-separated-by-a-space",
    ],
)
def test_the_proxy_check_refuses_an_overlay_site_past_the_proxy(address: str, body: str) -> None:
    overlay = _overlay(_POINTED, _POINTED, address=address, body=body)
    problems = _past_the_proxy(_configuration(_CADDYFILE.read_text(), [overlay]), {"80", "8080"})
    assert any(f"the site for {address} " in p for p in problems), problems


def test_the_proxy_check_passes_a_listener_bound_to_loopback() -> None:
    overlay = _overlay(
        _POINTED, _POINTED, address="http://127.0.0.1:9181", body="bind 127.0.0.1\n  respond 200"
    )
    ports = _capture_ports(yaml.safe_load(_COMPOSE.read_text()))
    problems = _past_the_proxy(_configuration(_CADDYFILE.read_text(), [overlay]), ports)
    assert not problems, problems


def test_the_queue_zone_reaches_the_front_and_is_routed() -> None:
    """local_ca.QUEUE_ZONE resolves to the TLS front and the capture proxy routes it.

    The order queue helpers build every name they queue, probe and drain under it.
    """
    services = yaml.safe_load(_COMPOSE.read_text())["services"]
    problems = zone_route_problems(services, QUEUE_ZONE, AGENT_DIRECTORY_SERVICE)
    assert not problems, "\n".join(problems)


@pytest.mark.parametrize(
    ("old", "new"),
    [
        ("kerameikos-agents.co.uk=agent-directory", "kerameikos-agents.co.uk=sites"),
        ("--address=/kerameikos-agents.co.uk/", "--address=/other-zone.co.uk/"),
    ],
    ids=["routed-elsewhere", "not-answered"],
)
def test_the_queue_zone_check_refuses_each_mistake(old: str, new: str) -> None:
    text = _COMPOSE.read_text()
    edited = text.replace(old, new, 1)
    assert edited != text, "the compose text this edit replaces is gone; update the edit"
    services = yaml.safe_load(edited)["services"]
    assert zone_route_problems(services, QUEUE_ZONE, AGENT_DIRECTORY_SERVICE)
