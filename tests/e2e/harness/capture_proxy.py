"""What the stack's services sent the Broker and the Exchanges, read from the capture proxy.

ADR-028 D8 H12: every request a service sends the Broker or an Exchange is
captured with its bytes. The ``capture-proxy`` compose service does it, built from
``tests/e2e/capture-proxy/``: the Broker, each Exchange, the identity service, the
console and the runner resolve those parties' names to the proxy, which records
each request and forwards it unchanged to the party the name names. A test reads
here what one party sent another, which no answer shows: the query the Broker
fanned out, the sub-request it relayed, the Register the identity service sent as
the agent.

**Each test reads its own traffic only.** :meth:`CaptureProxy.watch` takes a
scope, a string only the test's own requests carry, and returns the
:class:`Traffic` that carries it from that moment on. The scope is the test's own
agent's host, which every request signed as the agent names in its
Signature-Agent and every query on its behalf names as its requester, or an
X-Request-ID the test chose, which the Broker copies onto every request it sends
for the agent's call. Requests of another test, or sent before the watch began,
are never read.

One check reads past the scope. A call that must send nothing at all cannot be
checked by scope, because a request can carry nothing of the test's.
:meth:`Traffic.caller_sends_nothing` therefore reads every request one service
sends while the call runs. That is the test's own traffic only while no other
test drives the stack, so the check fails at once under more than one
pytest-xdist worker.

**What a test reads.** Each :class:`CapturedRequest` carries the bytes as they
arrived (method, request target, headers, body), the party it was sent to, the
compose service that sent it, and for a FORA RPC the request message decoded from
those bytes by the generated protocol types. A test asks for requests by the
generated model of the message they carry (``ResourceQuery``,
``TransactionRequest``, ``RegisterRequest``), so no RPC path is written here.

**Waiting.** A request is captured before it is forwarded, so it is in the record
by the time its caller hears back. A request sent behind the scenes is waited for
through :meth:`Traffic.await_carrying`, which polls with the harness's one poller.
An assertion that something was NOT sent is made only after the same test has
seen a request of the same scope arrive on the same leg, so an empty answer cannot
mean the proxy was bypassed; ``harness/test_capture_proxy.py`` proves each leg
runs through it.

**Faults.** :meth:`CaptureProxy.dropping` makes one party look unreachable to
one sender for the length of a block: the proxy records and drops the requests
it names, one kind of request to one party carrying one header value, and
forwards everything else. :meth:`CaptureProxy.holding` makes the party slow to
answer one of those requests instead: the proxy keeps the Nth that also carries
a given string, such as one site's domain, and forwards the rest. The importer's
catalog pushes to one seat are the case both exist for: in this stack only the
importer labels its pushes, so no other sender's request is touched.

**Behind the TLS front.** Every request reaches the proxy through the stack's TLS
front, which terminates TLS and names the client's scheme and address. It is
recorded with ``scheme`` naming the scheme the client used, ``caller`` naming
the client, and ``target`` the Host the client named, which carries no port when
the client named none.

In-network only: the proxy publishes no host port, and the services reach it by
names only the compose network resolves.
"""

from __future__ import annotations

import base64
import os
from collections.abc import Callable, Iterator, Sequence
from contextlib import contextmanager
from dataclasses import dataclass
from typing import Any, TypeVar

import httpx
from pydantic import BaseModel

from ._compose import project_services
from .poll import poll_until
from .signature_fields import declared_signatures

M = TypeVar("M", bound=BaseModel)

#: Where a run inside the compose network reads the record.
CONTROL_URL = "http://capture-proxy:9090"
#: The Broker's identity and the name its callers address it by: BROKER_DOMAIN in
#: docker-compose.e2e.yml.
BROKER_DOMAIN = "broker:8082"

#: The protocol package every FORA request message is declared in.
_PACKAGE = "fora.v1"
#: How long a request sent behind the scenes may take to reach the record.
DEFAULT_DEADLINE_S = 30.0
_TIMEOUT_SEC = 10.0


