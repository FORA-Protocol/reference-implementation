"""Shared Ed25519 key material helpers for the repo's key-gen scripts.

The key-gen scripts (``scripts/gen-e2e-keys.sh``,
``scripts/gen-examplenews-publisher-key.sh``,
``scripts/gen-buyer-delegation-key.sh``, and
``deploy/terraform/scripts/gen-keys.sh``) embed ``python3`` heredocs
that mint Ed25519 keypairs and, for the identity scripts, emit public Web Bot
Auth directory entries. The keypair mint and the WBA entry shape each used to
live in several byte-identical copies; they live here once. Each script keeps
its own JSON file shape, file layout, and side effects (chmod, env-file
emission).

``deploy/publisher-jwks/entrypoint.sh`` consumes this module too: its image is
built from the repo root so the Dockerfile copies this file to
``/opt/fora/lib``, and the entrypoint heredoc imports the same window and
entry helpers the scripts use — no shell-side copy to keep in sync.

The heredocs consume this module by inserting its directory onto ``sys.path``
(passed as a heredoc argv) and importing the helpers below.

Runnable as a CLI for ad-hoc use / verification::

    python3 scripts/lib/ed25519_keys.py
    {"seed": "<b64url>", "public_key": "<b64url>"}
"""

from __future__ import annotations

import base64
import errno
import fcntl
import json
import os
import secrets
import stat
from collections.abc import Callable, Iterator
from contextlib import contextmanager
from datetime import datetime, timedelta, timezone
from enum import Enum
from pathlib import Path
from typing import Literal, NamedTuple, get_args

from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PrivateKey
from cryptography.hazmat.primitives.serialization import (
    Encoding,
    NoEncryption,
    PrivateFormat,
    PublicFormat,
)


def _sibling_temp(target: Path, text: str, mode: int) -> Path:
    """Write ``text`` to a new temporary file beside ``target``; return its path.

    The file is created at ``mode`` itself, under a zero umask, so it never holds
    the text with other access than it ends with: no mode is set afterwards. A
    failed write removes it, interrupts included.
    """
    tmp = target.with_name(f".{target.name}.{secrets.token_hex(8)}.tmp")
    previous = os.umask(0)
    try:
        fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL, mode)
    finally:
        os.umask(previous)
    try:
        with os.fdopen(fd, "w") as handle:
            handle.write(text)
    except BaseException:
        tmp.unlink(missing_ok=True)
        raise
    return tmp


def _write_text_atomic(path, text: str, mode: int) -> None:
    """Replace ``path`` with ``text`` so a concurrent reader sees the old file or the new one.

    Several e2e stacks of one checkout can come up at once, and each runs the
    key-gen scripts before compose reads what they wrote. A plain write truncates
    the file first, so a reader that lands in between gets an empty or partial
    file. The text goes to a sibling temporary file, which then takes the name in
    one rename. A failed write or rename removes the temporary file, interrupts
    included, so none is left beside the target. The e2e harness writes the files
    other containers read through it too (write_public_file).
    """
    target = Path(path)
    tmp = _sibling_temp(target, text, mode)
    try:
        os.replace(tmp, target)
    except BaseException:
        tmp.unlink(missing_ok=True)
        raise


def _create_text_exclusive(path, text: str, mode: int) -> bool:
    """Create ``path`` holding ``text`` unless it exists; return whether this call created it.

    The file appears complete or not at all, and when two callers race to create
    it, exactly one wins: the other finds the winner's file and keeps it.
    """
    target = Path(path)
    tmp = _sibling_temp(target, text, mode)
    try:
        os.link(tmp, target)
    except FileExistsError:
        return False
    finally:
        tmp.unlink()
    return True


class KeyKind(Enum):
    """The kinds of key file, each kept only at its own mode.

    A caller names the kind of a key file, never a mode, to read it
    (:func:`read_kept_key`) or to write it (:func:`write_kept_key`), so a private
    key cannot be written or kept at a wider mode.
    """

    #: A private key, owner-only. scripts/lib/private-key.sh writes it
    #: (write_private_key) and states the same mode, PRIVATE_KEY_MODE, which
    #: test_guards_key_writers.py holds equal to this.
    PRIVATE = 0o600
    #: A key the e2e stack reads across a user boundary: the test identities
    #: ``scripts/gen-e2e-keys.sh`` mints.
    FIXTURE = 0o644
    #: A private key a service reads: owned by SERVICE_KEY_OWNER, root and the
    #: services' group, at 0640, so the service cannot write it. It is kept only
    #: with that owner and mode. scripts/lib/private-key.sh writes it
    #: (write_service_key) and states the same owner and mode, which
    #: test_guards_key_writers.py holds equal to these. The e2e Exchange keys,
    #: their seat copies and the console key are service keys.
    SERVICE = 0o640

    @property
    def mode(self) -> int:
        """The mode a key file of this kind is written and kept at."""
        return self.value

    @property
    def replaced(self) -> bool:
        """Whether a file of this kind that cannot be kept is replaced by a fresh key.

        Only a fixture is: it is test material, and a file sync can leave it at
        another mode (0666) with nothing wrong with the key. A private key that
        cannot be kept stops the run instead, because a key others could read
        may already be exposed.
        """
        return self is KeyKind.FIXTURE


