// Guard: depguard's test-code globs match every file no production build
// compiles.
//
// depguard's tlstrust-not-in-test-code rule names test code by path globs, so
// a file the globs miss can import tlstrust and pass lint. This guard derives
// test code from the build instead. A file no production binary compiles is
// one of these:
//
//   - a _test.go file;
//   - a file the build leaves out when no build tag is set, as it leaves out
//     the integration- and e2e-tagged files;
//   - a file of a package that no command under src/*/cmd imports, directly
//     or through another package, as go list -deps reports it.
//
// It fails, naming the file, for each such file the rule's files globs do not
// match. The globs are read from .golangci.yml and compiled with
// github.com/gobwas/glob, the library depguard compiles them with, and matched
// against the file's absolute slash path, the name depguard matches.
package guards

import (
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gobwas/glob"
	"gopkg.in/yaml.v3"
)

// tlstrustTestCodeRule is the depguard rule whose files globs name test code.
const tlstrustTestCodeRule = "tlstrust-not-in-test-code"

// productionCommands is the go list pattern for every production binary.
const productionCommands = "./src/.../cmd/..."

// depguardPathVariables are the files-list variables depguard expands, with
// their expansions.
var depguardPathVariables = map[string]string{"$all": "**/*.go", "$test": "**/*_test.go"}

// depguardFiles is a depguard rule's files list, compiled.
type depguardFiles struct {
	include, exclude []glob.Glob
}

// compileDepguardFiles compiles patterns as depguard does: a variable becomes
// its expansion, a leading "!" makes the glob exclude, and "/" separates path
// elements.
func compileDepguardFiles(t *testing.T, patterns []string) depguardFiles {
	t.Helper()
	var files depguardFiles
	for _, p := range patterns {
		into := &files.include
		if rest, negated := strings.CutPrefix(p, "!"); negated {
			into, p = &files.exclude, rest
		}
		if expansion, isVariable := depguardPathVariables[p]; isVariable {
			p = expansion
		}
		g, err := glob.Compile(p, '/')
		if err != nil {
			t.Fatalf("compile depguard files glob %q: %v", p, err)
		}
		*into = append(*into, g)
	}
	return files
}

// match reports whether the rule applies to the file at abs, as depguard
// decides it: an empty include list matches every file.
func (f depguardFiles) match(abs string) bool {
	matches := func(g glob.Glob) bool { return g.Match(abs) }
	included := len(f.include) == 0 || slices.ContainsFunc(f.include, matches)
	return included && !slices.ContainsFunc(f.exclude, matches)
}

// depguardRuleFiles reads the files list of the named depguard rule from
// .golangci.yml, and fails when the rule has none.
func depguardRuleFiles(t *testing.T, root, rule string) []string {
	t.Helper()
	var cfg struct {
		Linters struct {
			Settings struct {
				Depguard struct {
					Rules map[string]struct {
						Files []string `yaml:"files"`
					} `yaml:"rules"`
				} `yaml:"depguard"`
			} `yaml:"settings"`
		} `yaml:"linters"`
	}
	raw, err := os.ReadFile(filepath.Join(root, ".golangci.yml"))
	if err != nil {
		t.Fatalf("read .golangci.yml: %v", err)
	}
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("parse .golangci.yml: %v", err)
	}
	files := cfg.Linters.Settings.Depguard.Rules[rule].Files
	if len(files) == 0 {
		t.Fatalf("depguard rule %s has no files list in .golangci.yml", rule)
	}
	return files
}

// productionPackage is one package that some production binary compiles.
type productionPackage struct {
	// importPath is the package's import path.
	importPath string
	// dir is the package's root-relative slash directory when the package is
	// in this module, and "" when it is in the standard library or another
	// module.
	dir string
}

// productionPackages lists every package that some production binary
// compiles under the build tags tags ("" for none), as go list -deps reports
// it: the commands under src/*/cmd and every package they import, directly or
// through another package, the standard library's and other modules'
// included.
func productionPackages(t *testing.T, root, tags string) []productionPackage {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", "list", "-tags="+tags, "-deps",
		"-f", "{{.ImportPath}}\t{{if .Module}}{{if .Module.Main}}{{.Dir}}{{end}}{{end}}", productionCommands)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -tags=%s -deps %s: %v", tags, productionCommands, err)
	}
	var pkgs []productionPackage
	for line := range strings.Lines(string(out)) {
		importPath, dir, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
		pkg := productionPackage{importPath: importPath}
		if dir != "" {
			rel, relErr := filepath.Rel(root, dir)
			if relErr != nil {
				t.Fatalf("relate %s to %s: %v", dir, root, relErr)
			}
			pkg.dir = filepath.ToSlash(rel)
		}
		pkgs = append(pkgs, pkg)
	}
	if !slices.ContainsFunc(pkgs, func(pkg productionPackage) bool { return pkg.dir != "" }) {
		t.Fatalf("go list -tags=%s -deps %s found no package of this module", tags, productionCommands)
	}
	return pkgs
}

