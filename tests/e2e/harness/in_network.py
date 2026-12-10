"""Whether this run is the runner inside the compose network.

The one read of ``FORA_E2E_IN_NETWORK``. The runner container sets it; a run
from the host leaves it unset. Most of the stack's parties publish no host
port and resolve only on the compose network, so a test that reaches one
skips on the host instead of failing there.
"""

from __future__ import annotations

import os


def in_network() -> bool:
    """Whether this run is the runner inside the compose network."""
    return os.environ.get("FORA_E2E_IN_NETWORK") == "1"
