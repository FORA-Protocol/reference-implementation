"""One planted violation for each Python size and complexity limit, each at the
smallest size the limit refuses. The gate package requires every one of them to
keep firing here, so a limit switched off or excluded for test modules or for
tests/e2e by a path pattern in a tool's config fails the build. Nothing imports this
module, and no test run collects it.
"""


def cyclomatic(n):
    """Cyclomatic complexity 11."""
    if n == 0:
        n += 1
    if n == 1:
        n += 1
    if n == 2:
        n += 1
    if n == 3:
        n += 1
    if n == 4:
        n += 1
    if n == 5:
        n += 1
    if n == 6:
        n += 1
    if n == 7:
        n += 1
    if n == 8:
        n += 1
    if n == 9:
        n += 1
    return n


def branches(n):
    """13 branches."""
    for i in range(n):
        if i == 0:
            n += 1
        if i == 1:
            n += 1
        if i == 2:
            n += 1
        if i == 3:
            n += 1
        if i == 4:
            n += 1
        if i == 5:
            n += 1
        if i == 6:
            n += 1
        if i == 7:
            n += 1
        if i == 8:
            n += 1
        if i == 9:
            n += 1
        if i == 10:
            n += 1
        if i == 11:
            n += 1
    return n


def returns(n):
    """7 return statements."""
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


def statements(n):
    """51 statements."""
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
    n += 1
    return n


def arguments(a0, a1, a2, a3, a4, a5, a6):
    """7 arguments."""
    return a0


def cognitive(n):
    """Cognitive complexity 16."""
    if n > 0 and n < 100:
        n += 1
    if n > 1 and n < 101:
        n += 1
    if n > 2 and n < 102:
        n += 1
    if n > 3 and n < 103:
        n += 1
    if n > 4 and n < 104:
        n += 1
    if n > 5 and n < 105:
        n += 1
    if n > 6 and n < 106:
        n += 1
    if n > 7 and n < 107:
        n += 1
    return n


# The comment lines below pad this file to 501 lines, one more than the Python
# file-length limit allows.
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
#
