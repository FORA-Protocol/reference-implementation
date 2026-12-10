"""The FORA SDK's own client, wired for this stack.

This module builds every SDK client the harness and its scripts send through, over
the SDK's Connect-unary JSON client, and offers no way to put a body built by hand
on the wire: a request goes out through an SDK verb.

This module is the wiring such a client needs and does not supply itself. Three
pieces are load-bearing, and each is a thing the client refuses to guess:

* **the signer** — an RFC 9421 signing transport over the agent's own key. The
  SDK holds one agent key: the one the request is signed with.
* **the verifier** — fail-closed by default over a resolver that resolves
  nothing, so a client given no keys rejects EVERY offer, with a reason. That is
  the correct default and it looks exactly like a broken stack on first run.
  Real keys come out of each Exchange's Web Bot Auth directory, which is the only
  place an exchange's offer-signing key is published.
* **the endpoint resolver** — turns the exchange domain inside a signed offer
  into the origin that Exchange advertises for itself. A usage report goes where
  the signed offer says, never where configuration says, so this is not an
  optional convenience.

The blocking face (``fora_sdk.sync``) is used rather than the async core,
because everything around it here is synchronous. Prefetching the offer keys is
the one async step, and it runs once during setup rather than inside a call.

Scheme note: every FORA party in this stack is reached over https, under the
names the stack's TLS endpoint answers for, so the SDK's guarded client keeps its
https-only check on, as in a deployment.
"""

from __future__ import annotations

import asyncio
import time
from collections.abc import Callable, Mapping, Sequence
from dataclasses import dataclass
from functools import lru_cache
from typing import Protocol, TypeVar, cast
from pathlib import Path

import httpx
from fora_sdk.client import DEFAULT_CALL_TIMEOUT_SEC, ClientConfig
from fora_sdk.core import Mode, StaticOfferKeyResolver, Verifier
from fora_sdk.hosts import host_of
from fora_sdk.resolvers import (
    CachedOfferKeyResolver,
    create_wba_offer_directory_fetch,
    WellKnownEndpointResolver,
    WellKnownRequirementsReader,
    guarded_client,
)
from fora_sdk.sync import AdminClient, BrokerClient, CatalogClient, Client
from fora_sdk.signing_transport import SigningTransport
from fora_sdk.window import Window
from wire.models import WBAFile

from .constants import requester
from .exchanges import HOSTED_SEAT_HOSTS, SERVICE_IDENTITIES, exchange_url
from .httpsig_signer import load_keypair, signing_transport
from .stack_urls import StackURLs

#: The scheme every FORA party in the stack is reached on under its public name,
#: as in a deployment: through the stack's TLS front. The runner also reaches some
#: services by their bare service names over plain http (the edges' own
#: listeners, identity, zitadel, mailpit, and the sites and agent-directory
#: registration APIs); those are not the names any party is reached by.
FORA_SCHEME = "https"

_FETCH_TIMEOUT_SEC = 10.0

#: Called with every request just before the SDK signs it; what it returns is
#: signed and sent. The SDK's own pre-signing hook (``ClientConfig.before_sign``),
#: for a test that must send a deliberately altered message that still carries a
#: valid signature over the altered bytes.
BeforeSign = Callable[["httpx.Request"], "httpx.Request"]

#: Mints the X-Request-ID value each call carries: the SDK's own correlation hook
#: (``ClientConfig.request_id``), for a test that reads the id back where the
#: request arrived.
RequestID = Callable[[], str]


@dataclass(frozen=True)
class _Resolvers:
    """The read-only resolvers every client addressed in one scheme shares."""

    endpoints: WellKnownEndpointResolver
    requirements: WellKnownRequirementsReader


