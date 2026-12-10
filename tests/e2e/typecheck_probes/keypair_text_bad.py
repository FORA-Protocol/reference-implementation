"""Probe: a key read some other way than read_kept_key, handed to the key parser.

mypy must refuse each line marked ``# expect: <code>``. ``check.py`` beside this
file compares the markers with what mypy reports. This module is not in the main
mypy scope, because its errors are deliberate.
"""

from pathlib import Path

from harness.httpsig_signer import parse_keypair

parse_keypair(Path("agent-key.json").read_text())  # expect: arg-type
parse_keypair("{}")  # expect: arg-type
