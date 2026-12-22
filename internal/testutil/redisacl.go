//go:build integration

package testutil

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/redis/go-redis/v9"
	"github.com/testcontainers/testcontainers-go"
)

// redisACLTemplate is the deployment's Redis ACL, relative to the repository
// root. The deployed stacks render it with Terraform, the e2e stack with its
// redis-acl service, and StartSharedACLRedis with RenderRedisACL.
const redisACLTemplate = "deploy/storage/redis/users.acl.template"

// redisACLContainerPath is where the rendered ACL sits inside the container.
// /data exists in the redis image, and its entrypoint hands it to the redis user.
const redisACLContainerPath = "/data/users.acl"

// redisACLTestLogins are the test passwords StartSharedACLRedis renders the
// template with, one for each user the template lets log in.
var redisACLTestLogins = map[string]string{
	"broker": "test-redis-broker-login",
	"health": "test-redis-health-login",
	"ops":    "test-redis-ops-login",
}

// unfilledSlot matches a password slot a rendering left in the ACL. The slot
// pattern is narrower than "@": the ACL's category rules (-@all, +@all) hold
// "@" too.
var unfilledSlot = regexp.MustCompile(`@[A-Z_]+_SHA256@`)

// RenderRedisACL fills each user's password slot in the ACL template,
// @<USER>_PASSWORD_SHA256@, with the lowercase hex SHA-256 of that user's
// password, and changes nothing else: the rule the Terraform module and the
// e2e stack apply too. It refuses a result that still holds a slot, as Redis
// would.
func RenderRedisACL(template string, logins map[string]string) (string, error) {
	rendered := template
	for user, secret := range logins {
		sum := sha256.Sum256([]byte(secret))
		slot := "@" + strings.ToUpper(user) + "_PASSWORD_SHA256@"
		rendered = strings.ReplaceAll(rendered, slot, hex.EncodeToString(sum[:]))
	}
	if slot := unfilledSlot.FindString(rendered); slot != "" {
		return "", fmt.Errorf("redis acl: slot %s left unfilled", slot)
	}
	return rendered, nil
}

// SharedACLRedis is one redis:7-alpine container that loads the deployment's
// ACL, rendered with redisACLTestLogins. Tests reach it the way a service
// does, through a REDIS_URL from URL, so they run under the same rules as the
// deployed stacks.
type SharedACLRedis struct {
	addr string
	// ops is logged in as the ops user, for Reset only.
	ops *redis.Client
}

// URL is a REDIS_URL for database db, logged in as user with secret. An empty
// user leaves the login out.
func (s *SharedACLRedis) URL(user, secret string, db int) string {
	u := url.URL{Scheme: "redis", Host: s.addr, Path: "/" + strconv.Itoa(db)}
	if user != "" {
		u.User = url.UserPassword(user, secret)
	}
	return u.String()
}

// Login is the test password the template's user was rendered with.
func (s *SharedACLRedis) Login(user string) string {
	return redisACLTestLogins[user]
}

// Reset clears every database (FLUSHALL, as ops). Like SharedRedis.Reset, it
// is fixture lifecycle, not test arrange/assert state access.
func (s *SharedACLRedis) Reset(ctx context.Context) error {
	if err := s.ops.FlushAll(ctx).Err(); err != nil {
		return fmt.Errorf("flush shared acl redis: %w", err)
	}
	return nil
}

// StartSharedACLRedis renders the deployment's ACL with the test passwords,
// runs redis:7-alpine with it, and returns a handle plus a cleanup func for
// the caller (TestMain) to defer.
func StartSharedACLRedis(ctx context.Context, logger *slog.Logger) (*SharedACLRedis, func(), error) {
	root, err := repoRoot()
	if err != nil {
		return nil, nil, err
	}
	template, err := os.ReadFile(filepath.Clean(filepath.Join(root, redisACLTemplate)))
	if err != nil {
		return nil, nil, fmt.Errorf("read redis acl template: %w", err)
	}
	acl, err := RenderRedisACL(string(template), redisACLTestLogins)
	if err != nil {
		return nil, nil, err
	}
	c, ops, err := runRedis(ctx, redisLogin{user: "ops", secret: redisACLTestLogins["ops"]},
		testcontainers.WithFiles(testcontainers.ContainerFile{
			Reader:            strings.NewReader(acl),
			ContainerFilePath: redisACLContainerPath,
			FileMode:          0o644,
		}),
		testcontainers.WithCmd("redis-server", "--save", "", "--aclfile", redisACLContainerPath),
	)
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() {
		if closeErr := ops.Close(); closeErr != nil {
			logger.Warn("close shared acl redis", "err", closeErr)
		}
		if termErr := c.Terminate(context.Background()); termErr != nil {
			logger.Warn("terminate shared acl redis", "err", termErr)
		}
	}
	return &SharedACLRedis{addr: ops.Options().Addr, ops: ops}, cleanup, nil
}