@dataclass(frozen=True)
class CapturedRequest:
    """One request as it reached the proxy, on its way from ``caller`` to ``target``."""

    seq: int
    #: The scheme the client used, as the TLS front reports it.
    scheme: str
    #: The party the request was sent to, as the host:port its caller addressed.
    target: str
    #: The compose service that sent it; "" when the sender's address names none.
    caller: str
    method: str
    #: The request target exactly as sent, query included.
    path: str
    headers: tuple[tuple[str, str], ...]
    body: bytes
    #: The full protocol name of the message the body carries, for a FORA RPC.
    message_type: str
    message: dict[str, Any] | None
    #: Why a body sent to a FORA RPC was not decoded; "" when it was, or is no RPC.
    decode_problem: str
    #: Whether a fault armed through :meth:`CaptureProxy.dropping` dropped the
    #: request instead of forwarding it.
    dropped: bool
    #: Whether a fault armed through :meth:`CaptureProxy.holding` held the request.
    held: bool

    def header_values(self, name: str) -> list[str]:
        """Every value of header ``name``, in arrival order."""
        return [value for key, value in self.headers if key.lower() == name.lower()]

    def header(self, name: str) -> str:
        """The one value of header ``name``; "" when it is absent."""
        values = self.header_values(name)
        assert len(values) <= 1, f"{name} arrived {len(values)} times on request {self.seq}"
        return values[0] if values else ""

    @property
    def keyids(self) -> list[str]:
        """The keyid of every signature the request carries, in label order."""
        declared = declared_signatures(
            self.header_values("signature-input"), where=f"request {self.seq}"
        )
        return [str(signature.params.get("keyid", "")) for signature in declared.values()]

    def carries(self, model: type[BaseModel]) -> bool:
        """Whether the body is a ``model`` message, the request of the RPC it was sent to."""
        return self.message_type == _type_name(model)

    def message_as(self, model: type[M]) -> M:
        """The decoded request message, read through the generated ``model``."""
        assert self.carries(model), (
            f"request {self.seq} to {self.target} carries {self.message_type or 'no message'}, "
            f"not {_type_name(model)}"
        )
        assert self.message is not None, (
            f"request {self.seq} to {self.target}: its {self.message_type} did not decode: "
            f"{self.decode_problem}"
        )
        return model.model_validate(self.message)