@lru_cache(maxsize=None)
def _resolvers(scheme: str) -> _Resolvers:
    """One set of resolvers per scheme, built once for the process.

    The endpoint resolver reads each Exchange's advertised origin and shares
    its manifest cache and locks across clients. Sharing also avoids a separate
    keep-alive pool per client: ``Client.close()`` does not close resolvers.

    Register reads terms and the registration schema through the uncached
    requirements reader. Both readers use the stack's scheme; the SDK's default
    requirements reader would use HTTPS.

    Both dial through ``guarded_client``. It sets the ``follow_redirects``,
    ``max_redirects`` and ``timeout`` the SDK's ``default_client`` chooses, and
    adds ``trust_env=False``, so a set ``HTTP(S)_PROXY`` cannot tunnel these legs
    somewhere else. The dial-time address guard is on: the stack's peers have
    public addresses (``scripts/e2e-stack.sh``), and so is the https-only check:
    every party is reached over https. Each leg dials through the factory the SDK
    marks for a
    third-party-influenceable fetch. The resolvers expose no way to close their
    clients, so those pools close at interpreter exit.
    """
    return _Resolvers(
        endpoints=WellKnownEndpointResolver(
            scheme=scheme, http=guarded_client(timeout=_FETCH_TIMEOUT_SEC)
        ),
        requirements=WellKnownRequirementsReader(
            scheme=scheme, http=guarded_client(timeout=_FETCH_TIMEOUT_SEC)
        ),
    )


def own_http_client() -> httpx.Client:
    """A client of a test's own, for a server the SDK's guarded client refuses.

    The guarded client refuses plain http and every address that is not public, as
    in a deployment. A test of the harness against a stub on loopback, or a read of
    a service the stack serves over plain http only, hands the SDK this client
    instead: it follows no redirect and takes no proxy from the environment.
    """
    return httpx.Client(follow_redirects=False, trust_env=False, timeout=_FETCH_TIMEOUT_SEC)


class _Closeable(Protocol):
    def close(self) -> None: ...


class _ClosesItsPool:
    """An SDK face built on a pool the harness made: closing the face closes the pool too.

    An SDK face the caller gives no ``http`` builds its own pool for the home legs,
    and that pool reads no environment, so it trusts only the public roots and
    refuses every certificate the stack's CA issued. So the harness builds the
    guarded client instead: it trusts the stack's CA (its transport reads the
    runner's ``SSL_CERT_FILE``) and keeps the SSRF address guard on, and an injected
    client carries every leg the face sends, the offer-derived ones included. The
    SDK closes only what it built and leaves an injected client to whoever injected
    it, which here is the harness, so the face it returns closes that pool itself.
    """

    _harness_pool: httpx.Client

    def close(self) -> None:
        # The SDK face this mixin is combined with closes what it built; the pool
        # the harness built comes after it.
        cast(_Closeable, super()).close()
        self._harness_pool.close()


class _OwnedClient(_ClosesItsPool, Client):
    pass


class _OwnedBrokerClient(_ClosesItsPool, BrokerClient):
    pass


class _OwnedCatalogClient(_ClosesItsPool, CatalogClient):
    pass


class _OwnedAdminClient(_ClosesItsPool, AdminClient):
    pass


_FaceT = TypeVar("_FaceT", Client, BrokerClient, CatalogClient, AdminClient)

_OWNING: dict[type, type] = {
    Client: _OwnedClient,
    BrokerClient: _OwnedBrokerClient,
    CatalogClient: _OwnedCatalogClient,
    AdminClient: _OwnedAdminClient,
}


def _on_stack(face: type[_FaceT], config: ClientConfig, http: httpx.Client | None) -> _FaceT:
    """``face`` sending through the caller's ``http``, or through a guarded pool it closes.

    A caller-supplied ``http`` stays the caller's, as the SDK leaves it.
    """
    if http is not None:
        return face(config, http=http)
    pool = guarded_client(follow_redirects=False)
    client = cast("_FaceT", _OWNING[face](config, http=pool))
    cast("_ClosesItsPool", client)._harness_pool = pool
    return client


def offer_verifier(
    exchange_domains: Sequence[str],
    *,
    scheme: str = FORA_SCHEME,
    dial: Mapping[str, str] | None = None,
) -> Verifier:
    """A fail-closed verifier holding the offer-signing key of each named exchange.

    The Python SDK's cached resolver is a batch prefetch rather than a lookup
    per offer, so the caller names the exchanges it expects to hear from and the
    keys are read once. An exchange left out of that list is not an error here —
    its offers simply arrive rejected, which is what the caller asserts on.

    Each directory is read by the SDK's own ``create_wba_offer_directory_fetch``:
    no redirect, the directory media type, and the response signatures checked,
    keeping only the keys that signed it, so the verifier holds no key the
    directory did not sign for. Every failure is contained as None, so an
    exchange whose directory cannot be read is absent from the map and its offers
    arrive rejected, fail-closed. The read dials through the SDK's guarded client,
    which applies the address guard and the https-only check, and keeps the leg off
    the ambient proxy environment.

    Each directory is read at ``scheme://<domain>`` unless ``dial`` maps the
    domain to another host to read it from; the key is still filed under the
    domain, which is what an offer's ``exchange`` field names. The response
    signatures are checked against the host actually read, so a dial to another
    exchange reads that exchange's own signed directory, and a dial to an address
    the directory was not signed for keeps no key at all.
    """
    routes = dict(dial or {})
    with guarded_client(timeout=_FETCH_TIMEOUT_SEC) as http:
        read = create_wba_offer_directory_fetch(http=http, scheme=scheme)

        async def fetch(domain: str) -> WBAFile | None:
            return await read(routes.get(domain, domain))

        keys = asyncio.run(CachedOfferKeyResolver(fetch=fetch).prefetch(exchange_domains))
    return Verifier(
        mode=Mode.STRICT,
        resolver=StaticOfferKeyResolver(keys),
        now=lambda: int(time.time()),
    )


