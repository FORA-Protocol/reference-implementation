"""What the key writers and readers leave at a key's path, and what they refuse.

Each test runs the real entry point, a script, a ``make`` target, the key
library, a staging driver or the function both staging drivers sign through,
against a scratch directory. It then checks the file left at the key's path (its
mode, its owner, that it is a key), how the run ended (its exit status and its
message) or, for the signer, the signature it makes. Nothing here reads the
scripts' source.

The scripts are not in the e2e runner image (of scripts/ it carries only the key
library), so the suite runs in the host tier.
"""

from __future__ import annotations

import json
import os
import stat
import subprocess
import sys
from collections.abc import Mapping
import threading
from pathlib import Path
from typing import IO, Any

import pytest
from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PublicKey
from fora_sdk.b64 import b64url_decode

from .conftest import REPO_ROOT
from .guard_harness import (
    GATE_TIMEOUT,
    REPOSITORY_CHECKOUT,
    guard_marks,
    run_command,
    run_gate,
    stub_commands_env,
)
from .httpsig_signer import staging_agent_signer
from .script_lib import SCRIPT_LIB, key_library
from .wba_oracle import verify

_E2E = REPO_ROOT / "tests" / "e2e"
_STAGING_DRIVER = _E2E / "register_staging_agent.py"

pytestmark = guard_marks(skip_when=not REPOSITORY_CHECKOUT)


def _keyfile_text() -> str:
    """A keyfile in the harness format, for a key that was never published."""
    seed, public = key_library.generate_seed_pub_b64()
    return json.dumps({"kid": "agent.foramcp.org", "private_key": seed, "public_key": public})


def _register_staging_agent(key: Path) -> subprocess.CompletedProcess[str]:
    """Run the staging registration driver with its agent key at ``key``.

    The Exchange URL names a host that cannot resolve (RFC 6761 reserves
    ``.invalid``). The key is read before any request is built, so a refused key
    ends the run before the driver says it is registering.
    """
    env = {
        **os.environ,
        "FORA_STAGING_EXCHANGE_URL": "https://exchange.invalid",
        "FORA_STAGING_AGENT_KEY": str(key),
    }
    return run_command([sys.executable, str(_STAGING_DRIVER)], env=env, cwd=_E2E)


# ───── The staging agent key ──────────────────────────────────────────────────


def test_the_staging_driver_refuses_an_agent_key_others_can_read(tmp_path: Path) -> None:
    key = tmp_path / "agent-key.json"
    key_library.write_kept_key(key, _keyfile_text(), key_library.KeyKind.FIXTURE)
    done = _register_staging_agent(key)
    assert done.returncode != 0, done.stdout
    assert "is mode 0644; this key is kept only at 0600" in done.stderr, done.stderr
    assert "registering billing account" not in done.stderr, "a request was started"


def test_the_staging_driver_reads_an_owner_only_agent_key_before_registering(
    tmp_path: Path,
) -> None:
    key = tmp_path / "agent-key.json"
    key_library.write_kept_key(key, _keyfile_text(), key_library.KeyKind.PRIVATE)
    done = _register_staging_agent(key)
    assert "registering billing account at exchange.invalid" in done.stderr, done.stderr


def test_the_staging_agent_signs_with_the_key_its_keyfile_holds(tmp_path: Path) -> None:
    """staging_agent_signer, the function both staging drivers sign through, names the
    keyfile's kid and signs with the file's key: the signature verifies against the
    keyfile's own public key, under the keyfile's directory as its Signature-Agent.
    It checks that function, not the drivers, which no test runs against a deployed
    Exchange."""
    key = tmp_path / "agent-key.json"
    text = _keyfile_text()
    keyfile = json.loads(text)
    key_library.write_kept_key(key, text, key_library.KeyKind.PRIVATE)
    kid, signer = staging_agent_signer(key)
    assert kid == keyfile["kid"], kid
    url = "https://exchange.foramcp.org/fora.v1.ExchangeService/Register"
    signed = signer.sign_outbound(method="POST", url=url, body=b"{}", authorization="")
    public = Ed25519PublicKey.from_public_bytes(b64url_decode(keyfile["public_key"]))
    result = verify(signed.headers, "POST", url, b"{}", public)
    assert result.ok, f"{result.failed}: {result.detail}"
    assert result.signature_agent == f"https://{keyfile['kid']}", result.signature_agent


