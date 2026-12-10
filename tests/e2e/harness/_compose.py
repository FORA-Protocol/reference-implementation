"""Compose-derived runtime helpers for the E2E harness.

Resolves project-name-aware values (host ports, volume names) and
materializes named-volume content at fixture time so two compose stacks
brought up under different project names from different cwds (main tree
+ worktree) coexist on a single Docker daemon without compile-time
literal collisions.

Uses the docker-py SDK (``docker``) against the daemon socket rather
than shelling out to the ``docker`` / ``docker compose`` CLI. The SDK
is a hard test-side dependency (tests/e2e/pyproject.toml) and gives
typed exceptions, no argv assembly, and no subprocess overhead.
Compose-CLI semantics we cannot reach via the SDK (project name +
service ports) are reconstructed from container labels: every compose-
managed container carries ``com.docker.compose.project``,
``com.docker.compose.service``, and ``com.docker.compose.project.config_files``
labels, which together pin the project context exactly.
"""

from __future__ import annotations

import json
import os
import re
import secrets
import socket
from collections.abc import Callable, Iterator
from contextlib import contextmanager
from pathlib import Path
from typing import TYPE_CHECKING, Any

import docker
import pytest
import yaml

from .in_network import in_network
from .poll import poll_until_settled, read_after_settling

if TYPE_CHECKING:
    from docker import DockerClient
    from docker.models.containers import Container


def resolve_compose_file() -> Path:
    """Locate docker-compose.e2e.yml.

    Inside the runner container we bind-mount it at FORA_E2E_COMPOSE_FILE.
    From the repo root (host run) it lives three dirs up from this file.

    It lives here, beside the port lookup that reads it, rather than in
    ``conftest``: a module that only needs to ask compose a question should not
    have to import a pytest-convention file to do it. ``register_staging_agent``
    is the case that proves it — not a pytest run at all, and it would otherwise
    pull in pytest and the fixture stack to answer one question about a host.
    """
    env_path = os.environ.get("FORA_E2E_COMPOSE_FILE")
    if env_path:
        return Path(env_path)
    return Path(__file__).resolve().parents[3] / "docker-compose.e2e.yml"


COMPOSE_FILE = resolve_compose_file()

# The tree COMPOSE_FILE sits in. Defined beside it rather than in conftest.py for
# the reason readiness.py states about the poller: conftest.py is the pytest
# plugin file every module in this package already imports, so anything defined
# there cannot be imported BACK by a module conftest itself uses. REPO_ROOT was
# the last value still breaking that rule, and publish_harness.py reading it from
# conftest is what forced conftest to import publish_harness inside a fixture
# body. Defined here, both become ordinary top-level imports.
REPO_ROOT = COMPOSE_FILE.parent

# The script every e2e compose call goes through, and the line in it that names
# the optional overlay it adds when the tree carries one.
_E2E_STACK = REPO_ROOT / "scripts" / "e2e-stack.sh"
_OVERLAY_LINE = re.compile(r'^OPTIONAL_OVERLAY="\$ROOT/([^"]+)"$', re.MULTILINE)


def stack_files() -> list[Path]:
    """The compose files the stack is composed from by default, in compose order.

    The base file, and the optional overlay ``scripts/e2e-stack.sh`` adds when
    the tree carries it; the overlay is read from that script, so the two cannot
    disagree about which file it is, and no harness module has to name it.
    Overlays a caller adds itself, such as CI's build cache, define no service of
    their own and are not read. Without the script (the e2e runner image) the
    base file is all there is.
    """
    files = [COMPOSE_FILE]
    if _E2E_STACK.is_file():
        match = _OVERLAY_LINE.search(_E2E_STACK.read_text())
        assert match, f"{_E2E_STACK.name} names no OPTIONAL_OVERLAY to read the stack by"
        overlay = REPO_ROOT / match.group(1)
        if overlay.is_file():
            files.append(overlay)
    return files


def stack_documents() -> list[tuple[Path, dict[str, Any]]]:
    """Each file of :func:`stack_files`, parsed, beside its path, in compose order."""
    return [(path, yaml.safe_load(path.read_text())) for path in stack_files()]


