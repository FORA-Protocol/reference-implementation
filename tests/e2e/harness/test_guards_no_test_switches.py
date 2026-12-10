"""Guard: no test switch is set by the e2e stack or read by the platform.

The stack emulates a real deployment: real-shaped names, TLS, and the SDK's SSRF
guard on. A switch that relaxes a check for the stack's sake (skipping the
address guard, permitting plaintext, forcing a scheme, admitting a throwaway
key) makes the stack test a system no deployment runs, so none may be set. A
test that needs different behavior injects its own client instead.

One test-only surface is a documented exception and is not a switch this guard
looks for: the Exchange's e2e-only control service, compiled in by the ``e2e`` build
tag (ADR-028 D6). It sets state no admin RPC reaches. Some of its controls could
become admin RPCs, but others need real design consideration first, so it stays.

``_FORBIDDEN`` names every switch the stack must not set: the switches the
platform and the SDK read, or once read, for a test's sake, whether or not the
stack ever set one. Three checks read it:

* The compose check parses every ``docker-compose.e2e*.yml`` file, overlays
  included. It reads each service's ``environment`` after YAML merge keys are
  applied, as map keys and as list entries in any form (``NAME=value``, a bare
  ``NAME`` that passes the variable through from the shell, block or flow style),
  every top-level ``x-`` mapping, and every ``env_file`` a service names.
* The source check reads every text file under ``tests/e2e`` outside its
  dependency and build-output directories, whatever its name (the harness, the
  stack's own services, their Dockerfiles, Makefiles, the Caddyfile), the
  Dockerfile every compose service builds from (its ``build:`` context and
  ``dockerfile:``, so the services' own images under ``src/`` too, their e2e
  targets included), and the launcher files: the compose files, the root
  Makefile and the scripts that start the stack and write its inputs. No line of
  any of them may name a forbidden switch, written in full or inside a shell
  brace alternation such as ``FORA_WELLKNOWN_{SCHEME,PORT}``, so none can set
  one in a process's environment, pass one to a container or read one.
* The platform check reads every text file under ``src/``, ``internal/`` and
  ``deploy/`` the same way: code, tests, configuration and the services' own
  documents. No line may name a forbidden switch, so a switch removed from the
  platform cannot return in code that reads it, in a test that sets it, or in a
  document that tells an operator to set it. The switches the platform still
  reads are in ``_STILL_READ``, which the platform check skips; that set only
  shrinks, one entry leaving with the change that removes its switch. An entry
  no Go source outside a test names any more is refused. The check sees names,
  not reads, so a Go comment that still names a switch keeps its entry.

Pure file reading: no stack, no Docker. On the host every launcher and build
Dockerfile must exist, so one renamed without this list fails the check instead
of leaving it unread. Inside the runner image only the harness and the compose
file are present, so the platform check skips there, and the other two read
what is there.
"""

from __future__ import annotations

import re
from collections.abc import Iterable
from pathlib import Path

import pytest
import yaml

from .ast_scan import walk
from .conftest import REPO_ROOT
from .guard_harness import REPOSITORY_CHECKOUT, guard_marks

#: Every switch the stack must not set, one per line, grouped by what it relaxes.
_FORBIDDEN = frozenset(
    {
        # The SDK's address guard and plaintext opt-out.
        "SKIP_SSRF",
        "ALLOW_INSECURE",
        #
        # Plaintext and development-only switches.
        "BROKER_ALLOW_EPHEMERAL_KEY",
        "IMPORT_EXCHANGE_DIAL_ADDRESS",
        "BROKER_ES_ALLOW_HTTP",
        "ONBOARDING_SMTP_ALLOW_PLAINTEXT",
        #
        # Scheme and port overrides.
        "FORA_WELLKNOWN_SCHEME",
        "FORA_WELLKNOWN_PORT",
        "IDENTITY_WELLKNOWN_SCHEME",
        "IDENTITY_MCP_WELLKNOWN_SCHEME",
        "CONSOLE_FETCH_SCHEME",
        "ONBOARDING_FETCH_SCHEME",
        "EXCHANGE_CATALOG_URI_SCHEME",
        "BROKER_IN_MEMORY_URI_SCHEME",
        # es-seed's own name for the catalog URI scheme it once copied.
        "CATALOG_URI_SCHEME",
    }
)