def test_the_staging_driver_refuses_a_link_in_place_of_its_agent_key(tmp_path: Path) -> None:
    real = tmp_path / "real-key.json"
    key_library.write_kept_key(real, _keyfile_text(), key_library.KeyKind.PRIVATE)
    key = tmp_path / "agent-key.json"
    key.symlink_to(real)
    done = _register_staging_agent(key)
    assert done.returncode != 0, done.stdout
    assert "is a link, so it is no key to keep" in done.stderr, done.stderr
    assert "registering billing account" not in done.stderr, "a request was started"


def test_the_staging_driver_says_what_to_run_when_its_agent_key_is_missing(
    tmp_path: Path,
) -> None:
    done = _register_staging_agent(tmp_path / "agent-key.json")
    assert done.returncode != 0, done.stdout
    assert "run gen-keys.sh" in done.stderr, done.stderr


# ───── The key library: a key it cannot keep ──────────────────────────────────
#
# A private key is kept only as a non-empty regular 0600 file; anything else
# stops the run with what to do and is left as it was. An e2e fixture is test
# material at 0644: one at any other mode, or not a regular file, is replaced by
# a fresh key under a lock on its directory.


#: What a planted link points at: a valid owner-only key, so a writer that followed
#: the link would find a key it could keep, and only refusing the link refuses it.
_LINKED_KEY = _keyfile_text()

#: The mode each planted form is left at, which a refused run must not change.
_PLANTED_MODE = {"readable": 0o644, "synced": 0o666, "empty": 0o600, "group-readable": 0o640}


def _plant(path: Path, form: str) -> None:
    """Leave ``form`` at ``path``: a key others can read, an empty file, a FIFO or a link."""
    path.parent.mkdir(parents=True, exist_ok=True)
    if form == "readable":
        path.write_text("an earlier run's key\n")
        path.chmod(0o644)
    elif form == "synced":
        path.write_text("an earlier run's key\n")
        path.chmod(0o666)
    elif form == "group-readable":
        # The caller's umask would narrow the create mode, so it is set to one
        # that leaves 0640 whole for the create, and put back.
        previous = os.umask(0o027)
        try:
            fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o640)
        finally:
            os.umask(previous)
        with os.fdopen(fd, "w") as handle:
            handle.write("an earlier run's key\n")
    elif form == "empty":
        os.close(os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600))
    elif form == "fifo":
        os.mkfifo(path, 0o600)
    elif form == "directory":
        path.mkdir()
    elif form == "link":
        elsewhere = path.with_name("elsewhere")
        key_library.write_kept_key(elsewhere, _LINKED_KEY, key_library.KeyKind.PRIVATE)
        path.symlink_to(elsewhere)
    else:
        raise ValueError(form)


def _left_as_planted(path: Path, form: str) -> bool:
    """Whether ``path`` still holds what :func:`_plant` left there, at the same mode."""
    info = path.lstat()
    if form == "fifo":
        return stat.S_ISFIFO(info.st_mode)
    if form == "directory":
        return stat.S_ISDIR(info.st_mode) and not any(path.iterdir())
    if form == "link":
        elsewhere = path.with_name("elsewhere")
        return (
            path.is_symlink() and elsewhere.read_text() == _LINKED_KEY and _mode(elsewhere) == 0o600
        )
    if stat.S_IMODE(info.st_mode) != _PLANTED_MODE[form]:
        return False
    if form == "empty":
        return stat.S_ISREG(info.st_mode) and info.st_size == 0
    return path.read_text() == "an earlier run's key\n"


