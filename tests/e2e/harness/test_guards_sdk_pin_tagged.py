"""Meta-guard — the SDK pin gate's release form, pinned to a tagged prerelease.

The protocol cuts a beta, and then release candidates, before a final, and the
platform pins one: go.mod ``v1.3.0-beta.1``, npm ``1.3.0-beta.1``, PyPI
``1.3.0b1``. A tagged prerelease is a release in the gate's sense -- one tag, one
npm version, one PyPI version -- so the gate checks it in the release form, with
every invariant a final gets. What differs is the spelling: Go and npm write it one
way and PyPI another, and the gate maps the PyPI pin before comparing it.

These cases re-pin the release tree to a beta or a release candidate in each
ecosystem's own spelling, then break one pin at a time. The version literals are
forged tags, served from a module proxy on disk by ``sdk_pin_tagged``, so the cases
neither need the protocol to have published them nor break when it does.

The final-release cases live in test_guards_sdk_pin, and the commit form in
test_guards_sdk_pin_prerelease. All three modules build their trees through
``sdk_pin_tree``, whose docstring lists the environment they need.
"""

from __future__ import annotations

import json
from pathlib import Path

import pytest

from .sdk_pin_tagged import module_proxy_env, repin_release
from .sdk_pin_npm import (
    SDK_ENTRY,
    edit_json,
)
from .sdk_pin_tree import (
    MODULE,
    PYPROJECT,
    SDK_PIN_MARKS,
    build_release_tree,
    fail_lines,
    gate,
    read,
    replace_module_version,
    write,
)

pytestmark = SDK_PIN_MARKS

_BETA = ("v1.3.0-beta.1", "1.3.0b1", "1.3.0-beta.1")
_RC = ("v1.3.0-rc.1", "1.3.0rc1", "1.3.0-rc.1")

# The release spellings the gate's refusals list, for the two labels it maps.
_MAPPED = "X.Y.Z, X.Y.Z-beta.N or X.Y.Z-rc.N for Go and npm, X.Y.Z, X.Y.ZbN or X.Y.ZrcN for PyPI"


@pytest.fixture()
def tree(tmp_path: Path) -> Path:
    """A scratch copy of every file the gate reads, in the release form."""
    return build_release_tree(tmp_path / "repo")


def _repinned(tree: Path, tmp_path: Path, pins: tuple[str, str, str]) -> dict[str, str]:
    """Re-pin ``tree`` to ``pins`` and return the env whose proxy serves go.mod's tag."""
    repin_release(tree, *pins)
    return module_proxy_env(tmp_path, tree, pins[0])


@pytest.mark.parametrize("pins", [_BETA, _RC], ids=["beta", "rc"])
def test_a_consistent_beta_or_rc_tree_passes(
    tree: Path, tmp_path: Path, pins: tuple[str, str, str]
) -> None:
    """Go's -beta.1, npm's -beta.1 and PyPI's b1 are one release, and so are the rc spellings.

    The tag check runs against the forged tag, so this also shows a beta tag is
    checked as the released tag it is.
    """
    result = gate(tree, env=_repinned(tree, tmp_path, pins))
    assert result.returncode == 0, f"consistent tree rejected:\n{result.stdout}\n{result.stderr}"
    go, python, _ = pins
    assert f"release pins agree: go.mod {go} == Python {python}" in result.stdout, result.stdout
    assert f"go.mod pins a released tag (refs/tags/{go})" in result.stdout, result.stdout


