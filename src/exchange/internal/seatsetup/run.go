// Package seatsetup is the seat setup program, fora-seat: it creates a seat of
// the deployment, configures the shared deployment for it, checks it from
// outside and activates it (ADR-026, design S7).
//
// Each subcommand is a list of steps. Every step checks what exists and does
// only what is missing, so a run can be repeated: a second run of a seat that
// is set up changes nothing. Each step logs one structured line on stderr, and
// the last line on stdout is the run's Result as one JSON object. The exit
// status is 0 when every step is done, kept or skipped, 1 when a step failed, 2
// for bad input or input that conflicts with the stored seat, and 4 when a
// deadline expired.
//
// The resolver, the HTTP client and the clock are the caller's Deps, so a test
// drives the outside checks; the program itself reads only the environment of
// Env and its flags.
package seatsetup

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/clock"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/db"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/logging"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/internal/reqctx"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/db/sqlc"
	"gitlab.postindustria.com/pi-ai/prebid-agentic-content-access/src/exchange/internal/repo"
)

// Env is the program's configuration, read from the environment by its
// command. Each deployment value is the value the matching service has.
type Env struct {
	// DSN is the Exchange database (EXCHANGE_DSN).
	DSN string
	// LogLevel is EXCHANGE_LOG_LEVEL.
	LogLevel string
	// SeatDir is the seat directory mount (SEAT_DIR).
	SeatDir string
	// ExchangeDomain is the current seat's domain (EXCHANGE_DOMAIN). A seat
	// whose domain equals it is the current seat.
	ExchangeDomain string
	// OIDCIssuer is the publishers' issuer a sign-in must redirect into
	// (CONSOLE_OIDC_ISSUER).
	OIDCIssuer string
	// LegalPath is the deployment's legal document path, set only when the
	// deployment serves shared terms (SEAT_LEGAL_PATH).
	LegalPath string
	// StatusURL is the console's status route (CONSOLE_STATUS_URL), an https
	// URL.
	StatusURL string
	// StatusCAFile is the PEM file of the CA the status route's certificate
	// chains to, the only root the run trusts for that route
	// (CONSOLE_STATUS_CA_FILE).
	StatusCAFile string
}

// Resolver looks up a hostname's addresses. *net.Resolver is the production
// one.
type Resolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

// Deps are what a run reaches the outside world through.
type Deps struct {
	Resolver Resolver
	// HTTP is the client a check's HTTP requests are made with, except the
	// read of the console's status route, which keeps this client's settings
	// and replaces its transport with one built from CONSOLE_STATUS_CA_FILE. A
	// check never follows a redirect, whatever the client's own policy.
	HTTP   *http.Client
	Clock  clock.Clock
	Stdout io.Writer
	Stderr io.Writer
}

// command is one subcommand: its whole-run deadline and its steps.
type command struct {
	deadline time.Duration
	run      func(ctx context.Context, r *runner, args []string) error
}

// commands are the subcommands. A subcommand in its own file adds its entry
// here.
var commands = map[string]command{
	"prepare":  {deadline: 3 * time.Minute, run: prepare},
	"activate": {deadline: 5 * time.Minute, run: activate},
	"suspend":  {deadline: 5 * time.Minute, run: suspend},
	"resume":   {deadline: 5 * time.Minute, run: resume},
	"rotate":   {deadline: 5 * time.Minute, run: rotate},
	"status":   {deadline: time.Minute, run: status},
}

// runner is one run: its configuration, its dependencies, the database and the
// steps recorded so far.
type runner struct {
	env  Env
	deps Deps
	rec  *recorder
	pool *pgxpool.Pool
}

