package testutil

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// mainReturnedExit marks a child whose main() returned instead of exiting.
// No boot test lets a service boot: AssertBootStopped, which every one of them
// runs, wants exit 1. So every main() they run must end in os.Exit(1); this
// code turns one that returned into a visible failure rather than an exit
// status that happens to match.
const mainReturnedExit = 42

// RunMainAsHelper is the body of the helper test, Boot.Helper, through which a
// boot test runs a service's main() in a child. Outside a helper process it
// skips, so a normal test run never calls main() in-process.
func RunMainAsHelper(t *testing.T, main func()) {
	if !InHelperProcess(t) {
		t.Skip("helper process for a boot test; run via subprocess only")
	}
	os.Args = os.Args[:1]
	main()
	os.Exit(mainReturnedExit)
}

// LogLevelContract describes one service binary's log-level setting: how its
// boot runs, and the level variable that boot reads.
type LogLevelContract struct {
	Boot
	// Var is the level variable, such as BROKER_LOG_LEVEL.
	Var string
	// BootInfoEvent is an INFO record the service's boot writes before it stops
	// at the missing database, when there is one. It lets the contract see the
	// INFO threshold itself: the record is required when the variable is unset,
	// and ERROR must hide it. Leave it empty for a service whose boot writes
	// nothing between DEBUG and ERROR before that stop.
	BootInfoEvent string
}

// AssertLogLevelContract drives a service's main() in child processes and pins
// the part of the level setting that belongs to that binary: main reads its own
// variable, refuses a bad value before anything else runs, and applies the
// level it read.
//
//   - a value that is not a level stops start-up before anything else runs:
//     exit 1 and exactly one record, the exit record, naming the variable;
//   - unset writes no DEBUG record, and writes BootInfoEvent when there is one;
//   - debug, in any case, adds DEBUG records;
//   - ERROR writes only ERROR records, so BootInfoEvent is gone too.
//
// Which records each level keeps is pinned once, by the internal/logging
// tests; the contract does not repeat that mapping per service. On a boot that
// writes nothing between DEBUG and ERROR before its stop, the unset and ERROR
// cases can only see the DEBUG record, which is why BootInfoEvent exists.
//
// The DEBUG cases depend on the one DEBUG record every service writes before
// its boot stops at the missing database: the database helper's "database
// disabled: no DSN set". If that line ever goes, the debug case fails rather
// than passing on a stream that happened to hold no DEBUG line.
func AssertLogLevelContract(t *testing.T, c LogLevelContract) {
	t.Helper()
	t.Run("value that is not a level stops start-up", func(t *testing.T) {
		t.Parallel()
		stop := AssertRefusedBeforeDatabase(t, c.Boot, Refusal{Named: []string{c.Var + ": ", `"WARNING"`}}, c.Var+"=WARNING")
		if len(stop.Records) != 1 {
			t.Fatalf("%d records, want only the exit record: %v", len(stop.Records), stop.Records)
		}
		if rec := stop.Records[0]; rec["level"] != "ERROR" || !strings.HasPrefix(stop.Err, c.Var+": ") {
			t.Errorf("record = %v, want an ERROR %s whose err starts with %s", rec, c.ExitEvent, c.Var)
		}
	})
	t.Run("unset writes no DEBUG record", func(t *testing.T) {
		t.Parallel()
		records := AssertStoppedAtDatabase(t, c.Boot)
		if slices.ContainsFunc(records, isDebugRecord) {
			t.Errorf("unset %s wrote a DEBUG record: %v", c.Var, records)
		}
		if c.BootInfoEvent != "" && !slices.ContainsFunc(records, func(rec map[string]any) bool {
			return rec["msg"] == c.BootInfoEvent && rec["level"] == "INFO"
		}) {
			t.Errorf("unset %s did not write the INFO record %q: %v", c.Var, c.BootInfoEvent, records)
		}
	})
	t.Run("debug in any case adds DEBUG records", func(t *testing.T) {
		t.Parallel()
		records := AssertStoppedAtDatabase(t, c.Boot, c.Var+"=debug")
		if !slices.ContainsFunc(records, isDebugRecord) {
			t.Errorf("%s=debug wrote no DEBUG record: %v", c.Var, records)
		}
	})
	t.Run("ERROR writes only ERROR records", func(t *testing.T) {
		t.Parallel()
		for _, rec := range AssertStoppedAtDatabase(t, c.Boot, c.Var+"=ERROR") {
			if rec["level"] != "ERROR" {
				t.Errorf("%s=ERROR wrote a %v record: %v", c.Var, rec["level"], rec)
			}
		}
	})
}

// AssertStoppedAtDatabase runs main() with b.Required and env and fails unless
// the boot exited 1 at the missing database, which the exit record names: a
// boot that stopped earlier, or a main() that returned, fails it. It returns
// every record the child wrote.
func AssertStoppedAtDatabase(t *testing.T, b Boot, env ...string) []map[string]any {
	t.Helper()
	stop := AssertBootStopped(t, b, env...)
	if !strings.Contains(stop.Err, b.DSNVar+" is required") {
		t.Fatalf("exit record err = %q, want %s reporting %s is required", stop.Err, b.ExitEvent, b.DSNVar)
	}
	return stop.Records
}

func isDebugRecord(rec map[string]any) bool {
	return rec["level"] == "DEBUG"
}
