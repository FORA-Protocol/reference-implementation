//go:build integration

package rediscli_test

import (
	"context"
	"fmt"
	"os"
	"testing"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
)

// sharedRedis is the package's single Redis container, loading the
// deployment's ACL. TestMain brings it up once; each test resets it. Written
// once before m.Run and read-only thereafter, so the serial integration tests
// need no synchronization.
var sharedRedis *testutil.SharedACLRedis

// TestMain brings up the Redis container for the whole package. The os.Exit
// is delegated to runIntegrationMain so the container-terminate defer runs
// (os.Exit would skip it).
func TestMain(m *testing.M) {
	os.Exit(runIntegrationMain(m))
}

func runIntegrationMain(m *testing.M) int {
	rdb, cleanup, err := testutil.StartSharedACLRedis(context.Background(), testutil.DiscardLogger())
	if err != nil {
		fmt.Fprintf(os.Stderr, "start shared acl redis: %v\n", err)
		return 1
	}
	defer cleanup()
	sharedRedis = rdb
	return m.Run()
}

// acquireRedis resets the shared Redis to empty databases at the start of a
// test, so a test that panics cannot leave keys for the next one.
func acquireRedis(t *testing.T) *testutil.SharedACLRedis {
	t.Helper()
	if err := sharedRedis.Reset(context.Background()); err != nil {
		t.Fatalf("reset shared acl redis: %v", err)
	}
	return sharedRedis
}
