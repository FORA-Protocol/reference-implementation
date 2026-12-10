"""What no linter reports: inline suppressions, the files a lint pass loads,
and the revision the base check reads.

The expected files come from ``git ls-files``: the files git tracks or would
add, as they are on disk. What a tool loaded comes from ``go list`` for Go, from
ruff's own file list, and from oxlint's and biome's own file counts.
"""

from __future__ import annotations

import os
import re
import subprocess
from pathlib import Path

from .reports import GO_SOURCE, JS_SOURCE, PY_SOURCE, Finding, ReportError

# Every tool whose report the gate reads, and every other third-party linter or
# scanner make quality runs that honours an inline directive, with each
# directive at the tool's pinned version. The repository's own guard scripts
# keep their allow comments as part of each guard.
# An entry is one of three kinds: (languages, pattern), counted per file because
# no setting of the tool switches the directive off; "inert: <setting>", the
# setting that does; or "reported: <rule>", a rule that reports each use as a
# finding the gate ratchets. A tool that honours none has an empty entry. The
# gate refuses a report from a tool with no entry, so a tool cannot join the
# gate without its directives. Each pattern is the directive as the tool matches
# it; text that only mentions the directive also counts, which fails closed. A
# pattern's "rules" group captures the rules a directive names, which are part
# of the count's key, so a directive cannot be widened to other rules unseen.
Counted = tuple[tuple[str, ...], str]
_SOURCES = {"go": GO_SOURCE, "python": PY_SOURCE, "js": JS_SOURCE}
GO, PY, JS, ALL = ("go",), ("python",), ("js",), tuple(_SOURCES)
DIRECTIVES: dict[str, dict[str, Counted | str]] = {
    "golangci-lint": {
        # The list of linters runs from the colon to the next "//" and is split
        # on commas, as golangci-lint reads it.
        "nolint": (GO, r"//[/ ]*nolint(:(?P<rules>(?:(?!//).)*)| |$)"),
        "revive-disable": (GO, r"revive:(disable|enable)(-line|-next-line)?(:(?P<rules>\S+))?"),
        "lint-ignore": (
            GO,
            r"//\s*lint:(ignore|file-ignore)(\s+(?P<rules>\S+))?",
        ),  # unused, nilerr
        "gocognit-ignore": (GO, r"//gocognit:ignore"),
        # golangci-lint does not lint a file with this header. The Makefile passes
        # sqlc's output directories as --generated, so the count covers the
        # header only where it would hide hand-written code.
        "generated": (GO, r"^// Code generated .* DO NOT EDIT\.$"),
        "nosec": "inert: gosec's config.global.nosec (#nosec and //gosec:disable)",
        "permit": "inert: golangci-lint's forbidigo sets IgnorePermitDirectives",
    },
    "ruff": {
        "noqa": "inert: --ignore-noqa (every noqa form, file-level and ranges too)",
        "nested-config": "inert: --config ruff.toml",
        "fmt-off": (PY, r"#\s*(fmt:\s*(off|skip)|yapf:\s*disable)"),  # ruff format
    },
    "pylint": {
        # disable, enable, disable-next, disable-msg, enable-msg, disable-all, skip-file
        "pylint-pragma": (PY, r"#.*\bpylint:(\s*(?P<rules>[\w-]+(=[\w-]+(\s*,\s*[\w-]+)*)?))?"),
        "nested-config": "inert: --rcfile=pylintrc",
    },
    "complexipy": {"ignore": "inert: no-ignore in complexipy.toml"},
    "mypy": {
        "type-ignore": (PY, r"#\s*type:\s*ignore(\[(?P<rules>[^\]]*)\])?"),
        "mypy-inline": (PY, r"^#\s*mypy:"),  # per-file options
        "no-type-check": (PY, r"no_type_check"),  # the decorator
    },
    "vulture": {
        # vulture's own NOQA_REGEXP (vulture/noqa.py, at the version
        # tests/e2e/uv.lock pins), with its IGNORECASE inline: one whitespace
        # character at most after the colon, or the directive names no rule. It is
        # written in two strings, so this line does not hold the directive itself.
        # A gate test runs real vulture on the same lines and requires agreement.
        "noqa": (PY, r"(?i)#" r" noqa(?::\s?(?P<rules>([A-Z]+[0-9]+(?:[,\s]+)?)+))?")
    },
    "oxlint": {
        "oxlint-disable": (
            JS,
            r"(oxlint|eslint)-disable(-next-line|-line)?(\s+(?P<rules>[\w@/-]+(\s*,\s*[\w@/-]+)*))?",
        ),
        "nested-config": "inert: --disable-nested-config",
    },
    "biome": {
        "biome-ignore": (JS, r"(biome|rome)-ignore(-all|-start|-end)?(\s+(?P<rules>[^:]+))?")
    },
    # Each one is a finding of oxlint's typescript/ban-ts-comment, which the
    # gate ratchets; tests/gatefixtures/ts_comment.ts keeps the rule firing.
    "tsc": {"ts-directive": "reported: oxlint's typescript/ban-ts-comment"},
    "jscpd": {"jscpd-ignore": (ALL, r"jscpd:ignore-start")},
    "gitleaks": {"allow": "inert: --ignore-gitleaks-allow"},
}
SUPPRESSIONS: dict[str, dict[str, str]] = {
    language: {
        name: entry[1]
        for directives in DIRECTIVES.values()
        for name, entry in directives.items()
        if not isinstance(entry, str) and language in entry[0]
    }
    for language in ALL
}


