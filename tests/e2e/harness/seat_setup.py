"""Running the seat setup on the e2e stack: setup, suspend and resume of a seat.

The seat setup program, ``fora-seat`` (src/exchange/cmd/fora-seat), is a job in
the Exchange's image. On a deployment the host script
``deploy/terraform/scripts/seat-setup.sh`` runs it with ``docker compose run``.
The e2e runner has no compose CLI. It has the Docker socket, which the harness
drives through docker-py, so it runs the program the way it runs the catalog
importer (``harness/importer.py``): :func:`_compose.run_job` starts one container
from the profiled ``seat-setup`` service of docker-compose.e2e.yml, on the
stack's network, with the image the running ``exchange`` service was built from,
and removes it when the run ends. That service is shaped like the production
template's: root, the whole seat directory at /seats, and the deployment values
the matching services have.

The same mechanism is how any test changes a seat's status at runtime:

* :func:`setup` is what the host script's ``setup`` runs, phase by phase: ``fora-seat
  prepare``, the bootstrap's tenant mode for the seat's console client (the
  profiled ``seat-console-init`` service), then ``fora-seat activate``. The
  script's Caddy phase is left out: this stack has no Caddy, so the seat's proxy
  file is written and nothing reads it.
* :func:`suspend` and :func:`resume` run ``fora-seat suspend`` and ``fora-seat
  resume``. A suspended seat refuses new business and its Broker entry is
  BLOCKED; ``resume`` runs the activation checks again first, and repeats them
  until they pass, for at most 60 seconds since the seat last changed.
* :func:`status` runs ``fora-seat status``, which reports the seat as stored:
  its status, when and why that was set, and its keys. It changes nothing.
* :func:`fora_seat` runs any other subcommand with the flags a test gives it.

Each run returns a :class:`SeatRun`: the exit status and the result the program
prints as the last line on stdout, one JSON object with the seat's status and
each step's name and result. That line is the program's own record of what it
did, the one an operator reads.

The seat the suite sets up is exchange-a's fourth seat, ``tenant-seat-a4`` with
the domain ``fourth-seat.exchange.example`` and the console hostname
``console-c``. It is in no boot fixture and no registry file. Its hostnames
resolve to the stack's TLS front, which answers https for both, so the program's
checks reach them as they reach a seat's public hostnames on a deployment. The
seat stays set up for the rest of the stack's life, so a second pass on the same
stack finds it.
"""

from __future__ import annotations

import json
from dataclasses import dataclass
from http import HTTPStatus
from pathlib import Path
from typing import Any
from urllib.parse import parse_qs, urlsplit

import httpx
from fora_sdk.b64 import b64url_decode
from fora_sdk.thumbprint import thumbprint as ed25519_thumbprint

from ._compose import json_records, restart_service, run_job, tls_front_address
from .edge_fetch import EdgeAnswer, browse, present
from .lambda_edge import ExchangeDeliveryKey, delivery_key_from_pem, proof_of_possession
from .poll import poll_until
from .constants import WBA_DIRECTORY_PATH
from .publisher_sites import LICENSED_PATH, SITE_ZONE, Site
from .exchanges import (
    FOURTH_SEAT_CONSOLE_HOSTNAME,
    FOURTH_SEAT_OF_EXCHANGE_A,
    FOURTH_SEAT_OF_EXCHANGE_A_DOMAIN,
)

#: The job services in docker-compose.e2e.yml, and the service whose image and
#: network they run with.
_PROGRAM = "seat-setup"
_CONSOLE_INIT = "seat-console-init"
_IMAGE_OF = "exchange"

#: The seat directory as the runner mounts it: the same volumes, at the same
#: path, as the program sees them.
SEAT_DIR = Path("/seats")

#: The longest a run may take: the program's own deadline for the subcommand
#: (five minutes for activate, suspend and resume, three for prepare), and the
#: tenant mode's five minutes, with time to start the container.
_RUN_TIMEOUT_S = 360.0

SEAT = FOURTH_SEAT_OF_EXCHANGE_A
DOMAIN = FOURTH_SEAT_OF_EXCHANGE_A_DOMAIN
CONSOLE_HOSTNAME = FOURTH_SEAT_CONSOLE_HOSTNAME

#: The site the seat sells behind an edge of its own, the seat-a4-edge service
#: of docker-compose.e2e.yml: the domain is the edge's network alias, and the
#: edge forwards to the sites service under ``origin_host``. Unlike a minted
#: site it is the same on every pass, because the edge names it, so it is
#: onboarded once in the stack's life.
_PRESS_ORIGIN = "https://press.fourth-seat.example"
PRESS_SITE = Site(
    domain="press.fourth-seat.example",
    licensed=(f"{_PRESS_ORIGIN}{LICENSED_PATH}first-story.html",),
    unlicensed=(f"{_PRESS_ORIGIN}/members/briefing.html",),
    origin_host=f"seat-a4-press-origin.{SITE_ZONE}",
)
#: The key the site signs its own catalog pushes with, as its domain. The edge
#: serves its public half in the site's key directory; scripts/gen-e2e-keys.sh
#: makes both.
PRESS_KEY_PATH = Path(__file__).resolve().parent / "fixtures" / "selfpub_seat_a4_press_key.json"


