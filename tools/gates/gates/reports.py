"""Readers for the JSON reports the linters write.

A reader turns one report into findings. It never runs the tool, lists the
tool's files or reads source: the tool already did that. Each finding carries
the rule as the tool names it and, for a size or complexity rule, the measured
size: from a field of the report where the tool writes one, otherwise from the
one place in the message that states it. A size rule whose message no longer
states the size fails the read rather than recording 0.
"""

from __future__ import annotations

import json
import os
import re
from collections.abc import Callable
from typing import Any, NamedTuple


class Finding(NamedTuple):
    tool: str
    rule: str
    path: str
    line: int
    message: str
    size: int


GO_SOURCE = ("*.go",)
PY_SOURCE = ("*.py",)
JS_SOURCE = ("*.ts", "*.tsx", "*.mts", "*.cts", "*.js", "*.jsx", "*.mjs", "*.cjs")


class Report(NamedTuple):
    findings: list[Finding]
    files: int | None = None  # how many files the tool says it read, where it says so
    sources: tuple[str, ...] = ()  # the tracked files that count should equal


class ReportError(Exception):
    """A report is missing, malformed or incomplete."""


# Where each size rule's message states the measured size.
_SIZES = {
    ("golangci-lint", "cyclop"): r"complexity for function \S+ is (\d+),",
    ("golangci-lint", "gocognit"): r"^cognitive complexity (\d+) of",
    ("golangci-lint", "funlen/lines"): r"is too long \((\d+) >",
    ("golangci-lint", "funlen/statements"): r"too many statements \((\d+) >",
    ("golangci-lint", "lll"): r"^The line is (\d+) characters",
    ("golangci-lint", "nestif"): r"\(complexity: (\d+)\)$",
    ("golangci-lint", "revive/argument-limit"): r"but got (\d+)$",
    ("golangci-lint", "revive/file-length-limit"): r"file length is (\d+) lines",
    # A lower maintainability index is worse, so its negation is the size.
    ("golangci-lint", "maintidx"): r"Maintainability Index: (\d+)",
    ("oxlint", "eslint(complexity)"): r"has a complexity of (\d+)\.",
    ("oxlint", "eslint(max-params)"): r"too many parameters \((\d+)\)",
    ("oxlint", "eslint(max-lines-per-function)"): r"too many lines \((\d+)\)",
    ("oxlint", "eslint(max-lines)"): r"too many lines \((\d+)\)",
    ("biome", "lint/complexity/noExcessiveCognitiveComplexity"): r"complexity of (\d+) detected",
    ("pylint", "too-many-lines"): r"Too many lines in module \((\d+)/\d+\)",
}
_RUFF_SIZE = r"\((\d+) > \d+\)"
_RUFF_SIZED = {"C901", "PLR0911", "PLR0912", "PLR0913", "PLR0915"}


def _size(tool: str, rule: str, message: str) -> int:
    pattern = _RUFF_SIZE if tool == "ruff" and rule in _RUFF_SIZED else _SIZES.get((tool, rule))
    if pattern is None:
        return 0
    match = re.search(pattern, message)
    if match is None:
        raise ReportError(f"{tool} {rule} no longer states its size: {message!r}")
    size = int(match.group(1))
    return -size if rule == "maintidx" else size


def rel(path: str) -> str:
    """A report's path, relative to the repository root the gate runs in."""
    return os.path.relpath(path) if os.path.isabs(path) else os.path.normpath(path)


def finding(tool: str, rule: str, path: str, line: int, message: str) -> Finding:
    size = _size(tool, rule, message)
    if rule == "maintidx":
        # The message also states the Halstead volume, which any edit changes;
        # the key keeps only the function, as the other rules' keys do.
        message = message.split(",", 1)[0]
    return Finding(tool, rule, rel(path), line, message, size)


def _golangci_rule(linter: str, text: str) -> str:
    # revive and funlen each report several limits under one linter name.
    if linter == "revive":
        return f"revive/{text.split(':', 1)[0]}"
    if linter == "funlen":
        return "funlen/statements" if "too many statements" in text else "funlen/lines"
    return linter


