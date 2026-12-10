# flake8: noqa
"""A blanket file-level noqa, which ruff's --ignore-noqa makes inert, over a
function whose cyclomatic complexity the gate requires to keep firing. Nothing
imports this module.
"""


def blanket(n):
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
