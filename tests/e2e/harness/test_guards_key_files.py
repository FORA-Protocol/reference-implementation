"""Guard: no script writes a file and then takes access away from it.

A script that writes a secret and then restricts it (``chmod 0600 "$key"``) leaves
the secret, for a moment, in a file created under the caller's umask: with the
usual 022, a file any local user can read. A file is created with no more access
than it ends with instead: under ``umask 077`` in a subshell for a shell command,
or through the key library's ``_write_text_atomic`` and ``_create_text_exclusive``
(which create the file at its final mode in one step) for Python.

The guard reads every shell and Python file the repository runs: those under
``scripts/``, ``deploy/``, ``src/`` and ``tests/e2e/`` (the stack's own services
and the harness), and those at the repository's root. Each ``.sh`` and ``.py``
file counts, and each other file whose ``#!`` line names ``sh``, ``bash`` or
``python``. Left out are a directory named ``tests`` below those roots (the deploy
scripts' tests, which plant the forms this guard refuses), the directories that
hold no source (``ast_scan.NOT_SOURCE_DIRS``), and this guard's own four files,
whose cases spell every form it refuses. It is an allowlist. Every
occurrence of a mode setter in those files is a finding (the text ``chmod``, which
``fchmod`` and ``lchmod`` contain, the words ``copymode``, ``copystat``,
``setfacl`` and ``chacl``, ``--preserve``, and ``install`` followed in the same
command by ``-m`` or ``--mode``), counted in the line as
written and in its words with the quotes removed (``ch''mod``), unless the guard
recognizes that exact occurrence as one of the chmod forms below, read
statically. A spelling it does not recognize (``find -exec chmod``, ``xargs
chmod``, ``chmod`` in a string handed to ``python3 -c`` or ``subprocess``, ``from
os import chmod``, ``install -m``, ``shutil.copymode``) is therefore a finding
without a pattern of its own.

A mode widens when it leaves the group and others read access, the access the
usual umask 022 gives a new file. Execute or write access alone does not count:
``chmod 0611`` after a write under 022 takes read away from everyone else.

Recognized in a shell file:

* a ``chmod MODE TARGET...`` command, ``sudo`` allowed, no options, whose mode is
  octal or symbolic and widens;
* the same with a mode that takes read access away when every target is exempt,
  or with a mode that is not a literal when every target is exempt under (a) or
  (c): a mode the scanner cannot read may widen, so after an owner-only write it
  is a finding:

  (a) a directory the file made earlier: an operand of ``mkdir`` run as a command
      (a word inside a string does not count), or ``NAME="$(mktemp -d ...)"``; an
      empty directory leaks nothing before its mode is set. A target holding a
      command substitution is never exempt. A mktemp counts for (a) and (c)
      only when the scanner understands it: the grammar is stated once, in
      ``shell_mktemp``. Anything else (``-u``, ``"--dry-run"``, ``"$flags"``)
      exempts nothing;
  (b) a file written earlier in the same line under ``umask 077``, in the
      subshell that set it: the exact target word after ``>``, ``>>``, ``-out``,
      ``-o`` or ``tee``. A mode there that leaves the group or others without
      read (0640, 0600) is safe. One that gives everyone read (0644), or one the
      scanner cannot read, may open the secret and is a finding, as it is after a
      Python owner-only creation. A widening mode is also a finding on a file
      any mktemp made, understood or not, that a line has named since (as (c)
      counts it): mktemp creates it 0600, as ``mkstemp`` does in Python, so it
      may hold a secret. Such a file is not exempt from a narrowing mode, since
      a chmod may have widened it before the write;
  (c) a file ``NAME="$(mktemp ...)"`` made earlier, without ``-d`` or
      ``--directory``, that no line has named since the last such mktemp of that
      name. A line names it when its text mentions ``$NAME`` or ``${NAME}`` more
      often than its ``chown``, ``chgrp``, ``chmod`` and ``rm`` commands do,
      which put nothing in it: a write the scanner does not read as a command
      (a group's redirection, ``dd of=``, an environment assignment) still
      counts. Like the directory in (a), an empty file leaks nothing before its
      mode is set, so private-key.sh sets each kind's mode on its new file from
      the one constant that states it.

A variable's two spellings, ``$NAME`` and ``${NAME}`` with no word character
after it, are one path to every rule above. A string passed to ``ssh`` (or
``"${SSH_CMD[@]}"``) is read as the shell command it is. A heredoc starts at a
``<<`` operator in the lexed line, after comments are removed, so ``<<`` inside a
quoted word or a comment starts none; a line that does not lex falls back to
finding ``<<`` in its text, which can only turn more lines into heredoc text. A
heredoc's body is read as Python when it parses as Python, with no string
exempt; otherwise any mode setter in it is a finding. An unclosed heredoc runs to
the end of the file. Comment lines are not read.

Recognized in Python, including a heredoc's: ``os.chmod(TARGET, MODE)`` and
``PATH.chmod(MODE)``, positional arguments only, under the same rule. Here (a) is
``PATH.mkdir``, ``os.makedirs``, ``os.mkdir`` or ``tempfile.mkdtemp`` of that
target and (b) is ``mkstemp``, ``_write_text_atomic`` or ``_create_text_exclusive``
of it, each earlier in the file than the chmod. A comment, or the docstring of a
``.py`` file's module, class or function, is not code and is not a finding.

Known limits. The exemptions match a target by its name and its place in the
file, not by data flow: a name rebound between the mkdir or the write and the
chmod, a directory removed and its path reused for a file, or a creation inside a
function nothing calls, still exempts it. A line that names a mktemp file
through another name (a second variable, a path built from its directory), or a
heredoc body that names it, leaves it empty under (c). Order means place in the
file, not order of execution: a chmod written before a write inside a loop runs
after it from the second pass on, and is still exempt under (a) or (c). A
command name built at run time (``${c}mod``, ``getattr(os, "ch" + "mod")``) is
not seen. A ``umask`` wider than 022 (``umask 000``) before a write is not read:
the guard reads modes set after a write, not the umask a write runs under.

Not read as scripts: the Terraform templates (``*.tftpl``), the Dockerfiles and
the compose files. None of them is a shell or Python file: Terraform renders a
template (its ``${...}`` is Terraform's, and a cloud-init ``runcmd`` entry is
YAML), Docker reads a Dockerfile and Compose a compose file, so the guard cannot
apply its rule to their commands. Their mode setters are pinned instead: each one
is listed in ``_UNREAD_SETTERS`` with why it exposes nothing, and
``test_files_not_read_as_scripts_hold_only_the_listed_mode_setters`` fails on any
setter that is not listed, so a new one is read by a person before it passes.

Pure file reading. The runner image carries neither tree (of scripts/ it has only
the key library), so it skips there and
runs in the host tier.
"""