@lru_cache(maxsize=1)
def stack_offer_verifier() -> Verifier:
    """A verifier holding the offer key of every exchange and hosted seat this stack runs.

    Built once per process, the first time a suite asks for it, which is after
    the stack is up. A Web Bot Auth directory is per-Exchange configuration that
    no test changes, so one verifier is correct for the whole session.
    """
    return offer_verifier([*SERVICE_IDENTITIES.values(), *HOSTED_SEAT_HOSTS])


def agent_signer(key_path: Path, window: Window | None = None) -> SigningTransport:
    """The request signer over one agent keyfile.

    The keyfile's kid is the signer's DIRECTORY, not its keyid; the helper applies
    that split (its docstring says why). The default window is the SDK's own
    clock window; identical requests stay distinct through the fresh nonce the
    transport puts on every signature (see ``httpsig_signer``).
    """
    directory, priv = load_keypair(key_path)
    return signing_transport(directory, priv, window=window)


def _config(
    base_url: str,
    *,
    signer: SigningTransport | None,
    requester: dict[str, object] | None = None,
    verifier: Verifier | None = None,
    before_sign: BeforeSign | None = None,
    request_id: RequestID | None = None,
    scheme: str = FORA_SCHEME,
    call_timeout_sec: float = DEFAULT_CALL_TIMEOUT_SEC,
) -> ClientConfig:
    """The ONE place this harness builds an SDK ``ClientConfig``.

    Every client the harness sends through is built from what this returns, so
    two settings hold for every call without a test being able to opt out:

    * ``strict=True``: every answer is checked against the published strict JSON
      Schema of its response message and the proto's cross-field rules before the
      test sees it. An unknown field, a field-level rule broken or a cross-field
      rule broken fails the call as a ``MALFORMED`` ``CallError`` (ADR-028 D3,
      the universal shape check). There is no parameter for it.
    * ``strict_requests=True``: a verb takes only its own generated request model,
      or a ``RawBody``; a plain dict, or a model of another message, is refused as a
      ``MALFORMED`` ``CallError`` before anything is read, signed or sent. The
      message the SDK stamps (``ver``, the configured requester, a purchase's
      reflected offers) must then pass the same strict schema before it is signed,
      so a dictionary cannot reach the wire and a member the protocol does not
      define is refused by name (ADR-028 H1). There is no parameter for it either.

    A deliberately altered request goes through :func:`harness.malformed.malformed`,
    which builds its clients here too: its pre-signing hook runs after that check,
    and its raw mode sends a ``RawBody``, which the SDK never checks.
    """
    resolvers = _resolvers(scheme)
    return ClientConfig(
        base_url=base_url,
        signer=signer,
        requester=requester,
        verifier=verifier,
        endpoint_resolver=resolvers.endpoints,
        registration_requirements=resolvers.requirements,
        before_sign=before_sign,
        request_id=request_id,
        strict=True,
        strict_requests=True,
        call_timeout_sec=call_timeout_sec,
    )


def _agent_config(
    base_url: str,
    agent_id: str,
    signer: SigningTransport,
    verifier: Verifier,
    *,
    before_sign: BeforeSign | None = None,
    request_id: RequestID | None = None,
    scheme: str = FORA_SCHEME,
) -> ClientConfig:
    """One agent client's configuration.

    ``requester.domain`` is the host of the directory the signer signs as. That
    is what the field means — where a verifier fetches this agent's keys — and a
    Broker refuses a purchase that names any other host, because every Exchange
    it relays to resolves the agent's acceptance keys from it. ``agent_id`` is
    only the free label carried in ``requester.id``.
    """
    return _config(
        base_url,
        signer=signer,
        requester=requester(agent_id, host_of(signer.signature_agent)),
        verifier=verifier,
        before_sign=before_sign,
        request_id=request_id,
        scheme=scheme,
    )


