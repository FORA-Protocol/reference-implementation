package testutil

import (
	"strings"
	"testing"
)

// Each refusal check fails with a message, and runs no boot, when its Refusal
// names nothing.
func TestRefusalChecksRefuseAnEmptyNamedList(t *testing.T) {
	for name, check := range map[string]func(testing.TB, Boot, Refusal, ...string) BootStop{
		"AssertRefused":               AssertRefused,
		"AssertRefusedBeforeDatabase": AssertRefusedBeforeDatabase,
	} {
		got := FailuresOf(t, func(tb testing.TB) { check(tb, Boot{}, Refusal{Value: "v"}) })
		if len(got) != 1 || !strings.Contains(got[0], "Refusal.Named is empty") {
			t.Errorf("%s with no Named text: failures %q, want one saying Refusal.Named is empty", name, got)
		}
	}
}
