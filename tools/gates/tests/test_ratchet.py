"""The ratchet, the base check, the published split and the planted checks,
through the gate's command line."""

from __future__ import annotations

import unittest

from scratch import Tree, many_args

# A function of 62 statements, over the sample ruff config's statement limit.
STATEMENTS = "def s():\n" + "    x = 1\n" * 60 + "    return x\n"


class Ratchet(Tree):
    """The four rules of the ratchet, each through the command line."""

    def record(self, text: str) -> None:
        self.write("m.py", text)
        self.gates("--write", self.ruff())

    def check(self, text: str, expected: str) -> None:
        self.write("m.py", text)
        self.assertIn(expected, self.gates(self.ruff(), rc=1))

    def test_a_new_key_fails(self) -> None:
        self.record(many_args("f", 7))
        self.check("import os\n\n\n" + many_args("f", 7), "new or grown: ruff m.py:1: F401")

    def test_a_recorded_finding_that_is_gone_fails(self) -> None:
        self.record(many_args("f", 7))
        self.check(many_args("f", 3), "fixed, shrink the baseline: ruff m.py: PLR0913")

    def test_a_size_that_grows_or_shrinks_fails(self) -> None:
        self.record(many_args("f", 8))
        self.assertEqual(
            self.baseline()["ruff"]["m.py"],
            {"PLR0913: Too many arguments in function definition (# > #)": [8]},
        )
        self.gates(self.ruff())
        self.check(many_args("f", 9), "new or grown: ruff m.py:1: PLR0913")
        self.check(many_args("f", 7), "fixed, shrink the baseline")

    def test_the_smaller_of_two_findings_grows(self) -> None:
        self.record(many_args("f", 7) + many_args("g", 9))
        self.check(many_args("f", 8) + many_args("g", 9), "sizes [8, 9], baseline [7, 9]")
        self.check(
            many_args("f", 7) + many_args("g", 9) + many_args("h", 7),
            "sizes [7, 7, 9], baseline [7, 9]",
        )


class Recorded(Tree):
    """A committed baseline that records ruff's findings on one file."""

    def setUp(self) -> None:
        super().setUp()
        self.write("m.py", many_args("f", 7) + STATEMENTS)
        self.gates("--write", self.ruff())
        self.commit()


class Base(Recorded):
    """The base check refuses a baseline that grew since a revision."""

    def regrow(self, text: str) -> str:
        self.write("m.py", text)
        return self.gates("--write", "--base", "HEAD", self.ruff(), rc=1)

    def test_a_grown_size_new_path_added_entry_or_grown_smaller_entry_fails(self) -> None:
        self.assertIn(
            "ruff m.py: PLR0913: Too many arguments in function definition (# > #) sizes [8], base [7]",
            self.regrow(many_args("f", 8) + STATEMENTS),
        )
        self.assertIn(
            "ruff m.py: PLR0913: Too many arguments in function definition (# > #) sizes [7, 7], base [7]",
            self.regrow(many_args("f", 7) + many_args("g", 7) + STATEMENTS),
        )
        self.write("n.py", many_args("f", 7))
        self.assertIn(
            "ruff n.py: PLR0913: Too many arguments in function definition (# > #) sizes [7], base []",
            self.regrow(many_args("f", 7) + STATEMENTS),
        )

    def test_a_new_function_cannot_take_the_place_of_a_reduced_one(self) -> None:
        # The names differ only in a digit inside the word, which the key keeps.
        branchy = (
            "def {}(n):\n    if n:\n        if n > 1:\n            return 1\n    return 0\n\n\n"
        )
        self.write("c.py", branchy.format("handler2"))
        self.gates("--write", self.ruff())
        self.commit()
        self.write("c.py", "def handler2(n):\n    return n\n\n\n" + branchy.format("handler3"))
        out = self.gates("--write", "--base", "HEAD", self.ruff(), rc=1)
        self.assertIn(
            "baseline grew since the base: ruff c.py: C901: `handler3` is too complex", out
        )

    def test_one_rule_shrinking_does_not_make_room_for_another(self) -> None:
        out = self.regrow(many_args("f", 9) + "def s():\n    return 1\n")
        self.assertIn(
            "ruff m.py: PLR0913: Too many arguments in function definition (# > #) sizes [9], base [7]",
            out,
        )

    def test_deleting_the_smaller_of_two_recorded_findings_passes(self) -> None:
        self.write("m.py", many_args("f", 7) + many_args("g", 9) + STATEMENTS)
        self.gates("--write", self.ruff())
        self.commit()
        self.write("m.py", many_args("g", 9) + STATEMENTS)
        self.gates("--write", "--base", "HEAD", self.ruff())


