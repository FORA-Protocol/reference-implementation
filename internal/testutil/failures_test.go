package testutil

import (
	"strings"
	"testing"
)

// FailuresOf returns the message of each failure body reports, and refuses a
// body that leaves nothing to assert on. Each refusal is read through an outer
// FailuresOf, so the case shows FailuresOf failing its own tb exactly once.
func TestFailuresOf_ReturnsMessagesAndRefusesWhatHasNone(t *testing.T) {
	got := FailuresOf(t, func(tb testing.TB) {
		tb.Errorf("first")
		tb.Errorf("second")
	})
	if strings.Join(got, ",") != "first,second" {
		t.Fatalf("FailuresOf = %q, want the two messages", got)
	}
	for name, tc := range map[string]struct {
		body func(tb testing.TB)
		want string
	}{
		"panicked": {func(testing.TB) { panic("boom") }, "FailuresOf: body panicked"},
		"Fail":     {func(tb testing.TB) { tb.Fail() }, "FailuresOf: body failed without a message"},
		"FailNow":  {func(tb testing.TB) { tb.FailNow() }, "FailuresOf: body failed without a message"},
		"Skip":     {func(tb testing.TB) { tb.Skip("not here") }, "FailuresOf: body skipped: not here"},
	} {
		outer := FailuresOf(t, func(tb testing.TB) { FailuresOf(tb, tc.body) })
		if len(outer) != 1 || !strings.HasPrefix(outer[0], tc.want) {
			t.Errorf("%s: outer failures %q, want one starting %q", name, outer, tc.want)
		}
	}
}
