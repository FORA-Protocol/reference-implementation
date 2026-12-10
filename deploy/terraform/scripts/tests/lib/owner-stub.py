#!/usr/bin/env python3
"""chown and stat for a test that runs a root-only script as an ordinary user.

The bootstrap gives each credentials file to root:65532 through the key writer
(scripts/lib/private-key.sh, write_service_key), which only root may do, and
checks a file's owner and mode with ``stat -c``, as the guard tests do when they
read what it left. A guard test runs the script on the host as an ordinary user,
so it puts this stub on PATH under both names:

* as ``chown OWNER FILE...`` it records OWNER for each file's inode in
  ``$STUB_DIR/owners`` and changes nothing, so a rename keeps the record;
* as ``stat -c FORMAT FILE``, FORMAT one of ``%a`` and ``%u:%g`` (the key
  writer's) and ``%u:%g %a`` (the guard tests' own reads), it prints the
  recorded owner (the file's real one when none was recorded) and the file's
  real mode, as GNU stat would.

Any other use of either name fails loudly, so a script that starts relying on
another form is noticed.
"""

import os
import sys
from pathlib import Path


def _owners() -> Path:
    return Path(os.environ["STUB_DIR"]) / "owners"


def _chown(args: list[str]) -> int:
    if len(args) < 2 or args[0].startswith("-"):
        print(f"owner-stub: chown form not handled: {args}", file=sys.stderr)
        return 2
    owner = args[0]
    with _owners().open("a") as records:
        for name in args[1:]:
            records.write(f"{os.stat(name).st_ino} {owner}\n")
    return 0


_STAT_FORMATS = ("%u:%g %a", "%a", "%u:%g")


def _stat(args: list[str]) -> int:
    if len(args) != 3 or args[0] != "-c" or args[1] not in _STAT_FORMATS:
        print(f"owner-stub: stat form not handled: {args}", file=sys.stderr)
        return 2
    try:
        info = os.stat(args[2])
    except FileNotFoundError:
        print(f"stat: cannot stat '{args[2]}'", file=sys.stderr)
        return 1
    owner = f"{info.st_uid}:{info.st_gid}"
    if _owners().exists():
        for line in _owners().read_text().splitlines():
            inode, recorded = line.split(" ", 1)
            if int(inode) == info.st_ino:
                owner = recorded
    print(args[1].replace("%u:%g", owner).replace("%a", f"{info.st_mode & 0o7777:o}"))
    return 0


if __name__ == "__main__":
    name = Path(sys.argv[0]).name
    handlers = {"chown": _chown, "stat": _stat}
    sys.exit(handlers[name](sys.argv[1:]) if name in handlers else 2)