// Run runs the subcommand args[0] with the flags that follow it, and returns
// the exit status.
func Run(ctx context.Context, args []string, env Env, deps Deps) int {
	// The run's logger writes to the caller's stderr and is not installed as
	// the process default: the command installs that, so a test's runs do not
	// write into each other's output.
	// The run's request id is on every log line, on the result line and on
	// every check it sends, so a failed run's lines can be joined to each other
	// and to what the services it reached logged.
	ctx = reqctx.WithID(ctx, reqctx.IDOrNew(ctx))
	requestID := reqctx.IDFromContext(ctx)
	level, logErr := logging.ParseLevel(env.LogLevel)
	logger := slog.New(slog.NewJSONHandler(deps.Stderr, &slog.HandlerOptions{Level: level})).
		With("request_id", requestID)
	r := &runner{env: env, deps: deps, rec: &recorder{log: logger, res: Result{RequestID: requestID, Steps: []Step{}}}}
	if logErr != nil {
		return r.rec.finish(ctx, deps.Stdout, inputError("EXCHANGE_LOG_LEVEL: %w", logErr))
	}
	if len(args) == 0 {
		return r.rec.finish(ctx, deps.Stdout,
			inputError("name a subcommand: prepare, activate, suspend, resume, rotate or status"))
	}
	cmd, ok := commands[args[0]]
	if !ok {
		return r.rec.finish(ctx, deps.Stdout, inputError("unknown subcommand %q", args[0]))
	}
	if env.DSN == "" {
		return r.rec.finish(ctx, deps.Stdout, inputError("EXCHANGE_DSN is not set"))
	}
	ctx, cancel := context.WithTimeout(ctx, cmd.deadline)
	defer cancel()
	pool, err := db.Open(ctx, db.Config{DSN: env.DSN}, logger)
	if err != nil {
		return r.rec.finish(ctx, deps.Stdout, failure("open the Exchange database: %w", err))
	}
	defer pool.Close()
	r.pool = pool
	err = cmd.run(ctx, r, args[1:])
	if errors.Is(ctx.Err(), context.DeadlineExceeded) && err != nil {
		err = &Error{Kind: KindDeadline, Err: err}
	}
	return r.rec.finish(ctx, deps.Stdout, err)
}

// lockSeat takes the seat's run lock, held until the run ends. It is taken in
// the program, not by the host script, so it covers the process that writes:
// a container whose host command was killed keeps running, and keeps the lock
// until it ends, so a second run for the seat cannot overlap it. The host
// script's own lock is another file, so the run never waits on its caller.
func (r *runner) lockSeat(ctx context.Context, tenantID string) (func(), error) {
	dir := filepath.Join(r.env.SeatDir, "locks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, failure("create the lock folder: %w", err)
	}
	return r.lockFile(ctx, filepath.Join(dir, tenantID+".run.lock"), "seat's run lock")
}

// seats is the seat-writing port.
func (r *runner) seats() repo.SeatProvisionRepo { return repo.NewSeatProvisionRepo() }

// readSeat reads the seat tenantID, and records it in the result.
func (r *runner) readSeat(ctx context.Context, tenantID string) (repo.Tenant, error) {
	t, err := repo.NewTenantReadRepo(sqlc.New(r.pool)).ByID(ctx, tenantID)
	if errors.Is(err, repo.ErrTenantNotFound) {
		return repo.Tenant{}, inputError("there is no seat %q: run prepare first", tenantID)
	}
	if err != nil {
		return repo.Tenant{}, failure("read the seat: %w", err)
	}
	r.noteSeat(t)
	return t, nil
}

// noteSeat records the seat's identity and status in the result.
func (r *runner) noteSeat(t repo.Tenant) {
	res := &r.rec.res
	res.Domain, res.ConsoleHostname, res.Status = t.Domain, t.ConsoleHostname, string(t.Status)
	res.CurrentSeat = r.isCurrent(t.Domain)
}

// isCurrent reports whether domain is the current seat's.
func (r *runner) isCurrent(domain string) bool {
	return r.env.ExchangeDomain != "" && sameHost(domain, r.env.ExchangeDomain)
}

// inTx runs fn in one transaction.
func (r *runner) inTx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	return db.WithTx(ctx, r.pool, fn)
}