from __future__ import annotations

import re
from pathlib import Path

import pytest

from .ast_scan import walk
from .chmod_scan_python import _MODE_SETTERS, Finding, _python_findings
from .chmod_scan_shell import _shell_findings
from .conftest import REPO_ROOT
from .guard_harness import REPOSITORY_CHECKOUT, guard_marks

_TREE_NAMES = ("scripts", "deploy", "src", "tests/e2e")
_TREES = tuple(REPO_ROOT / name for name in _TREE_NAMES)
_HERE = Path(__file__).resolve().parent
#: This guard's own files: their cases spell every form it refuses.
_OWN_FILES = (
    _HERE / "test_guards_key_files.py",
    _HERE / "chmod_scan_python.py",
    _HERE / "chmod_scan_shell.py",
    _HERE / "test_guards_key_files_shell.py",
)

pytestmark = guard_marks(
    skip_when=not REPOSITORY_CHECKOUT,
    reason="the scripts and deploy/ are not in the runner image; the host tier runs this",
)


# ───── Files ──────────────────────────────────────────────────────────────────


_SHEBANG = re.compile(rb"#!.*?\b(?:(?P<python>python)[0-9.]*|(?:ba|da|k|z)?sh)\b")


def _kind(path: Path) -> str | None:
    """``"py"`` or ``"sh"`` for a file this guard reads, else None."""
    if path.suffix in (".py", ".sh"):
        return path.suffix[1:]
    with path.open("rb") as handle:
        found = _SHEBANG.match(handle.readline(256))
    if not found:
        return None
    return "py" if found.group("python") else "sh"