#: The forbidden switches the platform still reads, which the platform check
#: skips. It only shrinks: the change that removes a switch from the platform
#: deletes its line here in the same commit, and from then on the platform check
#: refuses any line that names it. One per line, grouped like ``_FORBIDDEN``.
#:
#: The platform check refuses an entry that no Go file under the platform's
#: trees names outside a test, so an entry left behind by the change that
#: removed its last reader fails instead of exempting the name for good. The
#: check sees names, not reads: ``SKIP_SSRF`` and ``ALLOW_INSECURE`` are read by
#: the pinned SDK, so what it finds for them is the platform's comments on the
#: clients the SDK builds.
_STILL_READ = frozenset(
    {
        # The SDK's address guard and plaintext opt-out.
        "SKIP_SSRF",
        "ALLOW_INSECURE",
    }
)

#: The size ``_STILL_READ`` may not exceed. Lower it with the change that
#: removes an entry; never raise it.
_STILL_READ_CEILING = 2

#: The platform's own trees: the services, the shared packages and the deployment.
_PLATFORM_ROOTS = tuple(REPO_ROOT / name for name in ("src", "internal", "deploy"))

_COMPOSE_FILES = sorted(REPO_ROOT.glob("docker-compose.e2e*.yml"))

#: The files outside tests/e2e that start the stack or write what it reads: the
#: root Makefile's e2e targets, the stack script, and the key generators the
#: e2e-keys target runs, which write the edges' env_file inputs.
_LAUNCHERS = (
    REPO_ROOT / "Makefile",
    REPO_ROOT / "scripts" / "e2e-stack.sh",
    REPO_ROOT / "scripts" / "gen-e2e-keys.sh",
    REPO_ROOT / "scripts" / "gen-e2e-signed-directories.sh",
    REPO_ROOT / "scripts" / "gen-examplenews-publisher-key.sh",
)

#: The harness and the stack's own services: tests/e2e beside the repository's
#: compose file, and the harness tree alone inside the runner image.
_E2E_ROOT = Path(__file__).resolve().parent.parent
#: The repository tree, not the runner image: there every file listed must exist.
_ON_HOST = REPOSITORY_CHECKOUT

pytestmark = guard_marks(
    skip_when=not _COMPOSE_FILES,
    reason="no docker-compose.e2e*.yml is beside this harness, and this guard reads them",
)


# ───── The compose check ──────────────────────────────────────────────────────


def _environment_names(value: object) -> list[str]:
    """The variable names an ``environment`` value, or an ``x-`` mapping, sets.

    A map sets its keys. A list sets each entry's name: the text before the first
    ``=``, or the whole entry when it has none, which passes the variable through
    from the shell that runs compose.
    """
    if isinstance(value, dict):
        return [str(key) for key in value]
    if isinstance(value, list):
        return [str(item).split("=", 1)[0].strip() for item in value if isinstance(item, str)]
    return []


def _env_file_paths(value: object) -> list[str]:
    """The paths an ``env_file`` value names: a string, or a list of strings or maps."""
    items = value if isinstance(value, list) else [value]
    paths = []
    for item in items:
        if isinstance(item, str):
            paths.append(item)
        elif isinstance(item, dict) and isinstance(item.get("path"), str):
            paths.append(item["path"])
    return paths


def _dotenv_names(text: str) -> list[str]:
    """The variable names a ``.env`` file sets, ``export`` prefix and comments allowed."""
    names = []
    for line in text.splitlines():
        line = line.strip()
        if not line or line.startswith("#"):
            continue
        line = line.removeprefix("export ").strip()
        names.append(line.split("=", 1)[0].strip())
    return names


def _compose_settings(path: Path, names: frozenset[str]) -> list[str]:
    """Every place ``path``, a compose file, sets one of ``names``."""
    document = yaml.safe_load(path.read_text()) or {}
    found: list[tuple[str, str]] = []
    for key, value in document.items():
        if str(key).startswith("x-"):
            found += [(str(key), name) for name in _environment_names(value)]
    for service, definition in (document.get("services") or {}).items():
        definition = definition or {}
        environment = definition.get("environment")
        found += [(f"{service}.environment", name) for name in _environment_names(environment)]
        for env_file in _env_file_paths(definition.get("env_file")):
            source = path.parent / env_file
            if source.is_file():
                found += [
                    (f"{service}.env_file {env_file}", name)
                    for name in _dotenv_names(source.read_text())
                ]
    return [f"{path.name}: {where}: {name}" for where, name in found if name in names]


def test_no_forbidden_switch_is_set_in_compose() -> None:
    found = [line for path in _COMPOSE_FILES for line in _compose_settings(path, _FORBIDDEN)]
    assert not found, "a forbidden test switch is set:\n" + "\n".join(found)


# ───── The source check ───────────────────────────────────────────────────────