@dataclass(frozen=True)
class SeatRun:
    """One run of the program: its exit status, its result line and its whole output."""

    exit: int
    result: dict[str, Any]
    output: str

    @property
    def status(self) -> str:
        return str(self.result.get("status", ""))

    def results(self) -> dict[str, str]:
        """Each step's result (done, kept, skipped or failed), by step name."""
        return {step["name"]: step["result"] for step in self.result.get("steps", [])}

    def failed_step(self) -> str:
        """The name of the step that failed, empty when none did."""
        return next((name for name, r in self.results().items() if r == "failed"), "")


def _result_line(output: str) -> dict[str, Any]:
    """The run's result: the last line of its output that is a JSON object with steps."""
    for _, record in reversed(json_records(output)):
        if "steps" in record:
            return record
    raise AssertionError(f"the program printed no result line; its output:\n{output[-4000:]}")


def fora_seat(subcommand: str, *flags: str) -> SeatRun:
    """Run ``fora-seat <subcommand> <flags>`` once on the stack."""
    code, output = run_job(
        _PROGRAM, image_of=_IMAGE_OF, timeout_s=_RUN_TIMEOUT_S, command=[subcommand, *flags]
    )
    run = SeatRun(exit=code, result=_result_line(output), output=output)
    assert run.result.get("exit") == code, (
        f"the result line names exit {run.result}, the run {code}"
    )
    return run


def prepare(*, domain: str = DOMAIN, console_hostname: str = CONSOLE_HOSTNAME) -> SeatRun:
    """``fora-seat prepare`` for the seat, with its hostnames at the TLS front's address."""
    return fora_seat(
        "prepare",
        "--tenant", SEAT,
        "--domain", domain,
        "--console-hostname", console_hostname,
        "--public-address", tls_front_address(),
        "--allow-broker-relay",
        "--activate-new-agents",
    )  # fmt: skip


def console_init() -> str:
    """The bootstrap's tenant mode for the seat's console client; returns its output.

    It writes the seat's credentials file, and keeps the stored secret while the
    provider's token endpoint still accepts it.
    """
    code, output = run_job(_CONSOLE_INIT, image_of=_IMAGE_OF, timeout_s=_RUN_TIMEOUT_S)
    assert code == 0, f"the tenant mode exited {code}:\n{output[-4000:]}"
    return output


def activate() -> SeatRun:
    return fora_seat("activate", "--tenant", SEAT)


def suspend(reason: str) -> SeatRun:
    return fora_seat("suspend", "--tenant", SEAT, "--reason", reason)


def resume(reason: str) -> SeatRun:
    return fora_seat("resume", "--tenant", SEAT, "--reason", reason)


def status() -> SeatRun:
    """``fora-seat status``: the seat as stored, under ``seat`` in the result; changes nothing."""
    return fora_seat("status", "--tenant", SEAT)


def rotate(*flags: str) -> SeatRun:
    """``fora-seat rotate`` for the seat: the next due step, or the one ``flags`` force."""
    return fora_seat("rotate", "--tenant", SEAT, *flags)


@dataclass(frozen=True)
class Setup:
    """The three phases of one setup, in the host script's order."""

    prepare: SeatRun
    console_init: str
    activate: SeatRun


def setup() -> Setup:
    """What the host script's ``setup`` runs for the seat, minus the Caddy phase.

    A phase that fails stops the setup, as it stops the script.
    """
    prepared = prepare()
    assert prepared.exit == 0, f"prepare exited {prepared.exit}: {prepared.result}"
    return Setup(prepared, console_init(), activate())


def credentials_file() -> Path:
    """The seat's console credentials file in the seat directory."""
    return SEAT_DIR / "console" / f"{SEAT}.json"


def credentials_file_fields() -> dict[str, str]:
    """The seat's credentials file: console_origin, client_id and client_secret."""
    fields = json.loads(credentials_file().read_text())
    assert isinstance(fields, dict), f"{credentials_file()} is not a JSON object"
    return {str(k): str(v) for k, v in fields.items()}


def key_folder() -> Path:
    return SEAT_DIR / "tenants" / SEAT / "keys"


def key_refs() -> set[str]:
    """The refs of the seat's keys: the names of the files in its key folder."""
    return {path.name for path in key_folder().iterdir()}


def seat_key(ref: str) -> ExchangeDeliveryKey:
    """The seat's key ``ref``, read from its file, to sign delivery URLs as the seat would."""
    return delivery_key_from_pem(key_folder() / ref)


def signing_key_ref() -> str:
    """The ref of the key the seat signs with, as ``fora-seat status`` reports it."""
    run = status()
    assert run.exit == 0, f"status exited {run.exit}: {run.result}"
    return str(run.result["seat"]["key_ref"])


def proxy_file() -> Path:
    return SEAT_DIR / "proxy" / f"{SEAT}.caddy"


