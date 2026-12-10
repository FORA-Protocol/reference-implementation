"""The stack's CA, from the harness side: the TLS contexts a test trusts it through.

The TLS front (the tls-front service in docker-compose.e2e.yml, configured by
tests/e2e/acme/Caddyfile) is the stack's one TLS endpoint: it answers https for
every party that signs or serves a key directory, under certificates its ACME CA
(Pebble) issues, whose root acme-trust writes at stack-up. The runner trusts that
root through SSL_CERT_FILE, so a plain httpx client verifies the front's
certificates. This module builds the two contexts a test needs to show that the
stack's CA, and nothing laxer, is what makes https verify: one that trusts the
stack's root alone, and one over the public roots alone.

What the capture proxy behind the front records about the requests it forwards
is read through ``harness/capture_proxy.py``.

In-network only: the names the front answers for resolve to it only inside the
compose network.
"""

from __future__ import annotations

import os
import secrets
import socket
import ssl
import threading
import time
from collections.abc import Callable, Iterator
from concurrent.futures import Future, ThreadPoolExecutor
from contextlib import contextmanager
from dataclasses import dataclass

import httpx
import pytest

from .in_network import in_network
from .poll import poll_until

# The runner's setting that names the local CA certificate (the x-tls-ca-file
# anchor in docker-compose.e2e.yml).
_CA_FILE_ENV = "FORA_E2E_TLS_CA_FILE"

#: How long a fresh name may take to get its first certificate: the TLS front
#: places an ACME order for it at the first handshake, behind Caddy's own limit
#: on how many orders it places at once.
_FIRST_CERTIFICATE_DEADLINE_S = 90.0


def _reaches_the_front() -> bool:
    """Whether the runner is inside the compose network, where the TLS front is."""
    return in_network()


def require_in_network() -> None:
    """Skip unless the runner is inside the compose network, where the TLS front is."""
    if not _reaches_the_front():
        pytest.skip("the stack's TLS front is reachable only in-network (FORA_E2E_IN_NETWORK=1)")


def local_ca_file() -> str:
    """Return the path of the local CA certificate, or fail naming the setting.

    No default: a path written here would be a second copy of the compose file's,
    and the failure mode of a stale copy is a verification error that names a
    certificate rather than the mismatch.
    """
    path = os.environ.get(_CA_FILE_ENV)
    if not path:
        pytest.fail(
            f"{_CA_FILE_ENV} is not set. docker-compose.e2e.yml sets it on the runner "
            "from the x-tls-ca-file anchor; run this test through `make test-e2e`."
        )
    return path


def local_ca_context() -> ssl.SSLContext:
    """A verifying TLS context that trusts the local CA and nothing else."""
    return ssl.create_default_context(cafile=local_ca_file())


def public_roots_context() -> ssl.SSLContext:
    """A verifying TLS context over the public roots alone, without the local CA.

    httpx's own default with the environment ignored: its bundled public roots,
    which is what a client that was never told about the local CA trusts. The
    environment has to be ignored because the runner's SSL_CERT_FILE names the
    bundle that already holds the local CA.
    """
    return httpx.create_ssl_context(trust_env=False)


@dataclass(frozen=True)
class HttpsAnswer:
    """What an https request got: the status and the start of the body, or why it got none.

    ``refused`` is the transport error when no answer came back (a certificate the
    trust store refused, a connection that failed); ``status`` is then 0.
    """

    url: str
    status: int
    text: str
    refused: str = ""

    @property
    def certificate_refused(self) -> bool:
        return "CERTIFICATE_VERIFY_FAILED" in self.refused

    @property
    def refused_by_front(self) -> bool:
        """Whether the TLS front itself refused the handshake, with no certificate for the name.

        Caddy answers the handshake for a name it holds no certificate for, and may
        not order one, with an internal-error alert. Any other failure (a name that
        does not resolve, a connection refused, a timeout) never reached the front.
        """
        return _FRONT_REFUSAL in self.refused


#: The alert the TLS front's refusal reaches a client as, exactly as a stack run
#: reports it.
_FRONT_REFUSAL = "[SSL: TLSV1_ALERT_INTERNAL_ERROR] tlsv1 alert internal error"


def https_request(
    method: str,
    url: str,
    *,
    trust: ssl.SSLContext | None = None,
    body: bytes | None = None,
    headers: dict[str, str] | None = None,
    timeout_s: float = 10.0,
) -> HttpsAnswer:
    """Send one request over https, trusting ``trust`` (the local CA alone by default).

    No redirect is followed. A transport failure is returned, not raised, so a test
    can tell a certificate refusal from an answer.
    """
    verify = trust if trust is not None else local_ca_context()
    try:
        with httpx.Client(verify=verify, follow_redirects=False, timeout=timeout_s) as client:
            response = client.request(method, url, content=body, headers=headers)
    except httpx.HTTPError as exc:
        return HttpsAnswer(url=url, status=0, text="", refused=repr(exc))
    return HttpsAnswer(url=url, status=response.status_code, text=response.text[:300])


