"""Provision a real agent through the identity service's OIDC sign-up, in-network.

This is how the e2e gets a usable agent for the Go MCP endpoint: it drives the
SAME sign-up an SDK-less developer would — register an OAuth client at identity,
start the authorize flow, log in through the real Zitadel UI headlessly, and let
identity's /callback provision the agent.

The bearer is then minted directly with the deterministic e2e token key
(:func:`mint_bearer`) rather than by finishing the consent → token dance:
identity verifies that self-minted token with the very same key it would have
signed one with, so it is the same credential, and skipping the UI steps that add
nothing to a discover/execute test keeps this driver from scraping more of
Zitadel's and identity's HTML than it must. Provisioning is real; only the final
token issuance is short-circuited.

The sign-in itself is the subject of one obligation, so the whole of it is here
too. :func:`sign_in` approves the consent screen and redeems the code at the token
endpoint. :func:`authorize_with`, :func:`token_grant` and
:func:`authorization_server_metadata` read how the authorization server answers
requests it must refuse. Each returns a typed answer; the raw responses stay here.
"""

from __future__ import annotations

import base64
import hashlib
import re
import secrets
import time
import uuid
from collections.abc import Callable, Iterator
from contextlib import contextmanager
from dataclasses import dataclass
from http import HTTPStatus
from typing import Any
from urllib.parse import parse_qs, parse_qsl, urlencode, urlsplit

import httpx
import jwt
from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PrivateKey

from fora_sdk.b64 import b64url_nopad

# The provider logins are re-exported: the suites that sign up import them from
# here, beside the sign-up that uses them. The `X as X` form marks the two this
# module does not use itself as deliberate re-exports.
from .provider_login import (
    ALICE_PASSWORD,
    ALICE_USER,
    BOB_USER as BOB_USER,
    CAROL_USER as CAROL_USER,
    Browser,
    Login,
    Registration,
    pass_provider,
)


# The harness's OAuth redirect — never actually dialed (the flow stops before the
# browser would follow it), but it must be registered and echoed consistently
# through the authorize flow.
CLIENT_REDIRECT = "http://127.0.0.1:5599/callback"

# The authorization server's metadata (RFC 8414), at a fixed path on its issuer.
_METADATA_PATH = "/.well-known/oauth-authorization-server"

SIGN_UP_WAIT_S = 45.0

EXCHANGE_LONGEST_READ_S = 10.0

_TIMEOUT_SEC = 60.0

# The consent page renders two spans with class "sub" — the subdomain and the
# redirect URI — so the id is what disambiguates them. The Go integration test
# asserts this same fragment, so a template edit that breaks this regex fails
# there first.
_SUB_RE = re.compile(r'<span class="sub" id="agent-subdomain">([^<]+)</span>')
# The consent form's one hidden input: the token the approval has to echo.
_CSRF_RE = re.compile(r'<input type="hidden" name="csrf_token" value="([^"]+)">')


def _body_excerpt(html: str, limit: int = 400) -> str:
    """Return an excerpt of a render starting at <body>, for a failure message.

    The consent page carries an inline stylesheet, so <body> does not start until
    roughly 700 characters in and the subdomain span not until roughly 880. An
    excerpt taken from the start of the document shows the doctype, the head and
    half the CSS — never the markup a regex mismatch is about.
    """
    start = html.find("<body")
    return html[start if start != -1 else 0 :][:limit]


class SignupError(RuntimeError):
    """A sign-up leg did not produce the expected result."""


def provision_agent(
    identity_base: str,
    *,
    login_name: str = ALICE_USER,
    password: str = ALICE_PASSWORD,
    registration: Registration | None = None,
    browser: Browser | None = None,
) -> str:
    """Run a full sign-up and return the minted agent subdomain.

    The provider is passed as ``login_name`` with ``password``, or, given a
    ``registration``, by signing up a new account there. ``browser`` keeps the
    provider's session for the caller to inspect afterwards.

    identity_base is the in-network origin (http://identity); the provider's
    address is whatever identity's authorize redirect names. Cookies are kept
    per origin: one client for identity (the authorize→callback session) and a
    separate per-host browser inside the provider login. ``password`` is the
    bootstrap logins' shared one unless the caller minted a login of its own.
    """
    with pending_sign_in(
        identity_base, Login(login_name, password, registration), browser=browser
    ) as pending:
        return pending.subdomain