def _signer(key_path: Path | None, signer: SigningTransport | None) -> SigningTransport:
    """What an agent client signs with: ``signer`` when given, else the key at ``key_path``.

    A client signs only as an agent its caller names. One built with neither is
    refused, so no client falls back to an identity the caller did not choose.
    """
    if signer is not None:
        return signer
    if key_path is None:
        raise TypeError("an SDK client signs as an agent: pass its key_path or a signer")
    return agent_signer(key_path)


def sdk_exchange_client(
    stack: StackURLs,
    exchange_domain: str,
    verifier: Verifier,
    *,
    agent_id: str,
    key_path: Path | None = None,
    signer: SigningTransport | None = None,
    before_sign: BeforeSign | None = None,
    http: httpx.Client | None = None,
    base_url: str | None = None,
) -> Client:
    """The SDK client for one Exchange, addressed at the URL this stack reaches it on.

    The client signs as the agent the caller names: ``agent_id`` is the free label
    in ``requester.id``, and the agent signs with the key at ``key_path``. There is
    no default agent.

    ``signer`` replaces the agent's own signer, ``before_sign`` alters each request
    before the SDK signs it, and ``http`` replaces the client the SDK sends
    through, so a transport can see or alter a request after it was signed.
    ``base_url`` addresses a party that is not one of the stack's seeded Exchanges,
    which :func:`exchange_url` does not know: the Exchange impostor, say.
    """
    config = _agent_config(
        base_url if base_url is not None else exchange_url(stack, exchange_domain),
        agent_id,
        _signer(key_path, signer),
        verifier,
        before_sign=before_sign,
    )
    return _on_stack(Client, config, http)


def sdk_content_client(
    stack: StackURLs, *, key_path: Path | None = None, signer: SigningTransport | None = None
) -> Client:
    """The SDK client a test fetches delivered content through, as the agent at ``key_path``
    or the one ``signer`` signs as.

    The ``fetch`` verb needs only the agent's signer: it mints the proof of
    possession of that key inside the SDK. A delivery URL names its own edge, so a
    fetch never dials the client's base URL (the stack's primary Exchange); it is
    set because every client is addressed somewhere.
    """
    return _on_stack(Client, _config(stack.exchange, signer=_signer(key_path, signer)), None)


def no_offer_verifier() -> Verifier:
    """A fail-closed verifier that holds no offer-signing keys at all.

    For a client that never receives an offer: the account calls (Register and
    GetAccountStatus) carry none, so there is nothing to resolve a key for. Any
    offer such a client did receive would be rejected, which is the right answer
    for a client that was never meant to buy.
    """
    return Verifier(
        mode=Mode.STRICT,
        resolver=StaticOfferKeyResolver(),
        now=lambda: int(time.time()),
    )


def sdk_account_client(base_url: str, *, agent_id: str, key_path: Path) -> Client:
    """The SDK client for one agent's account calls at the Exchange at ``base_url``.

    Built from a URL rather than from ``StackURLs`` because the seed calls it
    with the URLs it was handed, before any suite holds a stack. Register and
    GetAccountStatus are routed by the ``exchange`` named in the request, through
    that Exchange's own manifest, so ``base_url`` is where the client is
    addressed and not what decides where the call goes.

    It is also the one builder addressed by a URL rather than by a stack
    Exchange, so a test that needs a client pointed at an address no service
    answers on (a transient-failure scenario) builds it here. Such a client
    receives no offer, which is why the verifier holding no keys is no loss.
    """
    return _on_stack(
        Client,
        _agent_config(base_url, agent_id, agent_signer(key_path), no_offer_verifier()),
        None,
    )