def await_certificate(host: str) -> None:
    """Wait until the TLS front serves ``host`` under a certificate the stack's CA issued.

    Any answer at all means the handshake passed.
    """
    if not _reaches_the_front():
        return
    answer = _read_until_served(f"https://{host}/", _FIRST_CERTIFICATE_DEADLINE_S)
    if answer.refused:
        raise TimeoutError(f"{host} got no certificate from the TLS front: {answer.refused}")


def _read_until_served(url: str, within_s: float) -> HttpsAnswer:
    """Read ``url`` until it is answered or ``within_s`` has passed; return the last attempt.

    Each attempt's timeout is the time left, and at least 0.1 s.
    """
    deadline = time.monotonic() + within_s
    last: list[HttpsAnswer] = []

    def served() -> HttpsAnswer | None:
        last[:] = [https_request("GET", url, timeout_s=max(deadline - time.monotonic(), 0.1))]
        return None if last[0].refused else last[0]

    try:
        return poll_until(served, within_s, failure=lambda: url, interval_s=1.0)
    except TimeoutError:
        return last[0]


#: How many ACME orders the TLS front places in one window, and the window. They
#: are the limits of certmagic v0.25.6: ``RateLimitEvents = 10`` and
#: ``RateLimitEventsWindow = 10 * time.Second`` in its acmeclient.go.
ORDERS_PER_WINDOW = 10
ORDER_WINDOW_S = 10.0

#: How many windows of orders a test queues when a fresh name must wait longer
#: than one Exchange read; each test measures the wait with a probe.
WINDOWS_PAST_A_READ = 3

#: How long one queued name holds its connection open: long enough for its
#: certificate to arrive behind every window queued ahead of it, so
#: ``queued_orders`` can check that each name got one.
_QUEUED_ORDER_HOLD_S = 90.0

#: How long an order the front places can stay queued: certmagic v0.25.6,
#: handshake.go, ``context.WithTimeout(ctx, 180*time.Second)``.
_FRONT_ORDER_TIMEOUT_S = 180.0

#: A zone the TLS front issues certificates in whatever the name, and in which no
#: party registers a name: the stack's DNS sidecar answers it with the front's
#: address (docker-compose.e2e.yml). The front issues a name in the identity
#: service's agent zone only to an agent the service registered, so the order
#: queues below are built, probed and drained with fresh names in this zone.
QUEUE_ZONE = "kerameikos-agents.co.uk"


def agent_zone(agent: str) -> str:
    """The zone ``agent``'s address is a name in: its address without the first label."""
    return agent.split(".", 1)[1]


def fresh_name(prefix: str, zone: str) -> str:
    """A name under ``zone`` nobody has used yet."""
    return f"{prefix}-{secrets.token_hex(6)}.{zone}"


def _hold_fresh_name(pool: ThreadPoolExecutor, zone: str) -> Future[HttpsAnswer]:
    """Start a handshake for a fresh queued name, held open as long as a queue can need."""
    url = f"https://{fresh_name('queued', zone)}/"
    return pool.submit(https_request, "GET", url, timeout_s=_QUEUED_ORDER_HOLD_S)


class OrderQueue:
    """Orders queued at the TLS front, and a way to ask whether they hold a fresh name back.

    Probes run on a pool of their own, so a probe starts at once however many
    queued handshakes are open.
    """

    def __init__(self) -> None:
        self._probes = ThreadPoolExecutor(max_workers=4)

    def probe_fresh_name(self, within_s: float) -> Future[HttpsAnswer]:
        """Start reading a name nobody has used yet, for at most ``within_s``; resolve to how it ended.

        A handshake the front closes is tried again until a read is answered or the
        time is up. An answer that is still ``refused`` at the end shows that a fresh
        name went unserved for ``within_s`` at this moment.
        """
        url = f"https://{fresh_name('probe', QUEUE_ZONE)}/"
        return self._probes.submit(_read_until_served, url, within_s)

    def close(self) -> None:
        """Wait for every probe started to end."""
        self._probes.shutdown(wait=True)


@contextmanager
def fresh_name_handshakes(
    zone: str,
    count: int,
    entered_when: Callable[[list[Future[HttpsAnswer]]], bool] | None = None,
) -> Iterator[list[Future[HttpsAnswer]]]:
    """Send one https request to each of ``count`` fresh names under ``zone``, all at once.

    Each request may hold its connection open for ``_QUEUED_ORDER_HOLD_S``. The
    block is entered once ``entered_when`` holds for the requests' futures, by
    default once ``ORDERS_PER_WINDOW`` of them have ended, answered or refused, and
    gets the futures. On exit every request is waited for, so each future then
    holds its answer and no request outlives the test.
    """
    if entered_when is None:
        entered_when = _a_window_ended
    pool = ThreadPoolExecutor(max_workers=count)
    answers = [_hold_fresh_name(pool, zone) for _ in range(count)]
    try:
        poll_until(
            lambda: entered_when(answers),
            _FIRST_CERTIFICATE_DEADLINE_S,
            failure=lambda: f"{count} fresh names under {zone} never reached the block's entry",
            interval_s=0.2,
        )
        yield answers
    finally:
        pool.shutdown(wait=True)