def _link_scripts(root: Path) -> None:
    """Make ``root`` a scratch root: the repository's ``scripts/`` linked in, once.

    A key-gen script writes under the root its own path names, so it writes here.
    """
    if not (root / "scripts").exists():
        (root / "scripts").symlink_to(REPO_ROOT / "scripts")


def _run_script(
    root: Path, name: str, *args: str, env: dict[str, str] | None = None
) -> subprocess.CompletedProcess[str]:
    """Run ``scripts/<name>`` of the scratch root ``root`` through ``run_gate``.

    ``env`` holds the script's own settings, added to this process's environment.
    """
    _link_scripts(root)
    full_env = {**os.environ, **env} if env else None
    return run_gate(root, name, reads_root=False, args=args, env=full_env)


def _mode(path: Path) -> int:
    return stat.S_IMODE(path.lstat().st_mode)


_RELAY_KEY = Path("deploy/broker/broker-key.json")


@pytest.mark.parametrize("form", ["readable", "empty", "fifo", "link", "directory"])
def test_the_relay_key_script_refuses_a_private_key_it_cannot_keep(
    tmp_path: Path, form: str
) -> None:
    key = tmp_path / _RELAY_KEY
    _plant(key, form)
    done = _run_script(tmp_path, "gen-broker-relay-key.sh")
    assert done.returncode != 0, done.stdout
    assert "run again" in done.stderr, done.stderr
    assert _left_as_planted(key, form)


def test_the_relay_key_script_writes_a_0600_key_and_keeps_it(tmp_path: Path) -> None:
    key = tmp_path / _RELAY_KEY
    made = _run_script(tmp_path, "gen-broker-relay-key.sh")
    assert made.returncode == 0, made.stderr
    assert _mode(key) == 0o600
    first = key.read_text()
    again = _run_script(tmp_path, "gen-broker-relay-key.sh")
    assert again.returncode == 0 and "kept existing" in again.stdout, again.stderr
    assert key.read_text() == first and _mode(key) == 0o600


def test_the_relay_key_script_rotates_a_key_it_cannot_keep_when_asked(tmp_path: Path) -> None:
    key = tmp_path / _RELAY_KEY
    _plant(key, "readable")
    done = _run_script(tmp_path, "gen-broker-relay-key.sh", env={"BROKER_RELAY_ROTATE": "1"})
    assert done.returncode == 0, done.stderr
    assert _mode(key) == 0o600 and "an earlier run" not in key.read_text()


_FIXTURE = Path("tests/e2e/harness/fixtures/test_signer_key.json")


@pytest.mark.parametrize("form", ["synced", "empty", "fifo", "link"])
def test_an_e2e_fixture_that_cannot_be_kept_is_replaced_by_a_fresh_key(
    tmp_path: Path, form: str
) -> None:
    fixture = tmp_path / _FIXTURE
    _plant(fixture, form)
    done = _run_script(tmp_path, "gen-e2e-keys.sh")
    assert done.returncode == 0, done.stderr
    assert fixture.is_file() and not fixture.is_symlink()
    assert _mode(fixture) == 0o644
    assert "private_key" in json.loads(fixture.read_text())
    if form == "link":
        assert fixture.with_name("elsewhere").read_text() == _LINKED_KEY, "written through the link"


def test_an_e2e_fixture_path_holding_a_directory_stops_the_run(tmp_path: Path) -> None:
    """A fixture is replaced, but never by renaming over a directory."""
    fixture = tmp_path / _FIXTURE
    _plant(fixture, "directory")
    done = _run_script(tmp_path, "gen-e2e-keys.sh")
    assert done.returncode != 0 and "is a directory" in done.stderr, done.stderr
    assert "run again" in done.stderr, done.stderr
    assert _left_as_planted(fixture, "directory")


def test_an_e2e_fixture_at_0644_is_kept(tmp_path: Path) -> None:
    fixture = tmp_path / _FIXTURE
    assert _run_script(tmp_path, "gen-e2e-keys.sh").returncode == 0
    first = fixture.read_text()
    again = _run_script(tmp_path, "gen-e2e-keys.sh")
    assert again.returncode == 0, again.stderr
    assert fixture.read_text() == first and _mode(fixture) == 0o644


