package testutil

import "testing"

// FailuresOf runs body against the recorder StrictXFail uses and returns the
// message of each failure body reported, without failing tb. It is how a test
// checks that a check of its own refuses what it should: the check runs on the
// recorder, and the test asserts on the messages. A body that panics, fails
// without a message or skips fails tb, since none of those leaves a message to
// assert on, and an empty result would read as "refused nothing".
func FailuresOf(tb testing.TB, body func(tb testing.TB)) []string {
	tb.Helper()
	result := runRecorded(tb, body).seal()
	switch {
	case result.panicked != "":
		tb.Fatalf("FailuresOf: body panicked: %s", result.panicked)
	case result.failed && len(result.failures) == 0:
		tb.Fatalf("FailuresOf: body failed without a message")
	case result.skipped:
		tb.Fatalf("FailuresOf: body skipped: %s", result.skipReason)
	}
	return result.messages()
}