@dataclass(frozen=True)
class SignIn:
    """A sign-in carried to its end: the agent, the authorization response, the token.

    ``response`` holds the parameters the consent approval redirected back to the
    client with (``code``, ``state`` and ``iss``), and ``access_token`` is what the
    token endpoint answered for that code.
    """

    subdomain: str
    response: dict[str, str]
    access_token: str


def sign_in(identity_base: str, *, login_name: str, password: str) -> SignIn:
    """Sign in as ``login_name`` the way an MCP client does, through to the access token.

    The same sign-up as :func:`provision_agent`, then the two steps it skips: the
    developer approves the consent screen, and the client redeems the code with its
    PKCE verifier at the token endpoint.
    """
    with pending_sign_in(identity_base, Login(login_name, password)) as pending:
        response = pending.approve()
        redeemed = pending.redeem(response["code"])
    if redeemed.status != HTTPStatus.OK or not redeemed.access_token:
        raise SignupError(f"token: {redeemed.status} {redeemed.error}")
    return SignIn(
        subdomain=pending.subdomain, response=response, access_token=redeemed.access_token
    )


@dataclass(frozen=True)
class ConsentAnswer:
    """How /consent answered: its status, its body, and where it redirected, if it did."""

    status: HTTPStatus
    body: str
    #: The Location header, empty when the answer did not redirect.
    location: str


def _consent_answer(resp: httpx.Response) -> ConsentAnswer:
    return ConsentAnswer(
        status=HTTPStatus(resp.status_code),
        body=resp.text,
        location=resp.headers.get("location", ""),
    )


@dataclass(frozen=True)
class PendingSignIn:
    """A sign-in carried to the consent screen, with the client that holds its session."""

    identity_base: str
    _client: httpx.Client
    client_id: str
    verifier: str
    redirect_uri: str
    #: The agent the consent screen names.
    subdomain: str

    def submit_consent(self, body: str, *, as_stranger: bool = False) -> ConsentAnswer:
        """POST ``body`` to /consent as a form; return how /consent answered."""
        with self._sender(as_stranger) as client:
            return _consent_answer(_post_consent(client, body))

    def render_consent(self, *, as_stranger: bool = False) -> ConsentAnswer:
        """GET /consent; return how it answered."""
        with self._sender(as_stranger) as client:
            return _consent_answer(client.get("/consent"))

    @contextmanager
    def _sender(self, as_stranger: bool) -> Iterator[httpx.Client]:
        """This sign-in's client, or a new client of identity with none of its cookies."""
        if not as_stranger:
            yield self._client
            return
        with _identity_client(self.identity_base) as stranger:
            yield stranger

    def decide(self, decision: str) -> AuthorizationAnswer:
        """Submit ``decision`` on the consent screen with its form token; return the answer."""
        _, csrf = _consent(self._client)
        return _authorization_answer(
            _post_consent(self._client, urlencode({"csrf_token": csrf, "decision": decision}))
        )

    def approve(self) -> dict[str, str]:
        """Approve the consent screen; return the parameters it redirected the client with."""
        answer = self.decide("approve")
        if answer.status != HTTPStatus.FOUND:
            raise SignupError(f"consent POST answered {answer.status}")
        if answer.target != _split_redirect(self.redirect_uri)[0] or not answer.params.get("code"):
            raise SignupError(f"the approval redirected to {answer.target!r} with {answer.params}")
        return answer.params

    def redeem(self, code: str, **overrides: str) -> TokenAnswer:
        """Redeem ``code`` at the token endpoint; ``overrides`` replace request members."""
        data = {
            "grant_type": "authorization_code",
            "code": code,
            "code_verifier": self.verifier,
            "client_id": self.client_id,
            "redirect_uri": self.redirect_uri,
        }
        data.update(overrides)
        return _token_answer(self._client.post("/token", data=data))