def _text(path: Path) -> str | None:
    """``path``'s contents as UTF-8 text, or None for a file that is not text."""
    try:
        return path.read_text(encoding="utf-8")
    except (UnicodeDecodeError, OSError):
        return None


def _tree_files(root: Path, skip: Iterable[Path] = ()) -> list[Path]:
    """Every file under ``root`` outside a dependency or build-output directory.

    Through the one walk the harness's guards share (``ast_scan.walk``), so this
    guard and the others skip the same directories.
    """
    return walk([root], skip=skip)


#: A word that carries one or more brace alternations, such as
#: ``FORA_WELLKNOWN_{SCHEME,PORT}``: the shell's way of writing several names as one.
_BRACED_WORD = re.compile(r"\w*(?:\{\w*(?:,\w*)+\}\w*)+")
#: One brace alternation inside such a word.
_BRACE = re.compile(r"\{(\w*(?:,\w*)+)\}")


def _expanded(word: str) -> list[str]:
    """The names a word with brace alternations stands for, one alternation after another.

    Each alternation is a flat list of names; a nested one is not expanded.
    """
    brace = _BRACE.search(word)
    if brace is None:
        return [word]
    head, tail = word[: brace.start()], word[brace.end() :]
    return [name for alt in brace.group(1).split(",") for name in _expanded(head + alt + tail)]


def _mentions(text: str, names: frozenset[str]) -> list[tuple[int, str]]:
    """Each line of ``text`` that names one of ``names``, with its line number.

    A name counts when it is written in full, and when it is written inside a
    brace alternation: ``FORA_WELLKNOWN_{SCHEME,PORT}`` names both switches,
    though neither appears in it whole.
    """
    named = re.compile(r"\b(?:" + "|".join(re.escape(n) for n in sorted(names)) + r")\b")

    def names_one(line: str) -> bool:
        spelled = [name for word in _BRACED_WORD.findall(line) for name in _expanded(word)]
        return any(named.search(form) for form in (line, *spelled))

    if not named.search(text) and not _BRACE.search(text):
        return []
    return [(n, line) for n, line in enumerate(text.splitlines(), 1) if names_one(line)]


def _named_in(paths: Iterable[Path], names: frozenset[str]) -> list[str]:
    found = []
    for path in paths:
        text = _text(path)
        if text is not None:
            found += [f"{path}:{n}: {line.strip()}" for n, line in _mentions(text, names)]
    return found


def _names_found(paths: Iterable[Path], names: frozenset[str]) -> set[str]:
    """Which of ``names`` some line of some file in ``paths`` names."""
    found: set[str] = set()
    for path in paths:
        text = _text(path)
        lines = "\n".join(line for _, line in _mentions(text, names)) if text else ""
        found |= {name for name in names - found if _mentions(lines, frozenset({name}))}
    return found


def _build_dockerfiles(compose_files: Iterable[Path]) -> list[Path]:
    """The Dockerfile each service of ``compose_files`` builds from: context, then dockerfile.

    An overlay's ``build:`` that names neither (the CI cache's cache settings) is
    merged onto the base file's, which names the Dockerfile.
    """
    found = []
    for compose in compose_files:
        services = (yaml.safe_load(compose.read_text()) or {}).get("services") or {}
        for service in services.values():
            build = (service or {}).get("build")
            if isinstance(build, str):
                build = {"context": build}
            if isinstance(build, dict) and {"context", "dockerfile"} & build.keys():
                context = compose.parent / str(build.get("context", "."))
                found.append(context / str(build.get("dockerfile", "Dockerfile")))
    return list(dict.fromkeys(found))


def _present(paths: Iterable[Path], *, required: bool) -> list[Path]:
    """The files among ``paths``; with ``required``, a missing one fails the check."""
    paths = list(paths)
    missing = [str(path) for path in paths if not path.is_file()]
    assert not (required and missing), (
        "a file this guard must read is missing; if it was renamed, list the new name:\n"
        + "\n".join(missing)
    )
    return [path for path in paths if path.is_file()]


def test_no_stack_file_names_a_forbidden_switch() -> None:
    sources = _tree_files(_E2E_ROOT, skip=[Path(__file__)])
    assert any(path.name == "conftest.py" for path in sources), f"no harness under {_E2E_ROOT}"
    listed = [*_LAUNCHERS, *_build_dockerfiles(_COMPOSE_FILES)]
    launchers = [*_COMPOSE_FILES, *_present(listed, required=_ON_HOST)]
    found = _named_in(dict.fromkeys([*sources, *launchers]), _FORBIDDEN)
    assert not found, "a forbidden test switch is named:\n" + "\n".join(found)


