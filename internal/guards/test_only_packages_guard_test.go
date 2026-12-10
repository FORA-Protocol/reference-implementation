// Guard: no production binary compiles a test-only package.
//
// A test-only package is one of these:
//
//   - internal/dialaddr, whose transport dials one fixed address whatever host
//     a request names, while production dials the host a request names;
//   - internal/testutil and every package under it;
//   - the standard library's testing and net/http/httptest, which a package
//     imports when it takes a testing.TB or starts an httptest server.
//
// The production packages are the ones productionPackages lists: go list
// -deps over every command under src/*/cmd, once for each build in
// productionBuildTags. With no build tag set it is the same list
// testCodeFiles reads. A package is refused by the import path or
// directory it has, not by the name of the package that imports it, so a
// production package whose name ends in "test" is held to this guard like any
// other.
package guards

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// testOnlyDirs are the module's test-only packages by root-relative
// directory: each directory, and every directory under it.
var testOnlyDirs = []string{"internal/dialaddr", "internal/testutil"}

// testOnlyStdPackages are the standard-library packages only test code
// imports.
var testOnlyStdPackages = []string{"testing", "net/http/httptest"}

// productionBuildTags are the build tags production binaries are built with:
// none, and e2e, with which the Exchange image the e2e stack runs is built
// (src/exchange/Dockerfile, the builder-e2e stage).
var productionBuildTags = []string{"", e2eTag}

// testOnlyInProduction returns the import path of every package in pkgs that
// is test-only.
func testOnlyInProduction(pkgs []productionPackage) []string {
	var found []string
	for _, pkg := range pkgs {
		underTestOnlyDir := pkg.dir != "" && slices.ContainsFunc(testOnlyDirs, func(dir string) bool {
			return pkg.dir == dir || strings.HasPrefix(pkg.dir, dir+"/")
		})
		if underTestOnlyDir || (pkg.dir == "" && slices.Contains(testOnlyStdPackages, pkg.importPath)) {
			found = append(found, pkg.importPath)
		}
	}
	return found
}

// TestProductionCompilesNoTestOnlyPackage fails for every test-only package
// that some production binary compiles, under any of productionBuildTags.
func TestProductionCompilesNoTestOnlyPackage(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(repoRoot(t))
	if err != nil {
		t.Fatalf("resolve the repository root: %v", err)
	}
	untagged := map[string]bool{}
	for _, tags := range productionBuildTags {
		pkgs := productionPackages(t, root, tags)
		for _, importPath := range testOnlyInProduction(pkgs) {
			t.Errorf("a production binary built with -tags=%s compiles %s, a test-only package; `go list -tags=%s -deps -f "+
				"'{{.ImportPath}}: {{.Imports}}' %s` shows which package imports it", tags, importPath, tags, productionCommands)
		}
		if tags == "" {
			for _, pkg := range pkgs {
				untagged[pkg.importPath] = true
			}
		} else if !slices.ContainsFunc(pkgs, func(pkg productionPackage) bool { return !untagged[pkg.importPath] }) {
			t.Errorf("the build with -tags=%s compiles no package the untagged build does not, so this guard reads "+
				"nothing the untagged pass did not", tags)
		}
	}
}

// TestMeta_TestOnlyDetectorSeesEveryForm feeds the detector each test-only
// package and the packages it must not refuse, so a detector that stops
// matching a form fails here rather than passing the tree.
func TestMeta_TestOnlyDetectorSeesEveryForm(t *testing.T) {
	t.Parallel()
	const module = "example.test/m/"
	cases := []struct {
		pkg  productionPackage
		want bool
	}{
		{productionPackage{module + "internal/dialaddr", "internal/dialaddr"}, true},
		{productionPackage{module + "internal/dialaddr/sub", "internal/dialaddr/sub"}, true},
		{productionPackage{module + "internal/testutil", "internal/testutil"}, true},
		{productionPackage{module + "internal/testutil/httptesttls", "internal/testutil/httptesttls"}, true},
		{productionPackage{"testing", ""}, true},
		{productionPackage{"net/http/httptest", ""}, true},
		{productionPackage{module + "internal/attest", "internal/attest"}, false},
		{productionPackage{module + "internal/testutilities", "internal/testutilities"}, false},
		{productionPackage{module + "internal/dialaddress", "internal/dialaddress"}, false},
		{productionPackage{"testing/fstest", ""}, false},
		{productionPackage{"net/http", ""}, false},
	}
	for _, c := range cases {
		got := len(testOnlyInProduction([]productionPackage{c.pkg})) == 1
		if got != c.want {
			t.Errorf("%s (dir %q): refused = %v, want %v", c.pkg.importPath, c.pkg.dir, got, c.want)
		}
	}
}
