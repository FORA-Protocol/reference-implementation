// Package dirready waits until a new agent's key directory is served at the
// agent's public https address.
package dirready

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/FORA-Protocol/protocol/sdk/go/resolvers"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/forawellknown"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/guardedfetch"
)

// errNoSignedKey is a directory the read accepted that lists no key.
var errNoSignedKey = errors.New("the directory lists no key that signed it")

const (
	// DefaultBudget bounds the whole wait for one address.
	DefaultBudget = 45 * time.Second
	// DefaultPause separates two attempts.
	DefaultPause = time.Second
)

// Config wires a Checker. Client is required; Budget and Pause take the
// defaults above when zero or less, and a nil Clock is the system clock.
type Config struct {
	// Client is what both reads go through. Its Timeout and CheckRedirect are
	// replaced: see New.
	Client *http.Client
	// Clock judges the directory's response signatures.
	Clock  clock.Clock
	Budget time.Duration
	Pause  time.Duration
}

// Checker waits for an agent's address to serve its key directory.
type Checker struct {
	client *http.Client
	read   resolvers.OfferDirectoryFetcher
	budget time.Duration
	pause  time.Duration
}

// New builds a Checker, refusing a missing client.
//
// Each attempt is two requests over a copy of the client with no Timeout,
// returning a redirect as the answer (guardedfetch.KeepRedirect). The first only
// completes the handshake, held open for the rest of the budget; any answer to
// it ends it. The second reads the directory with
// forawellknown.NewDirectoryFetcher, and the attempt succeeds when that read
// lists a key.
func New(cfg Config) (*Checker, error) {
	if cfg.Client == nil {
		return nil, errors.New("dirready: Config.Client is required")
	}
	if cfg.Budget <= 0 {
		cfg.Budget = DefaultBudget
	}
	if cfg.Pause <= 0 {
		cfg.Pause = DefaultPause
	}
	client := *cfg.Client
	client.Timeout = 0
	client.CheckRedirect = guardedfetch.KeepRedirect
	if cfg.Clock == nil {
		cfg.Clock = clock.System{}
	}
	return &Checker{
		client: &client,
		read:   forawellknown.NewDirectoryFetcher(&client, cfg.Clock, 0),
		budget: cfg.Budget,
		pause:  cfg.Pause,
	}, nil
}

// Await returns nil once an attempt for https://host succeeds. Otherwise it
// returns an error that wraps why the wait ended and the last attempt's error:
// the budget running out (which wraps context.DeadlineExceeded), or the cause of
// ctx when the caller gave up first.
func (c *Checker) Await(ctx context.Context, host string) error {
	ranOut := fmt.Errorf("the %s wait ran out: %w", c.budget, context.DeadlineExceeded)
	ctx, cancel := context.WithTimeoutCause(ctx, c.budget, ranOut)
	defer cancel()
	url := resolvers.WBADirectoryURL("https", host)
	for {
		last := c.attempt(ctx, url, host)
		if last == nil {
			return nil
		}
		pause := time.NewTimer(c.pause)
		select {
		case <-ctx.Done():
			pause.Stop()
			return fmt.Errorf("dirready: %s: %w; last attempt: %w", url, context.Cause(ctx), last)
		case <-pause.C:
		}
	}
}

// attempt makes the handshake request, then reads host's directory, and
// returns why the attempt failed, or nil.
func (c *Checker) attempt(ctx context.Context, url, host string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDrain))
	_ = resp.Body.Close()
	file, err := c.read(ctx, host)
	if err != nil {
		return err
	}
	if len(file.GetKeys()) == 0 {
		return errNoSignedKey
	}
	return nil
}

// maxDrain bounds how much of the handshake's answer is read before the
// connection is released.
const maxDrain = 64 * 1024
