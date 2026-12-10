"""Directives the tools are configured to treat as inert, each on a violation
the gate requires to keep firing.

ruff runs with --ignore-noqa and complexipy with no-ignore, so none of these
comments switches its rule off. If either setting is removed, a violation stops
firing and the gate fails. Nothing imports this module.
"""

# ruff: noqa: PLR0911


def line_noqa(a0, a1, a2, a3, a4, a5, a6):  # noqa: PLR0913
    """Seven arguments under a line noqa."""
    return a0


def file_noqa(n):
    """Seven return statements under the file-level noqa above."""
    if n == 0:
        return 0
    if n == 1:
        return 1
    if n == 2:
        return 2
    if n == 3:
        return 3
    if n == 4:
        return 4
    if n == 5:
        return 5
    return n


# ruff: disable[PLR0915]
def range_disable():
    """Fifty-one statements inside a ruff disable range."""
    n = 0
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    n += 1
    return n


# ruff: enable[PLR0915]


def complexipy_ignore(a, b):  # complexipy: ignore
    """Cognitive complexity over the limit under a 'complexipy: ignore' comment."""
    for x in a:
        if x:
            for y in b:
                if y:
                    while x:
                        if y > 1:
                            return 1
    if a:
        return 2
    return 0


def noqa_complexipy(a, b):  # noqa: complexipy
    """Cognitive complexity over the limit under a 'noqa: complexipy' comment."""
    for x in a:
        if x:
            for y in b:
                if y:
                    while x:
                        if y > 1:
                            return 1
    if a:
        return 2
    return 0
