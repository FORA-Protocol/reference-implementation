package main

import (
	"context"
	"os"
	"os/exec"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
)

// TestHelperMain runs main() in a child process for TestLogLevelSetting.
func TestHelperMain(t *testing.T) { testutil.RunMainAsHelper(t, main) }

// consoleBoot runs the console's main() in a child for a boot test. Its
// children carry the status listener's certificate, which the boot reads
// before the database.
func consoleBoot(t *testing.T) testutil.Boot {
	t.Helper()
	certFile, keyFile := writeServerCertificate(t)
	return testutil.Boot{
		Command: func(ctx context.Context) *exec.Cmd {
			return exec.CommandContext(ctx, os.Args[0])
		},
		Helper:    "TestHelperMain",
		ExitEvent: "console.exit",
		DSNVar:    "CONSOLE_DSN",
		Required: []string{
			"CONSOLE_STATUS_TLS_CERT_FILE=" + certFile, "CONSOLE_STATUS_TLS_KEY_FILE=" + keyFile,
		},
	}
}

// TestLogLevelSetting pins CONSOLE_LOG_LEVEL through the binary's own main(): the
// variable main reads, a value that is not a level refusing the boot before
// anything runs, and the level it read being applied. AssertLogLevelContract
// says what each case can observe on this boot path.
func TestLogLevelSetting(t *testing.T) {
	t.Parallel()
	testutil.AssertLogLevelContract(t, testutil.LogLevelContract{Boot: consoleBoot(t), Var: "CONSOLE_LOG_LEVEL"})
}
