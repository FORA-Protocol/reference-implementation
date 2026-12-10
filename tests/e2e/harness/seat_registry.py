"""The Broker's seat registry file, written from the runner.

The Broker re-reads the file named by ``BROKER_SEAT_REGISTRY_FILE`` on every
refresher pass when its modification time changed, and applies each entry
(src/broker/internal/registry/tenant_registry.go). The file is the seat
directory's ``broker/seats.yml``, on the ``seats`` volume the runner, the Broker
and the seat setup program all mount at /seats, so a write here reaches the
running Broker with no restart.

Two writers share the file: the runtime-publish test, through this module, and
the seat setup program, which writes the entry of each seat it sets up
(``harness/seat_setup.py``). So a write here replaces the entries this module's
caller names and keeps every entry for a domain the program owns
(:data:`SEAT_SETUP_DOMAINS`), and it takes the program's lock on
``seats.yml.lock`` for the whole read and write, as the program does.

The file is published by rename, so the Broker never reads a half-written file,
and created readable by everyone, because the Broker runs as another user
(the key library's write_public_file).
"""

from __future__ import annotations

import fcntl
import re
from datetime import datetime
from pathlib import Path
from typing import Any

import yaml

from ._compose import LOG_VISIBILITY_S, LogMatch, await_log_records, settled_log_records
from .exchanges import FOURTH_SEAT_OF_EXCHANGE_A_DOMAIN
from .script_lib import key_library

SEAT_REGISTRY_FILE = Path("/seats/broker/seats.yml")
_LOCK_FILE = SEAT_REGISTRY_FILE.with_name("seats.yml.lock")

#: The domains whose entry the seat setup program writes. A write here keeps them.
SEAT_SETUP_DOMAINS = frozenset({FOURTH_SEAT_OF_EXCHANGE_A_DOMAIN})


def seat_entry(tenant_id: str, domain: str, trust_level: str, endpoint: str = "") -> str:
    """One exchanges[] item, as YAML: id is the tenant id, endpoint https://<domain> by default."""
    return (
        f"  - id: {tenant_id}\n"
        f'    domain: "{domain}"\n'
        f'    endpoint: "{endpoint or f"https://{domain}"}"\n'
        f"    trust_level: {trust_level}\n"
        "    priority: 10\n"
        "    supported_profiles: [fora-news-v1, fora-comp-v1, fora-music-v1]\n"
    )


def registry_entries() -> list[dict[str, Any]]:
    """The entries of the seat registry file as they stand; none when it is absent."""
    if not SEAT_REGISTRY_FILE.exists():
        return []
    return list((yaml.safe_load(SEAT_REGISTRY_FILE.read_text()) or {}).get("exchanges") or [])


def publish_seats(*entries: str) -> None:
    """Replace the seat registry file with ``entries`` and the seat setup program's own."""
    with _LOCK_FILE.open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        kept = [e for e in registry_entries() if e.get("domain") in SEAT_SETUP_DOMAINS]
        tail = yaml.safe_dump(kept, default_flow_style=None, sort_keys=False) if kept else ""
        _replace(
            "exchanges:\n" + "".join(entries) + "".join(f"  {line}\n" for line in tail.splitlines())
        )


def _replace(body: str) -> None:
    key_library.write_public_file(SEAT_REGISTRY_FILE, body)


def broker_records(
    message: str, after: datetime, *, what: str, deadline_s: float = LOG_VISIBILITY_S
) -> list[dict[str, Any]]:
    """The Broker's records named ``message`` written after ``after``, once one is visible.

    Waits up to ``deadline_s`` for the first, as :func:`_compose.await_log_records`
    does; ``what`` names them in a failure.
    """
    found = await_log_records(
        "broker", message, matching=_written_after(after), what=what, deadline_s=deadline_s
    )
    return [record for _, record in found]


def settled_broker_records(message: str, after: datetime) -> list[dict[str, Any]]:
    """The Broker's records named ``message`` written after ``after``, read one interval from now.

    For a check that a line is absent, after awaiting a line the same event writes.
    """
    return [
        record
        for _, record in settled_log_records("broker", message, matching=_written_after(after))
    ]


def _written_after(after: datetime) -> LogMatch:
    def written_after(_line: str, record: dict[str, Any]) -> bool:
        # Go writes nanoseconds; datetime keeps microseconds.
        written = re.sub(r"(\.\d{6})\d+", r"\1", str(record["time"])).replace("Z", "+00:00")
        return datetime.fromisoformat(written) > after

    return written_after