@dataclass(frozen=True)
class CaptureProxy:
    """The capture proxy's record, read at ``control_url``."""

    control_url: str

    def watch(self, scope: str) -> Traffic:
        """The requests carrying ``scope`` from now on: the test's own agent host, or its request id."""
        assert scope, "a watch needs a scope only this test's requests carry"
        return Traffic(self, scope, after=self.latest())

    def latest(self) -> int:
        """The sequence number of the latest request recorded, where a window begins."""
        return int(self._get("/latest", {})["latest"])

    def captured(self, scope: str, *, after: int) -> list[CapturedRequest]:
        """The requests carrying ``scope`` that arrived after ``after``; all of them for ""."""
        raw = self.read(scope, after=after)
        if not raw:
            return []
        services = project_services()
        return [_captured(record, services) for record in raw]

    def read(self, scope: str, *, after: int) -> list[dict[str, Any]]:
        """The raw records carrying ``scope`` that arrived after sequence number ``after``.

        An empty ``scope`` reads every record, as the proxy matches "" everywhere.

        Refuses a window whose first records were evicted, so a reader never takes
        a missing record for one that was not sent.
        """
        window = self._get("/captured", {"after": after, "contains": scope})
        assert window["oldest"] <= after + 1, (
            f"the capture proxy no longer holds the records after {after}: its oldest is "
            f"{window['oldest']}"
        )
        return list(window["records"])

    @contextmanager
    def dropping(
        self, model: type[BaseModel], *, target: str, header: str, value: str
    ) -> Iterator[None]:
        """Drop every ``model`` request to ``target`` that carries ``header: value``, for the block.

        The proxy records each such request with ``dropped`` set and closes the
        front's connection without an answer, as it does for a party it cannot
        reach. Every other request is forwarded as usual: one sent elsewhere, of
        another kind, or without that header value. The fault is disarmed however
        the block ends.
        """
        with self._armed(_fault(model, target=target, header=header, value=value)):
            yield

    @contextmanager
    def holding(
        self,
        model: type[BaseModel],
        *,
        target: str,
        header: str,
        value: str,
        contains: str,
        nth: int,
        seconds: int,
    ) -> Iterator[None]:
        """Hold the ``nth`` ``model`` request to ``target`` carrying ``header: value`` and ``contains``.

        The proxy forwards every other such request as usual, and records the
        ``nth`` with ``held`` set and keeps it for ``seconds``. If the client gives
        up first, the proxy closes the front's connection without an answer and the
        request never reaches its party; if the time runs out first, the request is
        forwarded, as to a party that answers late. The count starts when the block
        does, and the fault is disarmed however the block ends.
        """
        fault = _fault(model, target=target, header=header, value=value)
        fault |= {"contains": contains, "hold": {"nth": nth, "seconds": seconds}}
        with self._armed(fault):
            yield

    @contextmanager
    def _armed(self, fault: dict[str, Any]) -> Iterator[None]:
        """Arm ``fault`` on the proxy for the block, and disarm it however the block ends."""
        armed = httpx.post(f"{self.control_url}/faults", json=fault, timeout=_TIMEOUT_SEC)
        assert armed.status_code == httpx.codes.CREATED, (
            f"the capture proxy refused the fault {fault}: {armed.status_code} {armed.text}"
        )
        fault_id = armed.json()["id"]
        try:
            yield
        finally:
            disarmed = httpx.delete(f"{self.control_url}/faults/{fault_id}", timeout=_TIMEOUT_SEC)
            assert disarmed.status_code == httpx.codes.NO_CONTENT, (
                f"the capture proxy did not disarm fault {fault_id}: {disarmed.status_code}"
            )

    def _get(self, path: str, params: dict[str, str | int]) -> dict[str, Any]:
        response = httpx.get(f"{self.control_url}{path}", params=params, timeout=_TIMEOUT_SEC)
        assert response.status_code == httpx.codes.OK, (
            f"the capture proxy answered {path} with {response.status_code}: {response.text}"
        )
        answer: dict[str, Any] = response.json()
        return answer