def deployed_account_client(
    exchange_url: str, *, agent_id: str, signer: SigningTransport
) -> Client:
    """The SDK client for one agent's account calls at a deployed Exchange on https.

    The deployed counterpart of :func:`sdk_account_client`. It takes the agent's
    ``signer`` where that one takes a ``key_path``: its caller, the staging
    driver, reads its key once through ``staging_agent_signer`` and signs every
    call with the one signer. Its resolvers read the Exchange's manifest over
    https, which the SDK's https-only guard requires of every leg outside this
    stack. Register and GetAccountStatus go to the endpoint
    that manifest names, so ``exchange_url`` is where the client is addressed and
    not what decides where the call goes.
    """
    return Client(
        _agent_config(
            exchange_url,
            agent_id,
            signer,
            no_offer_verifier(),
            scheme=FORA_SCHEME,
        )
    )


def sdk_broker_client(
    stack: StackURLs,
    verifier: Verifier,
    *,
    agent_id: str,
    key_path: Path | None = None,
    signer: SigningTransport | None = None,
    before_sign: BeforeSign | None = None,
    http: httpx.Client | None = None,
    request_id: RequestID | None = None,
    broker_url: str | None = None,
) -> BrokerClient:
    """The SDK client for the Broker: Resolve to discover, ExecuteTransaction to buy.

    The client signs as the agent the caller names (``agent_id``, ``key_path``), as
    :func:`sdk_exchange_client` does; there is no default agent. ``verifier`` has
    no default either: :func:`stack_offer_verifier` reads every stack exchange's key
    directory over the network, so a caller that runs without a stack passes
    :func:`no_offer_verifier` instead.
    ``signer`` replaces the agent's own signer. ``before_sign`` alters each request
    before the SDK signs it, so the altered bytes still carry a valid signature;
    ``http`` replaces the client the SDK sends through, so a transport can alter a
    request after it was signed (see ``after_signing``). ``request_id`` mints the
    X-Request-ID every call carries; without it the SDK sends none. ``broker_url``
    addresses another Broker of the stack than ``stack.broker``: ``None`` means
    ``stack.broker``, and any other value, an empty one included, is used as given.
    """
    config = _agent_config(
        broker_url if broker_url is not None else stack.broker,
        agent_id,
        _signer(key_path, signer),
        verifier,
        before_sign=before_sign,
        request_id=request_id,
    )
    return _on_stack(BrokerClient, config, http)


def sdk_catalog_client(
    base_url: str,
    signer: SigningTransport,
    *,
    call_timeout_sec: float,
    before_sign: BeforeSign | None = None,
    http: httpx.Client | None = None,
) -> CatalogClient:
    """The SDK Catalog client for a publisher or contributor pushing to ``base_url``.

    ``before_sign`` alters each request before the SDK signs it, and ``http``
    replaces the client the SDK sends through: the two seams
    :func:`harness.malformed.malformed` alters a catalog call through.
    """
    config = _config(
        base_url, signer=signer, before_sign=before_sign, call_timeout_sec=call_timeout_sec
    )
    return _on_stack(CatalogClient, config, http)


def sdk_admin_client(
    admin_url: str,
    *,
    before_sign: BeforeSign | None = None,
    http: httpx.Client | None = None,
) -> AdminClient:
    """The SDK Admin client for one Exchange's admin listener at ``admin_url``.

    ``fora.admin.v1.AdminService`` authenticates no caller: it takes no request
    signature and has no operator identity, and the listener's address allowlist
    is its only gate (ADR-022). So the client carries no signer, and nothing here
    provisions an operator key. What lets a call through is the address it comes
    from: in this stack every Exchange's listener admits the runner's address and
    no other (``x-runner-address`` in ``docker-compose.e2e.yml``).

    ``before_sign`` and ``http`` are the two seams :func:`harness.malformed.malformed`
    alters a call through; an admin call is not signed, so ``before_sign`` only
    patches the request.
    """
    return _on_stack(AdminClient, _config(admin_url, signer=None, before_sign=before_sign), http)


def sdk_domain_verification_client(
    stack: StackURLs, exchange_domain: str, *, key_path: Path
) -> AdminClient:
    """The SDK client for the two domain-verification RPCs, at one Exchange's public listener.

    The SDK serves ``RequestDomainVerification`` and ``ConfirmDomainVerification``
    from its operator client, but they are ``fora.v1.ExchangeService`` methods on
    the listener every signed call reaches, so the client is addressed there and
    signs as the agent whose keyfile is ``key_path``: the Exchange verifies the
    signature before any handler answers.
    """
    return _on_stack(
        AdminClient,
        _config(exchange_url(stack, exchange_domain), signer=agent_signer(key_path)),
        None,
    )
