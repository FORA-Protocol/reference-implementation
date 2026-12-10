// A Go test reaches an httptest peer through a client built for the test,
// passed to the production constructor's own client or transport argument. It
// never relaxes the SDK's SSRF guard for the whole process through the SDK's
// environment opt-outs: a switch set that way reaches every client the code
// under test builds, so the test stops showing what a deployment does.
//
// This guard refuses any Go file below the directory holding go.mod that names
// one of those switches in a string literal, the form t.Setenv, os.Setenv, a
// table of variables and a constant all share. It reads every Go file
// moduleGoFiles yields: production, test and generated files, whatever their
// build tags, under tests/ as well as src/ and internal/. It leaves out only
// what the go command never reads, directories and files whose names begin
// with "." or "_" and directories named testdata, and node_modules, which
// go.mod ignores, so worktrees and module caches that tools keep in hidden
// directories of a checkout stay out. It reads production files because the
// mechanism it replaced was a helper in a plain .go file, and the tests that
// called the helper named neither switch. It reads whole literals only: a name
// assembled from pieces, even two literals joined with +, is not seen. A file
// that must name a switch, production or test, is exempt by path with a reason
// in testSwitchExemptions. Of the files it reads it skips one, its own, since
// it has to name the switches to look for them.
package guards

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil/testfile"
)

// testSwitches are the SDK's environment opt-outs: SKIP_SSRF turns the address
// guard off, ALLOW_INSECURE lets plain http through the scheme guard.
var testSwitches = []string{"SKIP_SSRF", "ALLOW_INSECURE"}

// testSwitchGuardFile is this file, the one file the scan skips.
const testSwitchGuardFile = "internal/guards/test_switch_guard_test.go"

// testSwitchExemptions are the files still allowed to name a switch, each with
// its reason. The list only shrinks: maxTestSwitchExemptions caps it, and an
// entry whose file no longer names a switch is refused, so the fix that removes
// a file's switch also removes its entry.
var testSwitchExemptions = map[string]string{
	// The identity MCP fixture sets both switches, and they stay until the SDK
	// or the placement of these tests changes. The pinned SDK v1.2.1 builds its
	// own guarded transport for two legs and takes no caller transport for
	// them: the offer-derived RPC pool (account RPCs and usage reports,
	// connect/client.go:99, offerDerivedClient over
	// resolvers.NewGuardedTransport) and the content fetch.
	// WithGuardedBaseTransport only sets a base under the guard, and SSRFGuard
	// (resolvers/wbakeyresolver.go:243) overwrites its DialContext with the
	// guarded dialer, which refuses a loopback peer. So no injected client
	// reaches this fixture's httptest peers on those legs.
	// TestGuardedLegs_DialUnderTheSSRFGuard in src/identity/internal/forasdk
	// shows all four (register, account status, the usage report and the
	// content fetch) refusing a loopback peer over plain http and over https
	// with the service's own transports passed in; that the SDK offers no
	// other transport slot on them is read from the source cited above.
	"src/identity/internal/mcp/fixture_test.go": "the SDK's offer-derived RPC pool and content fetch take no caller transport",
}

// maxTestSwitchExemptions is the ceiling on testSwitchExemptions. Lower it when
// an entry goes; never raise it.
const maxTestSwitchExemptions = 1

// switchesNamedIn returns "line: SWITCH" for every string literal in src whose
// value is one of the switches.
func switchesNamedIn(t *testing.T, name string, src []byte) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	var found []string
	ast.Inspect(f, func(n ast.Node) bool {
		if e, ok := n.(ast.Expr); ok {
			if value, ok := stringValue(e); ok && slices.Contains(testSwitches, value) {
				found = append(found, strconv.Itoa(fset.Position(e.Pos()).Line)+": "+value)
			}
		}
		return true
	})
	return found
}

// testSwitchUses maps every Go file moduleGoFiles yields under root that names
// a switch, this file aside, onto where it does.
func testSwitchUses(t *testing.T, root string) map[string][]string {
	t.Helper()
	uses := map[string][]string{}
	for _, rel := range moduleGoFiles(t, root) {
		if rel == testSwitchGuardFile {
			continue
		}
		src, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		if found := switchesNamedIn(t, rel, src); len(found) > 0 {
			uses[rel] = found
		}
	}
	return uses
}