# ───── The platform check ─────────────────────────────────────────────────────


def _platform_findings(
    roots: Iterable[Path], still_read: frozenset[str], forbidden: frozenset[str]
) -> tuple[list[str], list[str]]:
    """The stale ``still_read`` entries, and each line under ``roots`` naming a removed switch.

    An entry is stale when no Go file outside a test names it. A removed switch
    is one in ``forbidden`` and not in ``still_read``, named on any line of any
    text file.
    """
    sources = [path for root in roots for path in _tree_files(root)]
    assert any(path.suffix == ".go" for path in sources), f"no Go source under {list(roots)}"
    production = [p for p in sources if p.suffix == ".go" and not p.name.endswith("_test.go")]
    stale = sorted(still_read - _names_found(production, still_read))
    return stale, _named_in(sources, forbidden - still_read)


def test_no_platform_file_names_a_removed_switch() -> None:
    assert len(_STILL_READ) <= _STILL_READ_CEILING, (
        f"_STILL_READ holds {len(_STILL_READ)} switches, more than its ceiling of "
        f"{_STILL_READ_CEILING}: the set only shrinks"
    )
    if not _ON_HOST:
        pytest.skip("the platform's trees are not beside this harness")
    missing = [str(root) for root in _PLATFORM_ROOTS if not root.is_dir()]
    assert not missing, (
        "a tree this guard must read is missing; if it was renamed, list the new name:\n"
        + "\n".join(missing)
    )
    assert _STILL_READ <= _FORBIDDEN, sorted(_STILL_READ - _FORBIDDEN)
    stale, found = _platform_findings(_PLATFORM_ROOTS, _STILL_READ, _FORBIDDEN)
    assert not stale, f"_STILL_READ exempts a switch no platform Go source names: {stale}"
    assert not found, "a removed test switch is named in the platform:\n" + "\n".join(found)


# ───── The checks are not vacuous ─────────────────────────────────────────────

_SWITCH = frozenset({"SKIP_SSRF"})


def test_every_compose_form_of_a_setting_is_reported(tmp_path: Path) -> None:
    """Each way compose can set a variable is found, and a comment is not a setting."""
    (tmp_path / "stack.env").write_text("# a comment\nexport SKIP_SSRF=1\n")
    compose = tmp_path / "docker-compose.e2e.yml"
    compose.write_text(
        "\n".join(
            [
                "x-env: &env",
                '  SKIP_SSRF: "true"',
                "services:",
                "  anchored:",
                "    environment:",
                "      <<: *env",
                "  listed:",
                "    environment:",
                "      - SKIP_SSRF=true",
                "  quoted:",
                "    environment:",
                "      - 'SKIP_SSRF=1'",
                "  passed-through:",
                "    environment:",
                "      - SKIP_SSRF",
                "  flow-list:",
                "    environment: [SKIP_SSRF=1]",
                "  flow-map:",
                "    environment: {SKIP_SSRF: '1'}",
                "  from-file:",
                "    env_file: [stack.env]",
                "  commented:",
                "    # SKIP_SSRF is gone: this comment is not a setting.",
                "    environment: {OTHER: '1'}",
            ]
        )
    )
    found = _compose_settings(compose, _SWITCH)
    places = sorted(line.split(": ")[1] for line in found)
    assert places == [
        "anchored.environment",
        "flow-list.environment",
        "flow-map.environment",
        "from-file.env_file stack.env",
        "listed.environment",
        "passed-through.environment",
        "quoted.environment",
        "x-env",
    ], found


def test_a_mention_is_reported_in_any_form() -> None:
    """The source check finds a read, a write and an export, and no longer name."""
    text = "\n".join(
        [
            'os.environ["ALLOW_INSECURE"] = "1"',
            "monkeypatch.setenv('ALLOW_INSECURE', 'true')",
            "export ALLOW_INSECURE=1",
            "NOT_ALLOW_INSECURE_AT_ALL = 1",
        ]
    )
    assert [n for n, _ in _mentions(text, frozenset({"ALLOW_INSECURE"}))] == [1, 2, 3]


