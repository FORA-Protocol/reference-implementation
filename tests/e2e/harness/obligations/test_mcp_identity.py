"""Obligations MCP-002, -003, -005, -006, -014 and -017: the identity service's custody wiring.

The contract is the identity service overview of the pinned protocol module
``github.com/FORA-Protocol/protocol``
(``website/src/content/docs/components/identity/overview.mdx``):

* one developer, one subdomain, one key, so two MCP users are two distinct agents
  to the Broker and the Exchange;
* the agent signed for comes from the authenticated identity on the request, never
  from a field the caller filled in;
* an agent's subdomain serves its key directory as
  ``application/http-message-signatures-directory+json``,
  its card and its revocation list as ``application/json``, and a ``fora.json``
  carrying only ``ver``, ``role: ROLE_AGENT`` and ``domain``;
* ``fora_report`` takes no endpoint argument, and reaches the Exchange that sold;
* sign-in codes are PKCE-protected with ``S256``, authorization responses carry
  ``iss``, and ``authorization_code`` is the only grant type.

THE SURFACE. Every tool call goes through the MCP send seam (``mcp_client.py``),
a real MCP client speaking Streamable HTTP to the identity service's ``/mcp``
endpoint, as a custodial agent would (ADR-028 D2). The seam checks each tool
result's ``structuredContent`` against the tool's declared ``outputSchema`` before
returning it, so no assertion here reads an answer that failed its contract (D3).
The agent's documents are read
through the SDK's document readers; the sign-in and the reporting obligation are
read through the harness readers in ``identity_signup.py``, ``mcp_agents.py`` and
``admin_plane.py``.

THE IDENTITIES. Every test signs up agents of its own through
``fresh_mcp_agent_factory``, each a login the provider has never seen, so nothing
another test or run did as an agent reaches these assertions (ADR-028 D7).

AN ARGUMENT REFUSED BY THE INPUT SCHEMA. Each tool's input schema refuses members
it does not declare. A call with such a member is sent through the seam's
``refused(..., input_invalid=...)``, which checks that the schema the service
publishes in ``tools/list`` does refuse the arguments, and that the service
answers a tool error. The identity service sends a tool error as text alone, with
no structured content, so which check refused the call cannot be read from the
answer without reading its wording, which a test does not do (ADR-028 D4). What
proves that nothing was signed and sent is the side effect: each refused call is
one that would have left a trace at an Exchange, and the test checks the trace is
absent.
"""

from __future__ import annotations

import json
from http import HTTPStatus
import secrets
from concurrent.futures import Future
from typing import Any
from urllib.parse import urlencode, urlsplit

import pytest
from fora_sdk.b64 import b64url_nopad
from fora_sdk.resolvers import (
    MANIFEST_MEDIA_TYPE,
    WBA_DIRECTORY_MEDIA_TYPE,
    WBA_DIRECTORY_PATH,
)
from wire.models import GetAccountStatusRequest, Role

from ..admin_plane import ObligationEvidence, require_admin_plane, transaction_evidence
from ..capture_proxy import CaptureProxy
from ..identity_signup import (
    CLIENT_REDIRECT,
    EXCHANGE_LONGEST_READ_S,
    SIGN_UP_WAIT_S,
    Login,
    authorization_server_metadata,
    authorize_with,
    callback_and_consent_status,
    pending_sign_in,
    token_grant,
)
from ..local_ca import (
    WINDOWS_PAST_A_READ,
    HttpsAnswer,
    https_request,
    queued_orders,
    require_in_network,
    saturated_orders,
)
from ..mcp_agents import (
    McpAgentFactory,
    bound_agent_id,
    key_directory,
    revocation_list,
    role_marker,
    signature_agent_card,
    thumbprints,
)
from ..identity_requests import PRICED_SELLER, PRICED_URI
from ..mcp_client import McpSession, mcp_session
from ..mcp_helpers import (
    execute_offer,
    first_discovered_offer,
    register_and_confirm,
    report_arguments,
    status_entry,
)
from ..seed_accounts import REGISTRATION_DATA
from ..obligation_registry import Obligation, obligation
from ..poll import poll_until
from ..seed import SeededFixture
from ..stack_urls import StackURLs