#: A run that imports the library, says it is ready, and makes the fixture only
#: once the test releases it, so every run reaches the check at the same moment.
_RACER = """
import sys
sys.path.insert(0, sys.argv[1])
from ed25519_keys import KeyKind, materialize_keypair
print("ready", flush=True)
sys.stdin.readline()
print(materialize_keypair(sys.argv[2], "agent.foramcp.org", KeyKind.FIXTURE).public_key)
"""


def _drain(stream: IO[str] | None) -> str:
    assert stream is not None
    return stream.read()


def test_concurrent_runs_replace_an_unkept_fixture_once_and_read_back_one_key(
    tmp_path: Path,
) -> None:
    """Several e2e stacks of one checkout can come up at once, each minting keys.

    Without the directory lock each run replaces the file and reads back its own
    key; with eight runs released together that fails on every run seen so far.
    """
    fixture = tmp_path / "agent_key.json"
    _plant(fixture, "synced")
    runs = [
        subprocess.Popen(
            [sys.executable, "-c", _RACER, str(SCRIPT_LIB), str(fixture)],
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
        )
        for _ in range(8)
    ]
    try:
        for proc in runs:
            assert proc.stdout is not None and proc.stdout.readline().strip() == "ready"
        for proc in runs:
            assert proc.stdin is not None
            proc.stdin.write("go\n")
            proc.stdin.close()
        # wait, not communicate: communicate flushes stdin, which is closed by
        # now. Each run prints one line, far below a pipe's buffer.
        for proc in runs:
            proc.wait(timeout=GATE_TIMEOUT)
        outputs = [(_drain(proc.stdout), _drain(proc.stderr)) for proc in runs]
    finally:
        for proc in runs:
            proc.kill()
            proc.wait()
    assert all(proc.returncode == 0 for proc in runs), [err for _, err in outputs]
    read = {out.strip() for out, _ in outputs}
    assert read == {json.loads(fixture.read_text())["public_key"]}, (
        "two runs derived their files from different keys"
    )


# ───── The shell writer: a key is owner-only from its first byte ──────────────
#
# umask 077 applies only to a file being created, and openssl keeps the mode of
# a file it overwrites. Each script below once wrote a key with umask 077 into
# a name an earlier run could have left at another mode, or set a wide mode on
# the key itself.

_CONSOLE_KEYGEN = REPO_ROOT / "deploy" / "console-keys" / "keygen.sh"
_PRIVATE_KEY_LIB = REPO_ROOT / "scripts" / "lib" / "private-key.sh"
_SYSTEM_KEY = REPO_ROOT / "deploy" / "zitadel" / "bootstrap" / "system-key.sh"
#: Where rotate-keys.sh copies the new RSA public key, under PI_TERRAFORM_ROOT.
_CLOUDFRONT_KEY_DIR = Path("AWS/global/aws-fora-demo-cloudfront/keys")
#: The first line of the PKCS#8 PEM openssl genpkey writes. It is built from its
#: label, so this file carries no header the secret scanner reads as the start of
#: a private key.
_PKCS8_LABEL = "PRIVATE KEY"
_PKCS8_HEADER = f"-----BEGIN {_PKCS8_LABEL}-----"


def _sh(
    script: Path, *args: str, env: dict[str, str] | None = None
) -> subprocess.CompletedProcess[str]:
    """Run ``script`` with ``sh`` and ``args``; ``env`` is added to this process's environment."""
    return run_command(["sh", str(script), *args], env={**os.environ, **(env or {})})


def _with_key_library(
    body: str, *args: str, env: Mapping[str, str] | None = None
) -> subprocess.CompletedProcess[str]:
    """Run the shell ``body`` with scripts/lib/private-key.sh sourced; ``$1``... are ``args``.

    ``env`` is a complete environment, this process's when it is omitted.
    """
    return run_command(["sh", "-c", f'. "$0" && {body}', str(_PRIVATE_KEY_LIB), *args], env=env)