#: The kinds of key a Python writer writes: every kind but SERVICE, which only
#: private-key.sh's write_service_key writes, because it gives the file its owner
#: before the key is in it. The one statement of that rule: write_kept_key and the
#: materializers take this type, so mypy refuses any other kind, and
#: _refuse_unwritable reads the same kinds from it to refuse any other at run time,
#: from code mypy does not read (the key-gen heredocs).
PythonKeyKind = Literal[KeyKind.PRIVATE, KeyKind.FIXTURE]


#: The owner and group of a service key (KeyKind.SERVICE): root, read by the
#: services' group 65532, the nonroot user of the distroless images.
SERVICE_KEY_OWNER = (0, 65532)


class KeptKey(str):
    """The text of a key file that passed the keep check.

    :func:`read_kept_key` returns one, from the file it checked. A function that
    takes a ``KeptKey`` is refused a plain ``str`` by the type checker, so the
    text ``Path.read_text`` returns cannot be passed in by accident. The type does
    not stop code that wraps such text in ``KeptKey(...)`` itself; nothing in the
    repository does.
    """

    __slots__ = ()


def _why_not_kept(target: Path, info: os.stat_result, kind: KeyKind) -> str | None:
    """Why the file ``info`` describes cannot be kept as ``kind``, or None if it can."""
    if not stat.S_ISREG(info.st_mode) or info.st_size == 0:
        return (
            f"{target} is empty or not a regular file, so it is no key to keep: "
            "remove it and run again"
        )
    actual = stat.S_IMODE(info.st_mode)
    if actual != kind.mode:
        return (
            f"{target} is mode {actual:04o}; this key is kept only at {kind.mode:04o}: set its "
            f"mode to {kind.mode:04o} if it is the right key, or remove it, and run again"
        )
    owner = (info.st_uid, info.st_gid)
    if kind is KeyKind.SERVICE and owner != SERVICE_KEY_OWNER:
        want = "%d:%d" % SERVICE_KEY_OWNER
        return (
            f"{target} is owned by {owner[0]}:{owner[1]}; this key is kept only as {want}: give "
            f"it to {want} if it is the right key, or remove it, and run again"
        )
    return None


