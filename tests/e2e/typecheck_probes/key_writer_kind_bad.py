"""Probe: a Python key writer asked to write a service key.

Only private-key.sh's write_service_key writes a service key. mypy must refuse
each line marked ``# expect: <code>``. ``check.py`` beside this file compares
the markers with what mypy reports. This module is not in the main mypy scope,
because its errors are deliberate.
"""

from pathlib import Path

from ed25519_keys import KeyKind, materialize_keypair, materialize_raw_ed25519_pem, write_kept_key

key = Path("service.pem")
write_kept_key(key, "key", KeyKind.SERVICE)  # expect: arg-type
materialize_keypair(key, "svc", KeyKind.SERVICE)  # expect: arg-type
materialize_raw_ed25519_pem(key, KeyKind.SERVICE)  # expect: arg-type
