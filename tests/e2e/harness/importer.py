"""Running the automatic catalog importer once, and reading what it did.

The importer (``src/exchange/cmd/fora-import``) is a job: production runs it from
a timer, never as a daemon, and each run imports every listing that every active
seat of the deployment has made eligible (ACTIVE, with a sitemap). The stack
defines it as the profiled ``importer`` service, shaped like the production
template's, and :func:`run_import_job` runs that definition once through the
docker socket.

One run covers every eligible listing on every active seat, including the
listings other tests and earlier passes registered, and its exit status is
non-zero when ANY of them did not complete. So a test reads the exit status only
to see a failure its own listing forces. It reads the one structured line the
job logs for its own listing (``importer.listing``, written by
``src/exchange/internal/importer/job.go``), which carries the outcome, the counts
and the reason. One site listed on two seats gets one line for each seat, so the
line is selected by the seat's tenant id and the domain together. That line is
the job's operational record, the same one an operator reads; the listing's
stored outcome has no read surface a test may use.

Runs do not overlap: a run takes the job's advisory lock, and a run that finds it
held logs ``importer.skipped`` and imports nothing, so its test finds no line for
its listing and fails. The suite runs one test at a time on a stack
(``-n 1`` in ``tests/e2e/pyproject.toml``), so no two tests' runs meet.
"""

from __future__ import annotations

from dataclasses import dataclass
from typing import Any

from wire.models import PushResourcesRequest

from ._compose import json_records, run_job

#: The job service in docker-compose.e2e.yml, and the service whose image it runs.
IMPORTER_SERVICE = "importer"
IMPORTER_IMAGE_OF = "exchange"

#: The outcome the job records for a listing whose every page it did not skip was
#: accepted (``repo.ImportOutcomeComplete``).
COMPLETE = "complete"
#: The outcome of a listing a submission of which got no verdict
#: (``repo.ImportOutcomeUnconfirmed``).
UNCONFIRMED = "unconfirmed"

#: The request header every push of the importer carries, and its value
#: (``catalogid.SourceHeader`` and ``catalogid.SourceAutoImport``).
SOURCE_HEADER = "X-Fora-Catalog-Source"
AUTO_IMPORT = "auto-import"


def entries_per_push() -> int:
    """The most entries one PushResourcesRequest carries.

    It is the ``max_items`` the pinned protocol module puts on the request's
    ``entries``, read from the generated model, which carries it as the
    ``max_length`` of one of the field's constraints.
    """
    bounds = [
        bound
        for constraint in PushResourcesRequest.model_fields["entries"].metadata
        if isinstance(bound := getattr(constraint, "max_length", None), int)
    ]
    assert len(bounds) == 1, f"PushResourcesRequest.entries carries {len(bounds)} max lengths"
    return bounds[0]


#: The importer bounds one listing at five minutes (IMPORT_LISTING_TIMEOUT); a
#: run walks every eligible listing of every active seat one after another.
_RUN_TIMEOUT_SEC = 600.0

#: The message of the per-listing line the job logs once it has written the
#: listing's outcome to the listing's row.
RECORDED_LISTING = "importer.listing"
#: The message of the per-listing log line, recorded or not.
_LISTING_LINES = frozenset({RECORDED_LISTING, "importer.listing.unrecorded"})
#: The prefix of every line the job logs about its run.
_RUN_LINE_PREFIX = "importer."


def is_listing_line(record: dict[str, Any]) -> bool:
    """Whether ``record`` is a per-listing line of a run, recorded or not."""
    return record.get("msg") in _LISTING_LINES


@dataclass(frozen=True)
class ListingOutcome:
    """What one run of the importer did for one listing, as its log line records it."""

    domain: str
    publisher: str
    outcome: str
    entries: int
    accepted: int
    refused: int
    unconfirmed: int
    unsent: int
    skipped: int
    reason: str
    #: The level the line was logged at: INFO for a complete listing, WARN otherwise.
    level: str