def stack_overlays() -> list[tuple[Path, dict[str, Any]]]:
    """Each overlay the stack is composed from, parsed, beside its path: every file after the base."""
    return stack_documents()[1:]


# Compose's own project-name normalization (cli/utils.go::NormalizeProjectName):
# lowercase the cwd basename, then drop characters that aren't [a-z0-9_-].
_PROJECT_NAME_FORBIDDEN = re.compile(r"[^a-z0-9_-]")

_LABEL_PROJECT = "com.docker.compose.project"
_LABEL_SERVICE = "com.docker.compose.service"
_LABEL_CONFIG_FILES = "com.docker.compose.project.config_files"


def _client() -> DockerClient:
    """Return a docker-py client bound to the daemon socket."""
    return docker.from_env()


def host_project() -> str:
    """Return the compose project of the stack a host run of this harness drives.

    ``E2E_PROJECT`` when it is set. Otherwise ``<checkout>-e2e``, lowercased,
    with every character outside ``[a-z0-9_-]`` replaced by ``-``: the name
    ``make e2e-up`` gives the stack unless ``COMPOSE_PROJECT`` or
    ``COMPOSE_PROJECT_NAME`` is set. For a stack under any other name, export
    ``E2E_PROJECT``; ``make -s e2e-project`` prints the name make uses.

    Host-side lookups of this harness's own stack pass this to
    :func:`resolve_host_port` rather than discovering the project from
    container labels: several stacks of one checkout can run at once, all of
    them list the same compose file, and discovery can return another of them.
    """
    default = _PROJECT_NAME_FORBIDDEN.sub("-", f"{REPO_ROOT.name.lower()}-e2e")
    return os.environ.get("E2E_PROJECT") or default


def _resolve_project_name(compose_file: Path) -> str:
    """Return the compose project name for ``compose_file``.

    Walks all containers on the daemon, finds one whose
    ``com.docker.compose.project.config_files`` label lists ``compose_file``,
    and returns its ``com.docker.compose.project`` label. Catches
    ``-p <name>`` and ``COMPOSE_PROJECT_NAME`` overrides because the
    label captures whatever project name the stack was actually brought
    up under.

    Falls back to compose's cwd-basename normalization rule when no
    container matches (stack not running yet).

    ``E2E_PROJECT``, when set, names the project outright: several stacks of
    one checkout can run at once (``make test-e2e`` gives each run a project of
    its own), and all of them list the same compose file.
    """
    named = os.environ.get("E2E_PROJECT")
    if named:
        return named
    target = compose_file.resolve()
    for container in _client().containers.list(all=True):
        labels = container.labels or {}
        config_files = labels.get(_LABEL_CONFIG_FILES, "") or ""
        if any(Path(path).resolve() == target for path in config_files.split(",") if path):
            project = labels.get(_LABEL_PROJECT, "")
            if project:
                return project
    return _PROJECT_NAME_FORBIDDEN.sub("", compose_file.parent.name.lower())


def resolve_host_port(
    compose_file: Path, service: str, container_port: int, *, project: str | None
) -> int:
    """Return the host port Docker assigned to ``service:container_port``.

    ``project`` is the compose project to look in. ``None`` discovers it from
    ``compose_file`` (:func:`_resolve_project_name`). Every host-side lookup of
    this harness's own stack passes :func:`host_project` instead, because
    container labels cannot tell apart several stacks of one compose file. The
    keyword has no default, so no call site falls back to discovery unnoticed.

    Looks up the running container by its compose labels (project +
    service), then reads the host binding for ``container_port/tcp``
    from ``container.ports``. Equivalent to ``docker compose port
    <svc> <container_port>`` but goes straight to the daemon API.
    """
    if project is None:
        project = _resolve_project_name(compose_file)
    containers = _client().containers.list(
        filters={
            "label": [f"{_LABEL_PROJECT}={project}", f"{_LABEL_SERVICE}={service}"],
        },
    )
    if not containers:
        msg = (
            f"compose port lookup failed: service={service!r} not running "
            f"in project={project!r} (compose_file={compose_file})"
        )
        raise RuntimeError(msg)
    bindings = (containers[0].ports or {}).get(f"{container_port}/tcp", [])
    if not bindings:
        msg = (
            f"compose port lookup failed: service={service!r} "
            f"port={container_port} not published in {compose_file}"
        )
        raise RuntimeError(msg)
    return int(bindings[0]["HostPort"])


