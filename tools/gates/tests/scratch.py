"""A scratch git repository the gate tests run ``python3 -m gates`` in.

Tree gives each test a throwaway git repository, runs the gate there with
the caller's git state left out, and runs the real ruff and oxlint there for
their reports. The tools the tests run must be on PATH.
"""

from __future__ import annotations

import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

# Where the tests run the gate package from: this one, outside the scratch repository.
GATES_PYTHONPATH = Path(__file__).resolve().parents[1]
RUFF_CONFIG = (
    '[lint]\nselect = ["F401", "C901", "PLR0913", "PLR0915"]\npylint.max-args = 6\n'
    "mccabe.max-complexity = 2\n"
)


def many_args(name: str, count: int) -> str:
    return f"def {name}({', '.join(f'a{i}' for i in range(count))}):\n    return 0\n\n\n"


class Tree(unittest.TestCase):
    """A scratch git repository the tools and the gates run in."""

    def setUp(self) -> None:
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.root = Path(scratch.name)
        self.sh("git", "init", "-q")

    def sh(self, *cmd: str, ok: tuple[int, ...] = (0,), cwd: str = "") -> str:
        # The tools run in the scratch repository and never see the caller's git state.
        env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
        env.update(PYTHONPATH=str(GATES_PYTHONPATH), GIT_CONFIG_NOSYSTEM="1", HOME=str(self.root))
        done = subprocess.run(cmd, cwd=self.root / cwd, env=env, capture_output=True, text=True)
        self.assertIn(done.returncode, ok, f"{cmd}: {done.stdout}{done.stderr}")
        return done.stdout + done.stderr

    def write(self, path: str, text: str) -> None:
        (self.root / path).parent.mkdir(parents=True, exist_ok=True)
        (self.root / path).write_text(text)

    def commit(self) -> None:
        self.sh("git", "add", "-A")
        self.sh("git", "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "c")

    def ruff(self) -> str:
        self.write("ruff.toml", RUFF_CONFIG)
        self.sh("ruff", "check", "--exit-zero", "--output-format", "json", "-o", "r.json", ".")
        return "ruff=r.json"

    def oxlint(self) -> str:
        self.sh("sh", "-c", "oxlint --format json . > ox.json")
        return "oxlint=ox.json"

    def gates(self, *args: str, rc: int = 0, baseline: str = "b.json", cwd: str = "") -> str:
        command = (sys.executable, "-m", "gates", "--baseline", baseline, *args)
        return self.sh(*command, ok=(rc,), cwd=cwd)

    def baseline(self, name: str = "b.json") -> dict:
        return json.loads((self.root / name).read_text())
