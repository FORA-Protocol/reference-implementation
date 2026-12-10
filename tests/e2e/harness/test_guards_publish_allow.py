"""Meta-guard: an inline ``gitleaks:allow`` comment does not hide a key from the publish.

The publish's own secret scan, the last automated check before a public push,
passes --ignore-gitleaks-allow, as the quality gate's published-set scan does,
so an exemption has to live in .gitleaks.toml with its reason. A module of its
own because the publish gates' module is at the file-length limit.
"""

from __future__ import annotations

from pathlib import Path

from .guard_harness import allowed_private_key_pem, commit_all
from .publish_harness import PUBLISH_GUARD_MARKS, run_publish

pytestmark = PUBLISH_GUARD_MARKS

# A neutral extension, as in the publish gates' module: the repository's ignore
# rules exclude *.pem and *.key.
_PLANTED_KEY_PATH = "internal/allowed-signing-key.txt"


def test_an_inline_allow_comment_does_not_hide_a_key_from_the_publish(
    publish_fixture: tuple[Path, Path, Path],
) -> None:
    """A key whose first line carries ``gitleaks:allow`` stops the publish at the secret gate."""
    source, bare, worktree = publish_fixture
    (source / _PLANTED_KEY_PATH).write_bytes(allowed_private_key_pem())
    commit_all(source, "plant an allowed private key on a published path")

    proc = run_publish(source, bare, worktree)

    assert proc.returncode != 0, proc.stdout
    assert "gitleaks reported potential secrets" in (proc.stdout + proc.stderr), (
        proc.stdout + proc.stderr
    )