def _findings(path: Path) -> list[Finding]:
    text = path.read_text()
    return _python_findings(text) if _kind(path) == "py" else _shell_findings(text)


def _roots(repository: Path) -> list[Path]:
    """The trees this guard reads under ``repository``, and the files at its top."""
    trees = [repository / name for name in _TREE_NAMES if (repository / name).is_dir()]
    return [*trees, *(path for path in repository.iterdir() if path.is_file())]


def _scripts(repository: Path = REPO_ROOT) -> list[Path]:
    roots = _roots(repository)
    return walk(
        roots, skip_dirs={"tests"}, skip=_OWN_FILES, keep=lambda path: _kind(path) is not None
    )


def _not_read_as_scripts(path: Path) -> bool:
    name = path.name
    compose = name.startswith(("docker-compose", "compose")) and name.endswith((".yml", ".yaml"))
    return name.endswith(".tftpl") or name.startswith("Dockerfile") or compose


#: Each mode setter in a file this guard does not read as a script, keyed by the
#: file and the line as written, with why it exposes nothing.
_UNREAD_SETTERS = {
    ("deploy/ci/Dockerfile", "&& install -m 0755 -d /etc/apt/keyrings \\"): (
        "a directory, opened to everyone"
    ),
    ("deploy/ci/Dockerfile", "&& chmod 0755 /usr/local/bin/terraform \\"): (
        "a program, opened to everyone"
    ),
    (
        "deploy/publisher-jwks/Dockerfile",
        "RUN chmod +x /usr/local/bin/publisher-jwks-entrypoint.sh",
    ): ("a program's execute bits, added"),
    (
        "deploy/terraform/modules/compose-stack/templates/cloud-init.yaml.tftpl",
        "- chmod 0750 ${seat_dir}/tenants ${seat_dir}/console",
    ): "directories the line before makes",
    (
        "deploy/terraform/modules/compose-stack/templates/cloud-init.yaml.tftpl",
        "- chmod 0755 ${seat_dir}/proxy ${seat_dir}/broker",
    ): "directories the line before makes, opened to everyone",
    (
        "deploy/terraform/modules/compose-stack/templates/cloud-init.yaml.tftpl",
        "- chmod 0700 ${seat_dir}/locks",
    ): "a directory the line before makes",
    (
        "deploy/terraform/modules/compose-stack/templates/cloud-init.yaml.tftpl",
        "- find /opt/fora/keys -type d -exec chmod 0750 {} +",
    ): "the key directories",
    (
        "deploy/terraform/modules/compose-stack/templates/cloud-init.yaml.tftpl",
        "- find /opt/fora/keys -type f -exec chmod 0640 {} +",
    ): (
        "write_files creates each key 0600, so this opens it to the services' group; it "
        "narrows the three public files written 0644 there (es-ca.pem, "
        "es-search-template.mustache, es-search-filters.json) to 0640"
    ),
    (
        "deploy/terraform/modules/compose-stack/templates/docker-compose.yml.tftpl",
        "chown 100:65532 /vault-proxy && chmod 0750 /vault-proxy",
    ): "the proxy's mounted directory",
    (
        "docker-compose.e2e.yml",
        "chmod 0444 /rsa-keys/rsa-public.pem /rsa-keys/rsa-b-public.pem /rsa-keys/rsa-c-public.pem",
    ): "the public halves of the e2e Exchanges' RSA keys, opened to every service of the stack",
    ("docker-compose.e2e.yml", 'chmod 0750 "/seats/tenants/$$seat" "$$keys"'): (
        "directories the loop makes"
    ),
    ("docker-compose.e2e.yml", "chmod 0750 /seats/tenants /seats/console"): (
        "directories the line before makes"
    ),
    ("docker-compose.e2e.yml", "chmod 0755 /seats/proxy /seats/broker"): (
        "directories the line before makes, opened to everyone"
    ),
    ("docker-compose.e2e.yml", "chmod 0700 /seats/locks"): "a directory the line before makes",
    ("tests/e2e/fastly-edge/Dockerfile", "&& chmod +x /usr/local/bin/fastly \\"): (
        "a program's execute bits, added"
    ),
    ("tests/e2e/fastly-edge/Dockerfile", "&& chmod +x /usr/local/bin/viceroy \\"): (
        "a program's execute bits, added"
    ),
    ("tests/e2e/fastly-edge/Dockerfile", "RUN chmod +x /usr/local/bin/entrypoint.sh"): (
        "a program's execute bits, added"
    ),
}


