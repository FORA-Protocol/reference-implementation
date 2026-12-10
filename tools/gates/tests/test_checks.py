"""The suppression count, the checks of the files each tool read, and the
report readers, through the gate's command line.

The reader tests read golangci-lint, ruff, oxlint, biome, complexipy and
pylint reports recorded from the real pinned tools (tests/reports, made on
samples whose sizes the assertions name); the suppression and coverage tests
run ruff, oxlint and go list, and the noqa test runs vulture.
"""

from __future__ import annotations

import json
import os
import shutil
import unittest
from pathlib import Path

from scratch import Tree, many_args

REPORTS = Path(__file__).resolve().parent / "reports"


class OwnChecks(Tree):
    def test_each_suppression_is_ratcheted_per_file(self) -> None:
        # The directives are data, not lines of this module, which the gate would count:
        # path -> [the directive as written, the name the gate counts it under].
        samples = json.loads((REPORTS / "suppressions.json").read_text())
        for path, (line, _) in samples.items():
            self.write(path, line + "\n")
        # gosec's own setting makes #nosec inert, so the gate does not count it.
        self.write("c.go", "// #nosec G402\n")
        self.commit()
        langs = ["--suppressions", "go", "--suppressions", "python", "--suppressions", "js"]
        self.gates("--write", *langs)
        self.assertNotIn("c.go", self.baseline()["go-suppressions"])
        for path, (line, _) in samples.items():
            self.write(path, f"{line}\n{line}\n")
        out = self.gates(*langs, rc=1)
        languages = {".go": "go", ".py": "python", ".ts": "js", ".js": "js"}
        for path, (_, name) in samples.items():
            language = languages[os.path.splitext(path)[1]]
            self.assertIn(f"new or grown: {language}-suppressions {path}:0: {name}:", out)
        # Generated code is left out of the count; the rest of the count stands, and
        # the generated header in any other file is still counted.
        self.write("other.go", samples["m.go"][0] + "\n")
        self.gates("--write", "--suppressions", "go", "--generated", "m.go")
        counted = self.baseline()["go-suppressions"]
        self.assertNotIn("m.go", counted)
        self.assertIn("a.go", counted)
        self.assertTrue(any(k.startswith("generated:") for k in counted["other.go"]))

    def test_a_directive_widened_to_other_rules_fails_here_and_against_the_base(self) -> None:
        # path -> the directive as recorded, the same directive naming more or
        # other rules, and the key the changed one must appear under. The noqa lines are built
        # from two strings, so this module does not hold the directive itself.
        noqa = "# " + "noqa"
        cases = {
            "a.go": (
                "func f() { g() } //nolint:errcheck",
                "func f() { g() } //nolint:funlen,revive",
                "go-suppressions a.go:0: nolint: # inline suppressions for funlen,revive",
            ),
            # golangci-lint splits the list on commas and trims each name.
            "c.go": (
                "func f() { g() } //nolint:errcheck",
                "func f() { g() } //nolint:errcheck, gosec",
                "go-suppressions c.go:0: nolint: # inline suppressions for errcheck,gosec",
            ),
            "d.go": (
                "func f() { g() } //nolint: errcheck",
                "func f() { g() } //nolint: gosec",
                "go-suppressions d.go:0: nolint: # inline suppressions for gosec",
            ),
            "m.py": (
                f"import os  {noqa}: F401",
                f"import os  {noqa}: F401, F841",
                "python-suppressions m.py:0: noqa: # inline suppressions for F401,F841",
            ),
            # vulture reads one whitespace character at most after the colon; past that the
            # directive names no rule and suppresses every finding on its line.
            "w.py": (
                f"import os  {noqa}: F401",
                f"import os  {noqa}:  F401",
                "python-suppressions w.py:0: noqa: # inline suppressions sizes [1]",
            ),
            "b.ts": (
                "// biome-ignore lint/style/useConst: kept",
                "// biome-ignore lint/style/useConst lint/suspicious/noDebugger: kept",
                "js-suppressions b.ts:0: biome-ignore: # inline suppressions for "
                "lint/style/useConst lint/suspicious/noDebugger",
            ),
        }
        langs = ["--suppressions", "go", "--suppressions", "python", "--suppressions", "js"]
        for path, (before, _, _) in cases.items():
            self.write(path, before + "\n")
        self.gates("--write", *langs)
        self.commit()
        for path, (_, after, _) in cases.items():
            self.write(path, after + "\n")
        out = self.gates(*langs, rc=1)
        for _, _, key in cases.values():
            self.assertIn(f"new or grown: {key}", out)
        out = self.gates("--write", "--base", "HEAD", *langs, rc=1)
        for path, (_, _, key) in cases.items():
            tool = key.split(" ", 1)[0]
            self.assertIn(f"baseline grew since the base: {tool} {path}: ", out)

    def test_a_nolint_reason_can_change_and_the_count_stands(self) -> None:
        recorded = {"nolint: # inline suppressions for errcheck": [1]}
        self.write("a.go", "func f() { g() } //nolint:errcheck // the first reason\n")
        self.gates("--write", "--suppressions", "go")
        self.assertEqual(self.baseline()["go-suppressions"]["a.go"], recorded)
        self.write("a.go", "func f() { g() } //nolint:errcheck // a second reason\n")
        self.gates("--suppressions", "go")
        self.gates("--write", "--suppressions", "go")
        self.assertEqual(self.baseline()["go-suppressions"]["a.go"], recorded)

    def test_the_gate_reads_a_noqa_comment_as_vulture_does(self) -> None:
        # Real vulture, the version tests/e2e/uv.lock pins (2.16 when this was written),
        # reads the same lines: it reports the unused import exactly where the gate's
        # key names neither every rule nor F401 or V104, the codes vulture reads for it.
        noqa = "# " + "noqa"
        spellings = [
            noqa,
            noqa.upper(),
            f"{noqa}: F401",
            f"{noqa}: V104",
            f"{noqa}:  F401",
            f"{noqa}:  F841",
            f"{noqa}:F841,F401",
            f"{noqa}: F841",
            f"{noqa}: ABC1",
            f"{noqa}: F401 kept",
            f"{noqa.upper()}: f401",
            f"{noqa} : F401",
            "#" + "noqa: F401",
        ]
        files = [f"v{i}.py" for i in range(len(spellings))]
        for name, spelling in zip(files, spellings):
            self.write(name, f"import os  {spelling}\n")
        self.commit()
        self.gates("--write", "--suppressions", "python")
        keys = self.baseline()["python-suppressions"]
        reported = self.sh("vulture", *files, ok=(0, 3))
        for name, spelling in zip(files, spellings):
            noqa_keys = [k for k in keys.get(name, {}) if k.startswith("noqa:")]
            rules = [k.partition(" for ")[2].split(",") for k in noqa_keys]
            suppressed = any(r == [""] or {"F401", "V104"} & set(r) for r in rules)
            self.assertEqual(f"{name}:1: unused import" in reported, not suppressed, spelling)

    def test_a_pathspec_for_the_js_count_leaves_the_go_and_python_counts_whole(self) -> None:
        # The Makefile turns oxlint's ignorePatterns into such pathspecs; a non-JS
        # path there must not hide a Go or Python suppression.
        self.write("src/a.go", "package m //nolint:errcheck\n")
        self.write("src/b.py", "x = 1  # type" + ": ignore\n")  # split, so this module holds none
        self.write("src/c.ts", "// biome-ignore lint/style/useConst: kept\n")
        self.commit()
        langs = ["--suppressions", "go", "--suppressions", "python", "--suppressions", "js"]
        scoped = [f"--sources={t}=:(exclude)src/" for t in ("oxlint", "biome", "js-suppressions")]
        self.gates("--write", *langs, *scoped)
        self.assertIn("src/a.go", self.baseline()["go-suppressions"])
        self.assertIn("src/b.py", self.baseline()["python-suppressions"])
        self.assertNotIn("src/c.ts", self.baseline()["js-suppressions"])

    def test_a_write_keeps_the_other_tools_and_clears_a_tool_left_with_no_findings(self) -> None:
        self.write("m.py", many_args("f", 7))
        self.write("a.go", "package m //nolint\n")
        self.commit()
        self.gates("--write", self.ruff())
        self.gates("--write", "--suppressions", "go")
        self.assertIn("m.py", self.baseline()["ruff"])
        self.assertIn("a.go", self.baseline()["go-suppressions"])
        self.write("m.py", many_args("f", 5))
        self.gates("--write", self.ruff())
        self.assertEqual(self.baseline()["ruff"], {})
        self.assertIn("a.go", self.baseline()["go-suppressions"])