def _open_kept(target: Path, kind: KeyKind) -> tuple[int | None, str | None]:
    """Open the key file at ``target`` if it can be kept as ``kind``.

    Returns ``(descriptor, None)`` for a file that can be kept, ``(None, None)``
    when nothing is at the path, not even a link, and ``(None, reason)`` for
    anything else. The file is opened without following a link and without
    waiting on a FIFO, and the open descriptor is what is checked, so the caller
    reads the file that passed. Every error opening it is a reason, so no failure
    reads as success.
    """
    try:
        fd = os.open(target, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    except FileNotFoundError:
        return None, None
    except OSError as err:
        if err.errno == errno.ELOOP:
            return None, f"{target} is a link, so it is no key to keep: remove it and run again"
        return None, (
            f"{target} cannot be read by this user ({err.strerror}): make it readable to "
            "this user if it is the right key, or remove it, and run again"
        )
    reason = _why_not_kept(target, os.fstat(fd), kind)
    if reason is not None:
        os.close(fd)
        return None, reason
    return fd, None


def read_kept_key(path, kind: KeyKind) -> KeptKey | None:
    """Read a key file of ``kind``, checking the file it reads.

    The key-gen scripts and the e2e harness read every key they keep or sign with
    through it.

    Returns None when nothing is at ``path``. Anything that cannot be kept as
    ``kind`` stops the run with what to do. Otherwise it returns the text of the
    file that passed the check.
    """
    fd, reason = _open_kept(Path(path), kind)
    if reason is not None:
        raise SystemExit(reason)
    if fd is None:
        return None
    with os.fdopen(fd, "r") as handle:
        return KeptKey(handle.read())


def _refuse_unwritable(path, kind: KeyKind) -> None:
    """Refuse, before anything is written, a kind no Python writer writes.

    The kinds a Python writer writes are those of :data:`PythonKeyKind`, read
    from it here, so the type mypy checks and this run-time check cannot differ.
    A service key is not one of them: it must belong to root and the services'
    group, and scripts/lib/private-key.sh (write_service_key) is the one writer
    that gives it that owner before the key is written. Every Python writer of a
    key calls this first: write_kept_key and the materializers.
    """
    if kind not in get_args(PythonKeyKind):
        raise ValueError(
            f"{path}: a {kind.name.lower()} key is not written from Python; "
            "private-key.sh's write_service_key writes a service key"
        )


def write_kept_key(path, text: str, kind: PythonKeyKind) -> None:
    """Write the key file ``path`` holding ``text`` at the mode of ``kind``, in one rename.

    A service key is refused (:func:`_refuse_unwritable`).
    """
    _refuse_unwritable(path, kind)
    _write_text_atomic(path, text, kind.mode)


#: The mode of a file every user may read: a public key set or a document of
#: public keys another container serves.
PUBLIC_MODE = 0o644


def write_public_file(path, text: str) -> None:
    """Replace the public file ``path`` with ``text``, readable by everyone, in one rename.

    The one writer of a file that holds no secret. A key is written by
    :func:`write_kept_key`, at its kind's mode; the writers that take a mode are
    this module's own, so no caller writes a key at a mode it chose.
    """
    _write_text_atomic(path, text, PUBLIC_MODE)


def b64u(b: bytes) -> str:
    """Return the URL-safe, unpadded base64 encoding of raw bytes."""
    return base64.urlsafe_b64encode(b).rstrip(b"=").decode("ascii")


def generate_seed_pub_b64() -> tuple[str, str]:
    """Generate an Ed25519 keypair; return ``(seed_b64url, public_key_b64url)``.

    The seed is the 32-byte raw private key (``PrivateFormat.Raw``); the public
    half is the 32-byte raw public key. Both are b64url-encoded without padding,
    matching the on-disk fixture shape both scripts already write.
    """
    priv = Ed25519PrivateKey.generate()
    seed = priv.private_bytes(Encoding.Raw, PrivateFormat.Raw, NoEncryption())
    pub = priv.public_key().public_bytes(Encoding.Raw, PublicFormat.Raw)
    return b64u(seed), b64u(pub)


def wba_validity_window(lifetime_days: int, skew_hours: int = 1) -> tuple[str, str]:
    """Return ``(not_before, not_after)`` RFC 3339 strings for a WBA entry.

    ``not_before`` is backdated by ``skew_hours`` so a verifier whose clock
    runs slightly behind the generating machine never rejects a
    freshly-published key; ``not_after`` is ``lifetime_days`` ahead. The
    caller chooses the lifetime — it is a policy decision, not a default.
    """
    now = datetime.now(timezone.utc)
    fmt = "%Y-%m-%dT%H:%M:%SZ"
    return (
        (now - timedelta(hours=skew_hours)).strftime(fmt),
        (now + timedelta(days=lifetime_days)).strftime(fmt),
    )


def wba_directory_key(pub_b64: str, not_before: str, not_after: str) -> dict:
    """Return one WBA directory ``keys[]`` entry for an Ed25519 public key.

    The seven members are all required by the canonical directory schema
    (``internal/forawellknown/schema/fora-wba-directory.json``); a document
    missing one serves fine and then fails every signed request with an error
    that points at the signature, so the entry is built here once instead of
    hand-written per script. Entries carry no ``kid`` — verifiers name a key
    by its RFC 7638 thumbprint.
    """
    return {
        "kty": "OKP",
        "crv": "Ed25519",
        "use": "sig",
        "alg": "EdDSA",
        "x": pub_b64,
        "not_before": not_before,
        "not_after": not_after,
    }


#: The PEM label the Broker's key-file loader reads (BROKER_ED25519_KEY_FILE).
#: Named once and interpolated, so this file never carries a BEGIN header and its
#: matching END footer as literals: that pair is what the secret scanner matches
#: on, whatever sits between the two.
_RAW_KEY_LABEL = "ED25519 PRIVATE KEY"


def raw_ed25519_pem(seed: bytes) -> str:
    """Return the PEM of the raw 64-byte Ed25519 private key for ``seed``.

    The block payload is ``seed || public key``, the shape the Broker's key-file
    loader wants (``src/broker/internal/signing/cosign.go``). It is deliberately
    not the PKCS#8 shape ``openssl genpkey`` writes.
    """
    pub = Ed25519PrivateKey.from_private_bytes(seed).public_key()
    payload = base64.b64encode(seed + pub.public_bytes(Encoding.Raw, PublicFormat.Raw)).decode()
    body = "\n".join(payload[i : i + 64] for i in range(0, len(payload), 64))
    return f"-----BEGIN {_RAW_KEY_LABEL}-----\n{body}\n-----END {_RAW_KEY_LABEL}-----\n"


@contextmanager
def _directory_lock(directory: Path) -> Iterator[None]:
    """Hold an exclusive lock on ``directory`` itself, so no lock file is left in it."""
    fd = os.open(directory, os.O_RDONLY)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX)
        yield
    finally:
        os.close(fd)