pytestmark = pytest.mark.stack_isolation("shared-clean-fixtures")

#: How long a test waits for an accepted report to show on the obligation.
_REPORT_WAIT_SECONDS = 15.0


async def _assert_input_refused(
    mcp: McpSession, tool: str, arguments: dict[str, Any], argument: str
) -> None:
    """Fail unless the input schema refuses ``argument`` and the service refuses the call."""
    await mcp.refused(tool, arguments, input_invalid=f"{argument!r} is not a declared member")


async def _buy(mcp: McpSession, offer: dict[str, Any]) -> dict[str, Any]:
    """License ``offer`` without fetching its content; return the delivered item."""
    item = await execute_offer(mcp, offer)
    assert item.get("retrieval_endpoint"), f"the purchase delivered nothing: {item}"
    return item


def _obligation_of(transaction_id: str) -> ObligationEvidence:
    """The reporting obligation the seller holds for ``transaction_id``.

    PRICED_SELLER accepts purchases relayed through the Broker, which is how the
    identity service buys, and mints a reporting obligation for every sale.
    """
    held = transaction_evidence(PRICED_SELLER, transaction_id).obligation
    assert held is not None, f"{PRICED_SELLER} minted no reporting obligation for {transaction_id}"
    return held


@obligation(Obligation.MCP_002)
async def test_two_users_sign_as_two_distinct_agents(
    compose_stack: StackURLs,
    fresh_mcp_agent_factory: McpAgentFactory,
    seeded: SeededFixture,
) -> None:
    """Two users buying the same free offer get URLs bound to their own keys.

    Each user's purchase is answered with a delivery URL whose ``agent_id`` is the
    thumbprint of a key in that user's own subdomain directory, and not of any key
    in the other's. The two calls are interleaved on two open MCP sessions, so a
    service that kept one signer per process, or picked it up from the previous
    call, would bind both URLs to the same key.
    """
    first, second = fresh_mcp_agent_factory(), fresh_mcp_agent_factory()
    uri = seeded.free.uri

    async with (
        mcp_session(compose_stack, first.bearer) as one,
        mcp_session(compose_stack, second.bearer) as two,
    ):
        offer_one = await first_discovered_offer(one, uri)
        offer_two = await first_discovered_offer(two, uri)
        bought_one = await _buy(one, offer_one)
        bought_two = await _buy(two, offer_two)

    bound_one = bound_agent_id(bought_one["retrieval_endpoint"])
    bound_two = bound_agent_id(bought_two["retrieval_endpoint"])
    keys_one = thumbprints(key_directory(first).message)
    keys_two = thumbprints(key_directory(second).message)
    assert bound_one in keys_one, f"{first.subdomain} bought with {bound_one}, not its {keys_one}"
    assert bound_two in keys_two, f"{second.subdomain} bought with {bound_two}, not its {keys_two}"
    assert bound_one != bound_two, f"two users were bound to one key: {bound_one}"
    assert not keys_one & keys_two, f"two users' directories share a key: {keys_one & keys_two}"


