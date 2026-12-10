"""The other half of the planted import cycle in this package."""

from . import first

SECOND = 2


def total() -> int:
    return SECOND + first.FIRST