def test_a_name_inside_a_brace_alternation_is_reported() -> None:
    """A name written in a shell brace alternation is found, and a longer name is not."""
    switches = frozenset({"FORA_WELLKNOWN_SCHEME", "FORA_WELLKNOWN_PORT"})
    text = "\n".join(
        [
            "// FORA_WELLKNOWN_{SCHEME,PORT} still shape the fetch",
            "# reachable via FORA_WELLKNOWN_{PORT,SCHEME}.",
            "FORA_{WELLKNOWN,OTHER}_{PORT,HOST} is two alternations",
            "FORA_WELLKNOWN_{HOST,PATH} names neither",
            "NOT_FORA_WELLKNOWN_{SCHEME,PORT} is a longer name",
            "FORA_WELLKNOWN_{SCHEME,PORT}_TOO is a longer name",
        ]
    )
    assert [n for n, _ in _mentions(text, switches)] == [1, 2, 3]


def test_every_kind_of_text_file_is_read(tmp_path: Path) -> None:
    """Files of any name are read; binaries and dependency trees are not."""
    planted = {
        "Makefile": "test:\n\tSKIP_SSRF=1 uv run pytest\n",
        "acme/Caddyfile": "{\n\tenv SKIP_SSRF 1\n}\n",
        "service/entrypoint": "#!/bin/sh\nexport SKIP_SSRF=1\n",
        "service/.env": "SKIP_SSRF=1\n",
        "harness/conftest.py": 'os.environ["SKIP_SSRF"] = "1"\n',
    }
    for name, text in planted.items():
        (tmp_path / name).parent.mkdir(parents=True, exist_ok=True)
        (tmp_path / name).write_text(text)
    (tmp_path / "service" / "node_modules").mkdir()
    (tmp_path / "service" / "node_modules" / "dep.js").write_text("env.SKIP_SSRF\n")
    (tmp_path / "service" / "main.wasm").write_bytes(b"\xff\xfeSKIP_SSRF\x00\x81")
    found = _named_in(_tree_files(tmp_path), _SWITCH)
    named = sorted(str(Path(line.split(":", 1)[0]).relative_to(tmp_path)) for line in found)
    assert named == sorted(planted), found


def test_the_dockerfile_a_service_builds_from_is_read(tmp_path: Path) -> None:
    """A switch set in a service's build Dockerfile is found, in both build forms."""
    (tmp_path / "src" / "svc").mkdir(parents=True)
    (tmp_path / "src" / "svc" / "Dockerfile").write_text("FROM base AS e2e\nENV SKIP_SSRF=1\n")
    (tmp_path / "other").mkdir()
    (tmp_path / "other" / "Dockerfile").write_text("FROM base\nENV SKIP_SSRF=1\n")
    compose = tmp_path / "docker-compose.e2e.yml"
    compose.write_text(
        "services:\n"
        "  svc:\n"
        "    build: {context: ., dockerfile: src/svc/Dockerfile, target: e2e}\n"
        "  other:\n"
        "    build: other\n"
        "  pulled:\n"
        "    image: busybox\n"
        "  cached:\n"
        "    build: {cache_from: [a]}\n"
    )
    dockerfiles = _build_dockerfiles([compose])
    assert [p.relative_to(tmp_path).as_posix() for p in dockerfiles] == [
        "src/svc/Dockerfile",
        "other/Dockerfile",
    ]
    assert len(_named_in(dockerfiles, _SWITCH)) == 2


def test_a_missing_launcher_fails_on_the_host(tmp_path: Path) -> None:
    """A launcher renamed without this guard's list fails it; inside the runner it is skipped."""
    kept = tmp_path / "e2e-stack.sh"
    kept.write_text("#!/bin/sh\n")
    renamed_away = tmp_path / "e2e-stack-old.sh"
    with pytest.raises(AssertionError, match="e2e-stack-old.sh"):
        _present([kept, renamed_away], required=True)
    assert _present([kept, renamed_away], required=False) == [kept]


def test_the_platform_check_reports_a_stale_entry_and_a_removed_switch(tmp_path: Path) -> None:
    """An entry only a test names is stale; a removed switch is found in any file, a still-read one is not."""
    root = tmp_path / "src"
    root.mkdir()
    (root / "reader.go").write_text('package x\n\nconst read = "STILL_READ_SWITCH"\n')
    (root / "only_test.go").write_text('package x\n\nconst set = "STALE_SWITCH"\n')
    (root / "CONFIGURATION.md").write_text(
        "Set `REMOVED_SWITCH` to reach a peer.\nSet `STILL_READ_SWITCH` to relax the guard.\n"
    )
    still_read = frozenset({"STILL_READ_SWITCH", "STALE_SWITCH"})
    forbidden = still_read | {"REMOVED_SWITCH"}
    stale, found = _platform_findings([root], still_read, forbidden)
    assert stale == ["STALE_SWITCH"]
    assert [line.rsplit(": ", 1)[-1] for line in found] == ["Set `REMOVED_SWITCH` to reach a peer."]