def _post_consent(client: httpx.Client, body: str) -> httpx.Response:
    """POST ``body`` to /consent as a form."""
    return client.post(
        "/consent", content=body, headers={"Content-Type": "application/x-www-form-urlencoded"}
    )


@contextmanager
def pending_sign_in(
    identity_base: str,
    login: Login,
    *,
    redirect_uri: str = CLIENT_REDIRECT,
    browser: Browser | None = None,
    before_callback: Callable[[], None] | None = None,
) -> Iterator[PendingSignIn]:
    """Sign ``login`` in up to the consent screen, registering a client for ``redirect_uri``.

    ``browser`` keeps the provider's session for the caller to inspect afterwards;
    ``before_callback`` runs just before /callback is called.
    """
    with _identity_client(identity_base) as idc:
        start = _start(idc, redirect_uri)
        answer = _callback_answer(
            idc, identity_base, start, login, browser=browser, before_callback=before_callback
        )
        if answer.status_code != httpx.codes.FOUND:
            raise SignupError(f"callback: {answer.status_code} {answer.text[:256]}")
        subdomain, _ = _consent(idc)
        yield PendingSignIn(
            identity_base, idc, start.client_id, start.verifier, start.redirect_uri, subdomain
        )


def callback_and_consent_status(
    identity_base: str, login: Login, *, before_callback: Callable[[], None]
) -> tuple[HTTPStatus, HTTPStatus]:
    """Sign ``login`` in to /callback; return how /callback answered, and then /consent.

    ``before_callback`` runs once the provider has handed the code back and just
    before /callback is called.
    """
    with _identity_client(identity_base) as idc:
        callback = _callback_answer(
            idc, identity_base, _start(idc), login, before_callback=before_callback
        )
        consent = idc.get("/consent")
    return HTTPStatus(callback.status_code), HTTPStatus(consent.status_code)


@dataclass(frozen=True)
class AuthorizationAnswer:
    """How ``/authorize`` answered: its status, and where and with what it redirected."""

    status: HTTPStatus
    #: The redirect target without its query, empty when the answer did not redirect.
    target: str
    #: The query parameters of the redirect.
    params: dict[str, str]
    #: Every ``iss`` value the redirect carries, in order: one, when the server
    #: names itself and nothing else does.
    issuers: tuple[str, ...]


def _authorization_answer(resp: httpx.Response) -> AuthorizationAnswer:
    """How ``resp``, an answer that may redirect to the client, answered."""
    location = resp.headers.get("location", "")
    target, query = _split_redirect(location)
    issuers = tuple(parse_qs(urlsplit(location).query).get("iss", []))
    return AuthorizationAnswer(
        status=HTTPStatus(resp.status_code), target=target, params=query, issuers=issuers
    )


def authorize_with(
    identity_base: str,
    *,
    challenge_method: str | None,
    response_type: str = "code",
    redirect_uri: str = CLIENT_REDIRECT,
) -> AuthorizationAnswer:
    """Send an authorization request whose PKCE challenge uses ``challenge_method``.

    ``None`` sends no challenge at all. ``"plain"`` sends the verifier itself as the
    challenge, which is what the plain method means (RFC 7636 §4.2). The client is
    registered first, for ``redirect_uri``.
    """
    with _identity_client(identity_base) as idc:
        start = _start(idc, redirect_uri)
        params = _authorize_params(
            start, response_type=response_type, challenge=start.verifier, method=challenge_method
        )
        resp = idc.get("/authorize", params=params)
    return _authorization_answer(resp)


@dataclass(frozen=True)
class TokenAnswer:
    """How the token endpoint answered: its status, the OAuth error, and any token."""

    status: HTTPStatus
    #: The RFC 6749 ``error`` code, empty when the answer named none.
    error: str
    #: The access token, empty when none was issued.
    access_token: str


def token_grant(identity_base: str, *, grant_type: str) -> TokenAnswer:
    """POST a token request of ``grant_type`` as a freshly registered client."""
    with _identity_client(identity_base) as idc:
        client_id = _register_client(idc)
        resp = idc.post("/token", data={"grant_type": grant_type, "client_id": client_id})
    return _token_answer(resp)