def _golangci(doc: dict[str, Any]) -> Report:
    found = []
    for issue in doc["Issues"] or []:
        pos, text = issue["Pos"], issue["Text"]
        rule = _golangci_rule(issue["FromLinter"], text)
        found.append(finding("golangci-lint", rule, pos["Filename"], pos["Line"], text))
    return Report(found)


def _ruff(doc: list[dict[str, Any]]) -> Report:
    # A syntax error carries no rule code.
    return Report(
        [
            finding(
                "ruff",
                d["code"] or "syntax-error",
                d["filename"],
                d["location"]["row"],
                d["message"],
            )
            for d in doc
        ]
    )


def _oxlint(doc: dict[str, Any]) -> Report:
    found = []
    for diag in doc["diagnostics"]:
        line = diag["labels"][0]["span"]["line"] if diag["labels"] else 0
        found.append(finding("oxlint", diag["code"], diag["filename"], line, diag["message"]))
    return Report(found, doc["number_of_files"], JS_SOURCE)


def _biome(doc: dict[str, Any]) -> Report:
    if doc["summary"]["diagnosticsNotPrinted"]:
        raise ReportError("biome left diagnostics out of its report: raise --max-diagnostics")
    found = []
    for diag in doc["diagnostics"]:
        loc = diag["location"]
        # Biome reports a byte offset into the file's text, not a line.
        start = loc["span"][0] if loc.get("span") else 0
        text = (loc.get("sourceCode") or "").encode("utf-8")
        line = text[:start].count(b"\n") + 1
        found.append(
            finding("biome", diag["category"], loc["path"]["file"], line, diag["description"])
        )
    summary = doc["summary"]
    # Every file biome read, JSON included; --sources adds the JSON it is given.
    return Report(found, summary["changed"] + summary["unchanged"], JS_SOURCE)


def _complexipy(doc: list[dict[str, Any]]) -> Report:
    # The --failed JSON report: every function over the limit.
    return Report(
        [
            Finding(
                "complexipy",
                "cognitive-complexity",
                rel(f["path"]),
                f["line_start"],
                f"{f['function_name']} is too complex",
                f["complexity"],
            )
            for f in doc
        ]
    )


def _pylint(doc: dict[str, Any]) -> Report:
    # pylint reports a cycle once for the whole run, on whichever module it was
    # reading when it closed the check, so its path says nothing about the cycle.
    # The message names the cycle's modules; the finding is placed on the tree.
    found = []
    for m in doc["messages"]:
        path = "." if m["symbol"] == "cyclic-import" else m["path"]
        found.append(finding("pylint", m["symbol"], path, m["line"], m["message"]))
    return Report(found)


READERS: dict[str, Callable[[Any], Report]] = {
    "golangci-lint": _golangci,
    "ruff": _ruff,
    "oxlint": _oxlint,
    "biome": _biome,
    "complexipy": _complexipy,
    "pylint": _pylint,
}


def load(path: str) -> Any:
    try:
        with open(path, encoding="utf-8") as handle:
            return json.load(handle)
    except (OSError, ValueError) as exc:
        raise ReportError(f"{path}: {exc}") from exc


def baseline(text: str, where: str) -> dict[str, dict[str, dict[str, list[int]]]]:
    """A baseline's JSON: tool -> path -> key -> list of integer sizes."""
    try:
        doc = json.loads(text)
    except ValueError as exc:
        raise ReportError(f"{where}: {exc}") from exc
    ok = isinstance(doc, dict) and all(
        isinstance(paths, dict)
        and all(
            isinstance(keys, dict)
            and all(
                isinstance(sizes, list) and all(isinstance(n, int) for n in sizes)
                for sizes in keys.values()
            )
            for keys in paths.values()
        )
        for paths in doc.values()
    )
    if not ok:
        raise ReportError(f"{where} is not a baseline: tool -> path -> key -> list of sizes")
    return doc


def read(tool: str, path: str) -> Report:
    if tool not in READERS:
        raise ReportError(f"unknown tool {tool!r}; known: {', '.join(sorted(READERS))}")
    try:
        return READERS[tool](load(path))
    except (KeyError, TypeError, IndexError, AttributeError) as exc:
        raise ReportError(f"{path}: the {tool} report has an unexpected shape: {exc!r}") from exc
