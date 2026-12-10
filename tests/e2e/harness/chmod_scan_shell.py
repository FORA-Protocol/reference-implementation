"""Shell side of the key-file guard: which chmod commands in a shell file it accepts.

The rules are in the docstring of ``test_guards_key_files``, which runs this over
every script. A heredoc whose body parses as Python goes to ``chmod_scan_python``.
"""

from __future__ import annotations

import re
import shlex
from collections import Counter
from collections.abc import Iterator
from dataclasses import dataclass

from .chmod_scan_python import _MODE_SETTERS, Finding, _python_findings, _removes_access
from .shell_mktemp import MKTEMP_D, MKTEMP_F, MKTEMP_OTHER, SUBST, is_operator, mktemp_placeholder


# ───── Shell modes ────────────────────────────────────────────────────────────

_SYMBOLIC = re.compile(r"^(?:[ugoa]*[-+=][rwxXst]*)+(?:,(?:[ugoa]*[-+=][rwxXst]*)+)*$")
_CLAUSE = re.compile(r"([ugoa]*)((?:[-+=][rwxXst]*)+)")
_OP = re.compile(r"([-+=])([rwxXst]*)")


def _symbolic_removes(mode: str) -> bool:
    """Whether a symbolic mode takes read access from the group or others.

    A clause with no who letter applies to everyone. ``-`` with ``r`` takes read
    away; ``=`` without ``r`` does too.
    """
    for clause in mode.split(","):
        found = _CLAUSE.fullmatch(clause)
        if not found:
            return True
        who = found.group(1) or "a"
        if not set(who) & {"g", "o", "a"}:
            continue
        for op, perms in _OP.findall(found.group(2)):
            if (op == "-" and "r" in perms) or (op == "=" and "r" not in perms):
                return True
    return False


def _shell_mode_removes(mode: str) -> bool:
    """Whether a shell chmod mode removes access, or is not a literal (read as removing)."""
    if re.fullmatch(r"[0-7]{1,4}", mode):
        return _removes_access(int(mode, 8))
    if _SYMBOLIC.match(mode):
        return _symbolic_removes(mode)
    return True


# ───── Shell lines and heredocs ───────────────────────────────────────────────


_HEREDOC = re.compile(r"(?<!<)<<(?!<)(-?)\s*(?:'([^']*)'|\"([^\"]*)\"|\\?([A-Za-z_]\w*))")


@dataclass(frozen=True)
class _Heredoc:
    first_line: int
    body: str


@dataclass(frozen=True)
class _Line:
    number: int
    text: str
    tokens: list[str] | None  # None: a comment line, or one that does not lex


def _is_comment(text: str) -> bool:
    return text.lstrip().startswith("#")


def _continues(line: str) -> bool:
    return (len(line) - len(line.rstrip("\\"))) % 2 == 1


def _delimiters(logical: str, tokens: list[str] | None) -> list[tuple[str, bool]]:
    """``(delimiter, strip tabs)`` for each heredoc ``logical`` opens.

    From the ``<<`` operators in the lexed words; a line that does not lex falls
    back to its text, which can only take more lines out of the shell reading.
    """
    if tokens is None:
        return [
            (next(g for g in found.groups()[1:] if g is not None), found.group(1) == "-")
            for found in _HEREDOC.finditer(logical)
        ]
    return [
        (word[1:], True) if word.startswith("-") else (word, False)
        for operator, word in zip(tokens, tokens[1:])
        if operator == "<<"
    ]


def _split(text: str) -> tuple[list[_Line], list[_Heredoc]]:
    """The file's logical lines (backslash-newline joined), lexed, and its heredoc bodies.

    A heredoc that is never closed runs to the end of the file, so whatever
    follows it is read as heredoc text: never as an exempting command.
    """
    physical = text.split("\n")
    lines: list[_Line] = []
    heredocs: list[_Heredoc] = []
    i = 0
    while i < len(physical):
        start, logical = i + 1, physical[i]
        while _continues(logical) and i + 1 < len(physical):
            i += 1
            logical = logical[:-1] + physical[i]
        i += 1
        if _is_comment(logical):
            lines.append(_Line(start, logical, None))
            continue
        tokens = _lex(logical)
        lines.append(_Line(start, logical, tokens))
        for delimiter, strip in _delimiters(logical, tokens):
            first, body = i + 1, []
            while i < len(physical):
                line = physical[i].lstrip("\t") if strip else physical[i]
                i += 1
                if line == delimiter:
                    break
                body.append(line)
            heredocs.append(_Heredoc(first, "\n".join(body)))
    return lines, heredocs


