"""Ingesting the e2e feeds through the production catalog-ingest binary.

Split out of ``seed`` so the seed module stays under the file-length limit.
The dependency is one-directional: ``seed`` calls ``ingest_all_feeds`` and hands
it the publisher table; nothing here imports ``seed``.
"""

from __future__ import annotations

import subprocess
from pathlib import Path
from typing import NamedTuple

from .exchanges import seat_tenant_id
from .ingest_runner import require_ingested, run_ingest


class PublisherRow(NamedTuple):
    """One demo site of ``seed.E2E_PUBLISHERS``."""

    #: The site's domain, the kid of its self-publish key.
    domain: str
    #: The identity of the exchange that sells it.
    exchange: str
    #: Its catalog feed.
    feed: Path
    #: Its self-publish key.
    key: Path


def ingest_publisher(row: PublisherRow, exchange_url: str) -> subprocess.CompletedProcess[str]:
    """Push one publisher's feed to the exchange that sells it, through the
    production fora-ingest binary, and return the finished process.

    What the binary sends is in ``ingest_runner``. The row's key is the
    publisher's SELF-PUBLISH key (kid ==
    domain); the binary's caller_id is that kid, so Gate-1 self-signup resolves
    it from the publisher's edge well-known and Gate-2 passes caller==domain — no
    DB pre-seed. The tenant on the wire is the selling exchange's seat. A feed
    that did not store whole raises (:func:`require_ingested`).

    The push is addressed to the row's exchange (``run_ingest`` says why it
    names one).
    """
    tenant_id = seat_tenant_id(row.exchange)
    proc = run_ingest(
        exchange_url=exchange_url,
        exchange=row.exchange,
        tenant_id=tenant_id,
        key_path=row.key,
        feed=row.feed,
    )
    require_ingested(proc, row.feed, tenant_id)
    return proc


def ingest_all_feeds(
    url_by_exchange: dict[str, str],
    publishers: tuple[PublisherRow, ...],
) -> None:
    """Ingest each e2e feed into the catalog DB of the exchange that sells it.

    ``url_by_exchange`` maps each exchange identity to the URL this run reaches
    it at; the identity itself is who the push is addressed to. The music
    catalog lands in exchange-b's DB and the sfx catalog in exchange-c's DB —
    the catalog isolation the separate-DB topology guarantees.

    The tenant id carried on the wire is the SEAT's, not the publisher's. The
    Exchange resolves its own seat from EXCHANGE_DOMAIN and refuses a push that
    names a different one.
    """
    for row in publishers:
        ingest_publisher(row, url_by_exchange[row.exchange])