@obligation(Obligation.MCP_003, negative=True)
async def test_no_tool_argument_chooses_the_agent_signed_for(
    compose_stack: StackURLs,
    fresh_mcp_agent_factory: McpAgentFactory,
    seeded: SeededFixture,  # The seller's seat and catalog must exist before Register.
    capture_proxy: CaptureProxy,
) -> None:
    """Only the bearer says who is signed for; an argument naming another agent is refused.

    The caller holds an account at the seller and the other agent holds none, so
    the same fora_status call answers differently for each, by bearer alone. Then
    the caller sends fora_status and fora_execute with an extra argument naming
    the other agent, by subdomain and by directory URL. The published input schema
    refuses each of those arguments, and the service answers each call with a tool
    error. The refused purchase leaves the caller's balance where it was, and the
    other agent still has no account at the seller.

    No outbound request is made for a refused call: the stack's capture proxy
    recorded no request naming either agent while they ran. The status query sent
    afterwards is in the same record, so the record sees the caller's calls.
    """
    caller, other = fresh_mcp_agent_factory(), fresh_mcp_agent_factory()
    naming_other = {
        "subdomain": other.subdomain,
        "directory": f"{other.origin}{WBA_DIRECTORY_PATH}",
    }

    async with mcp_session(compose_stack, caller.bearer) as mcp:
        _, own = await register_and_confirm(mcp, PRICED_SELLER, REGISTRATION_DATA)
        offer = await first_discovered_offer(mcp, PRICED_URI)
        as_caller = capture_proxy.watch(caller.subdomain)
        as_other = capture_proxy.watch(other.subdomain)
        for argument, value in naming_other.items():
            await _assert_input_refused(
                mcp, "fora_status", {"exchange": PRICED_SELLER, argument: value}, argument
            )
            await _assert_input_refused(
                mcp,
                "fora_execute",
                {"offers": [offer], "embed_content": False, argument: value},
                argument,
            )
        sent_while_refused = as_caller.requests() + as_other.requests()
        after = await status_entry(mcp, PRICED_SELLER)
    as_caller.await_carrying(GetAccountStatusRequest, caller="identity", target=PRICED_SELLER)
    assert not sent_while_refused, (
        f"the refused calls were followed by outbound requests: "
        f"{[(r.caller, r.target, r.path) for r in sent_while_refused]}"
    )
    async with mcp_session(compose_stack, other.bearer) as mcp:
        others = await status_entry(mcp, PRICED_SELLER)

    assert others["registered"] is False, f"the other agent was registered at the seller: {others}"
    assert after["balances"] == own["balances"], (
        f"a refused purchase moved the caller's balance from {own['balances']} to "
        f"{after['balances']}"
    )


@obligation(Obligation.MCP_005)
def test_agent_subdomain_serves_its_key_directory_card_and_revocation_list(
    fresh_mcp_agent_factory: McpAgentFactory,
) -> None:
    """The new agent's subdomain serves its directory, card and revocation list.

    The SDK's directory reader accepts the directory, which it does only under
    ``application/http-message-signatures-directory+json`` and only when the body passes
    the strict WBAFile schema. The directory names a revocation list on the agent's own host, which
    answers as ``application/json``, and so does the Signature Agent Card.
    """
    agent = fresh_mcp_agent_factory()

    directory = key_directory(agent)
    assert directory.media_type == WBA_DIRECTORY_MEDIA_TYPE, directory.media_type
    keys = directory.message.keys or []
    assert keys, f"the directory of {agent.subdomain} publishes no key"
    for key in keys:
        assert (key.kty, key.crv) == ("OKP", "Ed25519"), f"not an Ed25519 key: {key}"

    revocations = revocation_list(directory.message)
    assert urlsplit(revocations.url).hostname == agent.subdomain, (
        f"the revocation list of {agent.subdomain} is served from {revocations.url}"
    )
    assert revocations.media_type == "application/json", revocations.media_type

    card = signature_agent_card(agent)
    assert card.status == 200, f"the card of {agent.subdomain} answered {card.status}"
    assert card.media_type == "application/json", card.media_type
    assert card.members, f"the card of {agent.subdomain} is not a JSON object with members"


@obligation(Obligation.MCP_006)
def test_agent_fora_json_is_a_role_marker_and_nothing_more(
    fresh_mcp_agent_factory: McpAgentFactory,
) -> None:
    """The new agent's fora.json carries ver, role ROLE_AGENT and its subdomain, nothing else.

    Read through the SDK's manifest reader, which refuses a wrong media type, a
    version it does not recognise and a body failing the strict schema. The members
    are counted on the bytes as served, so an empty list or a key the schema
    happened to allow would still be seen.
    """
    agent = fresh_mcp_agent_factory()

    marker = role_marker(agent)
    assert marker.media_type == MANIFEST_MEDIA_TYPE, marker.media_type
    served = json.loads(marker.body)
    assert set(served) == {"ver", "role", "domain"}, f"the role marker carries {sorted(served)}"
    assert served["ver"], f"the role marker carries no version: {served}"
    assert marker.message.role is Role.ROLE_AGENT, served
    assert marker.message.domain == agent.subdomain, served


