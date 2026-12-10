"""Python side of the key-file guard: which chmod calls in Python source it accepts.

The rules, and why a mode must leave the group and others read access, are in the
docstring of ``test_guards_key_files``, which runs this over every script.
"""

from __future__ import annotations

import ast
import io
import re
import stat
import tokenize
from collections.abc import Callable

Finding = tuple[int, str]


def _removes_access(mode: int) -> bool:
    """Whether ``mode`` takes read access from the group or from others."""
    return mode & 0o044 != 0o044


# install sets a mode only when given one; without -m it is a package manager's
# verb or an installer's name as often as the command. The -m may follow a space,
# or a quote or a comma, as in a Python argument list (["install", "-m", ...]).
_MODE_SETTERS = re.compile(
    r"chmod|\b(?:copymode|copystat|setfacl|chacl)\b|--preserve"
    r"|\binstall\b(?=[^;&|\n]*[\s\"',\[(](?:-m|--mode))"
)


# ───── Python ─────────────────────────────────────────────────────────────────

_OWNER_ONLY_CREATORS = frozenset({"_write_text_atomic", "_create_text_exclusive"})
Position = tuple[int, int]


def _mode_value(node: ast.expr) -> int | None:
    """The integer ``node`` evaluates to from literals and stat constants, else None."""
    if isinstance(node, ast.Constant) and isinstance(node.value, int):
        return node.value
    if (
        isinstance(node, ast.Attribute)
        and isinstance(node.value, ast.Name)
        and node.value.id == "stat"
    ):
        value = getattr(stat, node.attr, None)
        return value if isinstance(value, int) else None
    if isinstance(node, ast.Name) and node.id.startswith("S_"):
        value = getattr(stat, node.id, None)
        return value if isinstance(value, int) else None
    if isinstance(node, ast.BinOp):
        left, right = _mode_value(node.left), _mode_value(node.right)
        operators: dict[type, Callable[[int, int], int]] = {
            ast.BitOr: lambda a, b: a | b,
            ast.BitAnd: lambda a, b: a & b,
            ast.BitXor: lambda a, b: a ^ b,
            ast.Add: lambda a, b: a + b,
        }
        op = operators.get(type(node.op))
        return op(left, right) if op and left is not None and right is not None else None
    return None


def _called(node: ast.Call) -> str:
    func = node.func
    return func.attr if isinstance(func, ast.Attribute) else getattr(func, "id", "")


def _on_os(node: ast.Call) -> bool:
    func = node.func
    return (
        isinstance(func, ast.Attribute)
        and isinstance(func.value, ast.Name)
        and func.value.id == "os"
    )


def _created(tree: ast.AST) -> list[tuple[str, Position, bool]]:
    """``(target, position, owner_only)`` for each directory made and each file created owner-only."""
    made: list[tuple[str, Position, bool]] = []
    for node in ast.walk(tree):
        if isinstance(node, ast.Assign) and isinstance(node.value, ast.Call):
            called, at = _called(node.value), (node.lineno, node.col_offset)
            for target in node.targets:
                names = target.elts if isinstance(target, ast.Tuple) else [target]
                if called == "mkstemp" and len(names) == 2:
                    made.append((ast.unparse(names[1]), at, True))
                if called == "mkdtemp" and len(names) == 1:
                    made.append((ast.unparse(names[0]), at, False))
        if not isinstance(node, ast.Call):
            continue
        called, at = _called(node), (node.lineno, node.col_offset)
        if called in ("makedirs", "mkdir") and _on_os(node) and node.args:
            made.append((ast.unparse(node.args[0]), at, False))
        elif called == "mkdir" and isinstance(node.func, ast.Attribute):
            made.append((ast.unparse(node.func.value), at, False))
        elif called in _OWNER_ONLY_CREATORS and node.args:
            made.append((ast.unparse(node.args[0]), at, True))
    return made


def _chmod_shape(node: ast.Call) -> tuple[str, ast.expr] | None:
    """``(target, mode)`` for ``os.chmod(t, m)`` or ``p.chmod(m)``, positional only; else None."""
    func = node.func
    if not isinstance(func, ast.Attribute) or func.attr != "chmod" or node.keywords:
        return None
    if any(isinstance(a, ast.Starred) for a in node.args):
        return None
    if _on_os(node):
        return (ast.unparse(node.args[0]), node.args[1]) if len(node.args) == 2 else None
    return (ast.unparse(func.value), node.args[0]) if len(node.args) == 1 else None


def _safe_chmod_names(tree: ast.AST) -> set[Position]:
    """Where the ``chmod`` name of each recognized, safe chmod call sits."""
    created = _created(tree)
    safe = set()
    for node in ast.walk(tree):
        if not isinstance(node, ast.Call):
            continue
        shape = _chmod_shape(node)
        if shape is None:
            continue
        target, mode = shape
        at = (node.lineno, node.col_offset)
        value = _mode_value(mode)
        widening = value is not None and not _removes_access(value)
        earlier = [secret for path, where, secret in created if path == target and where < at]
        # Widening a file created owner-only opens a secret; any other widening is
        # safe. A narrowing mode needs the target made earlier. A mode that cannot
        # be read may widen, so it is safe only on a directory made earlier.
        narrowing = value is not None and not widening
        if (
            (widening and not any(earlier))
            or (narrowing and earlier)
            or (value is None and earlier and not any(earlier))
        ):
            func = node.func
            assert isinstance(func, ast.Attribute) and func.end_lineno and func.end_col_offset
            safe.add((func.end_lineno, func.end_col_offset - len("chmod")))
    return safe


def _docstring_starts(tree: ast.AST) -> set[Position]:
    """Where each module, class and function docstring starts."""
    starts = set()
    for node in ast.walk(tree):
        if isinstance(node, (ast.Module, ast.ClassDef, ast.FunctionDef, ast.AsyncFunctionDef)):
            first = node.body[0] if node.body else None
            if (
                isinstance(first, ast.Expr)
                and isinstance(first.value, ast.Constant)
                and isinstance(first.value.value, str)
            ):
                starts.add((first.lineno, first.col_offset))
    return starts


_NOT_CODE = frozenset(
    {tokenize.COMMENT, tokenize.NL, tokenize.NEWLINE, tokenize.INDENT, tokenize.DEDENT}
)


def _code_lines(source: str, exempt_strings: set[Position]) -> dict[int, str]:
    """Each line's code, its tokens joined by spaces, comments and exempt strings left out.

    A token is counted on the line it starts on, so a string over several lines
    is read once. Joining the tokens of a line lets a setter spelled across them
    (``["install", "-m", "0600"]``) be matched as it is on a shell line.
    """
    parts: dict[int, list[str]] = {}
    for token in tokenize.generate_tokens(io.StringIO(source).readline):
        if token.type in _NOT_CODE or token.type == tokenize.ENDMARKER:
            continue
        if token.type == tokenize.STRING and token.start in exempt_strings:
            continue
        parts.setdefault(token.start[0], []).append(token.string)
    return {line: " ".join(words) for line, words in parts.items()}


def _python_findings(source: str, offset: int = 0, *, docstrings: bool = True) -> list[Finding]:
    tree = ast.parse(source)
    safe_lines = [line for line, _ in _safe_chmod_names(tree)]
    exempt_strings = _docstring_starts(tree) if docstrings else set()
    lines = source.splitlines()
    return [
        (line + offset, lines[line - 1].strip())
        for line, code in sorted(_code_lines(source, exempt_strings).items())
        if len(_MODE_SETTERS.findall(code)) > safe_lines.count(line)
    ]