def _token_answer(resp: httpx.Response) -> TokenAnswer:
    """How the token endpoint answered ``resp``'s request."""
    is_json = resp.headers.get("content-type", "").startswith("application/json")
    body = resp.json() if is_json else {}
    return TokenAnswer(
        status=HTTPStatus(resp.status_code),
        error=str(body.get("error", "")),
        access_token=str(body.get("access_token", "")),
    )


def authorization_server_metadata(identity_base: str) -> dict[str, Any]:
    """The authorization server's RFC 8414 metadata document."""
    resp = httpx.get(f"{identity_base}{_METADATA_PATH}", timeout=_TIMEOUT_SEC)
    if resp.status_code != httpx.codes.OK:
        raise SignupError(f"metadata: {resp.status_code} {resp.text[:256]}")
    document: dict[str, Any] = resp.json()
    return document


def provider_login_page(identity_base: str, browser: Browser) -> httpx.Response:
    """The provider's login page, reached the way identity sends a developer there."""
    with _identity_client(identity_base) as idc:
        return browser.get(_upstream_authorize_url(idc))


def _upstream_authorize_url(idc: httpx.Client) -> str:
    """Register the harness at identity and start its authorize flow; return
    the provider's authorize address identity sends the browser to."""
    return _authorize(idc, _start(idc))


def mint_bearer(
    subdomain: str, *, issuer: str, audience: str, seed_b64: str, ttl_s: int = 600
) -> str:
    """Mint the EdDSA bearer identity's token verifier accepts for subdomain.

    Signed with the deterministic e2e token seed (IDENTITY_TOKEN_SIGNING_KEY), so
    it verifies under the same key identity mints with. sub is the subdomain — the
    durable agent identity every tool signs as.
    """
    key = Ed25519PrivateKey.from_private_bytes(base64.b64decode(seed_b64))
    now = int(time.time())
    claims = {
        "iss": issuer,
        "sub": subdomain,
        "aud": audience,
        "iat": now,
        "nbf": now,
        "exp": now + ttl_s,
        "jti": uuid.uuid4().hex,
    }
    return jwt.encode(claims, key, algorithm="EdDSA", headers={"typ": "JWT"})


def _identity_client(identity_base: str) -> httpx.Client:
    """A client for identity that keeps its cookies and shows every redirect."""
    return httpx.Client(base_url=identity_base, timeout=_TIMEOUT_SEC, follow_redirects=False)


def _split_redirect(location: str) -> tuple[str, dict[str, str]]:
    """A redirect's target without its query, and the query as a mapping."""
    if not location:
        return "", {}
    parts = urlsplit(location)
    return f"{parts.scheme}://{parts.netloc}{parts.path}", dict(parse_qsl(parts.query))


def _callback_answer(
    idc: httpx.Client,
    identity_base: str,
    start: _Start,
    login: Login,
    *,
    browser: Browser | None = None,
    before_callback: Callable[[], None] | None = None,
) -> httpx.Response:
    """Authorize ``start``'s client, get past the provider as ``login`` says (in
    ``browser`` when given), and return how identity's /callback answered the
    code it handed back.

    ``before_callback`` runs between the provider's answer and the call to /callback.
    """
    upstream_url = _authorize(idc, start)
    code, state = _zitadel_login(upstream_url, identity_base, login, browser)
    if before_callback is not None:
        before_callback()
    return idc.get("/callback", params={"code": code, "state": state})


def _register_client(idc: httpx.Client, redirect_uri: str = CLIENT_REDIRECT) -> str:
    """Dynamically register the harness as an OAuth client; return its client_id."""
    resp = idc.post(
        "/register",
        json={"redirect_uris": [redirect_uri], "client_name": "fora-e2e"},
        headers={"Content-Type": "application/json"},
    )
    if resp.status_code != httpx.codes.CREATED:
        raise SignupError(f"register: {resp.status_code} {resp.text[:256]}")
    client_id = resp.json().get("client_id")
    if not client_id:
        raise SignupError(f"register returned no client_id: {resp.text[:256]}")
    return client_id