def _make_dev_keys(root: Path) -> subprocess.CompletedProcess[str]:
    """``make dev-keys`` from the scratch root ``root``, with the repository's scripts linked in."""
    _link_scripts(root)
    return run_command(["make", "-s", "-f", str(REPO_ROOT / "Makefile"), "dev-keys"], cwd=root)


def test_the_console_keygen_writes_a_service_key_the_console_reads(tmp_path: Path) -> None:
    """Only root can give a file to root. As root the key is root's, read by the
    console's group 65532 at 0640; as anyone else the run fails at that step with
    nothing at the key's path."""
    key = tmp_path / "console-signing-key.pem"
    done = _sh(_CONSOLE_KEYGEN, env={"KEY_DIR": str(tmp_path)})
    if os.geteuid() == 0:
        assert done.returncode == 0, done.stderr
        assert _mode(key) == 0o640
        assert (key.stat().st_uid, key.stat().st_gid) == (0, 65532)
        assert key.read_text().startswith(_PKCS8_HEADER)
    else:
        assert done.returncode != 0 and "write_service_key: could not give" in done.stderr, (
            done.stderr
        )
        assert list(tmp_path.iterdir()) == [], "a key or a temporary file was left"


def test_the_system_key_is_owner_only_after_an_interrupted_run(tmp_path: Path) -> None:
    key = tmp_path / "private.pem"
    leftover = tmp_path / "private.pem.tmp"
    leftover.write_text("")
    leftover.chmod(0o644)
    done = _sh(_SYSTEM_KEY, str(key), str(tmp_path / "public.pem"))
    assert done.returncode == 0, done.stderr
    assert _mode(key) == 0o600
    assert key.read_text().startswith(_PKCS8_HEADER)


def test_rotate_keys_writes_owner_only_keys_over_files_an_earlier_run_left(
    tmp_path: Path,
) -> None:
    staging = tmp_path / "staging"
    staging.mkdir()
    for name in ("ed25519-private.pem", "rsa-private.pem"):
        (staging / name).write_text("an earlier run's key\n")
        (staging / name).chmod(0o644)
    terraform = tmp_path / "terraform"
    (terraform / _CLOUDFRONT_KEY_DIR).mkdir(parents=True)
    done = _run_script(
        tmp_path,
        "rotate-keys.sh",
        "generate",
        f"--staging={staging}",
        env={"PI_TERRAFORM_ROOT": str(terraform)},
    )
    assert done.returncode == 0, done.stderr
    for name in ("ed25519-private.pem", "rsa-private.pem"):
        assert _mode(staging / name) == 0o600, name
        assert (staging / name).read_text().startswith("-----BEGIN"), name
    assert sorted(p.name for p in staging.iterdir()) == [
        "ed25519-private.pem",
        "rsa-private.pem",
        "rsa-public.pem",
    ], "a temporary file was left"


def test_make_dev_keys_refuses_a_directory_at_a_key_path(tmp_path: Path) -> None:
    """The shell writer refuses a directory, which a rename would put the key inside."""
    key = tmp_path / "deploy" / "dev-keys" / "ed25519-private.pem"
    key.parent.mkdir(parents=True)
    _plant(key, "directory")
    done = _make_dev_keys(tmp_path)
    assert done.returncode != 0 and "is a directory" in done.stderr, done.stderr
    assert _left_as_planted(key, "directory")


@pytest.mark.parametrize("earlier", [False, True], ids=["fresh", "over-0644-files"])
def test_make_dev_keys_writes_owner_only_keys(tmp_path: Path, earlier: bool) -> None:
    """``make dev-keys`` from a scratch root with the repository's scripts linked in."""
    keys = [
        tmp_path / "deploy" / "dev-keys" / name
        for name in ("ed25519-private.pem", "rsa-private.pem")
    ]
    if earlier:
        for key in keys:
            key.parent.mkdir(parents=True, exist_ok=True)
            key.write_text("an earlier run's key\n")
            key.chmod(0o644)
    done = _make_dev_keys(tmp_path)
    assert done.returncode == 0, done.stderr
    for key in keys:
        assert _mode(key) == 0o600, key.name
        assert key.read_text().startswith(_PKCS8_HEADER), key.name


