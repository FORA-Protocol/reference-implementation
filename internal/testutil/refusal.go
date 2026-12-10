package testutil

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/runhttp/runhttptest"
)

// Boot is how a boot test runs one service binary's main() in a child: the
// command and helper test that re-execute it, the settings it starts from, and
// the record that ends a boot main() stops.
type Boot struct {
	// Command re-executes the current test binary with no arguments of its own,
	// exec.CommandContext(ctx, os.Args[0]). The caller builds it in its own
	// _test.go file (see RunHelper).
	Command func(ctx context.Context) *exec.Cmd
	// Helper is the test whose body is RunMainAsHelper(t, main).
	Helper string
	// ExitEvent is the record main() writes when the service refuses to start,
	// such as broker.exit.
	ExitEvent string
	// DSNVar is the service's database variable. A child runs with it empty
	// unless the caller's env sets it, so each boot that gets past the setting
	// under test stops at the missing database, deterministically and without
	// touching a network.
	DSNVar string
	// Required holds KEY=value settings a child also runs with unless the
	// caller's env replaces one: the ones the service refuses to boot without
	// before it reaches the database.
	Required []string
}

// Refusal is what the log of a boot refused on a setting must show.
type Refusal struct {
	// Named are the texts the exit record's err must hold: the setting's name,
	// or the refusal's own wording. The output must also hold the first one,
	// so it is the one that names the setting.
	Named []string
	// Value is the refused value, which no output may repeat, as no output
	// may repeat runhttptest.RefusedPassword. "" when there is no value to
	// hide.
	Value string
}

// AssertRefused runs main() with b.Required and env and fails unless the boot
// was refused on a setting: exit 1, the exit record last, its err holding
// every text of r.Named, and no output repeating r.Value or
// runhttptest.RefusedPassword. A setting in env replaces the one b.Required
// gives, so env can unset one with "KEY=". A Refusal with no Named text fails
// the test, since a refusal must name its setting.
func AssertRefused(tb testing.TB, b Boot, r Refusal, env ...string) BootStop {
	tb.Helper()
	if len(r.Named) == 0 {
		tb.Fatal("Refusal.Named is empty: it must hold at least the name of the refused setting")
	}
	stop := AssertBootStopped(tb, b, env...)
	for _, want := range r.Named {
		if !strings.Contains(stop.Err, want) {
			tb.Fatalf("exit record err = %q, want it to hold %q", stop.Err, want)
		}
	}
	runhttptest.AssertRefusalTextNamesOnly(tb, stop.Output, r.Named[0], r.Value, runhttptest.RefusedPassword)
	return stop
}

// AssertRefusedBeforeDatabase is AssertRefused for a boot refused before it
// reached the database: it also fails when any output names b.DSNVar.
func AssertRefusedBeforeDatabase(tb testing.TB, b Boot, r Refusal, env ...string) BootStop {
	tb.Helper()
	stop := AssertRefused(tb, b, r, env...)
	if strings.Contains(stop.Output, b.DSNVar) {
		tb.Fatalf("the boot went past the setting to the database:\n%s", stop.Output)
	}
	return stop
}

// BootStop is how a boot that main() stopped ended.
type BootStop struct {
	// Records are every record the child wrote.
	Records []map[string]any
	// Err is the err of the last record, the exit record.
	Err string
	// Output is the child's stdout and stderr together.
	Output string
}

// AssertBootStopped runs main() in a child with b.DSNVar empty, b.Required and
// env, a later setting replacing an earlier one, and fails unless the boot
// exited 1 with b.ExitEvent as its last record: a main() that returned fails
// it.
func AssertBootStopped(tb testing.TB, b Boot, env ...string) BootStop {
	tb.Helper()
	base := append([]string{b.DSNVar + "="}, b.Required...)
	res := RunHelper(tb, b.Command(tb.Context()), b.Helper, append(base, env...)...)
	records := DecodeRecords(tb, res.Stdout)
	if res.Code != 1 || len(records) == 0 {
		tb.Fatalf("exit %d with %d records, want exit 1 ending in %s:\n%s", res.Code, len(records), b.ExitEvent, res.Stdout)
	}
	last := records[len(records)-1]
	if last["msg"] != b.ExitEvent {
		tb.Fatalf("last record = %v, want %s", last, b.ExitEvent)
	}
	errText, _ := last["err"].(string)
	return BootStop{Records: records, Err: errText, Output: string(res.Stdout) + string(res.Stderr)}
}
