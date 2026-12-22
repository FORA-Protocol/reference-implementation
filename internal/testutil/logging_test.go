package testutil

import (
	"strings"
	"testing"
)

// sampleRecords is a decoded log stream as a boot test gets it back: one event
// at WARN, one event written twice, and a record whose other field holds the
// first event's name without being that event.
func sampleRecords() []map[string]any {
	return []map[string]any{
		{"msg": "svc.warned", "level": "WARN", "setting": "X"},
		{"msg": "svc.twice", "level": "INFO"},
		{"msg": "svc.twice", "level": "INFO"},
		{"msg": "svc.other", "level": "INFO", "detail": "svc.warned"},
	}
}

// RecordsWithMessage matches the msg exactly: a record that only mentions the
// event in another field is not returned, and an event nothing wrote returns
// nothing.
func TestRecordsWithMessage_ReturnsOnlyTheEventsOwnRecords(t *testing.T) {
	t.Parallel()
	got := RecordsWithMessage(sampleRecords(), "svc.warned")
	if len(got) != 1 || got[0]["setting"] != "X" {
		t.Fatalf("RecordsWithMessage(svc.warned) = %v, want only the WARN record", got)
	}
	if got := RecordsWithMessage(sampleRecords(), "svc.absent"); len(got) != 0 {
		t.Fatalf("RecordsWithMessage(svc.absent) = %v, want none", got)
	}
}

// AssertRecordOnce refuses a record at another level, and refuses no record or
// two. A wrong level is an error that still returns the record, so the caller can
// check its other fields; a wrong count stops the test before anything returns.
func TestAssertRecordOnce_RefusesAWrongLevelOrCount(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		event, level string
		// want is the one failure the check must report; "" when it must pass.
		want string
		// returns is whether the check returns the record: it stops the test
		// on a wrong count.
		returns bool
	}{
		"one record at the level":       {"svc.warned", "WARN", "", true},
		"one record at another level":   {"svc.warned", "INFO", "svc.warned logged at WARN, want INFO", true},
		"no record":                     {"svc.absent", "INFO", "0 svc.absent records, want exactly 1", false},
		"the same record written twice": {"svc.twice", "INFO", "2 svc.twice records, want exactly 1", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var got map[string]any
			failures := FailuresOf(t, func(tb testing.TB) {
				got = AssertRecordOnce(tb, sampleRecords(), tc.event, tc.level)
			})
			assertOneFailure(t, failures, tc.want)
			if returned := got != nil; returned != tc.returns {
				t.Fatalf("check returned %v; want a return %v", got, tc.returns)
			}
			if tc.returns && got["msg"] != tc.event {
				t.Errorf("returned record %v, want the %s record", got, tc.event)
			}
		})
	}
}

// LogCapture's own check reads the records it captured through the same
// helpers: a record logged at WARN passes as WARN and fails as INFO.
func TestLogCapture_AssertLoggedOnceChecksTheCapturedRecord(t *testing.T) {
	t.Parallel()
	capture, logger := NewLogCapture()
	logger.Warn("svc.warned", "setting", "X")

	if got := capture.AssertLoggedOnce(t, "svc.warned", "WARN"); got["setting"] != "X" {
		t.Errorf("AssertLoggedOnce returned %v, want the record carrying setting X", got)
	}
	failures := FailuresOf(t, func(tb testing.TB) { capture.AssertLoggedOnce(tb, "svc.warned", "INFO") })
	assertOneFailure(t, failures, "svc.warned logged at WARN, want INFO")
}

// AssertNeverLogged refuses a value found in any record, passes a capture that
// never wrote it, and refuses an empty value, which would match every record.
func TestLogCapture_AssertNeverLoggedRefusesAValueInAnyRecord(t *testing.T) {
	t.Parallel()
	capture, logger := NewLogCapture()
	logger.Info("svc.event", "contact", "mailto:someone@publisher.example")

	assertOneFailure(t, FailuresOf(t, func(tb testing.TB) {
		capture.AssertNeverLogged(tb, "someone@publisher.example", "the address")
	}), "a log record carries the address")
	assertOneFailure(t, FailuresOf(t, func(tb testing.TB) {
		capture.AssertNeverLogged(tb, "nobody@publisher.example", "another address")
	}), "")
	assertOneFailure(t, FailuresOf(t, func(tb testing.TB) {
		capture.AssertNeverLogged(tb, "", "nothing")
	}), "needs a value to look for")
}

// assertOneFailure fails t unless failures is empty when want is "", or holds
// exactly one message containing want.
func assertOneFailure(t *testing.T, failures []string, want string) {
	t.Helper()
	if want == "" {
		if len(failures) != 0 {
			t.Fatalf("failures %q, want none", failures)
		}
		return
	}
	if len(failures) != 1 || !strings.Contains(failures[0], want) {
		t.Fatalf("failures %q, want exactly one containing %q", failures, want)
	}
}