// productionPackageDirs is the set of root-relative directories of the
// module's packages that some production binary compiles, with no build tag
// set.
func productionPackageDirs(t *testing.T, root string) map[string]bool {
	t.Helper()
	dirs := map[string]bool{}
	for _, pkg := range productionPackages(t, root, "") {
		if pkg.dir != "" {
			dirs[pkg.dir] = true
		}
	}
	return dirs
}

// untaggedBuildIncludes reports whether a build with no build tag set
// compiles the file at root-relative rel.
func untaggedBuildIncludes(t *testing.T, root, rel string) bool {
	t.Helper()
	untagged := buildContext()
	included, err := untagged.MatchFile(filepath.Join(root, path.Dir(rel)), path.Base(rel))
	if err != nil {
		t.Fatalf("match %s against the untagged build: %v", rel, err)
	}
	return included
}

// testCodeKind names why no production build compiles rel, or returns "" when
// one does.
func testCodeKind(t *testing.T, root, rel string, production map[string]bool) string {
	t.Helper()
	switch {
	case strings.HasSuffix(rel, "_test.go"):
		return "a _test.go file"
	case !untaggedBuildIncludes(t, root, rel):
		return "built only under a build tag"
	case !production[path.Dir(rel)]:
		return "in a package no production binary imports"
	}
	return ""
}

// testCodeFiles maps every module Go file that no production build compiles
// to the reason.
func testCodeFiles(t *testing.T, root string) map[string]string {
	t.Helper()
	production := productionPackageDirs(t, root)
	kinds := map[string]string{}
	for _, rel := range moduleGoFiles(t, root) {
		if kind := testCodeKind(t, root, rel, production); kind != "" {
			kinds[rel] = kind
		}
	}
	return kinds
}

// TestTLSTrustRuleCoversAllTestCode fails for every file no production build
// compiles that depguard's tlstrust-not-in-test-code globs do not match.
func TestTLSTrustRuleCoversAllTestCode(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(repoRoot(t))
	if err != nil {
		t.Fatalf("resolve the repository root: %v", err)
	}
	rule := compileDepguardFiles(t, depguardRuleFiles(t, root, tlstrustTestCodeRule))
	kinds := testCodeFiles(t, root)
	for _, rel := range slices.Sorted(maps.Keys(kinds)) {
		if !rule.match(filepath.ToSlash(filepath.Join(root, rel))) {
			t.Errorf("%s is %s, so no production build compiles it, but no files glob of depguard's %s "+
				"rule in .golangci.yml matches it; add one", rel, kinds[rel], tlstrustTestCodeRule)
		}
	}
}

// TestMeta_TestCodeFilesSeesEveryKind checks that each kind of test code is
// found in the tree and that a production command's own file is not, so a
// classifier that stops seeing a kind fails here rather than passing a tree it
// no longer reads.
func TestMeta_TestCodeFilesSeesEveryKind(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(repoRoot(t))
	if err != nil {
		t.Fatalf("resolve the repository root: %v", err)
	}
	kinds := testCodeFiles(t, root)
	for rel, want := range map[string]string{
		"internal/guards/test_code_globs_guard_test.go":       "a _test.go file",
		"internal/tcstart/tcstart.go":                         "built only under a build tag",
		"src/exchange/internal/e2econtrol/routes.go":          "built only under a build tag",
		"src/broker/internal/essearch/essearchtest/server.go": "in a package no production binary imports",
		"src/exchange/cmd/server/main.go":                     "",
		"src/exchange/cmd/server/controls_production.go":      "",
	} {
		if got := kinds[rel]; got != want {
			t.Errorf("%s is classified %q, want %q", rel, got, want)
		}
	}
}

// TestMeta_DepguardFilesMatchAsDepguardDoes feeds the compiled files list the
// forms the rule uses, and checks each against paths depguard would and would
// not apply it to.
func TestMeta_DepguardFilesMatchAsDepguardDoes(t *testing.T) {
	t.Parallel()
	files := compileDepguardFiles(t, []string{"$test", "**/*test/*.go", "**/internal/db/testing.go", "!**/keep/**"})
	for abs, want := range map[string]bool{
		"/r/src/a/b_test.go":             true,
		"/r/src/a/sitemaptest/fake.go":   true,
		"/r/src/a/sitemaptest/deep/x.go": false,
		"/r/internal/db/testing.go":      true,
		"/r/internal/db/pool.go":         false,
		"/r/src/keep/b_test.go":          false,
		"/r/src/contest/main.go":         true,
		"/r/src/a/contest.go":            false,
	} {
		if got := files.match(abs); got != want {
			t.Errorf("match(%s) = %v, want %v", abs, got, want)
		}
	}
	if !compileDepguardFiles(t, nil).match("/r/any.go") {
		t.Error("an empty files list must match every file, as depguard reads it")
	}
}