class Coverage(Tree):
    def test_a_go_file_behind_an_unlisted_tag_or_a_tag_set_without_a_report_fails(self) -> None:
        self.write("go.mod", "module example.test/m\n\ngo 1.22\n")
        self.write("m.go", "package m\n")
        self.write("extra.go", "//go:build extra\n\npackage m\n")
        self.write("g.json", '{"Issues": null}')
        self.commit()
        out = self.gates("--write", "--go-pass", "=g.json", rc=1)
        self.assertIn("did not read extra.go", out)
        self.gates("--go-pass", "=g.json", "--go-pass", "extra=g.json")
        self.assertIn("missing.json", self.gates("--go-pass", "extra=missing.json", rc=2))
        # The findings of every pass are read, not only the first pass's.
        shutil.copy(REPORTS / "golangci.json", self.root / "tagged.json")
        self.gates("--write", "--go-pass", "=g.json", "--go-pass", "extra=tagged.json")
        self.assertIn("rec.go", self.baseline()["golangci-lint"])

    def test_ruff_and_oxlint_must_read_every_tracked_file(self) -> None:
        for name in ("a.py", "b.py", "a.ts", "b.ts"):
            self.write(name, "a = 1\n")
        self.write(".oxlintrc.json", '{"ignorePatterns": ["b.ts"]}')
        self.commit()
        self.sh("sh", "-c", "ruff check --show-files --exclude b.py . > files.txt")
        oxlint = self.oxlint()
        out = self.gates("--write", "--ruff-files", "files.txt", oxlint, rc=1)
        self.assertIn("ruff did not read b.py", out)
        self.assertIn("oxlint read 1 files, git lists 2", out)
        self.gates("--write", "--ruff-files", "files.txt", "--exclude", "b.*", oxlint)
        # A tool that reads more files than git lists fails too.
        self.write(".oxlintrc.json", "{}")
        out = self.gates("--sources", "oxlint=:(exclude)a.ts", self.oxlint(), rc=1)
        self.assertIn("oxlint read 2 files, git lists 1", out)

    def test_the_expected_files_are_the_ones_on_disk_tracked_or_not(self) -> None:
        self.write("a.ts", "export const a = 1;\n")
        self.write("gone.py", "a = 1\n")
        self.commit()
        # A new file not yet added, and a tracked file deleted without git rm.
        self.write("new.ts", "export const b = 1;\n")
        (self.root / "gone.py").unlink()
        self.gates("--write", "--suppressions", "python", self.oxlint())
        # A directive in a file not yet added is counted too.
        self.write("new.go", "package m //nolint\n")
        self.gates("--write", "--suppressions", "go")
        self.assertIn("new.go", self.baseline()["go-suppressions"])