def _a_window_ended(answers: list[Future[HttpsAnswer]]) -> bool:
    """Whether ``ORDERS_PER_WINDOW`` of ``answers`` have ended."""
    return sum(answer.done() for answer in answers) >= ORDERS_PER_WINDOW


@contextmanager
def queued_orders(windows: int) -> Iterator[OrderQueue]:
    """Queue ``windows`` windows' worth of orders at the TLS front, for fresh names in ``QUEUE_ZONE``.

    Whether the queue holds a fresh name back long enough is not inferred from
    timing: the caller measures it, with ``OrderQueue.probe_fresh_name`` at the
    moment it matters. The block is entered once the first name has answered under a
    certificate, which shows the handshakes reach the front. A handshake the
    front refuses fails the test. On exit every handshake is waited for, so no
    request outlives the test, and each must have got its certificate. Whether
    the block passed or failed, the exit then waits until a fresh name is served
    (``_await_drained``).
    """
    queue = OrderQueue()
    try:
        with fresh_name_handshakes(
            QUEUE_ZONE, windows * ORDERS_PER_WINDOW, lambda answers: _certified(answers) >= 1
        ) as answers:
            yield queue
    finally:
        queue.close()
        _await_drained()
    _certified(answers)


#: How often the saturating feeder starts a fresh name's handshake: twice
#: ``ORDERS_PER_WINDOW`` per window.
_FEED_INTERVAL_S = ORDER_WINDOW_S / (2 * ORDERS_PER_WINDOW)

#: Enough workers for every handshake the feeder can have open at once: one per
#: interval for as long as a handshake is held.
_FEED_WORKERS = int(_QUEUED_ORDER_HOLD_S / _FEED_INTERVAL_S) + 16


@contextmanager
def saturated_orders() -> Iterator[OrderQueue]:
    """Keep the TLS front's order queue growing, with fresh names in ``QUEUE_ZONE``, while the block runs.

    How long a fresh name waits at a given moment is the caller's to measure,
    with ``OrderQueue.probe_fresh_name``. The feeder's own handshakes are load,
    not results: none is checked.

    On exit, whether the block passed or failed, the feeder stops, every
    handshake it started is waited for, and then a fresh name is read until it
    is served (``_await_drained``).
    """
    pool = ThreadPoolExecutor(max_workers=_FEED_WORKERS)
    stop = threading.Event()

    def feed() -> None:
        while not stop.wait(_FEED_INTERVAL_S):
            _hold_fresh_name(pool, QUEUE_ZONE)

    feeder = threading.Thread(target=feed, daemon=True)
    feeder.start()
    queue = OrderQueue()
    try:
        yield queue
    finally:
        stop.set()
        feeder.join()
        queue.close()
        pool.shutdown(wait=True)
        _await_drained()


def _await_drained() -> None:
    """Wait until the front serves a fresh name in ``QUEUE_ZONE``: the queue ahead of it is gone."""
    url = f"https://{fresh_name('drained', QUEUE_ZONE)}/"
    answer = _read_until_served(url, _FRONT_ORDER_TIMEOUT_S)
    if answer.refused:
        pytest.fail(f"the TLS front's order queue did not drain: {url}: {answer.refused}")


def _certified(answers: list[Future[HttpsAnswer]]) -> int:
    """How many of ``answers`` have come back under a certificate; fail on a refused one."""
    done = [answer.result() for answer in answers if answer.done()]
    for answer in done:
        if answer.refused:
            pytest.fail(f"{answer.url} got no certificate from the TLS front: {answer.refused}")
    return len(done)


def smtp_greeting(host: str, port: int, *, tls: bool, timeout_s: float = 5.0) -> str | None:
    """The first line an SMTP server sends, or None when it sends none in ``timeout_s``.

    With ``tls`` the connection starts with a TLS handshake verified against the
    stack's CA alone, for ``host``. Without it the connection stays plain, and a
    server that requires TLS waits for a handshake that never comes, so no line
    arrives. A handshake the stack's CA does not verify raises.
    """
    with socket.create_connection((host, port), timeout=timeout_s) as raw:
        try:
            # A handshake that stalls is a server that sends no line, as a plain
            # read that stalls is; one the stack's CA does not verify still raises.
            conn: socket.socket = (
                local_ca_context().wrap_socket(raw, server_hostname=host) if tls else raw
            )
            line = conn.makefile("rb").readline()
        except (TimeoutError, ConnectionError):
            return None
        return line.decode("ascii", errors="replace").strip() or None