# ───── The shell writer's temporary file ───────────────────────────────────────

#: A mktemp that keeps mktemp's contract, an exclusive create (or, with -u, only a
#: name), but always picks the name ``<template>.planted``, so a test can plant a
#: link at the name the writer will be handed.
_FIXED_NAME_MKTEMP = """
exec python3 - "$@" <<'PY'
import os, sys
args = sys.argv[1:]
name = [a for a in args if a != "-u"][-1].replace("XXXXXX", "planted")
if "-u" not in args:
    os.close(os.open(name, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600))
print(name)
PY
"""


def _read_fifo(fifo: Path, received: list[bytes], stop: threading.Event) -> None:
    """Read what anyone writes to ``fifo``, open after open, until ``stop`` is set."""
    while not stop.is_set():
        with open(fifo, "rb") as reader:
            received.append(reader.read())


def test_a_link_at_the_temporary_name_never_receives_the_key(tmp_path: Path) -> None:
    """The writer creates its temporary file exclusively: a link someone planted at
    the name, here to a FIFO they read from, makes the write fail before any key is
    written. A shell's noclobber alone would not stop it: noclobber refuses only an
    existing regular file, and opens a FIFO behind a link."""
    key = tmp_path / "private.pem"
    fifo = tmp_path / "theirs"
    os.mkfifo(fifo, 0o600)
    (tmp_path / "private.pem.planted").symlink_to(fifo)
    received: list[bytes] = []
    stop = threading.Event()
    reader = threading.Thread(target=_read_fifo, args=(fifo, received, stop), daemon=True)
    reader.start()
    env = stub_commands_env(tmp_path, {"mktemp": _FIXED_NAME_MKTEMP})
    try:
        done = _with_key_library(
            'write_private_key "$1" printf "the secret key"', str(key), env=env
        )
    finally:
        stop.set()
        # Release a reader still waiting for a writer, so the thread ends.
        os.close(os.open(fifo, os.O_RDWR | os.O_NONBLOCK))
        reader.join(timeout=5)
    assert b"the secret key" not in b"".join(received), "the key reached the planted link"
    assert done.returncode != 0, done.stdout
    assert "write_private_key: could not create a file beside" in done.stderr, done.stderr
    assert not key.exists()


@pytest.mark.parametrize("earlier", [False, True], ids=["nothing-there", "over-a-kept-key"])
def test_a_key_command_that_fails_leaves_the_key_path_as_it_was(
    tmp_path: Path, earlier: bool
) -> None:
    """A key command that fails after writing part of its output leaves the key's
    path as it was: a kept key keeps its bytes and its mode, an absent one stays
    absent, and no temporary file is left beside it. make dev-keys and rotate-keys.sh
    write over a key an earlier run left, so a failed openssl must never put a
    partial key in its place."""
    key = tmp_path / "private.pem"
    text = _keyfile_text()
    if earlier:
        key_library.write_kept_key(key, text, key_library.KeyKind.PRIVATE)
    done = _with_key_library('write_private_key "$1" sh -c "printf partial; exit 1"', str(key))
    assert done.returncode != 0, done.stdout
    assert f"write_private_key: could not write {key}" in done.stderr, done.stderr
    if earlier:
        assert key.read_text() == text and _mode(key) == 0o600
    else:
        assert not key.exists()
    left = sorted(p.name for p in tmp_path.iterdir())
    assert left == (["private.pem"] if earlier else []), f"a temporary file was left: {left}"


# ───── The shell keep check: a script keeps only a non-empty 0600 key ─────────


@pytest.mark.parametrize("form", ["readable", "empty", "fifo", "link"])
def test_the_system_key_refuses_a_key_path_it_cannot_keep(tmp_path: Path, form: str) -> None:
    key = tmp_path / "private.pem"
    _plant(key, form)
    done = _sh(_SYSTEM_KEY, str(key), str(tmp_path / "public.pem"))
    assert done.returncode == 1, done.stderr
    assert "run again" in done.stderr, done.stderr
    assert _left_as_planted(key, form)