def _runner() -> Container:
    """The runner's own container, found by hostname (Docker sets it to the container id)."""
    return _client().containers.get(socket.gethostname())


def _runner_project() -> str:
    project = (_runner().labels or {}).get(_LABEL_PROJECT)
    if not project:
        msg = "the runner container carries no compose project label"
        raise RuntimeError(msg)
    return project


def _running_service(service: str) -> Container:
    """The one running ``service`` container in the runner's own compose project."""
    project = _runner_project()
    matches = _client().containers.list(
        filters={
            "label": [f"{_LABEL_PROJECT}={project}", f"{_LABEL_SERVICE}={service}"],
            "status": "running",
        },
    )
    if len(matches) != 1:
        msg = f"want exactly one running {service!r} in project={project!r}, found {len(matches)}"
        raise RuntimeError(msg)
    return matches[0]


def running_service_env(service: str) -> dict[str, str]:
    """Return the environment of the one running ``service`` container.

    In-network only: the runner looks only in its own container's compose
    project. Zero or several running matches raise, so a test never reads a stale
    container or one from another stack on the same daemon.
    """
    env = _running_service(service).attrs["Config"]["Env"] or []
    return dict(item.partition("=")[::2] for item in env)


def json_records(text: str) -> list[tuple[str, dict[str, Any]]]:
    """Each line of ``text`` that is a JSON object, beside its decoded record, in order.

    A program's output or a container's log mixes the structured lines with
    others, which are skipped. The raw line comes along for a reader that needs
    more than the decoded record holds.
    """
    records = []
    for line in text.splitlines():
        try:
            record = json.loads(line)
        except ValueError:
            continue
        if isinstance(record, dict):
            records.append((line, record))
    return records


def _service_log(service: str) -> str:
    """Everything the running ``service`` container has written, oldest first."""
    raw: bytes = _running_service(service).logs(stdout=True, stderr=True)
    return raw.decode(errors="replace")


def _service_log_records(service: str, message: str) -> list[tuple[str, dict[str, Any]]]:
    """The structured records named ``message`` that ``service`` has logged so far, oldest first.

    Each comes as the raw line beside the decoded record. A test that counts a key
    reads the raw line: slog appends a repeated attribute rather than replacing it,
    and decoding the line keeps only the last copy.

    Private, because the container's log shows a line some time after the service
    wrote it, so one read of it can miss a line already written. Suites read the
    log through the waiting readers below.
    """
    return [
        (line, record)
        for line, record in json_records(_service_log(service))
        if record.get("msg") == message
    ]


#: How long a service's container log may take to show a line the service wrote.
LOG_VISIBILITY_S = 10.0

#: Which of a message's records a reader wants, given the raw line and the decoded record.
LogMatch = Callable[[str, dict[str, Any]], bool]


def await_log_records(
    service: str,
    message: str,
    *,
    matching: LogMatch,
    what: str,
    deadline_s: float = LOG_VISIBILITY_S,
) -> list[tuple[str, dict[str, Any]]]:
    """Every ``message`` record ``service`` logged that ``matching`` accepts, once one is visible.

    Waits up to ``deadline_s`` for the first match, then reads the log again one
    poll interval later and returns every match on that read, so a second line
    visible within that interval is counted. ``what`` names what the records are
    for in a failure. Each comes as the raw line beside the decoded record.
    """
    return poll_until_settled(
        lambda: _matching_records(service, message, matching),
        deadline_s,
        failure=lambda: f"{service} logged no {message} line for {what}",
    )


def await_one_log_record(
    service: str, message: str, *, matching: LogMatch, what: str
) -> tuple[str, dict[str, Any]]:
    """The one ``message`` record ``service`` logged that ``matching`` accepts.

    As :func:`await_log_records`, and fails unless the later read holds exactly one
    match.
    """
    found = await_log_records(service, message, matching=matching, what=what)
    assert len(found) == 1, (
        f"{service} logged {len(found)} {message} lines for {what}: {[line for line, _ in found]}"
    )
    return found[0]


