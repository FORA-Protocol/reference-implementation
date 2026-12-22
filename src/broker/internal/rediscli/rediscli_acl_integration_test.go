//go:build integration

package rediscli_test

// These tests run the Broker's real Redis code against a Redis that loads the
// deployment's ACL, deploy/storage/redis/users.acl.template, rendered by the
// rule the deployed stacks use. The subject is that ACL: what it lets the
// Broker's user do, and what it refuses to everyone else. Its only interface is
// Redis's command interface, so the refusals are driven with raw commands, and
// every effect the Broker relies on is read back through the Broker's own code:
// rediscli.Setup, the replay store and the budget service. The rules of every
// user are read back as ops through ACL LIST, Redis's own listing of the loaded
// ACL, and must be exactly the expected ones, so a rule added to the file fails
// a test even when no refusal below covers it.

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/replay"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/testutil"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/broker/internal/budget"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/broker/internal/rediscli"
)

// setupAs opens a client the way the Broker does at boot, logged in as user.
func setupAs(t *testing.T, rdb *testutil.SharedACLRedis, user string, db int) *redis.Client {
	t.Helper()
	client, err := rediscli.Setup(context.Background(), rdb.URL(user, rdb.Login(user), db), testutil.DiscardLogger())
	if err != nil {
		t.Fatalf("rediscli.Setup as %s on database %d: %v", user, db, err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// aclRules maps each user ACL LIST reports to that user's rules, sorted. Each
// password hash becomes "#", so the test compares how many passwords a user
// has, not the test passwords. The sanitize-payload flag is left out: Redis
// gives it to every user unless the file says otherwise.
func aclRules(t *testing.T, ops *redis.Client) map[string][]string {
	t.Helper()
	lines, err := ops.ACLList(context.Background()).Result()
	if err != nil {
		t.Fatalf("ACL LIST as ops: %v", err)
	}
	users := make(map[string][]string, len(lines))
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "user" {
			t.Fatalf("ACL LIST line %q does not start with user <name>", line)
		}
		rules := []string{}
		for _, rule := range fields[2:] {
			if rule == "sanitize-payload" {
				continue
			}
			if strings.HasPrefix(rule, "#") {
				rule = "#"
			}
			rules = append(rules, rule)
		}
		slices.Sort(rules)
		users[fields[1]] = rules
	}
	return users
}

func TestACL_GivesEachUserExactlyItsRules(t *testing.T) {
	rdb := acquireRedis(t)
	ops := setupAs(t, rdb, "ops", 0)
	// The rules of users.acl.template as Redis reports them, "#" being one
	// password hash. default has no password and is off, so nobody can log in
	// as it. The broker's replay keys are the prefix its wiring uses.
	want := map[string][]string{
		"default": {"off", "resetchannels", "-@all"},
		"broker": {
			"on", "#", "resetchannels", "-@all",
			"+ping", "+client|setinfo", "+select", "+get", "+set", "+exists", "+incrby", "+expire", "+multi", "+exec",
			"~" + rediscli.ReplayKeyPrefix + "*", "~budget:*",
		},
		"health": {"on", "#", "resetchannels", "-@all", "+ping"},
		"ops":    {"on", "#", "~*", "&*", "+@all"},
	}
	for _, rules := range want {
		slices.Sort(rules)
	}
	if got := aclRules(t, ops); !maps.EqualFunc(got, want, slices.Equal[[]string]) {
		t.Fatalf("ACL users and their rules:\n got  %v\n want %v", got, want)
	}
}

func TestSetup_TheBrokerUserRunsTheBrokersRedisCode(t *testing.T) {
	rdb := acquireRedis(t)
	ctx := context.Background()
	// Database 1 as well: a REDIS_URL may name any database, and the client
	// then sends SELECT, which the ACL has to allow.
	for _, db := range []int{0, 1} {
		client := setupAs(t, rdb, "broker", db)

		store := replay.NewStore(client, rediscli.ReplayKeyPrefix)
		first, err := store.SeenOrAdd(ctx, "kid-1", "sig-1", replay.ReplayTTL)
		if err != nil || first {
			t.Fatalf("database %d: first sight of a signature = (seen %v, %v), want (false, nil)", db, first, err)
		}
		again, err := store.SeenOrAdd(ctx, "kid-1", "sig-1", replay.ReplayTTL)
		if err != nil || !again {
			t.Fatalf("database %d: the same signature again = (seen %v, %v), want (true, nil)", db, again, err)
		}

		spend := budget.Select(client, 0, clock.NewDeterministic(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)))
		if err := spend.Record(ctx, "agent-1", 250); err != nil {
			t.Fatalf("database %d: record spend: %v", db, err)
		}
		decision, err := spend.Check(ctx, "agent-1", 1000)
		if err != nil || decision.Consumed != 250 {
			t.Fatalf("database %d: check after a 250 spend = (consumed %d, %v), want (250, nil)", db, decision.Consumed, err)
		}
	}
}

func TestSetup_RefusesToStartWithoutAValidLogin(t *testing.T) {
	rdb := acquireRedis(t)
	cases := []struct {
		name, url, want string
	}{
		{"no login", rdb.URL("", "", 0), "NOAUTH"},
		{"a wrong password", rdb.URL("broker", "not-the-broker-login", 0), "WRONGPASS"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, err := rediscli.Setup(context.Background(), tc.url, testutil.DiscardLogger())
			if err == nil {
				_ = client.Close()
				t.Fatal("rediscli.Setup succeeded; the Broker would start against Redis without a valid login")
			}
			if client != nil {
				t.Fatal("rediscli.Setup returned a client together with its error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("rediscli.Setup error = %q, want it to report %s", err, tc.want)
			}
		})
	}
}

func TestBrokerUser_IsRefusedDestructiveCommandsAndForeignKeys(t *testing.T) {
	rdb := acquireRedis(t)
	ctx := context.Background()
	client := setupAs(t, rdb, "broker", 0)
	store := replay.NewStore(client, rediscli.ReplayKeyPrefix)
	if _, err := store.SeenOrAdd(ctx, "kid-1", "sig-1", replay.ReplayTTL); err != nil {
		t.Fatalf("record a signature: %v", err)
	}

	// Each value would be harmless if the ACL let it through, so a refusal that
	// stops working fails this test without breaking the shared container.
	refused := []struct {
		name string
		run  func() error
	}{
		{"FLUSHALL", func() error { return client.FlushAll(ctx).Err() }},
		{"FLUSHDB", func() error { return client.FlushDB(ctx).Err() }},
		{"DEL", func() error { return client.Del(ctx, rediscli.ReplayKeyPrefix+"other").Err() }},
		{"KEYS", func() error { return client.Keys(ctx, "*").Err() }},
		{"CONFIG SET", func() error { return client.ConfigSet(ctx, "maxmemory-policy", "noeviction").Err() }},
		{"EVAL", func() error { return client.Eval(ctx, "return 1", nil).Err() }},
		{"REPLICAOF", func() error { return client.Do(ctx, "REPLICAOF", "NO", "ONE").Err() }},
		{"SET outside its prefixes", func() error { return client.Set(ctx, "httpsig:exchange:replay:x", "1", 0).Err() }},
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.run(); err == nil || !strings.HasPrefix(err.Error(), "NOPERM") {
				t.Fatalf("%s as broker = %v, want a NOPERM refusal", tc.name, err)
			}
		})
	}

	// The refused FLUSHALL, FLUSHDB and DEL removed nothing: the Broker's own
	// store still finds the record it wrote.
	seen, err := store.Seen(ctx, "kid-1", "sig-1")
	if err != nil || !seen {
		t.Fatalf("replay record after the refusals = (seen %v, %v), want (true, nil)", seen, err)
	}
}

func TestHealthUser_IsRefusedAWrite(t *testing.T) {
	rdb := acquireRedis(t)
	// rediscli.Setup pings, so it succeeding is the PING the healthcheck runs.
	client := setupAs(t, rdb, "health", 0)
	err := client.Set(context.Background(), rediscli.ReplayKeyPrefix+"x", "1", 0).Err()
	if err == nil || !strings.HasPrefix(err.Error(), "NOPERM") {
		t.Fatalf("SET as health = %v, want a NOPERM refusal", err)
	}
}