// switchViolations returns one line per file in uses that is not exempt, and
// one per exemption whose file no longer names a switch.
func switchViolations(uses map[string][]string, exemptions map[string]string) []string {
	var out []string
	for rel, found := range uses {
		if _, ok := exemptions[rel]; !ok {
			out = append(out, rel+" names an SSRF opt-out ("+strings.Join(found, ", ")+
				"): inject a client built for the test instead")
		}
	}
	for rel := range exemptions {
		if _, ok := uses[rel]; !ok {
			out = append(out, rel+" is exempt but names no SSRF opt-out: remove its entry and lower maxTestSwitchExemptions")
		}
	}
	slices.Sort(out)
	return out
}

func TestNoGoFileNamesAnSSRFOptOut(t *testing.T) {
	t.Parallel()
	for _, v := range switchViolations(testSwitchUses(t, repoRoot(t)), testSwitchExemptions) {
		t.Error(v)
	}
}

func TestMeta_SSRFOptOutExemptionsOnlyShrink(t *testing.T) {
	t.Parallel()
	// An entry whose file no longer names a switch is refused by
	// switchViolations, which TestNoGoFileNamesAnSSRFOptOut runs.
	assertExemptionsOnlyShrink(t, "testSwitchExemptions", testSwitchExemptions, maxTestSwitchExemptions, nil)
}