def settled_log_records(
    service: str, message: str, *, matching: LogMatch
) -> list[tuple[str, dict[str, Any]]]:
    """The ``message`` records of ``service`` that ``matching`` accepts, read one interval on.

    For a check that a line is absent. A line written up to one poll interval ago is
    visible by then, so call it after awaiting a line the same event writes.
    """
    return read_after_settling(lambda: _matching_records(service, message, matching))


def _matching_records(
    service: str, message: str, matching: LogMatch
) -> list[tuple[str, dict[str, Any]]]:
    return [
        (line, record)
        for line, record in _service_log_records(service, message)
        if matching(line, record)
    ]


def _addresses(container: Container) -> list[str]:
    networks = container.attrs["NetworkSettings"]["Networks"] or {}
    return [net["IPAddress"] for net in networks.values() if net.get("IPAddress")]


def runner_addresses() -> list[str]:
    """The IPv4 addresses the runner's own container holds. In-network only."""
    return _addresses(_runner())


def project_addresses() -> dict[str, list[str]]:
    """Every running container of the runner's compose project, by name, with its addresses.

    The runner's own container is included, under its own name.
    """
    project = _runner_project()
    containers = _client().containers.list(
        filters={"label": [f"{_LABEL_PROJECT}={project}"], "status": "running"},
    )
    return {container.name: _addresses(container) for container in containers}


def project_services() -> dict[str, str]:
    """The compose service of every running container of the runner's project. In-network only.

    Keyed by container name and by each address the container holds, so a caller
    seen by either one is named.
    """
    project = _runner_project()
    containers = _client().containers.list(
        filters={"label": [f"{_LABEL_PROJECT}={project}"], "status": "running"},
    )
    services: dict[str, str] = {}
    for container in containers:
        service = (container.labels or {}).get(_LABEL_SERVICE, "")
        for key in (container.name, *_addresses(container)):
            services[key] = service
    return services


def require_docker_socket() -> None:
    """Skip unless this run is the runner, the one place with the Docker socket that
    ``stopped_service``, ``restart_service``, ``exec_in_service`` and
    ``running_service_env`` reach a service's container through."""
    if not in_network():
        pytest.skip(
            "reaching a service's container needs the runner's Docker socket (FORA_E2E_IN_NETWORK=1)"
        )


@contextmanager
def stopped_service(service: str) -> Iterator[None]:
    """``service`` stopped for the length of the block and started again on exit. In-network only.

    For a test that needs a party to be unreachable, such as the Broker whose key
    directory an Exchange must not depend on for a direct request. The container is
    stopped, not removed, so it comes back with its own configuration, volumes and
    network aliases. Starting it is all this does on exit: the caller waits until the
    service answers again, because only the caller knows what "answers" means for it.
    """
    container = _running_service(service)
    container.stop(timeout=10)
    try:
        yield
    finally:
        container.start()


def restart_service(service: str) -> None:
    """Restart the one running ``service`` container in place. In-network only.

    For a test that needs a service's process state gone, such as an edge's cache of
    a key directory, while its configuration, volumes and network aliases stay as
    they were. The container is running again when this returns; the caller waits
    until the service answers, because only the caller knows what "answers" means
    for it.
    """
    _running_service(service).restart(timeout=10)


def exec_in_service(service: str, argv: list[str]) -> tuple[int, str]:
    """Run ``argv`` inside the one running ``service`` container; return its exit code and output.

    For a check that has to originate from another container's address, which a
    request from the runner cannot. In-network only.
    """
    exit_code, output = _running_service(service).exec_run(argv)
    return int(exit_code), output.decode(errors="replace")


_LABEL_WORKING_DIR = "com.docker.compose.project.working_dir"

# The compose variable every static address in COMPOSE_FILE is written with: the
# first three octets of the stack's /24, which scripts/e2e-stack.sh hands compose.
_NET_VARIABLE = "${FORA_E2E_NET}"

