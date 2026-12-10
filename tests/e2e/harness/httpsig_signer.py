"""The harness's request signers, over the keyfiles ``scripts/gen-e2e-keys.sh`` writes.

Every signer here is the SDK's own ``SigningTransport``: the harness never builds
a signature base or signs one itself. The module only turns a keyfile, or a key
the test holds, into the signer an SDK client takes:

- :func:`load_keypair` reads an e2e fixture keyfile's ``(kid, key)`` pair through
  ``read_kept_key``, which checks the file it reads, and
  :func:`staging_agent_signer` reads the staging agent's owner-only keyfile the
  same way and returns its kid with the signer both staging drivers sign with;
- :func:`parse_keypair` turns the text ``read_kept_key`` returned into that pair,
  and the type checker refuses it anything else, so no key is signed with from a
  read that skipped the check;
- :func:`signing_transport` is the SDK's signer over that pair, with the
  keyid/directory split applied once, here, rather than at every client;
- :func:`unpublished_signer` and :func:`mislabelled_signer` are the signers of the
  "unknown key" and "wrong keyid" negatives, still signing inside the SDK.

The SDK's transport puts a fresh RFC 9421 ``nonce`` on every signature. Ed25519
is deterministic and the timestamps have one-second resolution, so without a
nonce identical requests signed in the same second share a signature and the
receiver's replay store refuses the second. Uniqueness belongs to the signer, not
to a body field or an advancing expiry. A test that wants a replay sends the same
signed bytes again through ``after_signing`` (``sends=2``, or ``resend`` for a
later send); it never re-signs.
"""

from __future__ import annotations

import json
from pathlib import Path
from typing import TYPE_CHECKING

from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PrivateKey
from fora_sdk.b64 import b64url_decode
from fora_sdk.identity import generate_key
from fora_sdk.signing_transport import SigningTransport
from fora_sdk.thumbprint import thumbprint as ed25519_thumbprint
from fora_sdk.window import Window

from .script_lib import key_library

if TYPE_CHECKING:
    from ed25519_keys import KeptKey, KeyKind


def parse_keypair(kept: KeptKey) -> tuple[str, Ed25519PrivateKey]:
    """The ``(kid, Ed25519PrivateKey)`` of a keyfile's text, as ``read_kept_key`` returned it.

    The key file format is the one written by ``scripts/gen-e2e-keys.sh``:
    ``{"kid": "...", "private_key": "<b64url seed>", "public_key": "..."}``.
    """
    doc = json.loads(kept)
    seed = b64url_decode(doc["private_key"])
    return doc["kid"], Ed25519PrivateKey.from_private_bytes(seed)


def _read_keypair(key_path: Path, kind: KeyKind, missing: str) -> tuple[str, Ed25519PrivateKey]:
    """The ``(kid, key)`` of the keyfile of ``kind`` at ``key_path``; ``missing`` says what to do."""
    kept = key_library.read_kept_key(key_path, kind)
    if kept is None:
        raise SystemExit(f"no keyfile at {key_path}: {missing}")
    return parse_keypair(kept)


def load_keypair(key_path: Path) -> tuple[str, Ed25519PrivateKey]:
    """The ``(kid, key)`` of the e2e fixture keyfile at ``key_path``, read as a fixture is kept."""
    return _read_keypair(key_path, key_library.KeyKind.FIXTURE, "run scripts/gen-e2e-keys.sh")


def staging_agent_signer(path: Path) -> tuple[str, SigningTransport]:
    """The staging agent's ``(kid, signer)``: the signer both staging drivers sign with.

    The key is read once, as the private key it is: gen-keys.sh writes it
    owner-only, and a key at another mode, a link or an empty file stops the run
    with what to do, before any request is sent. The signer is
    :func:`signing_transport` over that key, under the keyfile's kid.
    """
    kid, key = _read_keypair(path, key_library.KeyKind.PRIVATE, "run gen-keys.sh")
    return kid, signing_transport(kid, key)


def signing_transport(
    directory: str, priv: Ed25519PrivateKey, *, window: Window | None = None
) -> SigningTransport:
    """The SDK's request signer over a keyfile's ``(kid, key)`` pair.

    Two different values go in, and the split is load-bearing. After the Web
    Bot Auth split the RFC 9421 ``keyid`` is the key's RFC 7638 thumbprint,
    while the covered ``Signature-Agent`` names the directory the verifier
    fetches to resolve it. The harness's key fixtures carry the DIRECTORY
    under the name ``kid`` — in this stack an identity's directory, its caller
    name and its fixture kid are one string — so passing that as the keyid
    gets the request signed and then refused as an unknown keyid.

    ``window`` mints ``(created, expires)``; ``None`` takes the SDK's own
    clock window at its default validity. The transport supplies a fresh nonce;
    see the module docstring for why no advancing window is needed.
    """
    return SigningTransport(
        window=window,
        signer_seed=priv.private_bytes_raw(),
        keyid=ed25519_thumbprint(priv.public_key().public_bytes_raw()),
        signature_agent=directory_origin(directory),
    )


def directory_origin(directory: str) -> str:
    """The Signature-Agent origin for ``directory``: a bare host becomes its https origin.

    The Web Bot Auth profile names a signer's key directory by its https origin in
    the Signature-Agent member, and every directory in this stack is served over
    https (the stack's TLS front terminates it). The keyfiles name a directory
    by its bare host, so the scheme is added here, once. A value that already
    carries a scheme is passed through unchanged, for the negatives that sign
    under another origin on purpose.
    """
    return directory if "://" in directory else f"https://{directory}"


def unpublished_signer(directory: str) -> SigningTransport:
    """The SDK's request signer naming ``directory``, over a key no directory publishes.

    The key is minted fresh by the SDK's ``fora_sdk.identity.generate_key``, so no
    Web Bot Auth directory can serve it: a verifier that resolves the keyid against
    ``directory`` finds nothing. This is the signer of every "unknown key" negative,
    and it signs inside the SDK like every other signer the harness builds.
    """
    key, _thumbprint = generate_key()
    return signing_transport(directory, key)


def mislabelled_signer(directory: str, priv: Ed25519PrivateKey, keyid: str) -> SigningTransport:
    """The SDK's request signer signing with ``priv`` under a ``keyid`` that is not its thumbprint.

    For the negatives where the keyid names another key the directory publishes, or
    is a free label rather than a thumbprint. A verifier selects the key whose
    thumbprint equals the keyid, so the signature never verifies under it.
    """
    return SigningTransport(
        signer_seed=priv.private_bytes_raw(),
        keyid=keyid,
        signature_agent=directory_origin(directory),
    )
