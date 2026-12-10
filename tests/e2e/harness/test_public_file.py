"""write_public_file creates its file readable by everyone, whatever the umask.

The Broker reads seats.yml and the revocation list as another user, so the file
must be 0644 even when the runner runs under a stricter umask. The harness writes
both through the key library's write_public_file.
"""

from __future__ import annotations

import os
import stat
from pathlib import Path

import pytest

from .script_lib import key_library

pytestmark = pytest.mark.stack_isolation("isolated")


def test_the_file_is_0644_and_whole_under_a_strict_umask(tmp_path: Path) -> None:
    target = tmp_path / "seats.yml"
    target.write_text("old\n")
    previous = os.umask(0o077)
    try:
        key_library.write_public_file(target, "new\n")
    finally:
        os.umask(previous)
    assert stat.S_IMODE(target.stat().st_mode) == 0o644
    assert target.read_text() == "new\n"
    assert [p.name for p in tmp_path.iterdir()] == ["seats.yml"]


def test_a_failed_rename_leaves_the_old_file_and_no_temporary_file(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    """The write and the rename can each fail once the temporary file exists; this
    case fails the rename."""
    target = tmp_path / "seats.yml"
    target.write_text("old\n")

    def refuse(*_args: object) -> None:
        raise OSError("rename refused")

    monkeypatch.setattr(os, "replace", refuse)
    with pytest.raises(OSError, match="rename refused"):
        key_library.write_public_file(target, "new\n")
    assert target.read_text() == "old\n"
    assert [p.name for p in tmp_path.iterdir()] == ["seats.yml"]