# An IPv4 subnet as Docker reports it, e.g. "172.18.0.0/24".
_IPV4_SUBNET = re.compile(r"\d+\.\d+\.\d+\.\d+/\d+")


def _network_prefix(network: str) -> str:
    """The value compose reads as FORA_E2E_NET for a stack on ``network``.

    The first three octets of the network's IPv4 subnet, which scripts/e2e-stack.sh
    always creates as a /24, read the way that script reads them.
    """
    config = _client().networks.get(network).attrs["IPAM"]["Config"] or []
    for entry in config:
        subnet = str(entry.get("Subnet", ""))
        if _IPV4_SUBNET.fullmatch(subnet):
            return subnet.split("/", 1)[0].rsplit(".", 1)[0]
    msg = f"network {network!r} has no IPv4 subnet: {config}"
    raise RuntimeError(msg)


def _service_definition(service: str) -> dict[str, Any]:
    """``service``'s definition in COMPOSE_FILE, with its anchors and merge keys resolved."""
    services = yaml.safe_load(COMPOSE_FILE.read_text()).get("services") or {}
    definition = services.get(service)
    if not isinstance(definition, dict):
        msg = f"no {service!r} service in {COMPOSE_FILE}"
        raise RuntimeError(msg)
    return definition


def _job_mounts(volumes: list[str], working_dir: str, project: str) -> dict[str, dict[str, str]]:
    """Compose's short volume syntax (``source:target[:ro]``) as docker-py's ``volumes``.

    A relative bind mount (``./source``) is resolved against the project's working
    directory, which is where compose resolves it for the services it starts. Any
    other source names a volume of the file, which compose creates as
    ``<project>_<name>``.
    """
    mounts: dict[str, dict[str, str]] = {}
    for volume in volumes:
        source, target, *mode = volume.split(":")
        if source.startswith("./"):
            source = str(Path(working_dir) / source)
        elif "/" in source:
            msg = f"a job's volume must be a relative bind mount or a named volume, got {volume!r}"
            raise RuntimeError(msg)
        else:
            source = f"{project}_{source}"
        mounts[source] = {"bind": target, "mode": mode[0] if mode else "rw"}
    return mounts


def run_job(
    service: str,
    *,
    image_of: str,
    timeout_s: float,
    command: list[str] | None = None,
    environment: dict[str, str] | None = None,
) -> tuple[int, str]:
    """Run the profiled one-off ``service`` once, to completion; return its exit code and output.

    What ``docker compose --profile <p> run --rm [-e NAME=value] <service> [command]``
    does, through the docker socket the runner holds, since the runner carries no
    compose CLI. The container is built from ``service``'s own definition in
    COMPOSE_FILE (its entrypoint, user, environment, DNS, hosts entries and
    volumes) and runs on the network of the running ``image_of`` service. Each
    setting in ``environment`` replaces the definition's setting of that name for
    this run, as ``-e`` does. It runs
    the image the definition names, or, for a definition that only builds one,
    the image ``image_of`` was built from: a job service is never started by
    ``docker compose up``, so its own build may not exist, and ``image_of`` names
    the service whose build it shares.

    The definition is read as YAML, which leaves compose's variables unfilled, and
    a DNS server such as the wildcard sidecar or a hosts entry such as the capture
    proxy's address is written ``${FORA_E2E_NET}.<n>``. So the environment, the
    DNS servers and the hosts entries get that variable filled in from the
    network the job joins, the value compose fills in for the services it starts.

    The container is removed however the run ends, so no job outlives the call or
    holds the network when the stack comes down. In-network only.
    """
    definition = _service_definition(service)
    anchor = _running_service(image_of)
    labels = anchor.labels or {}
    working_dir = labels.get(_LABEL_WORKING_DIR, "")
    if not working_dir:
        msg = f"the running {image_of!r} carries no compose working directory label"
        raise RuntimeError(msg)
    networks = list((anchor.attrs["NetworkSettings"]["Networks"] or {}).keys())
    if len(networks) != 1:
        msg = f"want {image_of!r} on exactly one network, found {networks}"
        raise RuntimeError(msg)
    prefix = _network_prefix(networks[0])

    def filled(values: dict[str, Any]) -> dict[str, str]:
        return {key: str(value).replace(_NET_VARIABLE, prefix) for key, value in values.items()}

    dns = [str(server).replace(_NET_VARIABLE, prefix) for server in definition.get("dns") or []]
    project = labels.get(_LABEL_PROJECT, "e2e")
    container = _client().containers.run(
        definition.get("image") or anchor.image,
        command=command,
        entrypoint=definition.get("entrypoint"),
        user=definition.get("user"),
        environment=filled(definition.get("environment") or {}) | (environment or {}),
        dns=dns or None,
        extra_hosts=filled(definition.get("extra_hosts") or {}) or None,
        volumes=_job_mounts(definition.get("volumes") or [], working_dir, project),
        network=networks[0],
        name=f"{project}-{service}-{secrets.token_hex(4)}",
        detach=True,
    )
    try:
        status = container.wait(timeout=timeout_s)
        output = container.logs(stdout=True, stderr=True).decode(errors="replace")
    finally:
        container.remove(force=True)
    return int(status.get("StatusCode", -1)), output