class Readers(Tree):
    """Rule and size from reports the real tools wrote on known samples."""

    def recorded(self, tool: str, name: str, times: int = 1) -> dict:
        # Biome reads any file named biome.json as its config, so a report never takes that name.
        shutil.copy(REPORTS / name, self.root / f"report-{name}")
        self.gates("--write", *[f"{tool}=report-{name}"] * times)
        sizes: dict = {}
        for keys in self.baseline()[tool].values():
            for key, values in keys.items():
                sizes.setdefault(key.split(": ", 1)[0], []).extend(values)
        return {rule: sorted(values) for rule, values in sizes.items()}

    def test_golangci_lint_rules_and_sizes(self) -> None:
        # Read twice, as two build-tag passes would report it: each finding counts once.
        self.assertEqual(
            self.recorded("golangci-lint", "golangci.json", times=2),
            {
                "cyclop": [12, 53],
                "funlen/statements": [57, 106],
                "funlen/lines": [87],
                "gocognit": [52],
                "lll": [133],
                "maintidx": [-19],
                "nestif": [6],
                "revive/argument-limit": [7],
                "revive/file-length-limit": [560],
            },
        )
        # maintidx's message also states the Halstead volume; the key keeps the function only.
        keys = self.baseline()["golangci-lint"]["rec.go"]
        self.assertIn("maintidx: Function name: Maintainability", keys)

    def test_ruff_oxlint_biome_sizes(self) -> None:
        self.assertEqual(self.recorded("ruff", "ruff.json"), {"PLR0913": [8], "C901": [12]})
        self.write("rec.ts", "")
        self.commit()
        self.assertEqual(self.recorded("oxlint", "oxlint.json"), {"eslint(complexity)": [19, 19]})
        # A number before a sentence's full stop is a number: the key does not hold the size.
        key = "eslint(complexity): function `first` has a complexity of #. Maximum allowed is #."
        self.assertIn(key, self.baseline()["oxlint"]["rec.ts"])
        rule = "lint/complexity/noExcessiveCognitiveComplexity"
        self.assertEqual(self.recorded("biome", "biome-report.json"), {rule: [18, 18]})
        # The sample's text before the findings is non-ASCII: the lines come from bytes.
        self.write("b.json", "{}")
        self.assertIn("biome rec.ts:4,36:", self.gates("biome=report-biome-report.json", rc=1))
        # biome's own file count must cover its tracked files, the --sources ones too.
        self.write("extra.json", "{}")
        self.commit()
        out = self.gates("--sources", "biome=*.json", "biome=report-biome-report.json", rc=1)
        self.assertIn("biome read 1 files, git lists", out)

    def test_complexipy_is_ratcheted_and_feeds_the_planted_check(self) -> None:
        self.assertEqual(
            self.recorded("complexipy", "complexipy.json"), {"cognitive-complexity": [21]}
        )
        args = ["--fixture", "complexipy=rec.py", "complexipy=report-complexipy.json"]
        self.gates(*args, "--require", "complexipy:cognitive-complexity:: cognitive is", rc=1)
        self.gates("--write", *args, "--require", "complexipy:cognitive-complexity:: cognitive is")
        out = self.gates(*args, "--require", "complexipy:cognitive-complexity:: other is", rc=1)
        self.assertIn("no longer fires", out)

    def test_a_pylint_cycle_sits_on_the_tree_and_feeds_the_planted_check(self) -> None:
        # Recorded from pylint's cyclic-import and too-many-lines over a sample
        # with one cycle and one 601-line module; absolutePath was removed.
        self.assertEqual(
            self.recorded("pylint", "pylint.json"), {"cyclic-import": [0], "too-many-lines": [601]}
        )
        self.assertEqual(sorted(self.baseline()["pylint"]), [".", "long.py"])
        at = "--require-at", ".=pylint:cyclic-import:cyc.first -> cyc.second"
        # The planted cycle leaves the ratchet; the long module stays in it.
        self.gates("--write", *at, "pylint=report-pylint.json")
        self.assertEqual(list(self.baseline()["pylint"]), ["long.py"])
        self.gates(*at, "pylint=report-pylint.json")
        out = self.gates(
            "--require-at", ".=pylint:cyclic-import:other", "pylint=report-pylint.json", rc=1
        )
        self.assertIn("no longer fires", out)
        self.assertIn("new or grown: pylint .:1: cyclic-import", out)

    def test_a_report_that_is_incomplete_or_reworded_is_an_error(self) -> None:
        for name, text in [
            ("g.json", '{"Report": {}}'),
            (
                "o.json",
                '{"diagnostics": [{"code": "eslint(max-params)", "filename": "a.ts", '
                '"labels": [], "message": "too many"}], "number_of_files": 1}',
            ),
            ("bi.json", '{"summary": {"diagnosticsNotPrinted": 3}, "diagnostics": []}'),
        ]:
            self.write(name, text)
        self.assertIn("unexpected shape", self.gates("golangci-lint=g.json", rc=2))
        self.assertIn("no longer states its size", self.gates("oxlint=o.json", rc=2))
        self.assertIn("left diagnostics out", self.gates("biome=bi.json", rc=2))
        # A tool with no entry in the directive inventory cannot join the gate.
        self.assertIn(
            "nosuch has no entry in the directive inventory", self.gates("nosuch=bi.json", rc=2)
        )
        self.assertIn("unknown tool 'mypy'", self.gates("mypy=bi.json", rc=2))
        # A baseline of the wrong shape is a read failure too, not a traceback.
        self.write("empty.json", "[]")
        for text in ("[]", '{"ruff": {"m.py": {"k": [1.5]}}}', '{"ruff": []}'):
            self.write("b.json", text)
            self.assertIn("b.json is not a baseline", self.gates("ruff=empty.json", rc=2))


if __name__ == "__main__":
    unittest.main()