def _unread_setters(roots: list[Path], base: Path = REPO_ROOT) -> set[tuple[str, str]]:
    return {
        (str(path.relative_to(base)), line.strip())
        for path in walk(roots, skip_dirs={"tests"}, keep=_not_read_as_scripts)
        for line in path.read_text().splitlines()
        if _MODE_SETTERS.search(line)
    }


def test_files_not_read_as_scripts_hold_only_the_listed_mode_setters() -> None:
    found = _unread_setters(_roots(REPO_ROOT))
    assert found - set(_UNREAD_SETTERS) == set(), (
        "a mode setter in a template, Dockerfile or compose file is not listed in "
        "_UNREAD_SETTERS; read it, and list it with why it exposes nothing"
    )
    assert set(_UNREAD_SETTERS) - found == set(), "_UNREAD_SETTERS lists a setter no file holds"


def test_no_script_takes_access_from_a_file_after_writing_it() -> None:
    scripts = _scripts()
    names = {path.name for path in scripts}
    assert {"gen-keys.sh", "certs.sh"} <= names, sorted(names)
    found = [
        f"{path.relative_to(REPO_ROOT)}:{n}: {line}"
        for path in scripts
        for n, line in _findings(path)
    ]
    assert not found, "a chmod the guard does not recognize as safe:\n" + "\n".join(found)


# ───── The check is not vacuous ───────────────────────────────────────────────

_PYTHON_REFUSED = {
    "Path.chmod octal": "p.write_text(s)\np.chmod(0o600)",
    "os.chmod octal": "open(k, 'w').write(s)\nos.chmod(k, 0o600)",
    "os.chmod decimal": "os.chmod(k, 384)",
    "stat constants": "os.chmod(k, stat.S_IRUSR | stat.S_IWUSR)",
    "bare stat names": "os.chmod(k, S_IRUSR | S_IWUSR)",
    "an inverted mask": "os.chmod(k, 0o666 & ~0o077)",
    "a keyword": "os.chmod(path=k, mode=0o644)",
    "a call": "os.chmod(k, int('600', 8))",
    "a variable": "os.chmod(k, mode)",
    "splatted keywords": "os.chmod(k, **opts)",
    "fchmod": "os.fchmod(fd, 0o644)",
    "lchmod": "os.lchmod(k, 0o644)",
    "Path.chmod keyword": "p.chmod(mode=0o644)",
    "os under another name": "import os as o\no.chmod(k, 0o644)",
    "chmod imported bare": "from os import chmod\nchmod(k, 0o644)",
    "subprocess": "subprocess.run(['chmod', '644', k], check=True)",
    "a string": "cmd = 'chmod 644 ' + k",
    "the parent made, not the file": "k.parent.mkdir()\nk.write_text(s)\nk.chmod(0o600)",
    "another path created": "_write_text_atomic(q, s, 0o600)\np.write_text(s)\np.chmod(0o640)",
    "mkstemp after the chmod": "os.chmod(name, 0o600)\nfd, name = tempfile.mkstemp()",
    "_write_text_atomic after the chmod": "p.chmod(0o600)\n_write_text_atomic(p, s, 0o600)",
    "widening a file created owner-only": "_write_text_atomic(p, s)\np.chmod(0o644)",
    "widening a mkstemp file": "fd, name = tempfile.mkstemp()\nos.chmod(name, 0o644)",
    "a variable mode after mkstemp": "fd, name = tempfile.mkstemp()\nos.chmod(name, mode)",
    "a variable mode after _write_text_atomic": "_write_text_atomic(p, s, 0o600)\nos.chmod(p, mode)",
    "0o611": "p.write_text(s)\np.chmod(0o611)",
    "0o711": "os.chmod(k, 0o711)",
    "shutil.copymode": "p.write_text(s)\nshutil.copymode(template, p)",
    "shutil.copystat": "p.write_text(s)\nshutil.copystat(template, p)",
    "a string statement that is no docstring": "x = 1\n'chmod 0600 k'",
    "install in an argument list": "subprocess.run(['install', '-m', '0600', src, key])",
}
_PYTHON_PASSED = {
    "mkstemp first": "fd, name = tempfile.mkstemp()\nos.chmod(name, 0o640)",
    "_write_text_atomic first": "_write_text_atomic(p, s, 0o600)\nos.chmod(p, 0o640)",
    "_create_text_exclusive first": "_create_text_exclusive(p, s)\nos.chmod(p, 0o640)",
    "a directory": "d.mkdir(parents=True)\nd.chmod(0o700)",
    "os.makedirs": "os.makedirs(d)\nos.chmod(d, 0o700)",
    "mkdtemp": "d = tempfile.mkdtemp()\nos.chmod(d, 0o700)",
    "widening": "p.chmod(0o644)\nos.chmod(k, stat.S_IRUSR | stat.S_IRGRP | stat.S_IROTH)",
    "a docstring and a comment": '"""Sets modes (chmod) on files."""\n# chmod 0600 here',
    "a function docstring": 'def f():\n    """Calls chmod."""\n    return 1',
}


