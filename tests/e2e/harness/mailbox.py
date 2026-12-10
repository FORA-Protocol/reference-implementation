"""Read the mail a Mailpit in the stack holds.

Both Zitadel instances send through Mailpit (docker-compose.e2e.yml), so a
suite can sign up the way a person does: register, open the email, type the
code. A stack may run more than one Mailpit; :class:`Mailbox` reads the one whose
API base it is given. Mailpit's API is reachable in-network only.

A :class:`Mailbox` builds each message it reads with the reader it is given.
:meth:`Message.from_api` reads the subject and the two bodies. A suite that
checks more of a message reads it into a subclass of :class:`Message` instead.

Polling is bounded, through the harness's one poller: a message that does not
arrive within the wait fails with what did arrive, which is usually the clue.
"""

from __future__ import annotations

import re
from collections.abc import Callable
from dataclasses import dataclass
from typing import Any, Generic, TypeVar

import httpx

from .poll import poll_until

# Zitadel's sign-up and verification emails link to the page that takes the
# code, with the code in the link's query.
_CODE_RE = re.compile(r"[?&]code=([A-Za-z0-9]+)")
WAIT_SECONDS = 60.0
POLL_SECONDS = 0.5


class MailboxError(RuntimeError):
    """A message carried no code. A message that never arrives fails the poller's wait."""


@dataclass(frozen=True)
class Message:
    """One stored message, as Mailpit's message API reads it."""

    subject: str
    text: str
    html: str

    @classmethod
    def from_api(cls, body: dict[str, Any]) -> Message:
        return cls(
            subject=body.get("Subject", ""),
            text=body.get("Text", ""),
            html=body.get("HTML", ""),
        )

    def code(self) -> str:
        """The verification code the message's link carries."""
        found = _CODE_RE.search(self.text) or _CODE_RE.search(self.html)
        if not found:
            raise MailboxError(f"no code in the message {self.subject!r}: {self.text[:400]}")
        return found.group(1)


#: The type a :class:`Mailbox` reads each message into.
M = TypeVar("M", bound=Message)


class Mailbox(Generic[M]):
    """The messages Mailpit holds, read through its API at base, each one by read."""

    def __init__(self, base: str, read: Callable[[dict[str, Any]], M]) -> None:
        self._base = base.rstrip("/")
        self._read = read

    def search(self, query: str) -> list[M]:
        """Every message Mailpit's search ``query`` matches, oldest first."""
        with httpx.Client(timeout=10.0) as client:
            # Pairs rather than a dict: "query" is also a FORA request field,
            # and the ver guard reads a dict carrying it as a request body.
            search = (("query", query),)
            found = client.get(f"{self._base}/api/v1/search", params=search)
            found.raise_for_status()
            messages = []
            for summary in reversed(found.json().get("messages") or []):
                full = client.get(f"{self._base}/api/v1/message/{summary['ID']}")
                full.raise_for_status()
                messages.append(self._read(full.json()))
            return messages

    def messages(self, recipient: str) -> list[M]:
        """Every message to recipient, oldest first."""
        return self.search(f'to:"{recipient}"')

    def wait_for(self, recipient: str, subject: str, *, wait: float = WAIT_SECONDS) -> M:
        """The first message to recipient whose subject is exactly subject."""
        arrived: list[M] = []

        def found() -> M | None:
            arrived[:] = self.messages(recipient)
            return next((m for m in arrived if m.subject == subject), None)

        return poll_until(
            found,
            wait,
            failure=lambda: (
                f"no message {subject!r} to {recipient} within {wait:.0f}s; "
                f"arrived: {[m.subject for m in arrived]}"
            ),
            interval_s=POLL_SECONDS,
        )