@dataclass(frozen=True)
class _Start:
    """How every sign-in starts: a client registered for ``redirect_uri``, and its PKCE pair."""

    client_id: str
    redirect_uri: str
    verifier: str
    #: The S256 challenge of ``verifier``, base64url with no padding.
    challenge: str


def _start(idc: httpx.Client, redirect_uri: str = CLIENT_REDIRECT) -> _Start:
    """Register the harness as a client for ``redirect_uri`` and make its PKCE pair."""
    client_id = _register_client(idc, redirect_uri)
    verifier = b64url_nopad(secrets.token_bytes(32))
    challenge = b64url_nopad(hashlib.sha256(verifier.encode()).digest())
    return _Start(client_id, redirect_uri, verifier, challenge)


def _authorize_params(
    start: _Start, *, response_type: str = "code", challenge: str, method: str | None
) -> dict[str, str]:
    """The query of an authorization request for ``start``'s client.

    ``method`` is the PKCE challenge method sent with ``challenge``; ``None``
    sends no challenge at all.
    """
    params = {
        "response_type": response_type,
        "client_id": start.client_id,
        "redirect_uri": start.redirect_uri,
        "state": "e2e-state",
        "scope": "openid",
    }
    if method is not None:
        params["code_challenge"] = challenge
        params["code_challenge_method"] = method
    return params


def _authorize(idc: httpx.Client, start: _Start) -> str:
    """GET /authorize for ``start``'s client; return the upstream (Zitadel) URL it redirects to."""
    resp = idc.get(
        "/authorize", params=_authorize_params(start, challenge=start.challenge, method="S256")
    )
    if resp.status_code != httpx.codes.FOUND:
        raise SignupError(f"authorize: {resp.status_code} {resp.text[:256]}")
    loc = resp.headers.get("location", "")
    if not loc:
        raise SignupError("authorize returned no upstream redirect")
    return loc


def _consent(idc: httpx.Client) -> tuple[str, str]:
    """GET /consent; return the minted subdomain the render shows, and its form token.

    The consent screen names the identity it is about to grant a client access
    to, which is the same subdomain /callback just provisioned. It renders from
    the sealed pending cookie alone, so it is readable at this point in the flow
    without approving anything.
    """
    resp = idc.get("/consent")
    if resp.status_code != httpx.codes.OK:
        raise SignupError(f"consent GET: {resp.status_code} {resp.text[:256]}")
    m = _SUB_RE.search(resp.text)
    if not m:
        raise SignupError(f"consent render carried no subdomain: {_body_excerpt(resp.text)}")
    csrf = _CSRF_RE.search(resp.text)
    if not csrf:
        raise SignupError(f"consent render carried no form token: {_body_excerpt(resp.text)}")
    return m.group(1).strip(), csrf.group(1)


def _zitadel_login(
    authorize_url: str, redirect_prefix: str, login: Login, browser: Browser | None
) -> tuple[str, str]:
    """Pass the provider's login UI in browser (a fresh one when None) and
    return the callback's code+state.

    The login itself is the shared provider driver's. What is particular here
    is where it stops: at identity's /callback, which is NOT followed, because
    delivering it is identity's own client's job -- that client carries the
    flow cookie authorize set.
    """
    callback_prefix = redirect_prefix.rstrip("/") + "/callback"
    own = browser or Browser()
    try:
        _, matched = pass_provider(own, own.get(authorize_url), login, stop_prefix=callback_prefix)
    finally:
        if browser is None:
            own.close()
    if not matched:
        raise SignupError(f"the login did not reach {callback_prefix}")
    return _code_state(matched)


def _code_state(callback_url: str) -> tuple[str, str]:
    """Pull the OAuth code + state off the callback URL the login chain reached."""
    q = httpx.URL(callback_url).params
    if q.get("error"):
        raise SignupError(f"zitadel login error: {q.get('error')} {q.get('error_description')}")
    code = q.get("code")
    if not code:
        raise SignupError(f"reached callback without code: {callback_url}")
    return code, q.get("state", "")