# ── What the seat's hostnames and its login client answer ────────────────────
# Typed readers for the test module, which reads no raw response. Each request
# to a seat hostname goes over https through the stack's TLS front, trusting the
# stack's CA through SSL_CERT_FILE, as the program's own checks do.

_TIMEOUT_S = 10.0


@dataclass(frozen=True)
class SignInRedirect:
    """Where a sign-in started on a console hostname sends the browser."""

    status: int
    location: str

    @property
    def client_id(self) -> str:
        return (parse_qs(urlsplit(self.location).query).get("client_id") or [""])[0]

    def under(self, issuer: str) -> bool:
        """Whether the redirect goes to a page under ``issuer``."""
        return self.location.startswith(issuer.rstrip("/") + "/")


def sign_in_redirect(console_hostname: str) -> SignInRedirect:
    """The answer to ``GET https://<console_hostname>/login``, not followed."""
    response = httpx.get(
        f"https://{console_hostname}/login", follow_redirects=False, timeout=_TIMEOUT_S
    )
    return SignInRedirect(response.status_code, response.headers.get("location", ""))


def token_endpoint_accepts(issuer: str, client_id: str, secret: str) -> bool:
    """Whether the provider's token endpoint authenticates ``client_id`` with ``secret``.

    The probe the bootstrap's tenant mode keeps a secret by: a code the provider
    never issued, sent with the client's credentials. A wrong secret is refused
    as invalid_client; a right one passes authentication and the code is refused
    instead.
    """
    response = httpx.post(
        f"{issuer.rstrip('/')}/oauth/v2/token",
        auth=(client_id, secret),
        data={
            "grant_type": "authorization_code",
            "code": "never-issued",
            "redirect_uri": "https://unused.example/callback",
        },
        timeout=_TIMEOUT_S,
    )
    error = str(response.json().get("error", ""))
    assert error, f"the token endpoint answered {response.status_code} with no OAuth error"
    return error != "invalid_client"


def directory_keys(domain: str) -> set[str]:
    """The public keys (the JWK ``x`` members) the seat's key directory lists at https://<domain>.

    Only the key material: each key's validity window is computed at each read.
    """
    response = httpx.get(f"https://{domain}{WBA_DIRECTORY_PATH}", timeout=_TIMEOUT_S)
    assert response.status_code == httpx.codes.OK, (
        f"the key directory of {domain} answered {response.status_code}: {response.text[:300]}"
    )
    return {str(key["x"]) for key in response.json().get("keys") or []}


def directory_kids(domain: str) -> set[str]:
    """The key ids the seat's key directory lists: the thumbprints of its keys."""
    return {ed25519_thumbprint(b64url_decode(x)) for x in directory_keys(domain)}


# ── The press site's edge ────────────────────────────────────────────────────
# seat-a4-edge, a Cloudflare Worker under Miniflare that verifies delivery URLs
# against the seat's key directory only, and keeps the directory it read for an
# hour. A URL whose key id the copy it holds does not list is refused.

_PRESS_EDGE = "seat-a4-edge"
#: How long an edge restart may take to answer again, as in edge_runtimes.
_RESTART_S = 120.0
#: The edge's refusal token for a URL whose key it does not trust, or whose
#: signature does not verify. An expired URL is refused "expired" instead.
_SIGNATURE_MISMATCH = "signature_mismatch"


def _press_edge_answers() -> bool:
    try:
        answer = browse(f"{PRESS_SITE.origin}/healthz", user_agent="e2e-readiness")
    except httpx.HTTPError:
        return False
    return answer.status == HTTPStatus.OK


def restart_press_edge() -> None:
    """Restart the press site's edge, which empties its copy of the directory; return once it answers.

    The edge reads the directory again at the first signed URL it is handed after.
    """
    restart_service(_PRESS_EDGE)
    poll_until(_press_edge_answers, _RESTART_S, failure=lambda: f"{_PRESS_EDGE} did not come back")


def presented(url: str, key_path: Path) -> EdgeAnswer:
    """``url`` presented at the press edge with a proof of possession of ``key_path``, minted now."""
    return present(url, headers=proof_of_possession(url, key_path))


def assert_served(answer: EdgeAnswer, page: str, what: str) -> None:
    """The edge served ``what``: 200 with the page's bytes."""
    assert answer.status == HTTPStatus.OK, f"{what}: answered {answer.status}: {answer.text[:200]}"
    assert page in answer.text, f"{what}: not the page's bytes: {answer.text[:200]}"


def assert_key_refused(answer: EdgeAnswer, page: str, what: str) -> None:
    """The edge refused ``what`` for its key or signature, and sent none of ``page``."""
    assert answer.status == HTTPStatus.FORBIDDEN, (
        f"{what}: answered {answer.status}: {answer.text[:200]}"
    )
    assert answer.reason == _SIGNATURE_MISMATCH, f"{what}: refused {answer.reason!r}"
    assert page not in answer.text, f"{what}: the refusal carried the page"