def test_a_persistent_goprivate_does_not_send_the_tag_past_the_proxy(
    tree: Path, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    """A developer's go env file cannot route the forged tag around the proxy on disk.

    The go command reads the file GOENV names, which `go env -w` writes, for any
    variable that is unset or empty. This one makes the protocol module private,
    so the go command would fetch it directly instead of asking a proxy, and
    forbids every version control tool for private modules, so a direct fetch
    fails at once. The consistent beta tree passes only if the gate's go command
    never reads that file.
    """
    goenv = tmp_path / "goenv"
    goenv.write_text(f"GOPRIVATE={MODULE}\nGOVCS=private:off\n", encoding="utf-8")
    monkeypatch.setenv("GOENV", str(goenv))

    result = gate(tree, env=_repinned(tree, tmp_path, _BETA))
    assert result.returncode == 0, f"consistent tree rejected:\n{result.stdout}\n{result.stderr}"
    assert "go.mod pins a released tag (refs/tags/v1.3.0-beta.1)" in result.stdout, result.stdout


def test_a_go_beta_against_a_python_final_is_rejected(tree: Path, tmp_path: Path) -> None:
    """1.3.0 is the release the beta precedes, not the beta, and the gate says so alone."""
    result = gate(tree, env=_repinned(tree, tmp_path, ("v1.3.0-beta.1", "1.3.0", "1.3.0-beta.1")))
    assert result.returncode == 1
    failures = fail_lines(result)
    assert (
        failures
        == "FAIL  release pin split-brain: go.mod v1.3.0-beta.1 != Python 1.3.0 — re-pin uniformly"
    ), failures


def test_a_python_beta_against_another_npm_beta_is_rejected(tree: Path, tmp_path: Path) -> None:
    """b1 and -beta.2 are two betas. Go and PyPI agree, so the TypeScript pins are the split."""
    result = gate(tree, env=_repinned(tree, tmp_path, ("v1.3.0-beta.1", "1.3.0b1", "1.3.0-beta.2")))
    assert result.returncode == 1
    failures = fail_lines(result)
    assert "cross-language pin split-brain: go.mod v1.3.0-beta.1" in failures, failures
    assert len(failures.splitlines()) == 1, failures
    assert "release pins agree: go.mod v1.3.0-beta.1 == Python 1.3.0b1" in result.stdout


# go.mod on one tagged prerelease, PyPI and npm on another. Each pair is listed in
# both directions, because a mapping that loses the number or the label maps only
# the Python pin wrongly: the pin whose number is not 1, or whose label is not
# beta, is the one that would then read equal to go.mod.
_GO_ON_ANOTHER = {
    "python-on-a-higher-number": ("v1.3.0-beta.1", "1.3.0b2", "1.3.0-beta.2"),
    "go-on-a-higher-number": ("v1.3.0-beta.2", "1.3.0b1", "1.3.0-beta.1"),
    "python-on-rc": ("v1.3.0-beta.1", "1.3.0rc1", "1.3.0-rc.1"),
    "go-on-rc": ("v1.3.0-rc.1", "1.3.0b1", "1.3.0-beta.1"),
}


@pytest.mark.parametrize("pins", list(_GO_ON_ANOTHER.values()), ids=list(_GO_ON_ANOTHER))
def test_go_on_another_tagged_prerelease_than_python_and_npm_is_rejected(
    tree: Path, tmp_path: Path, pins: tuple[str, str, str]
) -> None:
    """go.mod names one tagged prerelease, PyPI and npm another.

    The Python pin is compared mapped into the Go spelling, and the refusal names
    what it maps to. Two rows differ in the number and two in the label, so both
    halves of the mapping are under test: a mapping that dropped the number, or
    read every label as one, would call one row's pins equal.
    """
    go, python, npm = pins
    result = gate(tree, env=_repinned(tree, tmp_path, pins))
    assert result.returncode == 1
    assert fail_lines(result).splitlines() == [
        f"FAIL  release pin split-brain: go.mod {go} != Python {python}, which is {npm} in"
        " the Go and npm spelling — re-pin uniformly",
        f"FAIL  cross-language pin split-brain: go.mod {go}, but src/edge={npm}"
        f" fastly-edge={npm} — re-pin every manifest to one release",
    ], result.stdout


def test_a_beta_lock_keeping_the_previous_integrity_is_rejected(tree: Path, tmp_path: Path) -> None:
    """One lock moved to the beta's version and kept the last release's tarball hash.

    Every version string in the tree names the beta. Only the two integrities
    differ, because src/edge's entry was edited rather than regenerated.
    """
    lock = "src/edge/package-lock.json"
    stale = json.loads(read(tree, lock))["packages"][SDK_ENTRY]["integrity"]
    env = _repinned(tree, tmp_path, _BETA)
    edit_json(tree, lock, lambda doc: doc["packages"][SDK_ENTRY].update(integrity=stale))

    result = gate(tree, env=env)
    assert result.returncode == 1
    failures = fail_lines(result)
    assert f"package-locks disagree on the SDK tarball: src/edge records {stale}" in failures, (
        failures
    )
    assert len(failures.splitlines()) == 1, failures


# Each Python pin PEP 440 accepts but does not write, the tree it is written into,
# and the normalized pin the refusal must name. The rows cover the separators, a
# leading zero, case, and the rc aliases PEP 440 normalizes.
_SPELLINGS = {
    "1.3.0-beta.1": (_BETA, "1.3.0b1"),
    "1.3.0.beta1": (_BETA, "1.3.0b1"),
    "1.3.0b01": (_BETA, "1.3.0b1"),
    "1.3.0C1": (_RC, "1.3.0rc1"),
    "1.3.0-preview.1": (_RC, "1.3.0rc1"),
}


@pytest.mark.parametrize("written", list(_SPELLINGS))
def test_a_python_pin_pep_440_does_not_write_is_refused_naming_the_pin_to_write(
    tree: Path, tmp_path: Path, written: str
) -> None:
    """PyPI records 1.3.0-beta.1 as 1.3.0b1, and the pin must say so.

    uv accepts the other spelling and locks the normalized one, so the lock is
    right and the pyproject is not. The message names the pin to write, and the
    lock is compared on what it holds rather than sent back to `uv lock`: the two
    spelling refusals are the only failures.
    """
    pins, normalized = _SPELLINGS[written]
    env = _repinned(tree, tmp_path, pins)
    write(tree, PYPROJECT, read(tree, PYPROJECT).replace(f"=={normalized}", f"=={written}"))

    result = gate(tree, env=env)
    assert result.returncode == 1
    assert fail_lines(result).splitlines() == [
        f"FAIL  tests/e2e/pyproject.toml: {dep}=={written} is not PEP 440's normalized"
        f" spelling — PyPI and uv.lock record this release as {normalized}, so pin"
        f" =={normalized}. The Go and npm spelling of a tagged prerelease is not the PyPI one."
        for dep in ("fora-protocol-sdk", "fora-protocol")
    ], result.stdout
    for dep in ("fora-protocol-sdk", "fora-protocol"):
        assert (
            f"uv.lock: {dep} resolves at the tests/e2e/pyproject.toml pin ({normalized})"
            in result.stdout
        ), result.stdout


@pytest.mark.parametrize("dep", ["fora-protocol", "fora-protocol-sdk"])
def test_one_misspelled_python_pin_fails_the_pair_and_its_spelling(
    tree: Path, tmp_path: Path, dep: str
) -> None:
    """One Python pin in the Go spelling beside one in PyPI's fails twice.

    Both pins name one release, but the pair check compares them as written, so it
    fails, naming both. The spelling refusal names the pin to write. The lock is
    compared with each pin normalized, so it passes for both distributions.
    """
    env = _repinned(tree, tmp_path, _BETA)
    pyproject = read(tree, PYPROJECT)
    respelled = pyproject.replace(f'"{dep}==1.3.0b1"', f'"{dep}==1.3.0-beta.1"')
    assert respelled != pyproject, f"the beta tree does not pin {dep}==1.3.0b1"
    write(tree, PYPROJECT, respelled)
    pins = {"fora-protocol": "1.3.0b1", "fora-protocol-sdk": "1.3.0b1", dep: "1.3.0-beta.1"}

    result = gate(tree, env=env)
    assert result.returncode == 1
    assert fail_lines(result).splitlines() == [
        "FAIL  tests/e2e/pyproject.toml: fora-protocol"
        f" {pins['fora-protocol']} != fora-protocol-sdk {pins['fora-protocol-sdk']}",
        f"FAIL  tests/e2e/pyproject.toml: {dep}==1.3.0-beta.1 is not PEP 440's normalized"
        " spelling — PyPI and uv.lock record this release as 1.3.0b1, so pin ==1.3.0b1."
        " The Go and npm spelling of a tagged prerelease is not the PyPI one.",
    ], result.stdout
    for name in ("fora-protocol-sdk", "fora-protocol"):
        assert (
            f"uv.lock: {name} resolves at the tests/e2e/pyproject.toml pin (1.3.0b1)"
            in result.stdout
        ), result.stdout


def test_a_python_pin_not_in_the_x_y_z_form_is_refused(tree: Path, tmp_path: Path) -> None:
    """``==1.3`` is refused, because X.Y.Z is the only release form the gate maps.

    PEP 440 reads ``1.3`` as the release 1.3.0, so the refusal does not call it
    something other than a release: it names the form and lists the spellings the
    gate maps.
    """
    env = _repinned(tree, tmp_path, _BETA)
    write(tree, PYPROJECT, read(tree, PYPROJECT).replace("==1.3.0b1", "==1.3"))

    result = gate(tree, env=env)
    assert result.returncode == 1
    failures = fail_lines(result)
    for dep in ("fora-protocol-sdk", "fora-protocol"):
        assert (
            f"FAIL  tests/e2e/pyproject.toml: {dep}==1.3 is not in the X.Y.Z form, the only"
            f" release form this gate maps — the mapped spellings are {_MAPPED}"
        ) in failures.splitlines(), failures
    assert "split-brain" not in failures, failures


def test_a_go_mod_version_that_is_not_a_release_is_refused(tree: Path, tmp_path: Path) -> None:
    """go.mod's ``v1.3`` is neither a release nor a pseudo-version, and the gate says so.

    The version is not compared with the Python pin, because it names no release
    the mapping covers; the other sections still report the version they cannot
    resolve.
    """
    env = _repinned(tree, tmp_path, _BETA)
    write(tree, "go.mod", replace_module_version(read(tree, "go.mod"), "v1.3"))

    result = gate(tree, env=env)
    assert result.returncode == 1
    failures = fail_lines(result)
    assert (
        "FAIL  go.mod requires v1.3, which is neither a release nor a pseudo-version — the"
        f" mapped spellings are {_MAPPED}"
    ) in failures.splitlines(), failures
    assert "release pin split-brain" not in failures, failures


def test_a_tagged_prerelease_label_other_than_beta_or_rc_is_rejected(
    tree: Path, tmp_path: Path
) -> None:
    """An alpha is spelled consistently here and still refused, by its label.

    The tag resolves, so the refusal is the label and not the lookup: no mapping
    between -alpha.1 and a1 has been checked, and the gate does not assume one.
    """
    env = _repinned(tree, tmp_path, ("v1.3.0-alpha.1", "1.3.0a1", "1.3.0-alpha.1"))

    result = gate(tree, env=env)
    assert result.returncode == 1
    failures = fail_lines(result)
    assert "go.mod requires v1.3.0-alpha.1, whose tagged prerelease label 'alpha.1'" in failures, (
        failures
    )
    assert "fora-protocol-sdk==1.3.0a1 carries the tagged prerelease label 'a1'" in failures, (
        failures
    )
    assert "go.mod pins a released tag (refs/tags/v1.3.0-alpha.1)" in result.stdout, result.stdout