@dataclass(frozen=True)
class Traffic:
    """The requests carrying one test's ``scope`` that arrived after sequence number ``after``."""

    proxy: CaptureProxy
    scope: str
    after: int

    def requests(self) -> list[CapturedRequest]:
        """Every request in the window so far, in arrival order."""
        return self.proxy.captured(self.scope, after=self.after)

    def paths(self, *, caller: str, target: str) -> list[str]:
        """The request target of each request ``caller`` sent ``target`` so far, in arrival order."""
        return [r.path for r in self.requests() if r.caller == caller and r.target == target]

    def carrying(
        self, model: type[BaseModel], *, target: str | None = None, caller: str | None = None
    ) -> list[CapturedRequest]:
        """The requests so far whose body is a ``model`` message, optionally to ``target`` from ``caller``."""
        return [
            request
            for request in self.requests()
            if request.carries(model)
            and (target is None or request.target == target)
            and (caller is None or request.caller == caller)
        ]

    def await_carrying(
        self,
        model: type[BaseModel],
        *,
        target: str | None = None,
        caller: str | None = None,
        targets: Sequence[str] = (),
        deadline_s: float = DEFAULT_DEADLINE_S,
    ) -> list[CapturedRequest]:
        """Wait until a ``model`` request has arrived, at each of ``targets`` when they are named.

        Returns every matching request in the window at that moment.
        """
        wanted = set(targets) if targets else None
        seen: list[list[CapturedRequest]] = [[]]

        def arrived() -> list[CapturedRequest] | None:
            seen[0] = self.carrying(model, target=target, caller=caller)
            reached = {request.target for request in seen[0]}
            done = bool(seen[0]) and (wanted is None or wanted <= reached)
            return seen[0] if done else None

        return poll_until(
            arrived,
            deadline_s,
            failure=_describe_wait(model, caller, target, wanted, lambda: seen[0]),
        )

    @contextmanager
    def adds_none(self, model: type[BaseModel], *, caller: str, what: str) -> Iterator[None]:
        """Assert that the block sends no further ``model`` request from ``caller``.

        The baseline is awaited first, so a request on this leg is known to reach the
        proxy: a check that nothing was sent, made without one, would also pass with
        the proxy out of the path.
        """
        before = len(self.await_carrying(model, caller=caller))
        yield
        sent = self.carrying(model, caller=caller)
        assert len(sent) == before, f"{what}: it sent {sent[before:]}"

    @contextmanager
    def caller_sends_nothing(self, caller: str, *, what: str) -> Iterator[None]:
        """Assert that ``caller`` sends no request at all through the proxy while the block runs.

        Every request ``caller`` sends in that time counts, whatever it carries and
        whoever it is for, so a request that carries nothing of this scope is seen
        too. That holds only while this test is the only one driving the stack, and
        the check fails at once when pytest-xdist runs more than one worker. A request
        from ``caller`` in this scope is awaited first, so the proxy is known to sit
        in that caller's path.
        """
        workers = int(os.environ.get("PYTEST_XDIST_WORKER_COUNT", "1"))
        assert workers == 1, (
            f"{what}: the check reads every request {caller} sends, which is this test's "
            f"own only while one test runs at a time; pytest-xdist runs {workers} workers"
        )
        poll_until(
            lambda: [request for request in self.requests() if request.caller == caller],
            DEFAULT_DEADLINE_S,
            failure=lambda: f"no request from {caller} carrying {self.scope} reached the proxy",
        )
        start = self.proxy.latest()
        yield
        sent = [r for r in self.proxy.captured("", after=start) if r.caller == caller]
        assert not sent, f"{what}: {caller} sent {[(r.method, r.target, r.path) for r in sent]}"


def _describe_wait(
    model: type[BaseModel],
    caller: str | None,
    target: str | None,
    wanted: set[str] | None,
    seen: Callable[[], list[CapturedRequest]],
) -> Callable[[], str]:
    def failure() -> str:
        where = sorted(wanted) if wanted else (target or "any party")
        return (
            f"no {_type_name(model)} from {caller or 'any service'} to {where} reached the "
            f"capture proxy; it saw {[(r.caller, r.target) for r in seen()]}"
        )

    return failure


def _type_name(model: type[BaseModel]) -> str:
    return f"{_PACKAGE}.{model.__name__}"


def _caller(record: dict[str, Any], services: dict[str, str]) -> str:
    """The compose service that sent ``record``: by the container its address names, else the address."""
    for name in record.get("caller_names") or []:
        container = name.split(".", 1)[0]
        if container in services:
            return services[container]
    return services.get(record["caller_address"], "")


def _fault(model: type[BaseModel], *, target: str, header: str, value: str) -> dict[str, Any]:
    """The fields every fault names: one kind of request to one party, carrying one header value."""
    return {"target": target, "message_type": _type_name(model), "header": header, "value": value}


def _captured(record: dict[str, Any], services: dict[str, str]) -> CapturedRequest:
    return CapturedRequest(
        seq=int(record["seq"]),
        scheme=record.get("scheme", "http"),
        target=record["target"],
        caller=_caller(record, services),
        method=record["method"],
        path=record["path"],
        headers=tuple((name, value) for name, value in record.get("headers") or []),
        body=base64.b64decode(record.get("body") or ""),
        message_type=record.get("message_type", ""),
        message=record.get("message"),
        decode_problem=record.get("decode_problem", ""),
        dropped=bool(record.get("dropped", False)),
        held=bool(record.get("held", False)),
    )