def _run(cmd: list[str], ok: tuple[int, ...] = (0,)) -> str:
    done = subprocess.run(cmd, capture_output=True, text=True, check=False)
    if done.returncode not in ok:
        raise ReportError(f"{' '.join(cmd)}: {done.stderr.strip()}")
    return done.stdout


def tracked(patterns: tuple[str, ...], exclude: list[str]) -> set[str]:
    """The files the tools walk: tracked or not ignored, and present on disk."""
    specs = ["--", *patterns, *(f":(exclude){e}" for e in exclude)]
    out = _run(["git", "ls-files", "-z", "--cached", "--others", "--exclude-standard", *specs])
    return {path for path in out.split("\0") if path and os.path.isfile(path)}


def resolve(rev: str) -> str:
    """The commit a revision names; an unknown or unfetched one fails."""
    try:
        return _run(["git", "rev-parse", "--verify", "--quiet", f"{rev}^{{commit}}"]).strip()
    except ReportError:
        raise ReportError(f"--base {rev} names no commit here: fetch it first") from None


def _holds(commit: str, path: str) -> bool:
    """Whether a resolved commit has a file or directory at path. A tree git
    cannot read is an error, never an absent path."""
    return bool(_run(["git", "ls-tree", "--name-only", commit, "--", path]).strip())


def show(commit: str, path: str) -> str | None:
    """A file's text at a resolved commit, or None when the commit has no such file."""
    return _run(["git", "show", f"{commit}:{path}"]) if _holds(commit, path) else None


def require_top_level() -> None:
    """Every path the gate reads starts at the repository's top level, so a run
    from any other directory is refused."""
    top = Path(_run(["git", "rev-parse", "--show-toplevel"]).strip()).resolve()
    if top != Path.cwd().resolve():
        raise ReportError(f"run the gate from the repository's top level, {top}")


def suppressions(
    language: str, exclude: list[str], sources: list[str] | None = None
) -> list[Finding]:
    """Per file, the count of lines holding each directive of one language, apart
    for each list of rules the directive names.

    The files are tracked(), the list every other check reads, with any
    pathspecs given for this language's count alone.
    """
    patterns = {name: re.compile(p) for name, p in SUPPRESSIONS[language].items()}
    tool = f"{language}-suppressions"
    found = []
    for path in sorted(tracked((*_SOURCES[language], *(sources or [])), exclude)):
        with open(path, encoding="utf-8", errors="replace") as handle:
            lines = handle.read().splitlines()
        for name, pattern in patterns.items():
            counts: dict[str, int] = {}
            for match in filter(None, map(pattern.search, lines)):
                raw = re.sub(r"\s*,\s*", ",", match.groupdict().get("rules") or "")
                rules = " ".join(raw.split())
                counts[rules] = counts.get(rules, 0) + 1
            for rules, count in sorted(counts.items()):
                message = f"{count} inline suppressions" + (f" for {rules}" if rules else "")
                found.append(Finding(tool, name, path, 0, message, count))
    return found


def go_loaded(tags: str) -> set[str]:
    """The Go files a lint pass with these build tags loads, as go list reports them."""
    fields = ("GoFiles", "CgoFiles", "TestGoFiles", "XTestGoFiles")
    template = "".join(f"{{{{range .{f}}}}}{{{{$.Dir}}}}/{{{{.}}}}\n{{{{end}}}}" for f in fields)
    out = _run(["go", "list", "-e", "-tags", tags, "-f", template, "./..."])
    return {os.path.relpath(line) for line in out.splitlines() if line}


def missing(
    loaded: set[str], patterns: tuple[str, ...], exclude: list[str], tool: str
) -> list[str]:
    return [f"{tool} did not read {p}" for p in sorted(tracked(patterns, exclude) - loaded)]


def count_mismatch(
    count: int, patterns: tuple[str, ...], exclude: list[str], tool: str
) -> list[str]:
    expected = len(tracked(patterns, exclude))
    return [] if count == expected else [f"{tool} read {count} files, git lists {expected}"]
