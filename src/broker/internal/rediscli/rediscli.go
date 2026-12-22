// Package rediscli wires a go-redis client for the Broker. Returns nil when
// no DSN is configured so callers can fall back to in-process behavior
// (demo-friendly).
package rediscli

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/redis/go-redis/v9"
)

// ReplayKeyPrefix is the Redis key prefix of the Broker's replay records: the
// signatures its BrokerService has already accepted. The deployment's ACL,
// deploy/storage/redis/users.acl.template, lets the broker user touch keys
// under this prefix and under budget: only, so a change here needs the same
// change there. The ACL integration test in this package fails until the two
// agree.
const ReplayKeyPrefix = "httpsig:broker:replay:"

// Setup opens a redis client using the given DSN (redis://...), pings it once
// to confirm reachability, and returns the client. When dsn is empty it
// returns (nil, nil) — the Broker operates in Redis-less fallback mode.
func Setup(ctx context.Context, dsn string, logger *slog.Logger) (*redis.Client, error) {
	if dsn == "" {
		logger.Info("broker.redis.disabled")
		return nil, nil
	}
	opts, err := redis.ParseURL(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse redis dsn: %w", err)
	}
	client := redis.NewClient(opts)
	if pingErr := client.Ping(ctx).Err(); pingErr != nil {
		_ = client.Close()
		return nil, fmt.Errorf("redis ping: %w", pingErr)
	}
	logger.Info("broker.redis.ready", "addr", opts.Addr)
	return client, nil
}
