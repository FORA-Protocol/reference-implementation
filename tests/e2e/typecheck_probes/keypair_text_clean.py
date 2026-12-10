"""Probe: the key parser handed what read_kept_key returned, which mypy must accept.

``check.py`` beside this file requires mypy to report nothing here.
"""

from pathlib import Path

from ed25519_keys import KeyKind, read_kept_key

from harness.httpsig_signer import parse_keypair

kept = read_kept_key(Path("agent-key.json"), KeyKind.PRIVATE)
if kept is not None:
    parse_keypair(kept)