def test_the_system_key_keeps_its_0600_key(tmp_path: Path) -> None:
    key = tmp_path / "private.pem"
    assert _sh(_SYSTEM_KEY, str(key), str(tmp_path / "public.pem")).returncode == 0
    first = key.read_text()
    again = _sh(_SYSTEM_KEY, str(key), str(tmp_path / "public.pem"))
    assert again.returncode == 0, again.stderr
    assert key.read_text() == first and _mode(key) == 0o600


@pytest.mark.parametrize("form", ["readable", "empty", "fifo", "link"])
def test_the_console_keygen_refuses_a_key_path_it_cannot_keep(tmp_path: Path, form: str) -> None:
    key = tmp_path / "console-signing-key.pem"
    _plant(key, form)
    done = _sh(_CONSOLE_KEYGEN, env={"KEY_DIR": str(tmp_path)})
    assert done.returncode == 1, done.stderr
    assert "run again" in done.stderr, done.stderr
    assert _left_as_planted(key, form)


def test_the_console_keygen_keeps_only_a_key_root_owns_for_the_console(tmp_path: Path) -> None:
    """As root, a 0640 root:65532 key is kept byte for byte. As anyone else, the
    0640 key a run can leave is this user's, not root's, and it is refused."""
    key = tmp_path / "console-signing-key.pem"
    _plant(key, "group-readable")
    if os.geteuid() == 0:
        os.chown(key, 0, 65532)
    done = _sh(_CONSOLE_KEYGEN, env={"KEY_DIR": str(tmp_path)})
    if os.geteuid() == 0:
        assert done.returncode == 0 and "kept existing" in done.stdout, done.stderr
    else:
        assert done.returncode == 1 and "kept only as 0:65532" in done.stderr, done.stderr
    assert _left_as_planted(key, "group-readable")


# ───── mint-signed-url signs only with a key it keeps ─────────────────────────


def _mint_signed_url(key: Path) -> subprocess.CompletedProcess[str]:
    return run_command(
        [sys.executable, str(REPO_ROOT / "scripts" / "mint-signed-url.py"), "/a", f"--key={key}"]
    )


def _rsa_key(tmp_path: Path) -> Path:
    # An RSA key written as rotate-keys.sh writes it, through write_private_key.
    key = tmp_path / "rsa-private.pem"
    made = _with_key_library('write_private_key "$1" openssl genrsa 2048', str(key))
    assert made.returncode == 0, made.stderr
    return key


def test_mint_signed_url_signs_with_an_owner_only_key(tmp_path: Path) -> None:
    key = _rsa_key(tmp_path)
    done = _mint_signed_url(key)
    assert done.returncode == 0, done.stderr
    assert done.stdout.startswith("/a?Expires=") and "&Signature=" in done.stdout


def test_mint_signed_url_refuses_a_key_others_can_read(tmp_path: Path) -> None:
    key = _rsa_key(tmp_path)
    key.chmod(0o644)
    done = _mint_signed_url(key)
    assert done.returncode != 0, done.stdout
    assert "is mode 0644; this key is kept only at 0600" in done.stderr, done.stderr
    assert "Signature=" not in done.stdout


# ───── Each kind's owner and mode, stated in shell and in Python ──────────────


@pytest.mark.parametrize(
    ("name", "python"),
    [
        ("PRIVATE_KEY_MODE", f"{key_library.KeyKind.PRIVATE.mode:o}"),
        ("SERVICE_KEY_MODE", f"{key_library.KeyKind.SERVICE.mode:o}"),
        ("SERVICE_KEY_OWNER", "%d:%d" % key_library.SERVICE_KEY_OWNER),
    ],
)
def test_the_shell_and_python_state_each_kinds_mode_and_owner_once(name: str, python: str) -> None:
    """Each constant private-key.sh states equals the key library's statement of it."""
    done = _with_key_library(f'echo "${name}"')
    assert done.returncode == 0, done.stderr
    assert done.stdout.strip() == python