@obligation(Obligation.MCP_014, negative=True)
async def test_fora_report_takes_no_endpoint_and_reaches_the_seller(
    compose_stack: StackURLs,
    fresh_mcp_agent_factory: McpAgentFactory,
    seeded: SeededFixture,  # The seller's seat and catalog must exist before Register.
) -> None:
    """fora_report declares no endpoint, refuses one, and files the report the seller records.

    The tool's input schema names no endpoint or URL and admits nothing undeclared.
    After a paid purchase at exchange-c, the seller holds a pending reporting
    obligation. A report carrying an ``endpoint`` or a ``url`` argument, which the
    published input schema refuses, is answered with a tool error, and the
    obligation is still pending afterwards. The report
    without one is accepted, and the obligation at exchange-c is fulfilled.
    """
    require_admin_plane()
    agent = fresh_mcp_agent_factory()

    async with mcp_session(compose_stack, agent.bearer) as mcp:
        schema = mcp.contract("fora_report").input_schema
        await register_and_confirm(mcp, PRICED_SELLER, REGISTRATION_DATA)
        offer = await first_discovered_offer(mcp, PRICED_URI)
        assert offer.get("exchange") == PRICED_SELLER, (
            f"the priced resource is sold elsewhere: {offer}"
        )
        item = await _buy(mcp, offer)

    declared = set(schema.get("properties", {}))
    assert not declared & {"endpoint", "url"}, f"fora_report declares {sorted(declared)}"
    assert schema.get("additionalProperties") is False, f"fora_report admits more: {schema}"
    transaction_id = str(item["transaction_id"])
    assert _obligation_of(transaction_id).fulfilled_at is None, "a report was filed before any"

    report = report_arguments(offer["exchange"], item)
    async with mcp_session(compose_stack, agent.bearer) as mcp:
        for argument in ("endpoint", "url"):
            arguments = {**report, argument: f"http://{PRICED_SELLER}/"}
            await _assert_input_refused(mcp, "fora_report", arguments, argument)
    assert _obligation_of(transaction_id).fulfilled_at is None, "a refused report was filed"

    async with mcp_session(compose_stack, agent.bearer) as mcp:
        filed = (await mcp.call("fora_report", report)).structured
    assert filed["report_id"], f"the report was accepted with no report_id: {filed}"
    poll_until(
        lambda: _obligation_of(transaction_id).fulfilled_at,
        _REPORT_WAIT_SECONDS,
        failure=lambda: f"{PRICED_SELLER} never recorded the report for {transaction_id}",
    )


@obligation(Obligation.MCP_017)
async def test_s256_sign_in_returns_a_code_with_iss_and_a_bearer_the_endpoint_accepts(
    compose_stack: StackURLs,
    fresh_mcp_agent_factory: McpAgentFactory,
) -> None:
    """The whole sign-in an MCP client runs: S256, a code with iss, a bearer that works.

    The metadata offers only the ``authorization_code`` grant and only ``S256``.
    The consent approval redirects to the client with the code, its state and the
    issuer the metadata names. The token endpoint exchanges the code and the PKCE
    verifier for a bearer, and fora_status answers that bearer for a new agent that
    holds no account anywhere.
    """
    metadata = authorization_server_metadata(compose_stack.identity)
    assert metadata["grant_types_supported"] == ["authorization_code"], metadata
    assert metadata["code_challenge_methods_supported"] == ["S256"], metadata
    assert metadata["authorization_response_iss_parameter_supported"] is True, metadata

    signed_in = fresh_mcp_agent_factory.sign_in()
    assert signed_in.response.get("iss") == metadata["issuer"], signed_in.response
    assert signed_in.response.get("state") == "e2e-state", signed_in.response

    async with mcp_session(compose_stack, signed_in.access_token) as mcp:
        status = (await mcp.call("fora_status", {})).structured
    assert status["accounts"] == [], f"a new agent reports accounts: {status}"


