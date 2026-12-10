"""Command line: python3 -m gates [options] TOOL=REPORT ...

Reads each linter's JSON report and fails when a finding is not in the
baseline, a recorded size grew, a recorded finding is gone (shrink the
baseline), a planted violation stopped firing, a Go file is loaded by no lint
pass, a Python file is not in ruff's file list, or oxlint's or biome's file
count differs from git's. With --base it also refuses a baseline that grew since
that revision. A base with no file at the baseline's path holds an empty
baseline, so renaming the file does not switch the check off. The gate runs
from the repository's top level, where every path it reads starts.
Exit 1 is a gate failure. Exit 2 means the run stopped on an error before
it decided: the command line was malformed, the gate ran outside the
repository's top level, a report, a baseline, a list file, a revision or the
tree could not be read or a baseline could not be written, or a report came
from a tool the directive inventory does not list.
"""

from __future__ import annotations

import argparse
import json
import os
import sys
from collections.abc import Callable

from . import ratchet, reports, tree


def _pair(text: str) -> tuple[str, str]:
    left, sep, right = text.partition("=")
    if not sep:
        raise argparse.ArgumentTypeError(f"expected NAME=VALUE, got {text!r}")
    return left, right


def _parse(argv: list[str]) -> argparse.Namespace:
    p = argparse.ArgumentParser(prog="gates", description=__doc__.split("\n", 1)[0])
    add = p.add_argument
    add(
        "reports",
        nargs="*",
        type=_pair,
        metavar="TOOL=REPORT",
        help=f"a report the ratchet reads; tools: {', '.join(reports.READERS)}",
    )
    add(
        "--go-pass",
        action="append",
        default=[],
        type=_pair,
        metavar="TAGS=REPORT",
        help="a golangci-lint report and the build tags of its pass",
    )
    add(
        "--sources",
        action="append",
        default=[],
        type=_pair,
        metavar="TOOL=PATHSPEC",
        help="a pathspec for one tool's files only: its own file count, or the "
        "suppression count of one language (TOOL go-suppressions, python-suppressions, "
        "js-suppressions)",
    )
    add("--baseline", required=True, help="the baseline of the published paths")
    add("--held-back-baseline", help="the baseline of the paths --published does not list")
    add("--published", help="file listing the published paths, one per line")
    add("--write", action="store_true", help="record the findings as the baseline")
    add("--base", default="", help="revision whose baseline this one may not exceed")
    add(
        "--fixture",
        action="append",
        default=[],
        type=_pair,
        metavar="TOOL=PATH",
        help="a planted file every required rule of TOOL must fire in",
    )
    add(
        "--require",
        action="append",
        default=[],
        metavar="TOOL:RULE[:TEXT]",
        help="a rule that must fire in each of its tool's fixtures",
    )
    add(
        "--require-at",
        action="append",
        default=[],
        type=_pair,
        metavar="PATH=TOOL:RULE[:TEXT]",
        help="a rule of any kind that must fire in one planted file",
    )
    add(
        "--generated",
        action="append",
        default=[],
        metavar="PATHSPEC",
        help="generated code, left out of the suppression count",
    )
    add(
        "--suppressions",
        action="append",
        default=[],
        choices=sorted(tree.SUPPRESSIONS),
        help="record a language's inline suppressions per file",
    )
    add("--ruff-files", help="output of ruff check --show-files")
    add("--exclude", action="append", default=[], help="git pathspec no gate reads")
    return p.parse_args(argv)