def _materialize(
    target: Path, kind: PythonKeyKind, fresh: Callable[[], str]
) -> tuple[KeptKey, bool]:
    """Leave a key file of ``kind`` at ``target``; return its text and whether it was kept.

    Nothing at the path gets ``fresh()``. A file already there is kept if it can
    be kept as ``kind``. One that cannot is refused for a private key, and for a
    fixture is replaced by ``fresh()``. The check and the replacement of a
    fixture run under a lock on the directory, so two runs that find the same
    file unkept replace it once and both read back the same key. A service key
    is refused before anything is written (:func:`_refuse_unwritable`).
    """
    _refuse_unwritable(target, kind)
    kept = True
    if not kind.replaced:
        if not (target.exists() or target.is_symlink()):
            # Exclusive: a concurrent run that created the file first wins, and
            # its key is the one read back.
            kept = not _create_text_exclusive(target, fresh(), kind.mode)
    else:
        if target.is_dir():
            raise SystemExit(
                f"{target} is a directory, so no key can be written there: remove it and run again"
            )
        with _directory_lock(target.parent):
            fd, _ = _open_kept(target, kind)
            if fd is None:
                write_kept_key(target, fresh(), kind)
                kept = False
            else:
                os.close(fd)
    text = read_kept_key(target, kind)
    if text is None:
        raise SystemExit(f"{target} was removed while this run made it: run again")
    return text, kept


def materialize_raw_ed25519_pem(path, kind: PythonKeyKind = KeyKind.PRIVATE) -> None:
    """Idempotently ensure a raw Ed25519 private-key PEM of ``kind`` at ``path``.

    An existing file that can be kept is reused, never rotated, for the reason
    :func:`materialize_keypair` gives. One that cannot is refused or replaced by
    the rule of its kind (:class:`KeyKind`).
    """

    def fresh() -> str:
        seed = Ed25519PrivateKey.generate().private_bytes(
            Encoding.Raw, PrivateFormat.Raw, NoEncryption()
        )
        return raw_ed25519_pem(seed)

    _materialize(Path(path), kind, fresh)


class Materialized(NamedTuple):
    """What :func:`materialize_keypair` left at the path."""

    #: The key's public half, b64url.
    public_key: str
    #: The kid the file names: the one asked for, or an earlier run's.
    kid: str
    #: Whether a key already at the path was kept, rather than written by this call.
    kept: bool


def materialize_keypair(path, kid: str, kind: PythonKeyKind = KeyKind.PRIVATE) -> Materialized:
    """Idempotently ensure an Ed25519 keypair file of ``kind`` at ``path``; return
    its public key, its kid and whether it was kept.

    An existing file that can be kept is REUSED, never rotated — re-running a
    key-gen script must not swap a live identity's key out from under the
    containers or documents derived from it. On reuse the ``issuer`` member is
    backfilled in place when absent: the jwks entrypoint requires it for the
    manifest domain and refuses to guess from the kid (whose first dot would
    truncate a dotted identity). New files carry
    ``{kid, issuer, kty, crv, alg, private_key, public_key}`` with
    ``issuer == kid``. One that cannot be kept is refused or replaced by the rule
    of its kind (:class:`KeyKind`). Either way the key is read back from the
    file, so concurrent runs of one checkout derive their files from the same
    key.
    """
    fixture = Path(path)

    def fresh() -> str:
        seed_b64, pub_b64 = generate_seed_pub_b64()
        spec = {
            "kid": kid,
            "issuer": kid,
            "kty": "OKP",
            "crv": "Ed25519",
            "alg": "EdDSA",
            "private_key": seed_b64,
            "public_key": pub_b64,
        }
        return json.dumps(spec, indent=2) + "\n"

    text, kept = _materialize(fixture, kind, fresh)
    spec = json.loads(text)
    if "issuer" not in spec:
        spec["issuer"] = kid
        write_kept_key(fixture, json.dumps(spec, indent=2) + "\n", kind)
    return Materialized(spec["public_key"], spec["kid"], kept)


def _main() -> None:
    seed_b64, pub_b64 = generate_seed_pub_b64()
    print(json.dumps({"seed": seed_b64, "public_key": pub_b64}))


if __name__ == "__main__":
    _main()
