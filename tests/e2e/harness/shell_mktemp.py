"""What a shell ``$(...)`` substitution makes, for the key-file guard's shell side.

``chmod_scan_shell`` lexes each substitution with its one shell lexer and replaces
it with the placeholder word ``mktemp_placeholder`` gives. The rules that use the
placeholders are in the docstring of ``test_guards_key_files``.

The mktemp grammar the scanner understands, stated once here. The substitution
holds the one command ``mktemp`` and no shell operator. An option is a short
cluster of ``-d`` (a directory) and ``-q``, which may end in ``-p`` (whose
argument, the directory, is the next word) or ``-t``; or ``--directory``,
``--quiet``, ``--suffix=SUFFIX`` or ``--tmpdir=DIR``. No option holds an
expansion, except the ``DIR`` of ``--tmpdir=``. Any other word holding an
expansion is the directory after ``-p`` or a template ending in ``XXX``.
"""

from __future__ import annotations

import re
import shlex

#: Not a mktemp.
SUBST = "__SUBST__"
#: A mktemp the scanner understands, making a directory or a file.
MKTEMP_D, MKTEMP_F = "__MKTEMP_D__", "__MKTEMP_F__"
#: A mktemp the scanner does not understand: it exempts nothing, but the file
#: it may make is still refused a widening mode once something names it.
MKTEMP_OTHER = "__MKTEMP__"

_SHORT = re.compile(r"-(?=.)[dq]*[pt]?")
_LONG = re.compile(r"--(?:quiet|directory|suffix=.+|tmpdir=.+)")


def _expands(word: str) -> bool:
    return "$" in word or "`" in word


#: The characters shlex reads as shell punctuation, the ones the scanner's lexer
#: splits operators from (``();<>|&``).
_OPERATOR_CHARS = frozenset(shlex.shlex(punctuation_chars=True).punctuation_chars)


def is_operator(token: str) -> bool:
    """Whether a lexed shell token is an operator: one made only of ``_OPERATOR_CHARS``."""
    return bool(token) and set(token) <= _OPERATOR_CHARS


def _option(word: str) -> bool | None:
    """For one option word in the grammar above, whether it asks for a directory;
    None when it is outside the grammar."""
    if word.startswith("--"):
        if _expands(word) and not word.startswith("--tmpdir="):
            return None
        return word == "--directory" if _LONG.fullmatch(word) else None
    if _expands(word) or not _SHORT.fullmatch(word):
        return None
    return "d" in word


def _read(words: list[str]) -> str | None:
    """``MKTEMP_D`` or ``MKTEMP_F`` for mktemp's arguments ``words`` in the grammar
    above, read in one pass; None for anything outside it."""
    directory = after_p = False
    for word in words:
        if after_p:
            after_p = False
        elif word.startswith("-"):
            asks = _option(word)
            if asks is None:
                return None
            directory |= asks
            after_p = not word.startswith("--") and word.endswith("p")
        elif _expands(word) and not word.endswith("XXX"):
            return None
    return MKTEMP_D if directory else MKTEMP_F


def mktemp_placeholder(words: list[str] | None) -> str:
    """The placeholder for a substitution whose lexed words, quotes removed, are
    ``words`` (None when it does not lex)."""
    if not words or words[0] != "mktemp":
        return SUBST
    if any(is_operator(word) for word in words):
        return MKTEMP_OTHER
    return _read(words[1:]) or MKTEMP_OTHER