class MissingBase(Recorded):
    """A base that is unknown, empty, or has no file at the baseline's path."""

    def test_an_unknown_base_is_an_error(self) -> None:
        out = self.gates("--base", "0123456789abcdef0123456789abcdef01234567", self.ruff(), rc=2)
        self.assertIn("names no commit here", out)

    def test_an_empty_baseline_is_an_error_at_the_head_and_at_the_base(self) -> None:
        report, recorded = self.ruff(), (self.root / "b.json").read_text()
        self.write("b.json", "")
        self.assertIn("gates: b.json: Expecting value", self.gates(report, rc=2))
        self.commit()
        self.write("b.json", recorded)
        out = self.gates("--base", "HEAD", report, rc=2)
        self.assertIn("gates: HEAD:b.json: Expecting value", out)

    def test_a_renamed_baseline_is_an_empty_one_at_the_base(self) -> None:
        report = self.ruff()
        self.sh("git", "mv", "b.json", "c.json")
        self.assertIn(
            "baseline grew since the base: ruff m.py: PLR0913: Too many arguments in "
            "function definition (# > #) sizes [7], base []",
            self.gates("--base", "HEAD", report, baseline="c.json", rc=1),
        )


class TopLevel(Recorded):
    def test_a_run_outside_the_top_level_is_refused_before_it_writes(self) -> None:
        recorded = (self.root / "b.json").read_text()
        self.write("m.py", many_args("f", 8) + STATEMENTS)
        self.ruff()
        (self.root / "sub").mkdir()
        out = self.gates("--write", "ruff=../r.json", rc=2, baseline="../b.json", cwd="sub")
        self.assertIn("run the gate from the repository's top level", out)
        self.assertEqual((self.root / "b.json").read_text(), recorded)


class Split(Tree):
    def test_held_back_paths_are_recorded_apart_from_the_published_baseline(self) -> None:
        self.write("pub.py", many_args("f", 7))
        self.write("held.py", many_args("f", 8))
        self.write("published.txt", "pub.py\n")
        split = ["--held-back-baseline", "h.json", "--published", "published.txt"]
        self.gates("--write", *split, self.ruff())
        self.assertEqual(list(self.baseline()["ruff"]), ["pub.py"])
        self.assertEqual(list(self.baseline("h.json")["ruff"]), ["held.py"])
        self.gates(*split, self.ruff())
        self.commit()
        self.write("held.py", many_args("f", 9))
        out = self.gates("--write", "--base", "HEAD", *split, self.ruff(), rc=1)
        self.assertIn(
            "ruff held.py: PLR0913: Too many arguments in function definition (# > #) sizes [9], base [8]",
            out,
        )


class Planted(Tree):
    def test_a_required_rule_must_fire_in_each_fixture_of_its_tool(self) -> None:
        self.write("fx/a.py", many_args("f", 7))
        self.write("fx/b.py", many_args("f", 7))
        fixtures = ["--fixture", "ruff=fx/a.py", "--fixture", "ruff=fx/b.py"]
        out = self.gates("--write", *fixtures, "--require", "ruff:PLR0913", self.ruff())
        self.assertIn("0 findings", out)
        self.write("fx/b.py", "import os\n\n\n" + many_args("f", 5))
        out = self.gates(*fixtures, "--require", "ruff:PLR0913:(# > #)", self.ruff(), rc=1)
        self.assertIn(
            "ruff:PLR0913:(# > #) no longer fires on its planted violation in fx/b.py", out
        )
        # Only the required rule's findings in a fixture leave the ratchet: an F401
        # there, and the required rule anywhere else, are new findings.
        self.assertIn("new or grown: ruff fx/b.py:1: F401", out)
        self.write("out.py", many_args("f", 7))
        out = self.gates(*fixtures, "--require", "ruff:PLR0913", self.ruff(), rc=1)
        self.assertIn("new or grown: ruff out.py:1: PLR0913", out)
        out = self.gates("--require", "ruff:PLR0913", self.ruff(), rc=1)
        self.assertIn("ruff:PLR0913 has no --fixture of ruff", out)
        # --require-at asks for one file and any rule, sized or not.
        self.write("fx/b.py", "import os\n\n\n" + many_args("f", 7))
        at = ["--require-at", "fx/b.py=ruff:F401"]
        self.gates("--write", *fixtures, "--require", "ruff:PLR0913", *at, self.ruff())
        self.assertNotIn("fx/b.py", self.baseline()["ruff"])
        self.write("fx/b.py", many_args("f", 7))
        out = self.gates(*fixtures, "--require", "ruff:PLR0913", *at, self.ruff(), rc=1)
        self.assertIn("ruff:F401 no longer fires on its planted violation in fx/b.py", out)
        # A --require-at rule leaves the ratchet only in its own file.
        self.write("fx/b.py", "import os\n\n\n" + many_args("f", 7))
        self.write("fx/a.py", "import sys\n\n\n" + many_args("f", 7))
        out = self.gates(*fixtures, "--require", "ruff:PLR0913", *at, self.ruff(), rc=1)
        self.assertIn("new or grown: ruff fx/a.py:1: F401", out)
        self.write("fx/a.py", many_args("f", 7))
        self.write("fx/b.py", "import os\n\n\n" + many_args("f", 5))
        # A required rule the reader holds no size for fires with size 0, which fails.
        out = self.gates(*fixtures, "--require", "ruff:F401", self.ruff(), rc=1)
        self.assertIn("ruff:F401 fires in fx/b.py with no size", out)


if __name__ == "__main__":
    unittest.main()