@obligation(Obligation.MCP_017, negative=True)
@pytest.mark.parametrize("method", ["plain", None], ids=["plain", "no_challenge"])
def test_authorize_issues_no_code_without_an_s256_challenge(
    identity_ready: StackURLs, method: str | None
) -> None:
    """An authorization request with plain PKCE or no challenge gets no code.

    The client and its redirect are registered, so the server answers through the
    redirect as RFC 6749 §4.1.2.1 has it: ``invalid_request``, the issuer, and no
    code.
    """
    issuer = authorization_server_metadata(identity_ready.identity)["issuer"]

    answer = authorize_with(identity_ready.identity, challenge_method=method)
    assert answer.status == 302, f"authorize answered {answer.status}: {answer.params}"
    assert answer.target == CLIENT_REDIRECT, f"refused through {answer.target!r}"
    assert answer.params.get("error") == "invalid_request", answer.params
    assert "code" not in answer.params, f"a code was issued: {answer.params}"
    assert answer.params.get("iss") == issuer, answer.params


@obligation(Obligation.MCP_017, negative=True)
def test_token_endpoint_refuses_client_credentials(identity_ready: StackURLs) -> None:
    """A client_credentials token request is refused 400 unsupported_grant_type, with no token."""
    answer = token_grant(identity_ready.identity, grant_type="client_credentials")
    assert answer.status == 400, f"the token endpoint answered {answer.status}: {answer.error}"
    assert answer.error == "unsupported_grant_type", answer.error
    assert not answer.access_token, "a token was issued for client_credentials"


#: Where a code is not bound to: another client, and another redirect.
_FOREIGN_CLIENT = "mcp-someone-else"
_FOREIGN_REDIRECT = "http://127.0.0.1:5599/other"

#: What /consent answers a caller that holds no sign-in, on the render and the
#: submission alike.
_NO_SESSION = "no active sign-in session"

#: How long the probe of a fresh name must go unanswered: sign-up's wait, plus
#: the moment between the probe's handshake and sign-up's own.
_PAST_THE_SIGN_UP_WAIT_S = SIGN_UP_WAIT_S + 5.0

#: How long the test keeps signing new developers in while the queue grows,
#: before it gives up on the queue ever holding a name back.
_HELD_BACK_WITHIN_S = 300.0


@obligation(Obligation.MCP_017)
def test_a_returning_developer_signs_in_to_the_agent_it_already_has(
    identity_ready: StackURLs, fresh_mcp_agent_factory: McpAgentFactory
) -> None:
    """A second sign-in reaches consent again, naming the agent the first one minted.

    A second developer signs up in between, so the first developer's account is
    not the only one sign-in could resolve to.
    """
    login = fresh_mcp_agent_factory.new_login()
    with pending_sign_in(identity_ready.identity, login) as first:
        first.approve()
    with pending_sign_in(identity_ready.identity, fresh_mcp_agent_factory.new_login()) as other:
        other.approve()
    with pending_sign_in(identity_ready.identity, login) as again:
        again.approve()

    assert other.subdomain != first.subdomain, (first.subdomain, other.subdomain)
    assert again.subdomain == first.subdomain, (
        f"the returning developer was given {again.subdomain}, not {first.subdomain}"
    )


@obligation(Obligation.MCP_017, negative=True)
def test_a_registered_redirect_cannot_seed_iss(
    identity_ready: StackURLs, fresh_mcp_agent_factory: McpAgentFactory
) -> None:
    """An iss a client registers in its redirect is replaced by this server's; its other parameters stay.

    A refusal and an approval each carry exactly one iss, the issuer the metadata
    names, and keep the registered ``keep`` parameter (RFC 6749 §3.1.2).
    """
    issuer = authorization_server_metadata(identity_ready.identity)["issuer"]
    seeded = f"{CLIENT_REDIRECT}?{urlencode({'keep': '1', 'iss': 'https://other-as.example'})}"

    refused = authorize_with(
        identity_ready.identity, challenge_method="S256", response_type="token", redirect_uri=seeded
    )
    with pending_sign_in(
        identity_ready.identity, fresh_mcp_agent_factory.new_login(), redirect_uri=seeded
    ) as pending:
        approved = pending.decide("approve")

    assert refused.params.get("error") == "unsupported_response_type", refused.params
    for answer in (refused, approved):
        assert answer.issuers == (issuer,), f"iss values {answer.issuers}, want only {issuer!r}"
        assert answer.params.get("keep") == "1", (
            f"the registered query was dropped: {answer.params}"
        )
    assert approved.params.get("code"), f"the approval issued no code: {approved.params}"


