"""The harness's one poller: ``poll_until(predicate, deadline_s)`` (ADR-028 D8 H6).

A wait for something to happen is a question asked again until it is answered
or the deadline passes. Written out by hand, each wait repeats the same loop with
its own deadline arithmetic and its own pause between attempts, and each copy can
get it wrong on its own: a pause after the last attempt, a deadline read from the
wall clock, a loop that never asks one final time.

One wait is not a poll: :func:`read_after_settling` pauses for a fixed time and
reads once. It is for a check that something is absent from a source that shows
entries late, such as a container's log. An absence gives no answer to wait for,
so no predicate can end that wait early; the pause bounds how late an entry can
be and still be seen. :func:`poll_until_settled` ends with the same pause.

The scoped harness ruff configuration (``tests/e2e/ruff-harness.toml``) refuses
``time.sleep`` and ``asyncio.sleep`` in every test module, so a test that has to
wait calls this.
"""

from __future__ import annotations

import time
from collections.abc import Callable, Sequence
from typing import TypeVar

T = TypeVar("T")

#: The pause between two attempts when the caller names none.
DEFAULT_INTERVAL_S = 1.0


def poll_until(
    predicate: Callable[[], T | None],
    deadline_s: float,
    *,
    failure: Callable[[], str],
    interval_s: float = DEFAULT_INTERVAL_S,
) -> T:
    """Call ``predicate`` until it returns a truthy value, and return that value.

    A predicate that answers "not yet" returns None (or another falsy value), so
    the value returned is never None.

    ``deadline_s`` is how long to keep asking, measured on the monotonic clock, so
    a wall-clock step cannot cut a wait short or stretch it. The predicate runs at
    least once, and an exception it raises ends the wait at once: a predicate
    asserts on an answer that is wrong rather than merely not ready yet.

    When the deadline passes, ``TimeoutError`` is raised with the message
    ``failure`` returns. It is a callable so the message can describe the last
    answer the predicate saw, which it records itself.
    """
    deadline = time.monotonic() + deadline_s
    while True:
        answer = predicate()
        if answer:
            return answer
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise TimeoutError(failure())
        time.sleep(min(interval_s, remaining))


def poll_until_settled(
    read: Callable[[], Sequence[T]],
    deadline_s: float,
    *,
    failure: Callable[[], str],
    settle_s: float = DEFAULT_INTERVAL_S,
) -> list[T]:
    """Wait until ``read`` answers an entry, then return what it answers ``settle_s`` later.

    For a source that shows an entry some time after it was written, such as a
    container's log. The first of two entries written together can be visible
    before the second, so a count taken from the read that first shows an entry
    can miss the second. The count is taken from the later read instead. An entry
    that becomes visible more than ``settle_s`` after the first is still missed.

    ``deadline_s`` and ``failure`` bound the wait for the first entry, as in
    :func:`poll_until`.
    """
    poll_until(read, deadline_s, failure=failure)
    return read_after_settling(read, settle_s=settle_s)


def read_after_settling(
    read: Callable[[], Sequence[T]], *, settle_s: float = DEFAULT_INTERVAL_S
) -> list[T]:
    """Return what ``read`` answers ``settle_s`` from now.

    For a check that an entry is absent from a source that shows entries late: an
    entry written up to ``settle_s`` ago is visible by then. It says nothing about
    an entry written later.
    """
    time.sleep(settle_s)
    return list(read())