def test_python_reads_a_service_key_only_as_root_and_the_services_group(tmp_path: Path) -> None:
    """A 0640 key this user owns is refused; as root, the same key given to root and
    65532 is read."""
    key = tmp_path / "service.pem"
    _plant(key, "group-readable")
    if os.geteuid() == 0:
        os.chown(key, 0, 65532)
        assert (
            key_library.read_kept_key(key, key_library.KeyKind.SERVICE) == "an earlier run's key\n"
        )
    else:
        with pytest.raises(SystemExit, match="kept only as 0:65532"):
            key_library.read_kept_key(key, key_library.KeyKind.SERVICE)


@pytest.mark.parametrize(
    "writer", ["write_kept_key", "materialize_keypair", "materialize_raw_ed25519_pem"]
)
def test_python_does_not_write_a_service_key(tmp_path: Path, writer: str) -> None:
    """Only private-key.sh writes a service key. Each Python writer refuses one and leaves
    nothing; mypy refuses the call, so the kind is Any: the refusal the heredocs reach."""
    path = tmp_path / "service.pem"
    service: Any = key_library.KeyKind.SERVICE
    write = {
        "write_kept_key": lambda: key_library.write_kept_key(path, "key", service),
        "materialize_keypair": lambda: key_library.materialize_keypair(path, "svc", service),
        "materialize_raw_ed25519_pem": lambda: key_library.materialize_raw_ed25519_pem(
            path, service
        ),
    }[writer]
    refusal = r"a service key is not written from Python; private-key\.sh's write_service_key"
    with pytest.raises(ValueError, match=refusal):
        write()
    assert list(tmp_path.iterdir()) == []


# ───── The catalog contributor key: the operator's signing key ────────────────

_CONTRIBUTOR = "catalog-contributor.publisher.example"
_CONTRIBUTOR_KEY = Path(f"deploy/publisher-keys/{_CONTRIBUTOR}-key.json")


def test_rerunning_the_contributor_key_script_keeps_the_operators_key(tmp_path: Path) -> None:
    """An operator's 0600 key survives a rerun byte for byte, at its mode."""
    key = tmp_path / _CONTRIBUTOR_KEY
    key.parent.mkdir(parents=True)
    # A complete envelope, issuer included, so the issuer backfill has nothing to add.
    envelope = {**json.loads(_keyfile_text()), "kid": _CONTRIBUTOR, "issuer": _CONTRIBUTOR}
    key_library.write_kept_key(key, json.dumps(envelope), key_library.KeyKind.PRIVATE)
    before = key.read_bytes()
    done = _run_script(tmp_path, "gen-contributor-key.sh", _CONTRIBUTOR)
    assert done.returncode == 0 and "kept existing" in done.stdout, done.stderr
    assert key.read_bytes() == before, "the operator's key was replaced"
    assert _mode(key) == 0o600


def test_the_contributor_key_script_writes_an_owner_only_key(tmp_path: Path) -> None:
    key = tmp_path / _CONTRIBUTOR_KEY
    done = _run_script(tmp_path, "gen-contributor-key.sh", _CONTRIBUTOR)
    assert done.returncode == 0 and "wrote" in done.stdout, done.stderr
    assert _mode(key) == 0o600
    assert json.loads(key.read_text())["kid"] == _CONTRIBUTOR


@pytest.mark.parametrize("form", ["readable", "empty", "fifo", "link"])
def test_the_contributor_key_script_refuses_a_key_path_it_cannot_keep(
    tmp_path: Path, form: str
) -> None:
    key = tmp_path / _CONTRIBUTOR_KEY
    _plant(key, form)
    done = _run_script(tmp_path, "gen-contributor-key.sh", _CONTRIBUTOR)
    assert done.returncode != 0, done.stdout
    assert "run again" in done.stderr, done.stderr
    assert _left_as_planted(key, form)