@obligation(Obligation.MCP_017, negative=True)
def test_a_code_is_redeemed_once(
    identity_ready: StackURLs, fresh_mcp_agent_factory: McpAgentFactory
) -> None:
    """The token endpoint exchanges a code once; the replay is refused invalid_grant."""
    with pending_sign_in(identity_ready.identity, fresh_mcp_agent_factory.new_login()) as pending:
        code = pending.approve()["code"]
        first = pending.redeem(code)
        replay = pending.redeem(code)

    assert first.status == 200 and first.access_token, first
    assert replay.status == 400 and replay.error == "invalid_grant", replay
    assert not replay.access_token, "a replayed code was exchanged for a token"


@obligation(Obligation.MCP_017, negative=True)
def test_a_code_presented_wrongly_is_refused_and_not_spent(
    identity_ready: StackURLs, fresh_mcp_agent_factory: McpAgentFactory
) -> None:
    """A wrong PKCE verifier, another client or another redirect is refused, and the code survives.

    Each is checked before the code is spent: the code still redeems afterwards.
    """
    wrongly = {
        "a wrong verifier": {"code_verifier": b64url_nopad(secrets.token_bytes(32))},
        "another client": {"client_id": _FOREIGN_CLIENT},
        "another redirect": {"redirect_uri": _FOREIGN_REDIRECT},
    }
    with pending_sign_in(identity_ready.identity, fresh_mcp_agent_factory.new_login()) as pending:
        code = pending.approve()["code"]
        refusals = {name: pending.redeem(code, **changed) for name, changed in wrongly.items()}
        legitimate = pending.redeem(code)

    for name, answer in refusals.items():
        assert answer.status == 400 and answer.error == "invalid_grant", (name, answer)
        assert not answer.access_token, f"{name} was exchanged for a token"
    assert legitimate.status == 200 and legitimate.access_token, (
        f"the code was spent by a refused redemption: {legitimate}"
    )


@obligation(Obligation.MCP_017, negative=True)
def test_a_denied_consent_issues_no_code(
    identity_ready: StackURLs, fresh_mcp_agent_factory: McpAgentFactory
) -> None:
    """Denying the consent screen sends the client access_denied and no code."""
    with pending_sign_in(identity_ready.identity, fresh_mcp_agent_factory.new_login()) as pending:
        denied = pending.decide("deny")

    assert denied.status == 302 and denied.target == CLIENT_REDIRECT, denied
    assert denied.params.get("error") == "access_denied", denied.params
    assert "code" not in denied.params, f"a denied consent issued a code: {denied.params}"


@obligation(Obligation.MCP_017, negative=True)
def test_consent_refuses_a_submission_it_cannot_trust_and_keeps_the_sign_in(
    identity_ready: StackURLs, fresh_mcp_agent_factory: McpAgentFactory
) -> None:
    """A submission without the form token, a malformed one, or one from a caller with no session is refused.

    Each is answered 400 with no redirect, so no code leaves. The missing session
    is refused in the same words on the render and the submission, and neither
    names the agent being signed up. None of them spends the developer's own
    sign-in: approving it afterwards still issues a code.
    """
    approve = urlencode({"decision": "approve"})
    with pending_sign_in(identity_ready.identity, fresh_mcp_agent_factory.new_login()) as pending:
        answers = {
            "no form token": (pending.submit_consent(approve), "invalid or expired form token"),
            "a malformed body": (pending.submit_consent("%zz"), "malformed submission"),
            "a render with no session": (pending.render_consent(as_stranger=True), _NO_SESSION),
            "a submission with no session": (
                pending.submit_consent(approve, as_stranger=True),
                _NO_SESSION,
            ),
        }
        afterwards = pending.approve()

    for name, (answer, refusal) in answers.items():
        assert answer.status == 400, f"{name}: answered {answer.status}"
        assert refusal in answer.body, f"{name}: answered {answer.body[:200]!r}, want {refusal!r}"
        assert pending.subdomain not in answer.body, f"{name}: the answer names the agent"
        assert not answer.location, f"{name}: redirected to {answer.location}"
    assert afterwards.get("code"), f"the refused submissions spent the sign-in: {afterwards}"


