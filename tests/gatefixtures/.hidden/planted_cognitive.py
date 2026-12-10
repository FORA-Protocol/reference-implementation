"""One planted violation of the Python cognitive complexity limit, in a
dot-directory. complexipy's own directory walk skips dot-directories, so the
gate fails here unless complexipy reads the files the Makefile names. Nothing
imports this module.
"""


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