# ───── Shell commands ─────────────────────────────────────────────────────────

_OPERATORS = sorted(
    ["<<<", "&&", "||", ";;", ">>", "<<", ">&", "<&", "&>", ">|", "|&"]
    + ["(", ")", ";", "|", "&", ">", "<"],
    key=len,
    reverse=True,
)
_SEPARATORS = frozenset({"&&", "||", ";;", "|&", ";", "|", "&"})
_REDIRECTS = frozenset({"<<<", ">>", "<<", ">&", "<&", "&>", ">|", ">", "<"})
_WRITES = frozenset({">", ">>", ">|", "&>"})
_LEADING = frozenset({"{", "}", "!", "then", "do", "else", "if", "elif", "while", "until", "sudo"})
_REMOTE_SHELLS = frozenset({"ssh", "${SSH_CMD[@]}"})


def _substitute(line: str) -> str:
    """``line`` with each ``$(...)`` and backtick span replaced by one placeholder word.

    ``mktemp_placeholder`` names the word: what a mktemp it understands makes, or
    ``SUBST`` for anything else, so a chmod or mkdir inside one is never read as a
    command.
    """
    out, i = [], 0
    while i < len(line):
        if line.startswith("$(", i):
            depth, j = 1, i + 2
            while j < len(line) and depth:
                depth += {"(": 1, ")": -1}.get(line[j], 0)
                j += 1
            out.append(mktemp_placeholder(_tokens(line[i + 2 : j - 1])))
            i = j
        elif line[i] == "`":
            j = line.find("`", i + 1)
            out.append(mktemp_placeholder(_tokens(line[i + 1 : j])) if j > 0 else SUBST)
            i = len(line) if j < 0 else j + 1
        else:
            out.append(line[i])
            i += 1
    return "".join(out)


def _strip_comment(line: str) -> str:
    """``line`` up to a ``#`` that starts a word outside quotes, where a comment begins."""
    quote, word_start, i = "", True, 0
    while i < len(line):
        char = line[i]
        if char == "\\" and quote != "'":
            i += 2
            word_start = False
            continue
        if quote:
            quote = "" if char == quote else quote
        elif char in "'\"":
            quote = char
        elif char == "#" and word_start:
            return line[:i]
        word_start = not quote and (char.isspace() or char in ";&|()")
        i += 1
    return line


def _operators(token: str) -> Iterator[str]:
    while token:
        found = next(op for op in _OPERATORS if token.startswith(op))
        yield found
        token = token[len(found) :]


def _tokens(line: str) -> list[str] | None:
    """The shell words and operators of ``line``, quotes removed; None if it does not lex."""
    lexer = shlex.shlex(line, posix=True, punctuation_chars=True)
    lexer.whitespace_split = True
    lexer.commenters = ""
    try:
        raw = list(lexer)
    except ValueError:
        return None
    tokens: list[str] = []
    for token in raw:
        tokens.extend(_operators(token) if is_operator(token) else [token])
    return tokens


def _lex(line: str) -> list[str] | None:
    """The words and operators of a shell line, substitutions replaced, comment removed."""
    return _tokens(_strip_comment(_substitute(line)))


@dataclass(frozen=True)
class _Command:
    line: int
    order: int
    words: tuple[str, ...]
    writes: tuple[str, ...]
    subshell: tuple[int, ...]


class _Reader:
    """Splits lexed lines into simple commands, in file order."""

    def __init__(self) -> None:
        self.commands: list[_Command] = []
        self._ids = 0

    def read(self, line: int, tokens: list[str], base: tuple[int, ...] = ()) -> None:
        stack: list[int] = list(base)
        current: list[str] = []
        for token in [*tokens, ";"]:
            if token in _SEPARATORS or token in ("(", ")"):
                self._emit(line, current, tuple(stack))
                current = []
                if token == "(":
                    self._ids += 1
                    stack.append(self._ids)
                elif token == ")" and len(stack) > len(base):
                    stack.pop()
            else:
                current.append(token)

    def _emit(self, line: int, tokens: list[str], subshell: tuple[int, ...]) -> None:
        words, writes = _words_and_writes(tokens)
        while words and words[0] in _LEADING:
            words = words[1:]
        if not words:
            return
        self.commands.append(_Command(line, len(self.commands), words, writes, subshell))
        if words[0] in _REMOTE_SHELLS:
            for argument in words[1:]:
                nested = _lex(argument)
                if nested and not argument.startswith("-"):
                    self._ids += 1
                    self.read(line, nested, (*subshell, self._ids))


