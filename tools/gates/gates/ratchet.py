"""The ratchet: findings against a recorded baseline that may only shrink.

A finding is keyed by tool, rule, path and its message with every free-standing
integer replaced by ``#``. Line numbers are not part of the key, so moving code
does not change it. The value is the size the reader took from the tool (0 for a
rule that measures nothing). A baseline maps each key to the sorted list of its
values: tool -> path -> key -> sizes. A message that names no function gives one
key per file, so its sizes are a per-file list: one function can take another's
place in that file.
"""

from __future__ import annotations

import re
from collections.abc import Callable, Iterable

from .reports import Finding

Table = dict[str, dict[str, dict[str, list[int]]]]
Where = dict[tuple[str, str, str], list[int]]

# An integer not inside a word or a decimal; "14." at a sentence end counts.
_NUMBER = re.compile(r"(?<![\w.])\d+(?!\w|\.\d)")


def key(found: Finding) -> str:
    return f"{found.rule}: {_NUMBER.sub('#', found.message)}"


def tabulate(findings: Iterable[Finding]) -> Table:
    """Group findings into a table.

    A finding repeated by several runs of one tool (the build-tag passes of
    golangci-lint) is counted once: duplicates share rule, path, line and text.
    """
    table: Table = {}
    for found in sorted(set(findings)):
        paths = table.setdefault(found.tool, {})
        paths.setdefault(found.path, {}).setdefault(key(found), []).append(found.size)
    for paths in table.values():
        for keys in paths.values():
            for sizes in keys.values():
                sizes.sort()
    return table


def where(findings: Iterable[Finding]) -> Where:
    """Map tool, path and key to the lines the findings sit on."""
    lines: Where = {}
    for found in findings:
        lines.setdefault((found.tool, found.path, key(found)), []).append(found.line)
    return lines


def _flat(table: Table, tools: Iterable[str], group: Callable[[str], str]) -> Where:
    """tool, path, group(key) -> sorted sizes, over the tools named."""
    flat: Where = {}
    for tool in tools:
        for path, keys in table.get(tool, {}).items():
            for k, sizes in keys.items():
                flat.setdefault((tool, path, group(k)), []).extend(sizes)
    for sizes in flat.values():
        sizes.sort()
    return flat


def _grew(now: list[int], before: list[int]) -> bool:
    """More entries, or the n-th largest size larger, than before."""
    if len(now) > len(before):
        return True
    return any(n > b for n, b in zip(sorted(now, reverse=True), sorted(before, reverse=True)))


def compare(head: Table, baseline: Table, tools: Iterable[str], lines: Where) -> list[str]:
    """One line per key whose sizes differ from the baseline.

    A new or grown key names the lines its findings sit on.
    """
    tools = sorted(tools)
    now_all, base_all = _flat(head, tools, str), _flat(baseline, tools, str)
    errors = []
    for ident in sorted(set(now_all) | set(base_all)):
        now, before = now_all.get(ident, []), base_all.get(ident, [])
        if now == before:
            continue
        tool, path, k = ident
        if _grew(now, before):
            at = ",".join(str(n) for n in sorted(set(lines.get(ident, []))))
            errors.append(f"new or grown: {tool} {path}:{at}: {k} sizes {now}, baseline {before}")
        else:
            errors.append(
                f"fixed, shrink the baseline: {tool} {path}: {k} sizes {now}, baseline {before}"
            )
    return errors


def compare_base(head: Table, base: Table, tools: Iterable[str]) -> list[str]:
    """Refuse a baseline that gained an entry or a size since the base.

    Keys are compared as the local check compares them. Where the message names
    the function, a new function over a limit fails even where another one in
    the same file was reduced; where it does not, the key is a per-file count of
    sizes, and one function can take another's place. A rename, or a tool
    upgrade that rewords its messages, reads as a new key and fails: a renamed
    function has to meet the limits. There is no approval path.
    """
    tools = sorted(tools)
    now_all, base_all = _flat(head, tools, str), _flat(base, tools, str)
    return [
        f"baseline grew since the base: {tool} {path}: {k} sizes {now}, "
        f"base {base_all.get((tool, path, k), [])}"
        for (tool, path, k), now in sorted(now_all.items())
        if _grew(now, base_all.get((tool, path, k), []))
    ]


def split(table: Table, keep: Callable[[str], bool]) -> tuple[Table, Table]:
    """Split a table by path: the paths ``keep`` accepts, and the rest."""
    kept: Table = {}
    rest: Table = {}
    for tool, paths in table.items():
        for path, keys in paths.items():
            (kept if keep(path) else rest).setdefault(tool, {})[path] = keys
    return kept, rest


def merge(first: Table, second: Table) -> Table:
    merged: Table = {tool: dict(paths) for tool, paths in first.items()}
    for tool, paths in second.items():
        merged.setdefault(tool, {}).update(paths)
    return merged