@pytest.mark.parametrize("form", list(_PYTHON_REFUSED))
def test_each_python_form_is_refused(form: str) -> None:
    assert _python_findings(_PYTHON_REFUSED[form]), form


@pytest.mark.parametrize("form", list(_PYTHON_PASSED))
def test_each_safe_python_form_passes(form: str) -> None:
    assert _python_findings(_PYTHON_PASSED[form]) == [], form


def test_python_in_a_heredoc_is_read_at_its_own_lines() -> None:
    script = "echo start\npython3 - <<'PY'\nimport os\nos.chmod(k, 0o600)\nPY\necho done\n"
    assert _shell_findings(script) == [(4, "os.chmod(k, 0o600)")]


def test_the_scripts_read_are_those_of_the_trees_and_the_top(tmp_path: Path) -> None:
    """Each tree and the top are read, a file by its suffix or its first line, and no more."""
    files = {
        "scripts/tool": "#!/usr/bin/env bash\n",
        "deploy/x/helper": "#!/usr/bin/env python3\n",
        "deploy/x/server": "#!/usr/bin/env node\n",
        "src/a/run.sh": "",
        "tests/e2e/svc/start.py": "",
        "tests/e2e/svc/node_modules/dep.sh": "",
        "deploy/x/tests/fixture.sh": "",
        "elsewhere/other.sh": "",
        "release.sh": "",
        "notes.txt": "chmod 0600 key\n",
    }
    for name, text in files.items():
        (tmp_path / name).parent.mkdir(parents=True, exist_ok=True)
        (tmp_path / name).write_text(text)
    read = sorted(str(p.relative_to(tmp_path)) for p in _scripts(tmp_path))
    assert read == [
        "deploy/x/helper",
        "release.sh",
        "scripts/tool",
        "src/a/run.sh",
        "tests/e2e/svc/start.py",
    ]


def test_a_mode_setter_in_a_file_not_read_as_a_script_is_seen(tmp_path: Path) -> None:
    """Each kind of file pinned instead of read is searched, and a script is not."""
    planted = {
        "templates/cloud-init.yaml.tftpl": "  - chmod 0600 /opt/key\n",
        "service/Dockerfile.local": "RUN chmod 0600 /key\n",
        "docker-compose.extra.yml": "    command: chmod 0600 /key\n",
        "compose.yaml": "    command: install -m 0600 a /key\n",
    }
    for name, text in planted.items():
        (tmp_path / name).parent.mkdir(parents=True, exist_ok=True)
        (tmp_path / name).write_text(text)
    (tmp_path / "service" / "run.sh").write_text("chmod 0600 /key\n")
    found = _unread_setters([tmp_path], base=tmp_path)
    assert {name for name, _ in found} == set(planted), found