def _words_and_writes(tokens: list[str]) -> tuple[tuple[str, ...], tuple[str, ...]]:
    """A simple command's words without its redirections, and the paths it writes."""
    words: list[str] = []
    writes: list[str] = []
    skip = False
    for n, token in enumerate(tokens):
        following = tokens[n + 1] if n + 1 < len(tokens) else ""
        if skip:
            skip = False
        elif token in _REDIRECTS:
            if token in _WRITES and following:
                writes.append(following)
            skip = True
        elif not (token.isdigit() and following in _REDIRECTS):
            words.append(token)
    for n, word in enumerate(words[:-1]):
        if word in ("-out", "-o"):
            writes.append(words[n + 1])
    if words and words[0] == "tee":
        writes += [w for w in words[1:] if not w.startswith("-")]
    return tuple(map(_one_spelling, words)), tuple(map(_one_spelling, writes))


def _one_spelling(text: str) -> str:
    """``text`` with each ``${NAME}`` that no word character follows written ``$NAME``.

    The two spellings name the same variable, so every path the scanner compares
    (a command's words, the files it writes, a line's mentions) is in this form.
    """
    return re.sub(r"\$\{(\w+)\}(?!\w)", r"$\1", text)


# ───── Shell exemptions ───────────────────────────────────────────────────────


#: ``(path, command)``: a path and the command that made or wrote it.
_MadeBy = list[tuple[str, _Command]]


def _made_by_mktemp(commands: list[_Command], *placeholders: str) -> _MadeBy:
    """``(path, command)`` for each ``NAME="$(mktemp ...)"`` replaced by one of ``placeholders``.

    The path is ``$NAME``, the one spelling ``_one_spelling`` gives every word.
    """
    made = []
    for command in commands:
        words = command.words
        if words[0] in ("local", "readonly") and len(words) == 2:
            words = words[1:]
        assignment = re.fullmatch(r"(\w+)=(\w+)", words[0])
        if assignment and len(words) == 1 and assignment.group(2) in placeholders:
            made.append((f"${assignment.group(1)}", command))
    return made


def _directories(commands: list[_Command]) -> _MadeBy:
    """``(path, command)`` for each directory a command makes: mkdir operands, mktemp -d."""
    made = _made_by_mktemp(commands, MKTEMP_D)
    for command in commands:
        words = command.words
        if words[0] != "mkdir":
            continue
        skip = False
        for word in words[1:]:
            if skip:
                skip = False
            elif word in ("-m", "--mode"):
                skip = True
            elif not word.startswith("-"):
                made.append((word, command))
    return made


def _owner_only_writes(commands: list[_Command]) -> _MadeBy:
    """``(path, command)`` for each file written under ``umask 077`` in the subshell that set it."""
    written = []
    for umask in commands:
        if umask.words not in (("umask", "077"), ("umask", "0077")):
            continue
        depth = len(umask.subshell)
        written += [
            (path, command)
            for command in commands
            if command.line == umask.line
            and command.order > umask.order
            and command.subshell[:depth] == umask.subshell
            for path in command.writes
        ]
    return written


#: Commands that name a file without putting anything in it.
_LEAVE_CONTENT = frozenset({"chown", "chgrp", "chmod", "rm"})


def _naming_lines(lines: list[_Line], commands: list[_Command]) -> list[tuple[str, int]]:
    """``($NAME, line number)`` for each line whose text, in ``_one_spelling``,
    mentions ``$NAME`` more often than its ``_LEAVE_CONTENT`` commands name it: a
    line that may put something in the file, whether or not the scanner reads the
    command that does."""
    named = []
    for line in lines:
        text = _one_spelling(_strip_comment(line.text))
        mentions = Counter(f"${name}" for name in re.findall(r"\$(\w+)", text))
        for command in commands:
            if command.line == line.number and command.words[0] in _LEAVE_CONTENT:
                mentions.subtract(command.words[1:])
        named += [(path, line.number) for path, count in mentions.items() if count > 0]
    return named


