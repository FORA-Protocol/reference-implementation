"""One half of a planted import cycle: this module and its sibling import each other.
The gate requires pylint's cyclic-import to keep reporting it. Nothing imports
this package from outside."""

from . import second

FIRST = 1


def total() -> int:
    return FIRST + second.SECOND