@obligation(Obligation.MCP_017, negative=True)
def test_sign_in_answers_503_while_a_queued_name_is_held_then_a_retry_completes(
    identity_ready: StackURLs, fresh_mcp_agent_factory: McpAgentFactory
) -> None:
    """While a fresh name in ``local_ca.QUEUE_ZONE`` is held past sign-up's wait, /callback answers 503.

    The front's order queue is kept growing with fresh names in QUEUE_ZONE. A
    fresh name read as /callback is called must get no answer within sign-up's
    wait; an attempt where it does answer is made again with a new developer
    while the queue grows, for a few minutes at most. Then /callback has
    answered 503 and no consent screen is shown. Once a fresh name is served
    again, the same developer signs in once more and reaches consent.
    """
    require_in_network()
    served: list[HttpsAnswer] = []

    with saturated_orders() as queue:

        def held_back_sign_in() -> tuple[Login, HTTPStatus, HTTPStatus] | None:
            login = fresh_mcp_agent_factory.new_login()
            probes: list[Future[HttpsAnswer]] = []
            callback, consent = callback_and_consent_status(
                identity_ready.identity,
                login,
                before_callback=lambda: probes.append(
                    queue.probe_fresh_name(within_s=_PAST_THE_SIGN_UP_WAIT_S)
                ),
            )
            probed = probes[0].result()
            if not probed.refused:
                served.append(probed)
                return None
            return login, callback, consent

        login, callback, consent = poll_until(
            held_back_sign_in,
            _HELD_BACK_WITHIN_S,
            failure=lambda: (
                f"in {len(served)} sign-ins a fresh name was served within "
                f"{_PAST_THE_SIGN_UP_WAIT_S}s ({served}): the queue never held a fresh name "
                "back past sign-up's wait, so the 503 was never tested"
            ),
            interval_s=0.0,
        )

    assert callback == 503, f"/callback answered {callback} while a queued name was held back"
    assert consent == 400, f"/consent answered {consent} after the 503; no sign-in may be pending"
    with pending_sign_in(identity_ready.identity, login) as retried:
        retried.approve()


_SERVED_AT_ONCE_S = 2.0


@obligation(Obligation.MCP_017)
def test_sign_in_reaches_consent_while_a_queued_name_is_held_past_a_read(
    identity_ready: StackURLs, fresh_mcp_agent_factory: McpAgentFactory
) -> None:
    """Sign-up reaches consent while a fresh ``local_ca.QUEUE_ZONE`` name is held past one read.

    A fresh name in QUEUE_ZONE read as /callback is called must get no answer
    within ``EXCHANGE_LONGEST_READ_S``; a run where it answers fails. Once
    /callback has led to the consent screen, the agent it names is read at its
    address, still inside the queue.
    """
    require_in_network()
    login = fresh_mcp_agent_factory.new_login()
    probes: list[Future[HttpsAnswer]] = []

    with queued_orders(WINDOWS_PAST_A_READ) as queue:
        with pending_sign_in(
            identity_ready.identity,
            login,
            before_callback=lambda: probes.append(
                queue.probe_fresh_name(within_s=EXCHANGE_LONGEST_READ_S)
            ),
        ) as pending:
            directory = https_request(
                "GET",
                f"https://{pending.subdomain}{WBA_DIRECTORY_PATH}",
                timeout_s=_SERVED_AT_ONCE_S,
            )
        held = probes[0].result()

    assert held.refused, (
        f"a fresh name was served within {EXCHANGE_LONGEST_READ_S}s as /callback was called "
        f"({held}); the queue held nothing back, so this run proves nothing"
    )
    assert directory.status == 200, (
        f"the agent the consent screen names was not served at its address: {directory}"
    )