class _Run:
    """The findings of one invocation, and the checks of what the tools read."""

    def __init__(self, args: argparse.Namespace) -> None:
        self.args = args
        self.found: list[reports.Finding] = []
        self.errors: list[str] = []
        self.owned: set[str] = set()
        for tool, path in [*args.reports, *(("golangci-lint", r) for _, r in args.go_pass)]:
            if tool not in tree.DIRECTIVES:
                raise reports.ReportError(f"{tool} has no entry in the directive inventory")
            report = reports.read(tool, path)
            self.found += report.findings
            self.owned.add(tool)
            if report.files is not None:
                sources = (*report.sources, *(spec for t, spec in args.sources if t == tool))
                self.errors += tree.count_mismatch(report.files, sources, args.exclude, tool)
        if args.go_pass:
            # A file counts as read when any pass's build tags load it.
            loaded = set().union(*(tree.go_loaded(tags) for tags, _ in args.go_pass))
            sets = ", ".join(repr(tags) for tags, _ in args.go_pass)
            self.errors += tree.missing(
                loaded,
                reports.GO_SOURCE,
                args.exclude,
                f"none of the golangci-lint passes ({sets})",
            )
        if args.ruff_files:
            with open(args.ruff_files, encoding="utf-8") as handle:
                loaded = {reports.rel(line.strip()) for line in handle if line.strip()}
            self.errors += tree.missing(loaded, reports.PY_SOURCE, args.exclude, "ruff")
        for language in args.suppressions:
            own = [spec for t, spec in args.sources if t == f"{language}-suppressions"]
            self.found += tree.suppressions(language, [*args.exclude, *args.generated], own)
            self.owned.add(f"{language}-suppressions")
        self._check_planted()

    def _check_planted(self) -> None:
        """Each --require limit fires, with a size, in each fixture of its tool;
        each --require-at rule fires in its one file.

        Only a required rule's findings in the files it is required in leave the
        ratchet.
        """
        fixtures = {(tool, os.path.normpath(path)) for tool, path in self.args.fixture}
        checks = []  # (spec, tool, rule, text, path, sized)
        for spec in self.args.require:
            tool, rule, text = (spec.split(":", 2) + [""])[:3]
            paths = sorted(p for t, p in fixtures if t == tool)
            if not paths:
                self.errors.append(f"{spec} has no --fixture of {tool} to fire in")
            checks += [(spec, tool, rule, text, path, True) for path in paths]
        for path, spec in self.args.require_at:
            tool, rule, text = (spec.split(":", 2) + [""])[:3]
            checks.append((spec, tool, rule, text, os.path.normpath(path), False))
        for spec, tool, rule, text, path, sized in checks:
            fired = [f for f in self.found if _matches(f, tool, rule, path, text)]
            if not fired:
                self.errors.append(f"{spec} no longer fires on its planted violation in {path}")
            elif sized and not any(f.size for f in fired):
                # A limit the ratchet holds has a size; 0 means the reader does not know it.
                self.errors.append(
                    f"{spec} fires in {path} with no size: the reader has no "
                    f"size pattern for {rule}"
                )
        # A --require limit leaves the ratchet in its fixture files; a --require-at
        # rule only for the findings that matched it.
        exempt = {(tool, rule, path) for _, tool, rule, _, path, sized in checks if sized}
        exempt_at = [(t, r, p, text) for _, t, r, text, p, sized in checks if not sized]
        self.found = [
            f
            for f in self.found
            if (f.tool, f.rule, f.path) not in exempt
            and not any(_matches(f, *check) for check in exempt_at)
        ]


def _matches(f: reports.Finding, tool: str, rule: str, path: str, text: str) -> bool:
    """A finding a planted check names: its tool, rule and file, with text in its key."""
    return (f.tool, f.rule, f.path) == (tool, rule, path) and text in ratchet.key(f)


FileText = Callable[[str], str | None]


def _disk(path: str) -> str | None:
    """A file's text in the working tree, or None when there is no such file."""
    if not os.path.exists(path):
        return None
    with open(path, encoding="utf-8") as handle:
        return handle.read()


def _baseline_file(path: str, read: FileText = _disk, prefix: str = "") -> ratchet.Table:
    """One baseline file as read() finds it: empty when there is no such file,
    and a baseline when there is."""
    text = read(path)
    return {} if text is None else reports.baseline(text, f"{prefix}{path}")


def _load_baseline(
    args: argparse.Namespace, read: FileText = _disk, prefix: str = ""
) -> ratchet.Table:
    """The baseline and the held-back baseline as read() finds them, merged."""
    table: ratchet.Table = {}
    for path in filter(None, (args.baseline, args.held_back_baseline)):
        table = ratchet.merge(table, _baseline_file(path, read, prefix))
    return table


def _write(args: argparse.Namespace, head: ratchet.Table, owned: set[str]) -> None:
    published = None
    if args.published:
        with open(args.published, encoding="utf-8") as handle:
            published = {line.strip() for line in handle if line.strip()}
    parts = ratchet.split(head, lambda p: published is None or p in published)
    for path, part in zip((args.baseline, args.held_back_baseline), parts):
        if path is None:
            continue
        old = _baseline_file(path)
        old.update({tool: part.get(tool, {}) for tool in owned})
        with open(path, "w", encoding="utf-8") as handle:
            json.dump(old, handle, indent=1, sort_keys=True)
            handle.write("\n")


def _base_errors(args: argparse.Namespace, head: ratchet.Table, owned: set[str]) -> list[str]:
    commit = tree.resolve(args.base)
    base = _load_baseline(args, lambda path: tree.show(commit, path), f"{args.base}:")
    return ratchet.compare_base(head, base, owned)


def main(argv: list[str]) -> int:
    args = _parse(argv)
    tree.require_top_level()
    run = _Run(args)
    head = ratchet.tabulate(run.found)
    errors = run.errors
    if args.write:
        _write(args, head, run.owned)
    else:
        errors += ratchet.compare(head, _load_baseline(args), run.owned, ratchet.where(run.found))
    if args.base:
        errors += _base_errors(args, _load_baseline(args), run.owned)
    for line in errors:
        print(f"gates: {line}", file=sys.stderr)
    print(
        f"gates: {len(run.found)} findings from {', '.join(sorted(run.owned))}; "
        f"{len(errors)} errors"
    )
    return 1 if errors else 0


if __name__ == "__main__":
    try:
        sys.exit(main(sys.argv[1:]))
    except (reports.ReportError, OSError, ValueError) as exc:
        print(f"gates: {exc}", file=sys.stderr)
        sys.exit(2)
