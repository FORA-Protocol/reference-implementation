"""Probe: the Python key writers asked for the kinds they write, which mypy must accept.

``check.py`` beside this file requires mypy to report nothing here.
"""

from pathlib import Path

from ed25519_keys import KeyKind, materialize_keypair, materialize_raw_ed25519_pem, write_kept_key

key = Path("agent-key.pem")
write_kept_key(key, "key", KeyKind.PRIVATE)
write_kept_key(key, "key", KeyKind.FIXTURE)
materialize_keypair(key, "agent")
materialize_keypair(key, "agent", KeyKind.FIXTURE)
materialize_raw_ed25519_pem(key)
materialize_raw_ed25519_pem(key, KeyKind.FIXTURE)
