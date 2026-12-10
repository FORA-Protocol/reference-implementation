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

// TestLogLevelSetting pins EXCHANGE_LOG_LEVEL through the binary's own main(): the
// variable main reads, a value that is not a level refusing the boot before
// anything runs, and the level it read being applied. AssertLogLevelContract
// says what each case can observe on this boot path.
func TestLogLevelSetting(t *testing.T) {
	t.Parallel()
	testutil.AssertLogLevelContract(t, testutil.LogLevelContract{
		Boot: testutil.Boot{
			Command: func(ctx context.Context) *exec.Cmd {
				return exec.CommandContext(ctx, os.Args[0])
			},
			Helper:    "TestHelperMain",
			ExitEvent: "exchange.exit",
			DSNVar:    "EXCHANGE_DSN",
			Required:  []string{"EXCHANGE_BROKER_WELLKNOWN_URL=" + requiredBrokerURL},
		},
		Var: "EXCHANGE_LOG_LEVEL",
		// The boot's one INFO line before it stops at the missing database.
		BootInfoEvent: "registration settings resolved",
	})
}