def tls_front_address() -> str:
    """The TLS front's address on this stack's network (``x-tls-front-address``).

    The address every hosts entry of ``x-through-capture-proxy`` names, so the one
    a seat's hostnames resolve to on this network. In-network only.
    """
    template = yaml.safe_load(COMPOSE_FILE.read_text())["x-tls-front-address"]
    networks = list((_runner().attrs["NetworkSettings"]["Networks"] or {}).keys())
    return str(template).replace(_NET_VARIABLE, _network_prefix(networks[0]))


# ───── The routing tables the compose file writes ─────────────────────────────
# Read by the guards that check a zone reaches its service; one parser of each
# table, so a change to the dnsmasq command or to CAPTURE_ZONES has one reader to
# update.

_DNS_SERVICE = "dns"
_FRONT_SERVICE = "tls-front"
_PROXY_SERVICE = "capture-proxy"


def proxy_zone_routes(services: dict) -> tuple[str, dict[str, str]]:
    """The TLS front's static address and the capture proxy's zone table (CAPTURE_ZONES)."""
    front, proxy = services.get(_FRONT_SERVICE), services.get(_PROXY_SERVICE)
    assert front is not None, f"no {_FRONT_SERVICE!r} service in docker-compose.e2e.yml"
    assert proxy is not None, f"no {_PROXY_SERVICE!r} service in docker-compose.e2e.yml"
    address = (front.get("networks") or {}).get("default", {}).get("ipv4_address")
    assert address, f"the {_FRONT_SERVICE!r} service holds no static address to resolve to"
    table = str((proxy.get("environment") or {}).get("CAPTURE_ZONES", ""))
    routes = dict(item.strip().split("=", 1) for item in table.split(",") if "=" in item)
    return address, routes


def zone_route_problems(services: dict, zone: str, service: str) -> list[str]:
    """What keeps https for names under ``zone`` from reaching ``service``.

    The DNS sidecar must answer ``zone`` with the TLS front's address, and the
    capture proxy behind the front must route ``zone`` to ``service``.
    """
    address, routes = proxy_zone_routes(services)
    answer = dnsmasq_addresses(services).get(zone)
    problems = []
    if answer != address:
        problems.append(
            f"the DNS sidecar answers {zone} with {answer!r}, but the TLS front, which "
            f"serves the zone's https, holds {address!r}"
        )
    if routes.get(zone) != service:
        problems.append(f"the capture proxy routes {zone} to {routes.get(zone)!r}, not {service!r}")
    return problems


def dnsmasq_addresses(services: dict) -> dict[str, str]:
    """The ``--address=/zone/ip`` pairs the DNS sidecar's dnsmasq command answers with."""
    dns = services.get(_DNS_SERVICE)
    assert dns is not None, f"no {_DNS_SERVICE!r} service in docker-compose.e2e.yml"
    command = " ".join(dns.get("command") or [])
    pairs = dict(re.findall(r"--address=/([^/\s]+)/(\S+)", command))
    assert pairs, f"the {_DNS_SERVICE!r} service's command names no --address zone: {command!r}"
    return pairs