// TestMeta_SSRFOptOutRuleRefusesUnlistedFilesAndStaleExemptions drives the
// rule rather than the detector, through inputs no passing tree produces. The
// real tree has no violation, so without this the rule could stop refusing
// and every test would still pass. A file that names a switch and has no entry
// is refused with each switch it names and the line, an entry whose file names
// none is refused as stale, an entry whose file names one is not refused, and
// the refusals come out sorted. The exemptions are made up here, so the real
// list can shrink to nothing without this test changing.
func TestMeta_SSRFOptOutRuleRefusesUnlistedFilesAndStaleExemptions(t *testing.T) {
	t.Parallel()
	const a, b = "src/a/a_test.go", "src/b/b_test.go"
	const (
		staleA     = a + " is exempt but names no SSRF opt-out: remove its entry and lower maxTestSwitchExemptions"
		bNamesBoth = b + " names an SSRF opt-out (7: SKIP_SSRF, 9: ALLOW_INSECURE): " +
			"inject a client built for the test instead"
		bNamesOne = b + " names an SSRF opt-out (3: ALLOW_INSECURE): inject a client built for the test instead"
	)
	for _, tc := range []struct {
		name       string
		uses       map[string][]string
		exemptions map[string]string
		want       []string
	}{
		{
			name: "a clean tree with no entry",
			uses: map[string][]string{}, exemptions: map[string]string{},
		},
		{
			name:       "a file with an entry that names a switch",
			uses:       map[string][]string{a: {"12: SKIP_SSRF"}},
			exemptions: map[string]string{a: "a reason"},
		},
		{
			name:       "a file with no entry that names both switches",
			uses:       map[string][]string{b: {"7: SKIP_SSRF", "9: ALLOW_INSECURE"}},
			exemptions: map[string]string{},
			want:       []string{bNamesBoth},
		},
		{
			name:       "an entry whose file names no switch",
			uses:       map[string][]string{},
			exemptions: map[string]string{a: "a reason"},
			want:       []string{staleA},
		},
		{
			name:       "a file with an entry beside a file with none",
			uses:       map[string][]string{a: {"12: SKIP_SSRF"}, b: {"3: ALLOW_INSECURE"}},
			exemptions: map[string]string{a: "a reason"},
			want:       []string{bNamesOne},
		},
		{
			name:       "a stale entry beside a file with no entry",
			uses:       map[string][]string{b: {"3: ALLOW_INSECURE"}},
			exemptions: map[string]string{a: "a reason"},
			want:       []string{staleA, bNamesOne},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := switchViolations(tc.uses, tc.exemptions); !slices.Equal(got, tc.want) {
				t.Errorf("switchViolations = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestMeta_SSRFOptOutDetectorReadsEveryForm runs the scan over each way a file
// can name a switch, so a scan that missed one form fails here, not in a later
// review.
func TestMeta_SSRFOptOutDetectorReadsEveryForm(t *testing.T) {
	t.Parallel()
	forms := map[string]string{
		"t.Setenv":     `t.Setenv("SKIP_SSRF", "1")`,
		"os.Setenv":    `_ = os.Setenv("ALLOW_INSECURE", "1")`,
		"a table key":  `_ = map[string]string{"ALLOW_INSECURE": "true"}`,
		"a raw string": "t.Setenv(`SKIP_SSRF`, \"\")",
	}
	for form, stmt := range forms {
		src := "package p\nimport (\"os\"; \"testing\")\nvar _ = os.Setenv\nfunc TestX(t *testing.T) {\n" + stmt + "\n}\n"
		if found := switchesNamedIn(t, form+"_test.go", []byte(src)); len(found) != 1 {
			t.Errorf("%s: the scan found %v, want one switch", form, found)
		}
	}
	const constant = "package p\nconst skip = \"SKIP_SSRF\"\n"
	if found := switchesNamedIn(t, "const_test.go", []byte(constant)); len(found) != 1 {
		t.Errorf("a constant: the scan found %v, want one switch", found)
	}
}

// plantFiles writes each of files, keyed by its slash path relative to root,
// into a tree under root.
func plantFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, src := range files {
		testfile.WriteAt(t, filepath.Join(root, filepath.FromSlash(rel)), []byte(src), testfile.Perm{Dir: 0o750, File: 0o600})
	}
}

// TestMeta_SSRFOptOutGuardReadsEveryPlacement plants the retired mechanism in a
// tree of its own: a helper in a plain .go file that sets both switches, called
// by a test that names neither. The guard must report the helper, and a test
// file that sets a switch itself.
func TestMeta_SSRFOptOutGuardReadsEveryPlacement(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	plantFiles(t, root, map[string]string{
		"internal/fixture/loopback.go": "package fixture\nimport \"testing\"\n" +
			"func AllowLoopback(t *testing.T) { t.Setenv(\"SKIP_SSRF\", \"1\"); t.Setenv(\"ALLOW_INSECURE\", \"1\") }\n",
		"src/svc/svc_test.go": "package svc\nimport (\"testing\"; \"example/internal/fixture\")\n" +
			"func TestX(t *testing.T) { fixture.AllowLoopback(t) }\n",
		"src/other/other_test.go": "package other\nimport \"testing\"\n" +
			"func TestY(t *testing.T) { t.Setenv(\"SKIP_SSRF\", \"1\") }\n",
	})
	got := slices.Sorted(maps.Keys(testSwitchUses(t, root)))
	want := []string{"internal/fixture/loopback.go", "src/other/other_test.go"}
	if !slices.Equal(got, want) {
		t.Errorf("the scan reported %v, want %v", got, want)
	}
}

// TestMeta_SSRFOptOutGuardReadsTheWholeModule plants a switch in each kind of
// place a Go file of the module can sit, and in each tree the guard leaves out,
// under a root whose name begins with a dot, as a checkout's can. The guard must
// report every file of the first group: one beside go.mod, files under tests/,
// a hand-written connect.go, generated files, and a test built only under a
// tag. It must report none of the second: a worktree and a module cache kept in
// hidden directories, node_modules, testdata, and other names beginning with
// "." or "_". The same tree read through a symbolic link must give the same
// answer.
func TestMeta_SSRFOptOutGuardReadsTheWholeModule(t *testing.T) {
	t.Parallel()
	const namesASwitch = "package p\nconst s = \"SKIP_SSRF\"\n"
	read := []string{
		"main.go",
		"tests/e2e/proxy/main.go",
		"tests/e2e/proxy/routes_test.go",
		"internal/x/connect.go",
		"src/svc/db/sqlc/models.go",
		"src/svc/gen/svc.pb.go",
	}
	leftOut := []string{
		".worktrees/agent-1/src/old/old_test.go",
		".cache/go/pkg/mod/example.com/sdk@v1/guard.go",
		"tests/e2e/fastly-edge/node_modules/@fora/edge/x.go",
		"internal/x/testdata/f.go",
		"src/_scratch/x.go",
		"src/svc/._svc.go",
		"src/svc/_svc.go",
	}
	files := map[string]string{}
	for _, rel := range append(slices.Clone(read), leftOut...) {
		files[rel] = namesASwitch
	}
	files["tests/e2e/proxy/routes_test.go"] = "//go:build integration\n\n" + namesASwitch
	root := filepath.Join(t.TempDir(), ".checkout")
	plantFiles(t, root, files)
	want := slices.Sorted(slices.Values(read))
	if got := slices.Sorted(maps.Keys(testSwitchUses(t, root))); !slices.Equal(got, want) {
		t.Errorf("the scan reported %v, want %v", got, want)
	}
	t.Run("a symlinked root", func(t *testing.T) {
		link := filepath.Join(t.TempDir(), "checkout")
		if err := os.Symlink(root, link); err != nil {
			t.Skipf("no symbolic link here: %v", err)
		}
		if got := slices.Sorted(maps.Keys(testSwitchUses(t, link))); !slices.Equal(got, want) {
			t.Errorf("through a symlinked root the scan reported %v, want %v", got, want)
		}
	})
}