@dataclass(frozen=True)
class _Made:
    """What the file's commands make, with the command that made each, and the lines
    that name each path; each method answers for the chmod ``at``. "Before" a
    chmod is by command order; the lines that name a mktemp file are counted from
    the mktemp's line to the chmod's."""

    directories: _MadeBy
    owner_only_writes: _MadeBy
    new_files: _MadeBy
    any_new_files: _MadeBy
    named_on_line: list[tuple[str, int]]

    @classmethod
    def of(cls, lines: list[_Line], commands: list[_Command]) -> _Made:
        return cls(
            directories=_directories(commands),
            owner_only_writes=_owner_only_writes(commands),
            new_files=_made_by_mktemp(commands, MKTEMP_F),
            any_new_files=_made_by_mktemp(commands, MKTEMP_F, MKTEMP_OTHER),
            named_on_line=_naming_lines(lines, commands),
        )

    @staticmethod
    def _before(made: _MadeBy, target: str, at: _Command) -> list[_Command]:
        return [command for path, command in made if path == target and command.order < at.order]

    def _named_since(self, made: _MadeBy, target: str, at: _Command) -> bool | None:
        """For a file a mktemp in ``made`` made before ``at``, whether a line from the
        last such mktemp's to ``at``'s names it; None if no mktemp made it."""
        mktemps = self._before(made, target, at)
        if not mktemps:
            return None
        start = max(command.line for command in mktemps)
        return any(p == target and start <= n <= at.line for p, n in self.named_on_line)

    def directory(self, target: str, at: _Command) -> bool:
        return bool(self._before(self.directories, target, at))

    def owner_only(self, target: str, at: _Command) -> bool:
        """Written under ``umask 077``: rule (b)."""
        return bool(self._before(self.owner_only_writes, target, at))

    def empty(self, target: str, at: _Command) -> bool:
        """A file a mktemp the scanner understands made, which no line names since: (c)."""
        return self._named_since(self.new_files, target, at) is False

    def may_hold_a_secret(self, target: str, at: _Command) -> bool:
        """Created owner-only, and possibly written since: widening it opens what it holds."""
        return self.owner_only(target, at) or bool(
            self._named_since(self.any_new_files, target, at)
        )


def _safe_chmod(command: _Command, made: _Made) -> bool:
    """Whether ``command`` is a recognized chmod that neither exposes nor narrows a written file.

    A widening mode is safe unless a target may hold a secret written owner-only
    (under umask 077, or into a file any mktemp made that a line has named since):
    widening it opens the secret. A narrowing mode is safe when every target is a
    directory made earlier, a file written under umask 077, or an empty mktemp
    file. A mode the scanner cannot read may widen, so it is safe only on a
    directory made earlier or an empty mktemp file: neither holds anything yet.
    """
    words = command.words
    if words[0] != "chmod" or len(words) < 3:
        return False
    # An option where the mode belongs (-R, -v) is not a literal mode, so it needs
    # every following word exempt, the real mode among them: it never is.
    mode, targets = words[1], words[2:]
    if not _shell_mode_removes(mode):
        return not any(made.may_hold_a_secret(target, command) for target in targets)
    literal = bool(re.fullmatch(r"[0-7]{1,4}", mode) or _SYMBOLIC.match(mode))
    return all(
        SUBST not in target
        and (
            made.directory(target, command)
            or made.empty(target, command)
            or (literal and made.owner_only(target, command))
        )
        for target in targets
    )


def _setters(line: _Line) -> int:
    """How many mode setters ``line`` holds, as written or with its quotes removed."""
    if _is_comment(line.text):
        return 0
    dequoted = " ".join(line.tokens or [])
    return max(len(_MODE_SETTERS.findall(line.text)), len(_MODE_SETTERS.findall(dequoted)))


def _shell_findings(text: str) -> list[Finding]:
    lines, heredocs = _split(text)
    reader = _Reader()
    for line in lines:
        if line.tokens:
            reader.read(line.number, line.tokens)
    made = _Made.of(lines, reader.commands)
    safe = Counter(c.line for c in reader.commands if _safe_chmod(c, made))
    found = [
        (line.number, line.text.strip()) for line in lines if _setters(line) > safe[line.number]
    ]
    for heredoc in heredocs:
        found += _heredoc_findings(heredoc)
    return sorted(found)


def _heredoc_findings(heredoc: _Heredoc) -> list[Finding]:
    """Python rules, with no string exempt, for a body that parses as Python;
    otherwise every mode setter in it."""
    if not _MODE_SETTERS.search(heredoc.body):
        return []
    try:
        return _python_findings(heredoc.body, heredoc.first_line - 1, docstrings=False)
    except SyntaxError:
        return [
            (heredoc.first_line + n, line.strip())
            for n, line in enumerate(heredoc.body.split("\n"))
            if _MODE_SETTERS.search(line)
        ]
