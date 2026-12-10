package guards

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
)

// assertExemptionsOnlyShrink holds a guard's exemption list, named list, to
// these rules: no more than ceiling entries, a reason on each, and each naming
// a file that exists under the repository root. Every reason-carrying
// exemption list in this package uses it: the test-switch, httptest-trust and
// both ver allowlists. When stillNeeded is not
// nil, an entry it reports as no longer needed is refused too, so an exemption
// that outlives its cause cannot exempt a file that later breaks the rule.
func assertExemptionsOnlyShrink(
	t testing.TB, list string, exempt map[string]string, ceiling int, stillNeeded func(rel string) bool,
) {
	t.Helper()
	if len(exempt) > ceiling {
		t.Errorf("%s holds %d files, more than its ceiling of %d: the list only shrinks",
			list, len(exempt), ceiling)
	}
	root := repoRoot(t)
	for rel, reason := range exempt {
		if strings.TrimSpace(reason) == "" {
			t.Errorf("%s: %s is exempt with no reason", list, rel)
		}
		if _, err := os.Stat(filepath.Join(root, rel)); err != nil {
			t.Errorf("%s: %s is exempt but unreadable (%v); drop the entry if the file is gone", list, rel, err)
			continue
		}
		if stillNeeded != nil && !stillNeeded(rel) {
			t.Errorf("%s: %s is exempt but the guard would not flag it; drop the entry and lower the ceiling",
				list, rel)
		}
	}
}

// TestAssertExemptionsOnlyShrink_RefusesEachBrokenRule runs the shared
// exemption check on lists that break one rule each, and on one that breaks
// none. Each broken list draws exactly the failure that names its rule.
func TestAssertExemptionsOnlyShrink_RefusesEachBrokenRule(t *testing.T) {
	valid := map[string]string{"go.mod": "a reason"}
	needed := func(string) bool { return true }
	for name, tc := range map[string]struct {
		exempt      map[string]string
		ceiling     int
		stillNeeded func(string) bool
		want        string
	}{
		"valid":            {valid, 1, needed, ""},
		"over the ceiling": {valid, 0, needed, "more than its ceiling"},
		"no reason":        {map[string]string{"go.mod": " "}, 1, needed, "with no reason"},
		"no such file":     {map[string]string{"no/such/file.go": "a reason"}, 1, needed, "unreadable"},
		"no longer needed": {valid, 1, func(string) bool { return false }, "the guard would not flag it"},
	} {
		got := testutil.FailuresOf(t, func(tb testing.TB) {
			assertExemptionsOnlyShrink(tb, "list", tc.exempt, tc.ceiling, tc.stillNeeded)
		})
		if tc.want == "" {
			if len(got) != 0 {
				t.Errorf("%s: refused with %q", name, got)
			}
			continue
		}
		if len(got) != 1 || !strings.Contains(got[0], tc.want) {
			t.Errorf("%s: failures %q, want one naming %q", name, got, tc.want)
		}
	}
}
