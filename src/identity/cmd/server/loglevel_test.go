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

// identityBoot runs the Identity Service's main() in a child for a boot test.
// Its children carry an https Broker URL, which the boot reads before the
// database.
var identityBoot = testutil.Boot{
	Command: func(ctx context.Context) *exec.Cmd {
		return exec.CommandContext(ctx, os.Args[0])
	},
	Helper:    "TestHelperMain",
	ExitEvent: "identity.exit",
	DSNVar:    "IDENTITY_DSN",
	Required:  []string{"IDENTITY_MCP_BROKER_URL=" + requiredBrokerURL},
}

// TestLogLevelSetting pins IDENTITY_LOG_LEVEL through the binary's own main(): the
// variable main reads, a value that is not a level refusing the boot before
// anything runs, and the level it read being applied. AssertLogLevelContract
// says what each case can observe on this boot path.
func TestLogLevelSetting(t *testing.T) {
	t.Parallel()
	testutil.AssertLogLevelContract(t, testutil.LogLevelContract{Boot: identityBoot, Var: "IDENTITY_LOG_LEVEL"})
}