@dataclass(frozen=True)
class ImportRun:
    """One run of the importer job: its exit code and every JSON line it logged."""

    exit_code: int
    output: str

    def records(self) -> list[dict[str, Any]]:
        """Every line of the output that is a JSON object, in order."""
        return [record for _, record in json_records(self.output)]

    def run_lines(self) -> list[dict[str, Any]]:
        """Every ``importer.*`` line the run logged, in order."""
        return [r for r in self.records() if str(r.get("msg", "")).startswith(_RUN_LINE_PREFIX)]

    def line(self, msg: str) -> dict[str, Any]:
        """The one line the run logged with message ``msg``."""
        found = [r for r in self.records() if r.get("msg") == msg]
        assert len(found) == 1, (
            f"the importer logged {len(found)} {msg} lines (exit {self.exit_code}); "
            f"its output:\n{self.output[-4000:]}"
        )
        return found[0]

    def listing_lines(self) -> list[dict[str, Any]]:
        """The per-listing line of every listing the run imported, recorded or not."""
        return [r for r in self.records() if is_listing_line(r)]

    def assert_failed(self) -> None:
        """Fail unless the run exited non-zero and counted every listing that did not complete.

        Other tests' listings share the run, so the exit status alone could come from
        one of theirs. ``importer.done``'s ``incomplete`` must also equal the number of
        listing lines that are not a recorded ``complete``: a run that leaves one of
        them out of that count fails here, unless it also counts a complete one.
        """
        assert self.exit_code != 0, "the run exited 0 with a listing it did not complete"
        not_complete = [
            line
            for line in self.listing_lines()
            if line.get("msg") != RECORDED_LISTING or line.get("outcome") != COMPLETE
        ]
        done = self.line("importer.done")
        assert done.get("incomplete") == len(not_complete), (
            f"the run counted {done.get('incomplete')} listings incomplete and logged "
            f"{len(not_complete)} that did not complete: {not_complete}"
        )

    def _listing_line(self, tenant_id: str, domain: str) -> tuple[int, dict[str, Any]]:
        """The position among :meth:`listing_lines` and the line of ``domain``'s listing on ``tenant_id``.

        A run that logs no line for that seat and domain fails here with the run's
        output: the listing was not eligible, or the run stopped before it reached it.
        """
        mine = [
            (position, line)
            for position, line in enumerate(self.listing_lines())
            if line.get("tenant_id") == tenant_id and line.get("domain") == domain
        ]
        assert len(mine) == 1, (
            f"the importer logged {len(mine)} listing lines for {domain} on {tenant_id} "
            f"(exit {self.exit_code}); its output:\n{self.output[-4000:]}"
        )
        return mine[0]

    def listing_position(self, tenant_id: str, domain: str) -> int:
        """Where ``domain``'s listing on ``tenant_id`` is among the run's per-listing lines.

        The run logs each listing's line once it has imported it, so a smaller
        position is a listing imported earlier.
        """
        return self._listing_line(tenant_id, domain)[0]

    def listing(self, tenant_id: str, domain: str) -> ListingOutcome:
        """The outcome the run logged for ``domain``'s listing on the seat ``tenant_id``.

        It must be an ``importer.listing`` line, which the job logs only once it has
        written the outcome to the listing's row; ``importer.listing.unrecorded``,
        the line of an outcome it could not write, fails here.
        """
        _, line = self._listing_line(tenant_id, domain)
        assert line.get("msg") == RECORDED_LISTING, (
            f"the run did not record the outcome of {domain} on {tenant_id}: {line}"
        )
        return ListingOutcome(
            domain=domain,
            publisher=str(line.get("publisher", "")),
            outcome=str(line.get("outcome", "")),
            entries=int(line.get("entries", 0)),
            accepted=int(line.get("accepted", 0)),
            refused=int(line.get("refused", 0)),
            unconfirmed=int(line.get("unconfirmed", 0)),
            unsent=int(line.get("unsent", 0)),
            skipped=int(line.get("skipped", 0)),
            reason=str(line.get("reason", "")),
            level=str(line.get("level", "")),
        )


def run_import_job(*, listing_timeout_s: int | None = None) -> ImportRun:
    """Run the importer once, to completion; return its exit code and output.

    ``listing_timeout_s`` sets the run's IMPORT_LISTING_TIMEOUT, the operator's
    bound on one listing's walk and submission, in place of the stack's.
    """
    environment = (
        {"IMPORT_LISTING_TIMEOUT": f"{listing_timeout_s}s"}
        if listing_timeout_s is not None
        else None
    )
    exit_code, output = run_job(
        IMPORTER_SERVICE,
        image_of=IMPORTER_IMAGE_OF,
        timeout_s=_RUN_TIMEOUT_SEC,
        environment=environment,
    )
    return ImportRun(exit_code, output)


def run_import(tenant_id: str, domain: str) -> ListingOutcome:
    """Run the importer once; return the outcome it logged for ``domain``'s listing
    on the seat ``tenant_id``."""
    return run_import_job().listing(tenant_id, domain)
